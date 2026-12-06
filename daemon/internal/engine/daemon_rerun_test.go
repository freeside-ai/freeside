package engine

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var stillRunning = execfake.StageScript{
	Outcome: execfake.OutcomeComplete, RunningInspects: 1 << 20,
	Result: exec.StageResult{Summary: "the implementation finished"},
}

func newRunningCampaignFixture(t *testing.T) failedImplementationFixture {
	t.Helper()
	return newFailedImplementationCampaignFixtureScript(t, stillRunning)
}

func (f failedImplementationFixture) restart(t *testing.T) failedImplementationFixture {
	t.Helper()
	f.driver = f.newDriver(t)
	f.engine = f.newEngine(t, f.driver)
	return f
}

func (f failedImplementationFixture) shutDown(t *testing.T, invocationID domain.InvocationID) failedImplementationFixture {
	t.Helper()
	if err := f.driver.Cancel(t.Context(), invocationID); err != nil {
		t.Fatal(err)
	}
	return f.restart(t)
}

func (f failedImplementationFixture) attemptRun(t *testing.T, n int) (domain.Run, bool) {
	t.Helper()
	runID, err := ProductionAttemptRunID(f.run.CampaignID, n)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.specificationFixture.run(runID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Run{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return run, true
}

func (f failedImplementationFixture) mustAttemptRun(t *testing.T, n int) domain.Run {
	t.Helper()
	run, found := f.attemptRun(t, n)
	if !found {
		t.Fatalf("campaign has no attempt %d", n)
	}
	return run
}

func (f failedImplementationFixture) startAttempt(
	t *testing.T, run domain.Run, script execfake.StageScript,
) (domain.Run, domain.Attempt) {
	t.Helper()
	f.driver.Script(productionInvocationID(run.ID), script)
	if err := dispatchParked(t, f, run); err != nil {
		t.Fatalf("dispatch attempt %s = %v", run.ID, err)
	}
	started, err := f.specificationFixture.run(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok := findProductionStage(started)
	if !ok || len(stage.Attempts) != 1 {
		t.Fatalf("started attempt %s stages = %+v", run.ID, started.Stages)
	}
	return started, stage.Attempts[0]
}

func (f failedImplementationFixture) collect(t *testing.T, run domain.Run, attempt domain.Attempt) {
	t.Helper()
	if accepted, err := f.engine.acceptProductionAttempt(t.Context(), run, attempt); err != nil || accepted {
		t.Fatalf("acceptProductionAttempt(%s) = %t, %v; want false, nil", attempt.InvocationID, accepted, err)
	}
}

func (f failedImplementationFixture) hasCard(t *testing.T, invocationID domain.InvocationID) bool {
	t.Helper()
	err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(t.Context(), domain.ExecutionFailureItemID(invocationID))
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func (f failedImplementationFixture) wantRerun(t *testing.T, n int, parent domain.Run, reason string) domain.Run {
	t.Helper()
	next, found := f.attemptRun(t, n)
	if !found || next.AttemptReason != reason || next.ParentRunID != parent.ID || next.TaskID != parent.TaskID {
		t.Fatalf("attempt %d = %+v (found %t), want a re-run of %s under %q", n, next, found, parent.ID, reason)
	}
	if f.hasCard(t, productionInvocationID(parent.ID)) {
		t.Fatalf("the re-run of %s raised its execution_failure card", parent.ID)
	}
	return next
}

func TestDaemonRerunAfterARestartLoss(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t).restart(t)
	f.collect(t, f.run, f.attempt)
	if outcome := f.outcome(t); outcome.Status != domain.ExecutionOutcomeLost {
		t.Fatalf("outcome = %+v, want lost", outcome)
	}
	f.wantRerun(t, 2, f.run, daemonLossRerunReason)
	f.collect(t, f.run, f.attempt)
	if _, found := f.attemptRun(t, 3); found {
		t.Fatal("a replayed loss allocated a second re-run")
	}
}

func TestDaemonRerunKeepsTheCardForALiveLoss(t *testing.T) {
	t.Parallel()
	crash := execfake.StageScript{Outcome: execfake.OutcomeCrashBeforeResult}
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{"seen live", false},
		{"unrecorded at a restart", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRunningCampaignFixture(t).restart(t)
			f.collect(t, f.run, f.attempt)
			second := f.wantRerun(t, 2, f.run, daemonLossRerunReason)
			second, attempt := f.startAttempt(t, second, crash)
			if tc.restart {
				f = f.restart(t)
			}
			f.collect(t, second, attempt)
			if !tc.restart {
				if _, found := f.attemptRun(t, 3); found || !f.hasCard(t, attempt.InvocationID) {
					t.Fatalf("a live loss re-ran (%t) or kept no card", found)
				}
				return
			}
			f.wantRerun(t, 3, second, daemonLossRerunReason)
		})
	}
}

func TestDaemonRerunCompletedWriterIsNotRerun(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationCampaignFixtureScript(t, execfake.StageScript{
		Outcome: execfake.OutcomeCrashAfterResult,
		Result:  exec.StageResult{Summary: "the implementation finished"},
	})
	if _, err := f.driver.Inspect(t.Context(), f.attempt.InvocationID); err != nil {
		t.Fatal(err)
	}
	f = f.restart(t)
	if _, err := f.engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil {
		t.Fatalf("acceptProductionAttempt = %v", err)
	}
	if _, found := f.attemptRun(t, 2); found {
		t.Fatal("a completed writer was re-run")
	}
}

func TestDaemonRerunKeepsTheCardForATaskStop(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t)
	stopRunTask(t, f.store, f.run.ID)
	if err := f.driver.Cancel(t.Context(), f.attempt.InvocationID); err != nil {
		t.Fatal(err)
	}
	f.collect(t, f.run, f.attempt)
	if !f.hasFailureItem(t) {
		t.Fatal("a stopped task's canceled terminal raised no card")
	}
	if _, found := f.attemptRun(t, 2); found {
		t.Fatal("a stopped task was re-run")
	}
}

