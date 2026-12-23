package engine

import (
	"errors"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func newCordonedCheckAdmissionDaemonOnly(t *testing.T, cordon execfake.RunnerBackend) checkCandidate {
	t.Helper()
	f := newInputFilesFixture(t)
	writer, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("writer admitted %t, %v", admitted, err)
	}
	c := newCheckCandidate(f.recordFirstWriter(t, writer), writer,
		CordonedCheckPorts{domain.DaemonHostID: exitedPort()})
	c.engine.admission.environment.OperatingMode = domain.ModeUnattended
	c.engine.admission.cordons = daemonCordon(cordon)
	proveHost(t, c.store, domain.DaemonHostID, domain.BackendCordonedHostProcess,
		cordon.ConfigurationDigest(), domain.CordonedCapabilities())
	return c
}

func cordonedCheckAdmissionCordon(caps ...exec.Capability) execfake.RunnerBackend {
	return execfake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess), Caps: exec.NewCapabilitySet(caps...),
	}
}

func TestACheckOnTheDaemonsHostAloneNeedsAComposedCordonAtItsFloor(t *testing.T) {
	t.Parallel()
	full := cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...)
	for name, tc := range map[string]struct {
		cordon  execfake.RunnerBackend
		compose bool
		admits  bool
	}{
		"a cordon at the floor":    {cordon: full, compose: true, admits: true},
		"no cordon composed":       {cordon: full},
		"a cordon below the floor": {cordon: cordonedCheckAdmissionCordon(), compose: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCheckAdmissionDaemonOnly(t, tc.cordon)
			if !tc.compose {
				c.engine.admission.cordons = nil
			}
			admission, err := c.engine.admitCordonedCheck(t.Context(), c.task, 1, false)
			if tc.admits {
				if err != nil || admission.ExecutionHostID != domain.DaemonHostID {
					t.Fatalf("admitCordonedCheck = %+v, %v; want the daemon's host", admission, err)
				}
				return
			}
			if !errors.Is(err, errCordonedCheckUnavailable) {
				t.Fatalf("admitCordonedCheck = %v, want errCordonedCheckUnavailable", err)
			}
			if held := c.held(t); held != nil {
				t.Fatalf("held = %+v, want no place", held)
			}
		})
	}
}

func TestAnUnattendedDaemonHostIsClosedUnlessItsNewestProofPassedAndCoversItsCordon(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	cordon := cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...)
	for name, prove := range map[string]func(*testing.T, checkCandidate){
		"its newest proof failed": func(t *testing.T, c checkCandidate) {
			proveHost(t, c.store, domain.DaemonHostID, class, cordon.ConfigurationDigest(), domain.CordonedCapabilities())
			failHostProof(t, c.store, domain.DaemonHostID, class, cordon.ConfigurationDigest())
		},
		"its proof covers less than its cordon declares": func(t *testing.T, c checkCandidate) {
			proveHost(t, c.store, domain.DaemonHostID, class, cordon.ConfigurationDigest(),
				domain.NewCapabilitySnapshot(domain.CordonedCapabilities()[0]))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			named := newCordonedCandidate(t, "studio")
			c := named.checkCandidate
			c.engine.admission.environment.OperatingMode = domain.ModeUnattended
			c.engine.admission.cordons = daemonCordon(cordon)
			c.engine.cordonedChecks[domain.DaemonHostID] = exitedPort()
			prove(t, c)
			_, err := c.rooms(t)
			hold := c.requireHold(t, err, domain.HoldCordonedLaunchCap)
			if hold.CordonedLaunch == nil {
				t.Fatalf("hold = %+v, want the hosts it names", hold)
			}
			at := slices.IndexFunc(hold.CordonedLaunch.Hosts, func(host domain.CordonedLaunchHost) bool {
				return host.HostID == domain.DaemonHostID
			})
			want := closedHost(domain.DaemonHostID, domain.ExecutionHostProofNotCurrent)
			if at < 0 || !slices.Equal(hold.CordonedLaunch.Hosts[at].Conditions, want.Conditions) {
				t.Fatalf("hold hosts = %+v, want %+v", hold.CordonedLaunch.Hosts, want)
			}
		})
	}
}

func TestACheckGateWithNoAdmissionConfiguredIsUnavailable(t *testing.T) {
	t.Parallel()
	engine := &Engine{cordonedChecks: CordonedCheckPorts{domain.DaemonHostID: exitedPort()}}
	task := verificationTask("run-1", productionInvocationID("run-1"))
	if _, err := engine.admitCordonedCheck(t.Context(), task, 1, false); !errors.Is(err, errCordonedCheckUnavailable) {
		t.Fatalf("admitCordonedCheck = %v, want errCordonedCheckUnavailable", err)
	}
}

