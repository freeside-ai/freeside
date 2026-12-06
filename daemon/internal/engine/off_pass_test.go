package engine

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func reconcileSettled(t *testing.T, e *Engine) (ReconcileResult, error) {
	t.Helper()
	var sum ReconcileResult
	for range 10 {
		result, err := e.Reconcile(t.Context())
		sum.RunTransitions += result.RunTransitions
		sum.InvocationsStarted += result.InvocationsStarted
		sum.ResultsAccepted += result.ResultsAccepted
		sum.PublicationTasksCompleted += result.PublicationTasksCompleted
		sum.ReadyCleanItemsCreated += result.ReadyCleanItemsCreated
		sum.ReadyDegradedItemsCreated += result.ReadyDegradedItemsCreated
		sum.ReadyItemsCreated += result.ReadyItemsCreated
		sum.BlockedItemsCreated += result.BlockedItemsCreated
		if result.LastPRNumber != 0 {
			sum.LastPRNumber = result.LastPRNumber
		}
		if err != nil {
			return sum, err
		}
		e.waitOffPass()
		if !e.discussionOutcomes.holdsOutcome() && !e.research.holdsResult() {
			return sum, nil
		}
	}
	t.Fatal("off-pass calls kept producing results after 10 passes")
	return sum, nil
}

func (r *researchFetches) holdsResult() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.done) > 0
}

func (o *offPassOutcomes) holdsOutcome() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.accepted > 0 || len(o.errs) > 0
}

func TestCanceledResearchFetchKeepsNoResult(t *testing.T) {
	t.Parallel()
	var (
		fetches researchFetches
		calls   atomic.Int32
	)
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	fetch := func(context.Context) ([]domain.ArtifactID, error) {
		calls.Add(1)
		<-release
		return []domain.ArtifactID{"artifact-1"}, nil
	}
	if _, ok, err := fetches.take(ctx, "inv-1", fetch); ok || err != nil {
		t.Fatalf("first take = %t, %v; want a fetch started", ok, err)
	}
	if _, ok, _ := fetches.take(ctx, "inv-1", fetch); ok {
		t.Fatal("a take while the fetch runs returned a result")
	}
	cancel()
	close(release)
	fetches.runs.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("fetches = %d while one ran, want 1", got)
	}
	if fetches.holdsResult() {
		t.Fatal("a fetch whose context ended kept its result")
	}
	ids, ok, err := fetches.take(t.Context(), "inv-1", fetch)
	if ok || ids != nil || err != nil {
		t.Fatalf("take after a canceled fetch = %v, %t, %v; want a fresh fetch started", ids, ok, err)
	}
	fetches.runs.Wait()
	if got := calls.Load(); got != 2 {
		t.Fatalf("fetches = %d, want the canceled one and a fresh one", got)
	}
	if ids, ok, err := fetches.take(t.Context(), "inv-1", fetch); !ok || err != nil || len(ids) != 1 {
		t.Fatalf("take after the fresh fetch = %v, %t, %v; want its result", ids, ok, err)
	}
}