func TestDaemonRerunLimitsLossesPerChain(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t).restart(t)

	f.collect(t, f.run, f.attempt)
	second := f.wantRerun(t, 2, f.run, daemonLossRerunReason)

	second, attempt := f.startAttempt(t, second, stillRunning)
	f = f.shutDown(t, attempt.InvocationID)
	f.collect(t, second, attempt)
	third := f.wantRerun(t, 3, second, daemonCancelRerunReason)

	third, attempt = f.startAttempt(t, third, stillRunning)
	f = f.restart(t)
	f.collect(t, third, attempt)
	fourth := f.wantRerun(t, 4, third, daemonLossRerunReason)

	fourth, attempt = f.startAttempt(t, fourth, stillRunning)
	f = f.restart(t)
	f.collect(t, fourth, attempt)
	if !f.hasCard(t, attempt.InvocationID) {
		t.Fatal("the third loss on a chain raised no card")
	}
	if _, found := f.attemptRun(t, 5); found {
		t.Fatal("the third loss on a chain re-ran")
	}

	retry, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
		ParentRunID: fourth.ID, Reason: "Operator retry after repeated losses.",
	})
	if err != nil {
		t.Fatal(err)
	}
	fifth, attempt := f.startAttempt(t, retry.Run.Run, stillRunning)
	f = f.restart(t)
	f.collect(t, fifth, attempt)
	f.wantRerun(t, 6, fifth, daemonLossRerunReason)
}

func TestDaemonRerunOnlyAnswersTheLatestRootAttempt(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t).restart(t)
	root := productionInvocationID(f.run.ID)
	for _, tc := range []struct {
		name     string
		terminal productionTerminalRecord
	}{
		{"failed root", productionTerminalRecord{InvocationID: root, RunID: f.run.ID, Status: exec.StatusFailed}},
		{"lost operator feedback", productionTerminalRecord{
			InvocationID: "inv-operator-feedback-1", RunID: f.run.ID, Status: exec.StatusGone,
		}},
		{"canceled remediation round", productionTerminalRecord{
			InvocationID: remediationInvocationID(f.run.ID, 1), RunID: f.run.ID, Status: exec.StatusCanceled,
		}},
	} {
		if reason := f.rerunReason(t, f.run, tc.terminal); reason != "" {
			t.Errorf("%s: re-run reason = %q, want none", tc.name, reason)
		}
	}
	lost := productionTerminalRecord{InvocationID: root, RunID: f.run.ID, Status: exec.StatusGone}
	if reason := f.rerunReason(t, f.run, lost); reason != daemonLossRerunReason {
		t.Fatalf("latest root loss re-run reason = %q, want the loss reason", reason)
	}

	f.collect(t, f.run, f.attempt)
	if reason := f.rerunReason(t, f.run, lost); reason != "" {
		t.Errorf("superseded attempt: re-run reason = %q, want none", reason)
	}

	second := f.mustAttemptRun(t, 2)
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		task, err := tx.GetTask(t.Context(), second.TaskID)
		if err != nil {
			return err
		}
		if _, err := tx.AbandonTask(t.Context(), task.ID, *f.now); err != nil {
			return err
		}
		_, _, err = tx.CloseTaskWorkflow(t.Context(), task.ID, task.CurrentStart().Ordinal, *f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lostSecond := productionTerminalRecord{
		InvocationID: productionInvocationID(second.ID), RunID: second.ID, Status: exec.StatusGone,
	}
	if reason := f.rerunReason(t, second, lostSecond); reason != "" {
		t.Errorf("closed workflow: re-run reason = %q, want none", reason)
	}
}