func cordonedCheckAdmissionOffer(
	c checkCandidate, class domain.RunnerBackendClass, host domain.ExecutionHostID,
) store.CordonedCheckOffers {
	return store.CordonedCheckOffers{Offers: []store.CordonedCheckOffer{{
		Admission: domain.CordonedCheckAdmission{
			InvocationID: c.task.verificationInvocationID(), RunID: c.task.RunID,
			IsolationClass: class, ExecutionHostID: host,
			BackendConfigurationDigest: domain.UnboundBackendConfigurationDigest,
			OperatingMode:              domain.ModeAttendedDev, Commands: 1, Places: 1, AdmittedAt: agentTestAt,
		},
	}}}
}

func TestCheckOffersTheStoreRefusesForTheirHostOrClassAreUnavailable(t *testing.T) {
	t.Parallel()
	const simulator = domain.BackendUncordonedSimulatorHostProcess
	for name, tc := range map[string]struct {
		offer func(*testing.T, checkCandidate) store.CordonedCheckOffers
		cause error
	}{
		"the daemon owner's host": {
			offer: func(_ *testing.T, c checkCandidate) store.CordonedCheckOffers {
				return cordonedCheckAdmissionOffer(c, simulator, domain.DaemonHostID)
			},
			cause: domain.ErrUncordonedOnDaemonOwnerHost,
		},
		"a place held under another class": {
			offer: func(t *testing.T, c checkCandidate) store.CordonedCheckOffers {
				addRunnerHost(t, c.store, "studio")
				if _, err := c.engine.admitCordonedCheck(t.Context(), c.task, 1, false); err != nil {
					t.Fatal(err)
				}
				return cordonedCheckAdmissionOffer(c, simulator, "studio")
			},
			cause: store.ErrCordonedCheckClassChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCheckAdmissionDaemonOnly(t, cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...))
			c.engine.admission.environment.OperatingMode = domain.ModeAttendedDev
			_, err := c.engine.admitCheckOffers(t.Context(), c.task, tc.offer(t, c))
			if !errors.Is(err, errCordonedCheckUnavailable) || !errors.Is(err, tc.cause) {
				t.Fatalf("admitCheckOffers = %v, want errCordonedCheckUnavailable over %v", err, tc.cause)
			}
		})
	}
}

func TestACheckIsNeverAdmittedOnceItsTaskIsStopped(t *testing.T) {
	t.Parallel()
	c := newCordonedCheckAdmissionDaemonOnly(t, cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...))
	state, err := c.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, _, err := tx.StopTask(t.Context(), domain.StopTaskRequest{
			CommandID: "stop-1", DeviceID: "device-1", TaskID: c.taskID, ProjectID: c.run.ProjectID,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, agentTestAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.engine.admitCordonedCheck(t.Context(), c.task, 1, false); !errors.Is(err, store.ErrTaskCancellationFenced) {
		t.Fatalf("admitCordonedCheck = %v, want ErrTaskCancellationFenced", err)
	}
	if held := c.held(t); held != nil {
		t.Fatalf("held = %+v, want no place", held)
	}
}

func TestACheckGateRefusesAModeOutsideAttendedAndUnattended(t *testing.T) {
	t.Parallel()
	c := newCordonedCheckAdmissionDaemonOnly(t, cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...))
	c.engine.admission.environment.OperatingMode = "Unattended"
	if _, err := c.engine.admitCordonedCheck(t.Context(), c.task, 1, false); !errors.Is(err, domain.ErrInvalidOperatingMode) {
		t.Fatalf("admitCordonedCheck = %v, want ErrInvalidOperatingMode", err)
	}
	if held := c.held(t); held != nil {
		t.Fatalf("held = %+v, want no place", held)
	}
}

func TestACheckGateRefusesEveryWardRolesInvocation(t *testing.T) {
	t.Parallel()
	c := newCordonedCheckAdmissionDaemonOnly(t, cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...))
	for _, invocation := range []domain.InvocationID{
		productionInvocationID(c.task.RunID),
		remediationInvocationID(c.task.RunID, 1),
	} {
		task := c.task
		task.VerificationID = invocation
		if _, err := c.engine.admitCordonedCheck(t.Context(), task, 1, false); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("admitCordonedCheck under %q = %v, want ErrParentKeyMismatch", invocation, err)
		}
	}
}

