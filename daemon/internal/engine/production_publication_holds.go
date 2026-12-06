package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (w *productionPublicationWorkflow) pruneHeldTaskRetries(pending []store.QueueEntry) {
	pendingKeys := make(map[string]struct{}, len(pending))
	for _, entry := range pending {
		pendingKeys[entry.IdempotencyKey] = struct{}{}
	}
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	for key := range w.holdRetryAfter {
		if _, found := pendingKeys[key]; !found {
			delete(w.holdRetryAfter, key)
		}
	}
	for key := range w.successorObservationPending {
		if _, found := pendingKeys[key]; !found {
			delete(w.successorObservationPending, key)
		}
	}
}

func (w *productionPublicationWorkflow) heldTaskDue(task productionPublicationTask) bool {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	retryAfter, held := w.holdRetryAfter[task.intentKey()]
	if !held {
		return true
	}
	if w.now().Before(retryAfter) {
		return false
	}
	delete(w.holdRetryAfter, task.intentKey())
	return true
}

func (w *productionPublicationWorkflow) countLaggingSuccessorObservation(task productionPublicationTask) int {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	if w.successorObservationPending == nil {
		w.successorObservationPending = make(map[string]int)
	}
	w.successorObservationPending[task.intentKey()]++
	return w.successorObservationPending[task.intentKey()]
}

func (w *productionPublicationWorkflow) endLaggingSuccessorObservation(task productionPublicationTask) {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	delete(w.successorObservationPending, task.intentKey())
}

func (w *productionPublicationWorkflow) reviewRetryDeadline(runID domain.RunID) (time.Time, bool) {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	at, ok := w.reviewRetryAfter[runID]
	return at, ok
}

func (w *productionPublicationWorkflow) setReviewRetryDeadline(runID domain.RunID, at time.Time) {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	if w.reviewRetryAfter == nil {
		w.reviewRetryAfter = make(map[domain.RunID]time.Time)
	}
	w.reviewRetryAfter[runID] = at
}

func (w *productionPublicationWorkflow) clearReviewRetryDeadline(runID domain.RunID) {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	delete(w.reviewRetryAfter, runID)
}

func (w *productionPublicationWorkflow) recordAttendedPublicationHolds(ctx context.Context) error {
	var pending []store.QueueEntry
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.ListPendingOutbox(ctx, KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		reevaluations, err := tx.ListPendingOutbox(ctx, signet.PublicationReevaluationRequestedKind)
		if err != nil {
			return err
		}
		pending = append(pending, reevaluations...)
		continuations, err := tx.ListPendingOutbox(ctx, domain.PublicationContinuationRequestedKind)
		if err != nil {
			return err
		}
		pending = append(pending, continuations...)
		return nil
	}); err != nil {
		return err
	}
	runIDs := make([]domain.RunID, 0, len(pending))
	var joined error
	for _, entry := range pending {
		var runID domain.RunID
		var ok bool
		if entry.Kind == signet.PublicationReevaluationRequestedKind {
			task, err := w.reconstructProductionReevaluationTask(ctx, entry)
			if _, waiting := waitingReevaluationRun(entry, err); waiting {
				continue
			}
			if err != nil {
				joined = errors.Join(joined, fmt.Errorf(
					"reevaluation intent %q cannot be reconstructed: %w: %w",
					entry.IdempotencyKey, err, domain.ErrParentKeyMismatch,
				))
				continue
			}
			runID, ok = task.RunID, true
		} else {
			runID, ok = productionRunIDFromPendingTaskKey(entry.IdempotencyKey)
		}
		if !ok {
			continue
		}
		runIDs = append(runIDs, runID)
	}
	if joined != nil {
		return joined
	}
	for _, runID := range runIDs {
		now := w.now().UTC()
		if !w.holdPace.due("hold:"+string(runID), string(domain.HoldAttendedModeActive), now) {
			continue
		}
		if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
			return recordRunHold(ctx, tx, runID,
				domain.ProductionPublicationInvocationID(runID),
				domain.HoldAttendedModeActive, holdDetail{}, now)
		}); err != nil {
			w.holdPace.forget("hold:" + string(runID))
			return err
		}
	}
	return nil
}

func (w *productionPublicationWorkflow) deferHeldTask(task productionPublicationTask) {
	w.pacingMu.Lock()
	defer w.pacingMu.Unlock()
	if w.holdRetryAfter == nil {
		w.holdRetryAfter = make(map[string]time.Time)
	}
	w.holdRetryAfter[task.intentKey()] = w.now().Add(w.holdRetryInterval)
}

func (w *productionPublicationWorkflow) recordPublicationEnvironmentHold(
	ctx context.Context, task productionPublicationTask,
) error {
	if ctx.Err() != nil {
		return nil
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordRunHold(ctx, tx, task.RunID, task.PublicationID,
			domain.HoldPublicationEnvironment, holdDetail{}, w.now().UTC())
	})
}

