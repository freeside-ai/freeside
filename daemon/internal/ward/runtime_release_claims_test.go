package ward

import (
	"context"
	"sync"
	"testing"
	"time"
)

type runtimeReleaseClaimsContextRecorder struct {
	mu          sync.Mutex
	calls       int
	ctxErr      error
	hasDeadline bool
}

func (r *runtimeReleaseClaimsContextRecorder) release(ctx context.Context, _ RuntimeResourceNames) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.ctxErr = ctx.Err()
	_, r.hasDeadline = ctx.Deadline()
	return nil
}

func (r *runtimeReleaseClaimsContextRecorder) requireLiveBoundedCall(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls != 1 || r.ctxErr != nil || !r.hasDeadline {
		t.Fatalf("release calls = %d, ctx err = %v, deadline = %t; want one call on a live, bounded context",
			r.calls, r.ctxErr, r.hasDeadline)
	}
}

func TestReleaseAfterCloseOutlivesACanceledCallerOnABoundedContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var recorder runtimeReleaseClaimsContextRecorder
	releaseAfterClose(ctx, newFakeRuntime(t), recorder.release, time.Minute, nil, "run-1",
		RuntimeResourceNamesFor("run-1"))
	recorder.requireLiveBoundedCall(t)
}

func TestReleaseFinishedHandoffsOutlivesACanceledCallerOnABoundedContext(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	var recorder runtimeReleaseClaimsContextRecorder
	fx.cfg.ReleaseRuntimeResources = recorder.release
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fx.backend(t).ReleaseFinishedHandoffs(ctx, []string{"run-absent"})
	recorder.requireLiveBoundedCall(t)
}

type runtimeReleaseClaimsJournal struct {
	*fakeJournal
	served map[string]HandoffJournalRecord
}

func (j runtimeReleaseClaimsJournal) Get(ctx context.Context, runID string) (HandoffJournalRecord, error) {
	if rec, ok := j.served[runID]; ok {
		return rec, nil
	}
	return j.fakeJournal.Get(ctx, runID)
}

func TestReleaseFinishedHandoffsKeepsNamesBehindAnInvalidOrMisaddressedRecord(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	var recorder releaseRecorder
	fx.cfg.ReleaseRuntimeResources = recorder.release
	const closed, invalid, misaddressed = "run-closed", "run-invalid", "run-misaddressed"
	hs := testHandoffSpec()
	hs.RunID = closed
	fx.openRecord(t, hs)
	if err := fx.j.Close(context.Background(), closed, HandoffLoss); err != nil {
		t.Fatal(err)
	}
	closedRecord, err := fx.j.Get(context.Background(), closed)
	if err != nil || closedRecord.Outcome == nil {
		t.Fatalf("closed record = %+v, %v", closedRecord, err)
	}
	broken := closedRecord
	broken.RunID = invalid
	broken.SpecDigest = "not-a-digest"
	fx.cfg.Journal = runtimeReleaseClaimsJournal{fakeJournal: fx.j, served: map[string]HandoffJournalRecord{
		invalid:      broken,
		misaddressed: closedRecord,
	}}

	fx.backend(t).ReleaseFinishedHandoffs(context.Background(), []string{invalid, misaddressed})
	if calls := recorder.callCount(); calls != 0 {
		t.Fatalf("released %+v behind an invalid or misaddressed record", recorder.released())
	}
}

func TestReleaseFinishedHandoffsKeepsANameAnObjectStillHolds(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	var recorder releaseRecorder
	fx.cfg.ReleaseRuntimeResources = recorder.release
	const closed = "run-closed"
	hs := testHandoffSpec()
	hs.RunID = closed
	fx.openRecord(t, hs)
	if err := fx.j.Close(context.Background(), closed, HandoffLoss); err != nil {
		t.Fatal(err)
	}
	held := namesFor(closed).Workspace
	fx.worldVolume(t, held, nil)

	fx.backend(t).ReleaseFinishedHandoffs(context.Background(), []string{closed})
	got := recorder.released()
	requireNotReleased(t, got, RuntimeResourceNames{Volumes: []string{held}})
	requireReleased(t, got, RuntimeResourceNames{Containers: RuntimeResourceNamesFor(closed).Containers})
}