func TestAGrantedCheckClearsOnlyTheLaunchHoldItsOwnInvocationRecorded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		under   func(checkCandidate) domain.InvocationID
		cleared bool
	}{
		"its own verification's": {under: func(c checkCandidate) domain.InvocationID {
			return c.task.verificationInvocationID()
		}, cleared: true},
		"its writer's": {under: func(c checkCandidate) domain.InvocationID {
			return c.task.ProducingInvocationID
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCheckAdmissionDaemonOnly(t, cordonedCheckAdmissionCordon(domain.CordonedCapabilities()...))
			invocation := tc.under(c)
			if err := c.store.Write(t.Context(), func(tx *store.WriteTx) error {
				return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
					RunID: c.task.RunID, InvocationID: &invocation, Reason: domain.HoldCordonedLaunchCap,
					FirstObservedAt: agentTestAt, LastObservedAt: agentTestAt,
					CordonedLaunch: &domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
						closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable),
					}},
				})
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := c.engine.admitCordonedCheck(t.Context(), c.task, 1, false); err != nil {
				t.Fatal(err)
			}
			if hold := storedRunHold(t, c.store, c.task.RunID); (hold == nil) != tc.cleared {
				t.Fatalf("hold after the grant = %+v, want cleared %t", hold, tc.cleared)
			}
		})
	}
}

func TestACheckGateAcceptsOnlyTheTasksOwnVerifications(t *testing.T) {
	t.Parallel()
	e := &Engine{admission: &admitter{environment: AdmissionEnvironment{OperatingMode: domain.ModeAttendedDev}}}
	const runID domain.RunID = "run-reentry"
	firstCycle := verificationTask(runID, productionInvocationID(runID))
	firstCycle.PublicationID = domain.ProductionPublicationInvocationID(runID)
	handoffOf := func(task productionPublicationTask) productionPublicationTask {
		task.VerificationID = handoffVerificationInvocationID(task)
		return task
	}
	successor := reentrySuccessorForTest(productionReadyItemID(runID), domain.ReadinessInvalidationBaseAdvanced)
	reentry := newReentryTask("project-reentry", successor)
	rerun := firstCycle
	rerun.reevaluation = &productionReevaluation{CommandID: "cmd-rerun"}
	for name, task := range map[string]productionPublicationTask{
		"first cycle":              firstCycle,
		"remediation round":        verificationTask(runID, remediationInvocationID(runID, 2)),
		"operator feedback":        verificationTask(runID, operatorFeedbackInvocationID("cmd-1")),
		"re-evaluation":            rerun,
		"re-entry":                 reentry,
		"handoff of a first cycle": handoffOf(firstCycle),
		"handoff of a re-entry":    handoffOf(reentry),
	} {
		if _, err := e.checkJob(task); err != nil {
			t.Errorf("%s: checkJob = %v, want accepted", name, err)
		}
	}

	otherSuccessor := successor
	otherSuccessor.RunID = "run-other"
	otherSuccessor.PredecessorItemID = productionReadyItemID("run-other")
	otherSuccessor.PriorReviewInvocationID = ProductionReviewInvocationID("run-other", 1)
	forged := firstCycle
	forged.VerificationID = "verify-something-else"
	stolen := reentry
	stolen.VerificationID = reentryVerificationInvocationID(otherSuccessor)
	borrowed := reentry
	borrowed.Successor = &otherSuccessor
	borrowed.PublicationID = otherSuccessor.PublicationID()
	borrowed.VerificationID = reentryVerificationInvocationID(otherSuccessor)
	otherPublication := firstCycle
	otherPublication.PublicationID = domain.ProductionPublicationInvocationID("run-other")
	strayPublication := reentry
	strayPublication.PublicationID = domain.ProductionPublicationInvocationID(runID)
	for name, task := range map[string]productionPublicationTask{
		"an underived id":                        forged,
		"another run's producer":                 verificationTask(runID, productionInvocationID("run-other")),
		"another run's re-entry id":              stolen,
		"another run's successor":                borrowed,
		"another run's successor's handoff":      handoffOf(borrowed),
		"another publication's handoff":          handoffOf(otherPublication),
		"re-entry id beside a stray publication": strayPublication,
	} {
		if _, err := e.checkJob(task); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s: checkJob = %v, want ErrParentKeyMismatch", name, err)
		}
	}
}
