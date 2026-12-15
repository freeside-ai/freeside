package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func setUncordoned(e *Engine, simulator, desktopControl bool) {
	base := e.admission.environment.Base
	e.projectAuthoritySource = FixedProjectAuthority(ProjectAuthority{
		Repo: base.Repo, RepositoryID: base.RepositoryID, BaseRef: base.BaseRef,
		Simulator: simulator, DesktopControl: desktopControl,
	})
}

func addRunnerHost(t *testing.T, st *store.Store, id domain.ExecutionHostID, conditions ...domain.ExecutionHostCondition) {
	t.Helper()
	account := "runner"
	host := domain.ExecutionHost{
		ID: id, Name: string(id), RunAccount: domain.HostRunAccount{Name: &account},
		Reach:      &domain.HostReach{Address: string(id) + ".local", HostKey: "ssh-ed25519 AAAA" + string(id)},
		Conditions: []domain.HostObservedCondition{},
	}
	for _, condition := range conditions {
		host.Conditions = append(host.Conditions, domain.HostObservedCondition{Condition: condition, Since: agentTestAt})
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(t.Context(), host)
	}); err != nil {
		t.Fatal(err)
	}
}

func closedHost(id domain.ExecutionHostID, conditions ...domain.ExecutionHostCondition) domain.CordonedLaunchHost {
	return domain.CordonedLaunchHost{HostID: id, Conditions: append([]domain.ExecutionHostCondition{}, conditions...)}
}

func requireHostsClosed(t *testing.T, admitted bool, err error, hosts ...domain.CordonedLaunchHost) {
	t.Helper()
	if admitted || !errors.Is(err, errHostsClosed) || !errors.Is(err, domain.ErrCordonedLaunchCap) {
		t.Fatalf("admit = %t, %v; want every host closed", admitted, err)
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldCordonedLaunchCap || !invocationDispatchHold(err) {
		t.Fatalf("hold = %q, %t; want an invocation hold under cordoned_launch_cap", reason, ok)
	}
	want := domain.CordonedLaunchHold{Hosts: hosts}
	got := holdDetailFor(err).cordonedLaunch
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("hold fact = %+v, want %+v", got, want)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("hold fact: %v", err)
	}
}

func TestUncordonedWriterWaitsForAHostThatCanTakeIt(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.composeCordon()
	setUncordoned(f.engine, true, false)

	_, admitted, err := f.admitAs(t, domain.RoleImplementer)
	requireHostsClosed(t, admitted, err, closedHost(domain.DaemonHostID, domain.ExecutionHostNoSimulator))
	if err := recordLaunchOrder(t.Context(), f.store, f.engine.signet, f.run.ID,
		f.binding.invocation.ID, err, agentTestAt); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, _, waiting, err := tx.LaunchWait(t.Context(), f.binding.invocation.ID)
		if waiting {
			return errors.New("the held launch joined a launch order")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	full := errors.Join(store.ErrUncordonedUnplaced, &domain.CordonedLaunchCapError{})
	if err := recordLaunchOrder(t.Context(), f.store, f.engine.signet, f.run.ID,
		f.binding.invocation.ID, full, agentTestAt); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, _, waiting, err := tx.LaunchWait(t.Context(), f.binding.invocation.ID)
		if waiting {
			return errors.New("the unplaced launch joined a launch order")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	addRunnerHost(t, f.store, "attic", domain.ExecutionHostNoSimulator)
	addRunnerHost(t, f.store, "studio", domain.ExecutionHostUnreachable, domain.ExecutionHostNoDesktopControl)
	_, admitted, err = f.admitAs(t, domain.RoleImplementer)
	requireHostsClosed(t, admitted, err,
		closedHost("attic", domain.ExecutionHostNoSimulator),
		closedHost(domain.DaemonHostID, domain.ExecutionHostNoSimulator),
		closedHost("studio", domain.ExecutionHostUnreachable))

	addRunnerHost(t, f.store, "yew", domain.ExecutionHostNoDesktopControl)
	addRunnerHost(t, f.store, "zed")
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admit with an open host = %t, %v", admitted, err)
	}
	if admission.Backend != string(domain.BackendUncordonedSimulatorHostProcess) ||
		admission.ExecutionHostID != "yew" || admission.EgressProfile != domain.EgressHostOpen ||
		admission.BackendConfigurationDigest != "" {
		t.Fatalf("admission = %s on %s with %s, digest %q; want the Simulator class on yew with the host's network",
			admission.Backend, admission.ExecutionHostID, admission.EgressProfile, admission.BackendConfigurationDigest)
	}
	f.record(t, admission)
}

func TestCordonedWriterStaysOnTheDaemonsHost(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.composeCordon()
	setUncordoned(f.engine, false, false)
	addRunnerHost(t, f.store, "attic")
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if admission.Backend != string(domain.BackendCordonedHostProcess) || admission.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("admission = %s on %s, want the cordon on the daemon's host", admission.Backend, admission.ExecutionHostID)
	}
}