func (f failedImplementationFixture) rerunReason(
	t *testing.T, run domain.Run, terminal productionTerminalRecord,
) string {
	t.Helper()
	var reason string
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		reason, err = daemonRerunReason(t.Context(), tx, run, terminal, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return reason
}

func TestDaemonRerunPassesTheAdmissionReGate(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t).restart(t)
	f.collect(t, f.run, f.attempt)
	second := f.wantRerun(t, 2, f.run, daemonLossRerunReason)
	invocationID := productionInvocationID(second.ID)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, found, err := tx.LookupExecutionAdmission(t.Context(), invocationID)
		if err == nil && found {
			return errors.New("the re-run inherited an admission before dispatch")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	floor := f.specificationFixture
	floor.admissionFloor = []exec.Capability{exec.CapEnforcedProviderEgress}
	refusing := f
	refusing.engine = floor.newEngine(t, f.driver)
	f.driver.Script(invocationID, stillRunning)
	if err := dispatchParked(t, refusing, second); !errors.Is(err, exec.ErrCapabilityRefused) {
		t.Fatalf("dispatch below the floor = %v, want ErrCapabilityRefused", err)
	}
	if inspection, err := f.driver.Inspect(t.Context(), invocationID); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("refused re-run inspection = %+v, %v; want it never started", inspection, err)
	}

	second, attempt := f.startAttempt(t, second, stillRunning)
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(),
		`UPDATE execution_admissions SET body = json_set(body, '$.egress_profile', 'provider_web_read') WHERE invocation_id = ?`,
		string(invocationID)); err != nil {
		t.Fatal(err)
	}
	f = f.restart(t)
	if _, err := f.engine.acceptProductionAttempt(t.Context(), second, attempt); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("collection over a tampered re-run admission = %v, want ErrAdmissionInconsistent", err)
	}
	if _, found := f.attemptRun(t, 3); found {
		t.Fatal("a tampered re-run admission yielded another re-run")
	}
}

func (f failedImplementationFixture) chainLosses(t *testing.T, run domain.Run) int {
	t.Helper()
	var losses int
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		losses, err = daemonRerunLosses(t.Context(), tx, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return losses
}

func TestDaemonRerunSurvivesACrashOnEitherSide(t *testing.T) {
	t.Parallel()
	for _, side := range AllDurableTransitionSides {
		t.Run(string(side), func(t *testing.T) {
			t.Parallel()
			f := newRunningCampaignFixture(t).restart(t)
			injected := errors.New("injected process loss")
			crashing := f.newEngineWithTransitionHook(t, f.driver,
				func(transition DurableTransition, at DurableTransitionSide) error {
					if transition == DurableTransitionDaemonRerun && at == side {
						return injected
					}
					return nil
				})
			if _, err := crashing.acceptProductionAttempt(t.Context(), f.run, f.attempt); !errors.Is(err, injected) {
				t.Fatalf("collection with a crash %s = %v, want the injected loss", side, err)
			}
			_, allocated := f.attemptRun(t, 2)
			if allocated != (side == DurableTransitionAfter) {
				t.Fatalf("re-run allocated at the crash %s = %t", side, allocated)
			}
			f = f.restart(t)
			f.collect(t, f.run, f.attempt)
			f.wantRerun(t, 2, f.run, daemonLossRerunReason)
			if _, found := f.attemptRun(t, 3); found {
				t.Fatal("the repeat allocated a second re-run")
			}
		})
	}
}
