package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func setDaemonHostCondition(t *testing.T, st *store.Store, condition domain.ExecutionHostCondition, at time.Time) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(t.Context(), domain.DaemonHostID, condition, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type cordonedImplementer struct {
	specificationFixture
	driver *execfake.StageDriver
	engine *Engine
	cordon execfake.RunnerBackend
	runID  domain.RunID
	id     domain.InvocationID
}

func newCordonedImplementer(t *testing.T) cordonedImplementer {
	t.Helper()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.launchBound = runnerio.LaunchBound{BudgetMiB: 3072, RuntimeVersion: runnerio.RuntimeNone}
	driver := f.newDriver(t)
	scriptSpecification(t, driver, specificationInvocationID("specification-run", 1), 0)
	f.submit(t)
	engine := f.newEngine(t, driver)
	setExecutionMode(engine, nil)
	if result, err := engine.Reconcile(ctx); err != nil || result.ResultsAccepted != 1 {
		t.Fatalf("specification reconcile = %+v, %v", result, err)
	}
	cordon := composeProvenDaemonCordon(t, f.store, engine)
	runID := domain.RunID("implementation-run")
	id := productionInvocationID(runID)
	driver.Script(id, execfake.StageScript{RunningInspects: 10, Outcome: execfake.OutcomeFail})
	return cordonedImplementer{
		specificationFixture: f, driver: driver, engine: engine, cordon: cordon, runID: runID, id: id,
	}
}

func composeProvenDaemonCordon(t *testing.T, st *store.Store, engine *Engine) execfake.RunnerBackend {
	t.Helper()
	ctx := t.Context()
	engine.admission.environment.OperatingMode = domain.ModeUnattended
	engine.admission.environment.ReviewConfigurationDigest = "sha256:review-config"
	seedUnattendedAdmissionTrust(t, st, engine.admission.environment.Base)
	cordon := execfake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess),
		Caps:        exec.NewCapabilitySet(domain.CordonedCapabilities()...),
	}
	engine.admission.cordons = daemonCordon(cordon)
	proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		ConfigurationDigest: cordon.ConfigurationDigest(), Capabilities: domain.CordonedCapabilities(),
		ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return cordon
}

