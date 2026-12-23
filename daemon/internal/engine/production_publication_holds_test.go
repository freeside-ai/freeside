package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRetryableHoldWaitsOnANotReadyProjectUnderBlockingSystemHealth(t *testing.T) {
	t.Parallel()
	h := newSelectionHoldFixture(t)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	lane := &productionPublicationWorkflow{store: h.fixture.store, now: func() time.Time { return now }}
	task := productionPublicationTask{RunID: "specification-run", PublicationID: h.invocationID}
	notReady := productionPublicationRetryableError(fmt.Errorf("re-entry: %w", domain.ErrProjectNotReady))
	if err := lane.recordRetryableHold(t.Context(), task, notReady); err != nil {
		t.Fatal(err)
	}
	if hold, found := h.hold(t); !found || hold.Reason != domain.HoldBlockingSystemHealth {
		t.Fatalf("not-ready re-entry hold = %+v, %t; want blocking_system_health", hold, found)
	}
}

func TestPublicationEnvironmentHoldRecordsNothingOnceTheDaemonStops(t *testing.T) {
	t.Parallel()
	h := newSelectionHoldFixture(t)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	lane := &productionPublicationWorkflow{store: h.fixture.store, now: func() time.Time { return now }}
	task := productionPublicationTask{RunID: "specification-run", PublicationID: h.invocationID}
	stopping, cancel := context.WithCancel(t.Context())
	cancel()
	if err := lane.recordPublicationEnvironmentHold(stopping, task); err != nil {
		t.Fatalf("hold on a cancelled context = %v, want nil", err)
	}
	if hold, found := h.hold(t); found {
		t.Fatalf("hold = %+v on a cancelled context, want none", hold)
	}
}

func TestAStoredImageUpkeepHoldIsClearedOnTheNextAttempt(t *testing.T) {
	t.Parallel()
	h := newSelectionHoldFixture(t)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	lane := &productionPublicationWorkflow{store: h.fixture.store, now: func() time.Time { return now }}
	task := productionPublicationTask{RunID: "specification-run", PublicationID: h.invocationID}
	if err := h.fixture.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
			RunID: task.RunID, Reason: domain.HoldImageUpkeepPending, FirstObservedAt: now, LastObservedAt: now,
			ImageUpkeep: &domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, found := h.hold(t); !found {
		t.Fatal("no hold recorded")
	}
	if err := lane.clearImageUpkeepHold(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if hold, found := h.hold(t); found {
		t.Fatalf("hold = %+v after an attempt, want it cleared", hold)
	}
}