func (w *productionPublicationWorkflow) recordRetryableHold(
	ctx context.Context, task productionPublicationTask, err error,
) error {
	invocationID := task.verificationInvocationID()
	var reservation *verificationReservationRefused
	if errors.As(err, &reservation) {
		invocationID = reservation.invocationID
	}
	if store.NewWorkClosed(err) {
		reason := domain.HoldUpdateDrain
		if errors.Is(err, store.ErrExecutionPauseInForce) {
			reason = domain.HoldBlockingSystemHealth
		}
		return w.store.Write(ctx, func(tx *store.WriteTx) error {
			return recordRunHold(ctx, tx, task.RunID, invocationID, reason, holdDetail{}, w.now().UTC())
		})
	}
	if errors.Is(err, domain.ErrProjectNotReady) {
		return w.store.Write(ctx, func(tx *store.WriteTx) error {
			return recordRunHold(ctx, tx, task.RunID, invocationID,
				domain.HoldBlockingSystemHealth, holdDetail{}, w.now().UTC())
		})
	}
	if launchMemoryRefusal(err) {
		return noticeLaunchMemoryRefusal(
			ctx, w.store, w.attention, &w.holdPace, task.RunID, invocationID, task.ProjectID, err)
	}
	var capacity *domain.MachineCapacityError
	if errors.As(err, &capacity) {
		return w.store.Write(ctx, func(tx *store.WriteTx) error {
			return recordRunHold(ctx, tx, task.RunID, invocationID,
				domain.HoldMachineCapacity, holdDetailFor(err), w.now().UTC())
		})
	}
	var reason domain.RunHoldReason
	switch {
	case errors.Is(err, domain.ErrCordonedLaunchCap):
		reason = domain.HoldCordonedLaunchCap
	case errors.Is(err, errCordonedCheckUnavailable):
		reason = domain.HoldBackendNotConformant
	}
	if reason != "" {
		var (
			refused   *uncordonedCheckRefused
			noticeErr error
		)
		if errors.As(err, &refused) {
			noticeErr = recordProductionQuarantine(ctx, w.store, w.attention, uncordonedCheckRefusedPrefix,
				task.RunID, task.ProjectID, uncordonedCheckRefusedReason(refused))
		}
		return errors.Join(noticeErr, w.store.Write(ctx, func(tx *store.WriteTx) error {
			return recordRunHold(ctx, tx, task.RunID, invocationID, reason, holdDetailFor(err), w.now().UTC())
		}))
	}
	var pending *ImageUpkeepPendingError
	upkeep := errors.As(err, &pending)
	if !upkeep && !errors.Is(err, ErrProjectImageBuilderBusy) {
		var noticeErr error
		if refused, quarantined := hostSlotsQuarantined(err); quarantined && ctx.Err() == nil {
			noticeErr = recordProductionQuarantine(ctx, w.store, w.attention, hostSlotsQuarantinedPrefix,
				task.RunID, task.ProjectID, hostSlotsQuarantinedReason(refused))
		}
		return errors.Join(noticeErr, w.recordPublicationEnvironmentHold(ctx, task))
	}
	if ctx.Err() != nil {
		return nil
	}
	hold := domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild}
	if upkeep {
		hold = pending.Hold
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordRunHold(ctx, tx, task.RunID, task.PublicationID,
			domain.HoldImageUpkeepPending, holdDetail{imageUpkeep: &hold}, w.now().UTC())
	}); err != nil {
		return err
	}
	w.holdPace.forget(imageUpkeepClearKey(task))
	return nil
}

func imageUpkeepClearKey(task productionPublicationTask) string {
	return "image-upkeep:" + string(task.RunID)
}

func (w *productionPublicationWorkflow) clearImageUpkeepHold(
	ctx context.Context, task productionPublicationTask,
) error {
	key := imageUpkeepClearKey(task)
	if !w.holdPace.due(key, publicationAttemptPaceState, w.now().UTC()) {
		return nil
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ClearRunHoldCause(ctx, task.RunID, domain.HoldImageUpkeepPending)
	}); err != nil {
		w.holdPace.forget(key)
		return err
	}
	return nil
}

func waitsOnImage(err error) bool {
	return productionPublicationRetryableFailure(err) &&
		(errors.Is(err, ErrImageUpkeepPending) || errors.Is(err, ErrProjectImageBuilderBusy))
}

const publicationAttemptPaceState = "attempt-accepted"

func (w *productionPublicationWorkflow) clearAttendedPublicationHold(
	ctx context.Context, task productionPublicationTask,
) error {
	key := "hold:" + string(task.RunID)
	if !w.holdPace.due(key, publicationAttemptPaceState, w.now().UTC()) {
		return nil
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ClearRunHoldCause(ctx, task.RunID, domain.HoldAttendedModeActive)
	}); err != nil {
		w.holdPace.forget(key)
		return err
	}
	return nil
}
