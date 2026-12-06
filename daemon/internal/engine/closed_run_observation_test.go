package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type driverCallCounter struct {
	exec.StageDriver
	calls *atomic.Int64
}

func (d driverCallCounter) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	d.calls.Add(1)
	return d.StageDriver.Inspect(ctx, id)
}

func (d driverCallCounter) Collect(ctx context.Context, id domain.InvocationID) (exec.StageResult, error) {
	d.calls.Add(1)
	return d.StageDriver.Collect(ctx, id)
}

func TestClosedRunSettledAttemptStaysQuiet(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "Late provider failure.")
	closeWorkflowForTest(t, f.store, f.run.ID, true)
	if _, err := f.newEngine(t, f.driver).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetInbox(t.Context(), closedWorkflowResultKey(f.attempt.InvocationID))
		return err
	}); err != nil {
		t.Fatalf("closed-workflow-result row after the first pass: %v", err)
	}
	runBefore, taskBefore := f.lastActivity(t)

	calls := &atomic.Int64{}
	for range 2 {
		e := f.newEngine(t, driverCallCounter{StageDriver: f.driver, calls: calls})
		if _, err := e.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("settled attempt reached the driver %d times, want 0", n)
	}
	runAfter, taskAfter := f.lastActivity(t)
	if !runAfter.Equal(runBefore) || !taskAfter.Equal(taskBefore) {
		t.Errorf("last activity moved: run %v -> %v, task %v -> %v",
			runBefore, runAfter, taskBefore, taskAfter)
	}
}

type streamFailingDriver struct{ exec.StageDriver }

func (streamFailingDriver) Stream(context.Context, domain.InvocationID) (io.ReadCloser, error) {
	return nil, errors.New("transcript unavailable")
}