func TestUnattendedUncordonedPlacementNeedsTheHostsProof(t *testing.T) {
	t.Parallel()
	const digest domain.Digest = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
	class := domain.BackendUncordonedSimulatorDesktopHostProcess
	f := newInputFilesFixture(t)
	addRunnerHost(t, f.store, "attic")
	addRunnerHost(t, f.store, "studio")
	place := func() ([]uncordonedPlacement, map[domain.ExecutionHostID][]domain.ExecutionHostCondition, error) {
		return f.engine.placeUncordoned(t.Context(), domain.ModeUnattended, class)
	}
	unproven := []domain.CordonedLaunchHost{
		closedHost("attic", domain.ExecutionHostProofNotCurrent),
		closedHost(domain.DaemonHostID, domain.ExecutionHostProofNotCurrent,
			domain.ExecutionHostNoDesktopControl, domain.ExecutionHostNoSimulator),
		closedHost("studio", domain.ExecutionHostProofNotCurrent),
	}

	_, _, err := place()
	requireHostsClosed(t, false, err, unproven...)

	f.engine.admission.hostConfiguration = func(host domain.ExecutionHostID, got domain.RunnerBackendClass) domain.Digest {
		if host != domain.DaemonHostID && got == class {
			return digest
		}
		return ""
	}
	_, _, err = place()
	requireHostsClosed(t, false, err, unproven...)

	ceiling, _ := domain.ProvableCapabilities(class)
	floor, err := domain.RequiredCapabilities(domain.ModeUnattended, class, nil)
	if err != nil || len(floor) == 0 {
		t.Fatalf("floor = %v, %v; want a non-empty unattended floor", floor, err)
	}
	weaker := domain.CapabilitySnapshot{}
	for _, capability := range ceiling {
		if capability != floor[0] {
			weaker = append(weaker, capability)
		}
	}
	record := func(host domain.ExecutionHostID, capabilities domain.CapabilitySnapshot) {
		t.Helper()
		proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend: class, Outcome: domain.ConformancePassed, ConfigurationDigest: digest,
			Capabilities: capabilities, ProvedAt: agentTestAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			_, err := tx.RecordBackendConformance(context.Background(), host, proof)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("attic", weaker)
	_, _, err = place()
	requireHostsClosed(t, false, err, unproven...)

	record("studio", ceiling)
	placements, closed, err := place()
	if err != nil {
		t.Fatalf("place with a proof: %v", err)
	}
	if len(placements) != 1 || placements[0].host != "studio" || placements[0].digest != digest ||
		!reflect.DeepEqual(placements[0].capabilities, ceiling) {
		t.Fatalf("placements = %+v, want studio alone under %s with %v", placements, digest, ceiling)
	}
	if want := map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
		"attic": unproven[0].Conditions, domain.DaemonHostID: unproven[1].Conditions,
	}; !reflect.DeepEqual(closed, want) {
		t.Fatalf("closed = %v, want %v", closed, want)
	}
}