func TestCordonedDispatchWaitsForAPlaceAndReservesNoMemory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	f, driver, engine, cordon, runID, id := c.specificationFixture, c.driver, c.engine, c.cordon, c.runID, c.id
	fillMemory(t, f.store, runID, 3072, 3072, *f.now)
	setDaemonHostCondition(t, f.store, domain.ExecutionHostOtherBuild, *f.now)
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	hold := storedRunHold(t, f.store, runID)
	if hold == nil || hold.Reason != domain.HoldCordonedLaunchCap {
		t.Fatalf("hold = %+v, want cordoned_launch_cap", hold)
	}
	wantFact := domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{{
		HostID:     domain.DaemonHostID,
		Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostOtherBuild},
	}}}
	if hold.CordonedLaunch == nil || !reflect.DeepEqual(*hold.CordonedLaunch, wantFact) {
		t.Fatalf("hold fact = %+v, want %+v", hold.CordonedLaunch, wantFact)
	}
	if _, started := driver.StartSpec(id); started {
		t.Fatal("a cordoned dispatch started with its only host closed")
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, resource, waiting, err := tx.LaunchWait(ctx, id)
		if err == nil && (!waiting || resource != store.LaunchWaitCordonedLaunch) {
			t.Errorf("wait = %q, %t; want the cordoned launch order", resource, waiting)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(ctx, domain.DaemonHostID, domain.ExecutionHostOtherBuild)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	spec, started := driver.StartSpec(id)
	if !started {
		t.Fatal("a cordoned dispatch with a place free did not start beside a full memory budget")
	}
	if spec.BackendClass != domain.BackendCordonedHostProcess || spec.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("started with runner class %q on host %q, want the cordon on the daemon's host",
			spec.BackendClass, spec.ExecutionHostID)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
		if err == nil && (admission.BackendConfigurationDigest != cordon.ConfigurationDigest() ||
			admission.EgressProfile != domain.EgressHostOpen) {
			t.Errorf("admission binds %s with %s, want the cordon's %s with host_open",
				admission.BackendConfigurationDigest, admission.EgressProfile, cordon.ConfigurationDigest())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("hold after the start = %+v", hold)
	}
	if launchWaiting(t, f.store, id) {
		t.Fatal("the started dispatch still waits")
	}
}

func TestLaunchOrderWaitsOnTheRefusingResource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	waitsOn := func() store.LaunchWaitResource {
		t.Helper()
		var resource store.LaunchWaitResource
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var (
				waiting bool
				err     error
			)
			_, resource, waiting, err = tx.LaunchWait(ctx, id)
			if err == nil && !waiting {
				t.Error("the launch is not waiting")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return resource
	}
	start := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	capRefusal := fmt.Errorf("admit: %w", domain.ErrCordonedLaunchCap)
	if err := recordLaunchOrder(ctx, f.store, f.signet, runID, id, capRefusal, start); err != nil {
		t.Fatal(err)
	}
	if got := waitsOn(); got != store.LaunchWaitCordonedLaunch {
		t.Fatalf("after a cap refusal the launch waits on %q", got)
	}
	if err := recordLaunchOrder(ctx, f.store, f.signet, runID, id, memoryRefusal(0), start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := waitsOn(); got != store.LaunchWaitMemory {
		t.Fatalf("after a memory refusal inside the refresh the launch waits on %q", got)
	}
}

func TestACordonedSpecifierWaitsForTheDaemonsHost(t *testing.T) {
	t.Parallel()
	for daemon, hold := range map[string]domain.RunHoldReason{
		"full":         domain.HoldCordonedLaunchCap,
		"not composed": domain.HoldBackendNotConformant,
	} {
		t.Run(daemon, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newSpecificationFixture(t, false, 4)
			f.launchBound = runnerio.LaunchBound{BudgetMiB: 3072, RuntimeVersion: runnerio.RuntimeNone}
			driver := f.newDriver(t)
			id := specificationInvocationID("specification-run", 1)
			scriptSpecification(t, driver, id, 0)
			f.submit(t)
			engine := f.newEngine(t, driver)
			moveProject(engine, nil)
			cordon := composeProvenDaemonCordon(t, f.store, engine)
			digest := agentTestDigest("5")
			addRunnerHost(t, f.store, "studio")
			proveHost(t, f.store, "studio", domain.BackendCordonedHostProcess, digest, domain.CordonedCapabilities())
			engine.admission.namedHosts = []domain.ExecutionHostID{"studio"}
			engine.admission.hostConfiguration = func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest {
				return digest
			}
			setCount := func(count int) {
				if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
					_, err := tx.SetExecutionHostCordonedCountOverride(ctx, domain.DaemonHostID, &count)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			switch daemon {
			case "full":
				setCount(1)
				if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
					_, err := tx.AdmitCordonedCheck(ctx, domain.CordonedCheckAdmission{
						InvocationID: "verify-other", RunID: "specification-run",
						IsolationClass:  domain.BackendCordonedHostProcess,
						ExecutionHostID: domain.DaemonHostID, BackendConfigurationDigest: cordon.ConfigurationDigest(),
						OperatingMode: domain.ModeUnattended, Commands: 1, Places: 1, AdmittedAt: *f.now,
					}, domain.CordonedCapabilities())
					return err
				}); err != nil {
					t.Fatal(err)
				}
			case "not composed":
				engine.admission.cordons = nil
			}
			for range 2 {
				if _, err := engine.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				if got := storedRunHold(t, f.store, "specification-run"); got == nil || got.Reason != hold {
					t.Fatalf("hold = %+v, want %s", got, hold)
				}
				if spec, started := driver.StartSpec(id); started {
					t.Fatalf("the specifier started as %q on %q with the daemon's host %s", spec.BackendClass, spec.ExecutionHostID, daemon)
				}
			}
			switch daemon {
			case "full":
				setCount(2)
			case "not composed":
				engine.admission.cordons = daemonCordon(cordon)
			}
			if _, err := engine.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			spec, started := driver.StartSpec(id)
			if !started || spec.BackendClass != domain.BackendCordonedHostProcess || spec.ExecutionHostID != domain.DaemonHostID ||
				spec.EgressProfile != domain.EgressHostOpen {
				t.Fatalf("started %t as %q on %q with %s, want the cordon on the daemon's host with host_open",
					started, spec.BackendClass, spec.ExecutionHostID, spec.EgressProfile)
			}
		})
	}
}