func TestClosedRunReplyLandsBeforeSettling(t *testing.T) {
	t.Parallel()
	f, driver, discussionID := discussionAwaitingReply(t, 0)
	refuseCollect(t, f, driver, discussionID)
	closeWorkflowForTest(t, f.store, "specification-run", false)
	item, _ := f.item(t, "spec-approval-implementation-run-1")
	settled := func() bool {
		t.Helper()
		err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			_, err := tx.GetInbox(t.Context(), closedWorkflowResultKey(discussionID))
			return err
		})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	replies := func() int {
		t.Helper()
		n := 0
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			conversation, err := tx.GetConversation(t.Context(), *item.ConversationID)
			for _, m := range conversation.Messages {
				if m.Body == "The approved artifact bounds it." {
					n++
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if _, err := f.newEngine(t, streamFailingDriver{driver}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if settled() || replies() != 0 {
		t.Fatalf("failed reply: settled=%v replies=%d, want unsettled with no reply", settled(), replies())
	}
	calls := &atomic.Int64{}
	for range 2 {
		if _, err := f.newEngine(t, driverCallCounter{StageDriver: driver, calls: calls}).Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if !settled() || replies() != 1 {
		t.Fatalf("retried reply: settled=%v replies=%d, want settled with one reply", settled(), replies())
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("driver calls = %d, want 2 from the retry pass alone", n)
	}
}

func (f failedImplementationFixture) lastActivity(t *testing.T) (run, task time.Time) {
	t.Helper()
	snapshot, err := f.signet.Bootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var runTask domain.TaskID
	for _, r := range snapshot.Runs {
		if r.Run.ID == f.run.ID {
			if r.Run.LastActivityAt == nil {
				t.Fatal("closed run has no last activity")
			}
			run, runTask = *r.Run.LastActivityAt, r.Run.TaskID
		}
	}
	for _, s := range snapshot.Tasks {
		if runTask != "" && s.Task.ID == runTask {
			task = s.Task.LastActivityAt
		}
	}
	if run.IsZero() || task.IsZero() {
		t.Fatalf("run %s or its task missing from the snapshot", f.run.ID)
	}
	return run, task
}

type unknownInvocationDriver struct{ exec.StageDriver }

func (unknownInvocationDriver) Inspect(_ context.Context, id domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{}, fmt.Errorf("invocation %s: %w", id, exec.ErrUnknownInvocation)
}

func (f failedImplementationFixture) attemptObservation(t *testing.T) (domain.InvocationObservation, bool) {
	t.Helper()
	var observations []domain.InvocationObservation
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		observations, err = tx.ListInvocationObservations(t.Context(), f.run.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, o := range observations {
		if o.InvocationID == f.attempt.InvocationID {
			return o, true
		}
	}
	return domain.InvocationObservation{}, false
}

func (f failedImplementationFixture) assertRunReads(t *testing.T, outcome domain.RunOutcome, lifecycle domain.RunLifecycle) {
	t.Helper()
	got, err := f.signet.GetRun(t.Context(), f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Run.Outcome != outcome || got.Run.Lifecycle != lifecycle {
		t.Errorf("run = outcome %s lifecycle %s, want %s %s",
			got.Run.Outcome, got.Run.Lifecycle, outcome, lifecycle)
	}
}

func (f failedImplementationFixture) assertClosedCollectionKeepsRevision(t *testing.T, e *Engine) {
	t.Helper()
	ctx := t.Context()
	before, err := f.store.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.collectClosedRun(ctx, f.run); err != nil {
		t.Fatal(err)
	}
	after, err := f.store.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision {
		t.Errorf("closed-run collection moved sync revision from %d to %d", before.Revision, after.Revision)
	}
}

func observeRunningThenClose(t *testing.T) failedImplementationFixture {
	t.Helper()
	f := newFailedImplementationFixtureScript(t, execfake.StageScript{
		RunningInspects: 100, Outcome: execfake.OutcomeComplete,
	})
	if _, err := f.newEngine(t, f.driver).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if o, ok := f.attemptObservation(t); !ok || o.Status != domain.ObservedStatusRunning {
		t.Fatalf("open pass observation = %+v (found %t), want running", o, ok)
	}
	closeWorkflowForTest(t, f.store, f.run.ID, false)
	return f
}

func TestClosedRunUnknownAfterRunningSettlesGone(t *testing.T) {
	t.Parallel()
	f := observeRunningThenClose(t)
	e := f.newEngine(t, unknownInvocationDriver{f.driver})
	if _, err := e.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if o, ok := f.attemptObservation(t); !ok || o.Status != domain.ObservedStatusGone || o.Live {
		t.Fatalf("observation = %+v (found %t), want gone and not live", o, ok)
	}
	f.assertRunReads(t, domain.RunOutcomeAbandoned, domain.RunLifecycleFinished)
	f.assertClosedCollectionKeepsRevision(t, e)
}

func TestClosedRunStillRunningStaysPending(t *testing.T) {
	t.Parallel()
	f := observeRunningThenClose(t)
	if _, err := f.newEngine(t, f.driver).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if o, ok := f.attemptObservation(t); !ok || o.Status != domain.ObservedStatusRunning {
		t.Fatalf("observation = %+v (found %t), want running", o, ok)
	}
	f.assertRunReads(t, domain.RunOutcomePending, domain.RunLifecycleActive)
}

func TestClosedRunLostSettlesGone(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeCrashBeforeResult, "")
	closeWorkflowForTest(t, f.store, f.run.ID, false)
	if _, err := f.newEngine(t, f.driver).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if o, ok := f.attemptObservation(t); !ok || o.Status != domain.ObservedStatusGone || o.Live {
		t.Fatalf("observation = %+v (found %t), want gone and not live", o, ok)
	}
	f.assertRunReads(t, domain.RunOutcomeAbandoned, domain.RunLifecycleFinished)
}

func TestClosedRunUnknownWithoutRowRecordsNothing(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeComplete, "")
	closeWorkflowForTest(t, f.store, f.run.ID, false)
	f.assertClosedCollectionKeepsRevision(t, f.newEngine(t, unknownInvocationDriver{f.driver}))
	if o, ok := f.attemptObservation(t); ok {
		t.Fatalf("observation = %+v, want none", o)
	}
}