func TestUncordonedLaunchIsJudgedByItsOwnProof(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess,
		domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			addRunnerHost(t, f.store, "approved", domain.ExecutionHostProofNotCurrent)
			addRunnerHost(t, f.store, "cordoned")
			digest := agentTestDigest("4")
			f.engine.admission.hostConfiguration = func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest {
				return digest
			}
			for host, proven := range map[domain.ExecutionHostID]domain.RunnerBackendClass{
				"approved": class, "cordoned": domain.BackendCordonedHostProcess,
			} {
				capabilities, _ := domain.ProvableCapabilities(proven)
				proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
					Backend: proven, Outcome: domain.ConformancePassed, ConfigurationDigest: digest,
					Capabilities: capabilities, ProvedAt: agentTestAt,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
					_, err := tx.RecordBackendConformance(context.Background(), host, proof)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			placements, closed, err := f.engine.placeUncordoned(t.Context(), domain.ModeUnattended, class)
			if err != nil {
				t.Fatal(err)
			}
			if len(placements) != 1 || placements[0].host != "approved" || placements[0].digest != digest {
				t.Fatalf("placements = %+v, want the host with the class's own proof alone", placements)
			}
			if got, want := closed["cordoned"], []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the host proven only for the cordoned class is closed by %v, want %v", got, want)
			}
			placements, _, err = f.engine.placeUncordoned(t.Context(), domain.ModeAttendedDev, class)
			if err != nil || len(placements) != 2 {
				t.Fatalf("attended placements = %+v, %v; want both hosts", placements, err)
			}
		})
	}
}

func TestUncordonedSettingsFollowTheRunsFirstWriterClass(t *testing.T) {
	t.Parallel()
	for _, simulatorFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "cordoned first", true: "uncordoned first"}[simulatorFirst], func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			addRunnerHost(t, f.store, "studio")
			setUncordoned(f.engine, simulatorFirst, false)
			admission, _, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			f = f.recordFirstWriter(t, admission)

			setUncordoned(f.engine, !simulatorFirst, false)
			_, admitted, err := f.admitAs(t, domain.RoleRemediator)
			if admitted || !errors.Is(err, ErrWriterClassChanged) {
				t.Fatalf("admit after the change = %t, %v; want ErrWriterClassChanged", admitted, err)
			}
			_, found, err := readProductionQuarantineItem(t.Context(), f.store,
				productionQuarantineOccurrenceID(writerClassChangedPrefix, f.run.ID, 1))
			if err != nil || !found {
				t.Fatalf("class-change notice found %t, %v", found, err)
			}
			reason := writerClassChangedReason(domain.RunnerBackendClass(admission.Backend), "")
			if want := map[bool]string{false: "simulator setting off", true: "simulator setting on"}[simulatorFirst]; !strings.Contains(reason, want) {
				t.Fatalf("remedy %q doesn't say %q", reason, want)
			}

			setUncordoned(f.engine, simulatorFirst, false)
			if _, _, err := f.admitAs(t, domain.RoleRemediator); err != nil {
				t.Fatalf("admit after the setting was restored: %v", err)
			}
		})
	}
}