func TestACordonedSpecifierStartsOnThePassAfterItsAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.launchBound = runnerio.LaunchBound{BudgetMiB: 3072, RuntimeVersion: runnerio.RuntimeNone}
	driver := f.newDriver(t)
	id := specificationInvocationID("specification-run", 1)
	scriptSpecification(t, driver, id, 0)
	f.submit(t)
	engine := f.newEngine(t, driver)
	moveProject(engine, nil)
	composeProvenDaemonCordon(t, f.store, engine)
	holdDaemonLock(t, engine, f.dbPath)
	engine.startAuthority = func(context.Context, domain.InvocationID, exec.StartSpec) error { return nil }
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	engine.startChecks.runs.Wait()
	if _, started := driver.StartSpec(id); started {
		t.Fatal("the specifier started on its admitting pass, before the start-authority check deferred it")
	}
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, _, err := tx.GetAttentionItemSnapshot(ctx, productionQuarantineOccurrenceID(
			specificationMarkerQuarantinePrefix, "specification-run", 1))
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("specification quarantine item = %v, want absent", err)
	}
	spec, started := driver.StartSpec(id)
	if !started || spec.BackendClass != domain.BackendCordonedHostProcess || spec.ExecutionHostID != domain.DaemonHostID ||
		spec.EgressProfile != domain.EgressHostOpen {
		t.Fatalf("started %t as %q on %q with %s, want the cordon on the daemon's host with host_open",
			started, spec.BackendClass, spec.ExecutionHostID, spec.EgressProfile)
	}
}

func TestACordonedSpecificationDiscussionStartsOnThePassAfterItsAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, true, 4)
	f.launchBound = runnerio.LaunchBound{BudgetMiB: 3072, RuntimeVersion: runnerio.RuntimeNone}
	driver := f.newDriver(t)
	scriptSpecification(t, driver, specificationInvocationID("specification-run", 1), 0)
	f.submit(t)
	engine := f.newEngine(t, driver)
	moveProject(engine, nil)
	composeProvenDaemonCordon(t, f.store, engine)
	holdDaemonLock(t, engine, f.dbPath)
	pass := func() {
		t.Helper()
		if _, err := engine.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		engine.startChecks.runs.Wait()
	}
	itemID := domain.ItemID("spec-approval-implementation-run-1")
	for range 6 {
		pass()
		if _, err := f.signet.GetAttentionItem(ctx, itemID); err == nil {
			break
		}
	}
	item, snapshot := f.item(t, itemID)
	engine.startAuthority = func(context.Context, domain.InvocationID, exec.StartSpec) error { return nil }
	if _, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: "explain-specification", DeviceID: "device-1",
		ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, Action: domain.ActionDiscuss, ItemVersion: item.ItemVersion,
			ArtifactDigests: item.ArtifactDigests,
			Message:         "Why does the specification keep the workflow bounded?",
		},
	}); err != nil {
		t.Fatal(err)
	}
	reply := "It pins the approved artifact and declared scope."
	discussionID := specDiscussionInvocationID("explain-specification")
	if err := specifyfake.Script(driver, discussionID, 0, 0, specify.Output{Reply: &reply}); err != nil {
		t.Fatal(err)
	}
	admitted := false
	for range 4 {
		pass()
		if _, started := driver.StartSpec(discussionID); started {
			break
		}
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			admission, err := tx.GetExecutionAdmissionRecord(ctx, discussionID)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if admission.Backend != string(domain.BackendCordonedHostProcess) || admission.EgressProfile != domain.EgressHostOpen {
				return fmt.Errorf("discussion admitted on %q with %s, want the cordon with host_open",
					admission.Backend, admission.EgressProfile)
			}
			admitted = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	spec, started := driver.StartSpec(discussionID)
	if !admitted || !started || spec.BackendClass != domain.BackendCordonedHostProcess || spec.EgressProfile != domain.EgressHostOpen {
		t.Fatalf("admitted before its start %t, started %t as %q with %s, want the cordon with host_open",
			admitted, started, spec.BackendClass, spec.EgressProfile)
	}
}

func holdDaemonLock(t *testing.T, engine *Engine, dbPath string) {
	t.Helper()
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	engine.databaseLock = lock
}
