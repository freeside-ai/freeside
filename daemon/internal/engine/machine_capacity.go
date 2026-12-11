package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func WithMachineCapacity(bound runnerio.LaunchBound) Option {
	return func(e *Engine) error {
		if bound.BudgetMiB < 0 {
			return fmt.Errorf("machine capacity: budget %d MiB: %w", bound.BudgetMiB, domain.ErrNegativeSize)
		}
		e.launchBound = bound
		return nil
	}
}

func launchBoundAt(ctx context.Context, tx *store.ReadTx, startup runnerio.LaunchBound) (runnerio.LaunchBound, error) {
	budgetMiB, recorded, err := tx.MemoryBudget(ctx)
	if err != nil {
		return runnerio.LaunchBound{}, err
	}
	if recorded {
		startup.BudgetMiB = budgetMiB
	}
	return startup, nil
}

func currentLaunchBound(ctx context.Context, st *store.Store, startup runnerio.LaunchBound) (runnerio.LaunchBound, error) {
	var bound runnerio.LaunchBound
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		bound, err = launchBoundAt(ctx, tx, startup)
		return err
	})
	return bound, err
}

func (e *Engine) executionMemory(
	ctx context.Context, tx *store.ReadTx, run domain.Run, admission domain.ExecutionAdmission,
) (*store.MemoryReservation, error) {
	if admission.AuthIdentityID == nil || domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
		return nil, nil
	}
	bound, err := launchBoundAt(ctx, tx, e.launchBound)
	if err != nil || !bound.Budgeted() {
		return nil, err
	}
	policy, err := runResolvedPolicy(ctx, tx, run)
	if err != nil {
		return nil, fmt.Errorf("writer size policy: %w", err)
	}
	sizes, err := runnerio.ResolveLaunchSizes(policy.Keys, runnerio.LaunchBound{})
	if err != nil {
		return nil, err
	}
	reservation, _, err := bound.LaunchReservation(
		admission.InvocationID, run.ID, domain.ReservationExecution, sizes.Writer)
	if err != nil {
		return nil, err
	}
	return &store.MemoryReservation{
		BudgetMiB: bound.BudgetMiB, Reservation: reservation, At: time.Now().UTC(),
	}, nil
}

func reviewReservation(
	bound runnerio.LaunchBound, runID domain.RunID, id domain.InvocationID,
) (domain.LaunchReservation, bool, error) {
	return bound.LaunchReservation(id, runID, domain.ReservationReview, runnerio.DefaultLaunchSize(runnerio.LaunchReview))
}

const launchMemoryRefusedPrefix = "launch-memory-refused-"

func launchMemoryRefusal(err error) bool {
	return errors.Is(err, domain.ErrLaunchNeverFits) || errors.Is(err, domain.ErrRuntimeOverheadUnknown)
}

func launchMemoryRefusalReason(err error) string {
	var never *domain.LaunchNeverFitsError
	if errors.As(err, &never) {
		return fmt.Sprintf("This task's launch can never fit the machine's memory budget: "+
			"%d MiB declared plus %d MiB per-VM overhead exceeds the %d MiB budget. "+
			"Raise the budget with freesided set-memory-budget or lower the policy's size, or stop the task.",
			never.SizeMiB, never.OverheadMiB, never.BudgetMiB)
	}
	var unknown *domain.RuntimeOverheadUnknownError
	if errors.As(err, &unknown) {
		return fmt.Sprintf("The container runtime %q has no recorded per-VM memory overhead, "+
			"so no launch can reserve memory under the budget. A daemon upgrade that records it, "+
			"or a start without a budget, lets the task continue; or stop the task.", unknown.RuntimeVersion)
	}
	return "This task's launch was refused under the machine's memory budget."
}