func TestClosedWorkflowEndsAnUnstartedLaunch(t *testing.T) {
	t.Parallel()
	refused := errors.New("the driver can't answer")
	for _, tc := range []struct {
		name                         string
		simulator, desktop, refusing bool
		inspect                      error
	}{
		{name: "never started", simulator: true, inspect: exec.ErrUnknownInvocation},
		{name: "desktop control, never started", desktop: true, inspect: exec.ErrUnknownInvocation},
		{name: "never started on the daemon's host", inspect: exec.ErrUnknownInvocation},
		{name: "start refused", simulator: true, refusing: true, inspect: exec.ErrUnknownInvocation},
		{name: "started", simulator: true, inspect: nil},
		{name: "driver can't answer", simulator: true, inspect: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			setUncordoned(f.engine, tc.simulator, tc.desktop)
			addRunnerHost(t, f.store, "studio")
			admission, _, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			onDaemonHost := !tc.simulator && !tc.desktop
			if onDaemonHost != (admission.Host() == domain.DaemonHostID) {
				t.Fatalf("admission on %s, want the daemon's host %t", admission.Host(), onDaemonHost)
			}
			id := admission.InvocationID
			var entry store.QueueEntry
			if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
				entry, _, err = tx.EnqueueOutbox(t.Context(), string(id), string(domain.AgentInvocationRequestedKind), []byte("{}"))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f = f.recordFirstWriter(t, admission)
			f.engine.driver = inspectDriver{f.engine.driver, tc.inspect}
			holds := func() bool {
				t.Helper()
				var launches []domain.InvocationID
				if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
					switch {
					case tc.desktop:
						launches, err = tx.DesktopControlLaunches(t.Context(), "studio")
					case tc.simulator:
						launches, err = tx.SimulatorLaunches(t.Context(), "studio")
					default:
						var slots int
						slots, err = tx.ActiveUsagePoolSlotCount(t.Context(), domain.AuthIdentity{ID: *admission.AuthIdentityID}.EffectiveUsagePool())
						if slots == 1 {
							launches = []domain.InvocationID{id}
						}
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return len(launches) == 1 && launches[0] == id
			}
			if retired, err := f.engine.retireClosedInvocationIntent(t.Context(), entry, f.run.ID, nil, true); err != nil || retired || !holds() {
				t.Fatalf("with the workflow open: retired %t, %v, holds %t; want it held", retired, err, holds())
			}
			closeWorkflowForTest(t, f.store, f.run.ID, false)
			if tc.refusing {
				if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
					return tx.RecordExecutionOutcome(t.Context(), domain.ExecutionOutcome{
						InvocationID: id, AdmissionID: admission.ID, Status: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseInvalidConfiguration,
						Summary: "The prompt was refused.", RecordedAt: time.Now().UTC(),
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
			ends := errors.Is(tc.inspect, exec.ErrUnknownInvocation)
			if ends && !tc.refusing {
				if retired, err := f.engine.retireClosedInvocationIntent(t.Context(), entry, f.run.ID, nil, false); err != nil || retired || !holds() {
					t.Fatalf("beside the pass: retired %t, %v, holds %t; want it left", retired, err, holds())
				}
			}
			if retired, err := f.engine.retireClosedInvocationIntent(t.Context(), entry, f.run.ID, nil, true); err != nil || !retired {
				t.Fatalf("retire = %t, %v", retired, err)
			}
			if holds() == ends {
				t.Fatalf("holds = %t, want %t", holds(), !ends)
			}
			want := domain.ExecutionOutcomeCanceled
			if tc.refusing {
				want = domain.ExecutionOutcomeFailed
			}
			requireOutcome(t, f.store, id, ends, want)
		})
	}
}

func requireOutcome(t *testing.T, st *store.Store, id domain.InvocationID, recorded bool, status domain.ExecutionOutcomeStatus) {
	t.Helper()
	var outcome domain.ExecutionOutcome
	err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		outcome, err = tx.GetExecutionOutcomeRecord(t.Context(), id)
		return err
	})
	if !recorded {
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("outcome = %+v, %v; want none", outcome, err)
		}
		return
	}
	if err != nil || outcome.Status != status {
		t.Fatalf("outcome = %+v, %v; want %s", outcome, err, status)
	}
}

type inspectDriver struct {
	exec.StageDriver
	err error
}

func (d inspectDriver) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{}, d.err
}

func TestStartedAttemptWaitsForASilentHost(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		stale := domain.ExecutionAdmission{Backend: string(class), ExecutionHostID: "studio"}
		requireHostsClosed(t, false, hostConfigurationUnknown(stale, ""),
			closedHost("studio", domain.ExecutionHostProofNotCurrent))
		if err := hostConfigurationUnknown(stale, agentTestDigest("7")); err != nil {
			t.Errorf("%s on a host that names another configuration: %v", class, err)
		}
	}
	for class, host := range map[domain.RunnerBackendClass]domain.ExecutionHostID{
		domain.BackendCordonedHostProcess: domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff: "studio",
	} {
		stale := domain.ExecutionAdmission{Backend: string(class), ExecutionHostID: host}
		if err := hostConfigurationUnknown(stale, ""); err != nil {
			t.Errorf("a %s attempt on %s: %v", class, host, err)
		}
	}
}

func TestRefusedNamedHostStartHoldsOnlyItself(t *testing.T) {
	t.Parallel()
	launches := map[string]struct {
		simulator bool
		host      domain.ExecutionHostID
	}{
		"uncordoned":                    {simulator: true, host: "studio"},
		"cordoned":                      {host: "studio"},
		"cordoned on the daemon's host": {host: domain.DaemonHostID},
	}
	for launchName, launch := range launches {
		for name, refusal := range map[string]error{
			"probe":         exec.ErrPreJobRefused,
			"proof":         store.ErrBackendNotConformant,
			"configuration": domain.ErrAdmissionConfigurationMismatch,
		} {
			t.Run(launchName+" "+name, func(t *testing.T) {
				t.Parallel()
				f := newInputFilesFixture(t)
				setUncordoned(f.engine, launch.simulator, false)
				addRunnerHost(t, f.store, "studio")
				if launch.host == domain.DaemonHostID {
					f.composeCordon()
				} else {
					f.engine.admission.namedHosts = []domain.ExecutionHostID{launch.host}
				}
				admission, _, err := f.admitAs(t, domain.RoleImplementer)
				if err != nil || admission.Host() != launch.host {
					t.Fatalf("admitted on %s, %v; want %s", admission.Host(), err, launch.host)
				}
				ownHold := launch.host != domain.DaemonHostID
				id := admission.InvocationID
				var entry store.QueueEntry
				if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
					entry, _, err = tx.EnqueueOutbox(t.Context(), string(id), string(domain.AgentInvocationRequestedKind), []byte("{}"))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				f = f.recordFirstWriter(t, admission)
				f.engine.driver = refusingDriver{inspectDriver{f.engine.driver, exec.ErrUnknownInvocation}, refusal}
				_, _, err = f.engine.dispatchIntent(t.Context(), entry, f.binding, f.stage, id)
				if reason, ok := dispatchHoldReason(err); !errors.Is(err, refusal) || invocationDispatchHold(err) != ownHold ||
					ownHold && (!ok || reason != domain.HoldBackendNotConformant) {
					t.Errorf("a start the driver refuses = %v (hold %s)", err, reason)
				}
				f.engine.startAuthority = func(context.Context, domain.InvocationID, exec.StartSpec) error { return refusal }
				for err = errStartAuthorityPending; errors.Is(err, errStartAuthorityPending); {
					_, _, err = f.engine.dispatchIntent(t.Context(), entry, f.binding, f.stage, id)
					f.engine.startChecks.runs.Wait()
				}
				if !errors.Is(err, refusal) || invocationDispatchHold(err) != ownHold {
					t.Errorf("a start the authority refuses = %v", err)
				}
				other := errors.New("the disk is full")
				f.engine.startAuthority = nil
				f.engine.driver = refusingDriver{inspectDriver{f.engine.driver, exec.ErrUnknownInvocation}, other}
				_, _, err = f.engine.dispatchIntent(t.Context(), entry, f.binding, f.stage, id)
				if !errors.Is(err, other) || invocationDispatchHold(err) {
					t.Errorf("another failure = %v", err)
				}
				if err := f.engine.hostRefusal(t.Context(), "another-attempt", refusal); invocationDispatchHold(err) {
					t.Errorf("a refusal of another attempt = %v", err)
				}
			})
		}
	}
}

type refusingDriver struct {
	exec.StageDriver
	refusal error
}

func (d refusingDriver) Start(context.Context, domain.InvocationID, exec.StartSpec) error {
	return d.refusal
}