func noticeLaunchMemoryRefusal(
	ctx context.Context, st *store.Store, attention attentionService, pace *observationPace,
	runID domain.RunID, invocationID domain.InvocationID, projectID domain.ProjectID, refusal error,
) error {
	var held, waiting bool
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		hold, present, err := tx.GetRunHold(ctx, runID)
		if err != nil {
			return err
		}
		held = present && hold.Reason == domain.HoldMachineCapacity
		waiting, err = tx.LaunchWaiting(ctx, invocationID)
		return err
	}); err != nil {
		return err
	}
	if held || waiting {
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.LeaveLaunchWait(ctx, invocationID); err != nil {
				return err
			}
			return tx.ClearRunHoldCause(ctx, runID, domain.HoldMachineCapacity)
		}); err != nil {
			return err
		}
		pace.forget("hold:" + string(runID))
	}
	return recordProductionQuarantine(
		ctx, st, attention, launchMemoryRefusedPrefix, runID, projectID, launchMemoryRefusalReason(refusal))
}

func recordLaunchOrder(
	ctx context.Context, st *store.Store, attention attentionService,
	runID domain.RunID, invocationID domain.InvocationID, refusal error, now time.Time,
) error {
	if refusal == nil || store.NewWorkClosed(refusal) {
		return nil
	}
	resource, join := store.LaunchWaitMemory, errors.Is(refusal, domain.ErrMachineCapacity)
	if errors.Is(refusal, domain.ErrCordonedLaunchCap) &&
		!errors.Is(refusal, errHostsClosed) && !errors.Is(refusal, store.ErrUncordonedUnplaced) {
		resource, join = store.LaunchWaitCordonedLaunch, true
	}
	var (
		waiting   bool
		refusedAt time.Time
		waitsOn   store.LaunchWaitResource
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		refusedAt, waitsOn, waiting, err = tx.LaunchWait(ctx, invocationID)
		return err
	}); err != nil {
		return fmt.Errorf("launch %q launch order: %w", invocationID, err)
	}
	if join == waiting && (!join || (waitsOn == resource && now.Sub(refusedAt) < store.LaunchWaitRefresh)) {
		return nil
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if join {
			return tx.RecordLaunchWait(ctx, invocationID, runID, resource, now)
		}
		return tx.LeaveLaunchWait(ctx, invocationID)
	}); err != nil {
		return fmt.Errorf("launch %q launch order: %w", invocationID, err)
	}
	if join && !waiting {
		return releaseProductionQuarantine(ctx, st, attention, launchMemoryRefusedPrefix, runID)
	}
	return nil
}

type launchWaitKeeper struct {
	mu        sync.Mutex
	lastStart time.Time
	holders   map[time.Time]int
	stop      func()
}

func (k *launchWaitKeeper) startPass(start time.Time) (since time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	since = k.lastStart
	if since.IsZero() {
		since = start
	}
	k.lastStart = start
	return since
}

func (k *launchWaitKeeper) keep(
	ctx context.Context, st *store.Store, now func() time.Time, logger *slog.Logger, since time.Time,
) (end func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.holders == nil {
		k.holders = map[time.Time]int{}
	}
	k.holders[since]++
	if k.stop == nil {
		k.stop = k.startTicker(context.WithoutCancel(ctx), st, now, logger)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			k.mu.Lock()
			k.holders[since]--
			if k.holders[since] == 0 {
				delete(k.holders, since)
			}
			var stop func()
			if len(k.holders) == 0 {
				stop, k.stop = k.stop, nil
			}
			k.mu.Unlock()
			if stop != nil {
				stop()
			}
		})
	}
}

func (k *launchWaitKeeper) earliestSince() (time.Time, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var earliest time.Time
	for since := range k.holders {
		if earliest.IsZero() || since.Before(earliest) {
			earliest = since
		}
	}
	return earliest, !earliest.IsZero()
}

func (k *launchWaitKeeper) startTicker(
	ctx context.Context, st *store.Store, now func() time.Time, logger *slog.Logger,
) (stop func()) {
	keepCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(store.LaunchWaitRefresh)
		defer ticker.Stop()
		for {
			select {
			case <-keepCtx.Done():
				return
			case <-ticker.C:
			}
			since, held := k.earliestSince()
			if !held {
				continue
			}
			err := st.WriteInternal(keepCtx, func(tx *store.InternalTx) error {
				return tx.KeepLaunchWaits(keepCtx, since, now())
			})
			if err != nil && keepCtx.Err() == nil {
				logger.WarnContext(keepCtx, "launch wait keepalive failed", "error", err)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
