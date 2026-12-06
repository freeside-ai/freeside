package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type UpdateDrain struct {
	Store          *store.Store
	Build          domain.Digest
	Now            func() time.Time
	TransitionHook DurableTransitionHook
}

func (d UpdateDrain) Request(ctx context.Context) (domain.UpdateDrainTransition, error) {
	var drain domain.UpdateDrainTransition
	err := d.write(ctx, DurableTransitionUpdateDrainRequest, func(tx *store.WriteTx) (bool, error) {
		existing, err := tx.UpdateDrainInForce(ctx)
		if err != nil || existing != nil {
			if existing != nil {
				drain = *existing
			}
			return false, err
		}
		drain = d.transition(domain.UpdateDrainDraining)
		return true, tx.RecordUpdateDrainTransition(ctx, drain)
	})
	return drain, err
}

func (d UpdateDrain) Force(
	ctx context.Context, cancel func(context.Context) error,
) (domain.UpdateDrainTransition, error) {
	var drain domain.UpdateDrainTransition
	err := d.write(ctx, DurableTransitionUpdateDrainRequest, func(tx *store.WriteTx) (bool, error) {
		existing, err := tx.UpdateDrainInForce(ctx)
		if err != nil || (existing != nil && existing.Forced) {
			if existing != nil {
				drain = *existing
			}
			return false, err
		}
		drain = d.transition(domain.UpdateDrainDraining)
		drain.Forced = true
		return true, tx.RecordUpdateDrainTransition(ctx, drain)
	})
	if err != nil {
		return domain.UpdateDrainTransition{}, err
	}
	if err := runDurableTransitionHook(d.TransitionHook,
		DurableTransitionUpdateDrainForce, DurableTransitionBefore); err != nil {
		return domain.UpdateDrainTransition{}, err
	}
	if err := cancel(ctx); err != nil {
		return domain.UpdateDrainTransition{}, err
	}
	if err := runDurableTransitionHook(d.TransitionHook,
		DurableTransitionUpdateDrainForce, DurableTransitionAfter); err != nil {
		return domain.UpdateDrainTransition{}, err
	}
	return drain, nil
}

func (e *Engine) CancelRootImplementations(ctx context.Context) error {
	var (
		running    []domain.InvocationID
		unreadable error
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		running, unreadable = nil, nil
		entries, err := tx.ListDispatchedOutbox(ctx, KindProductionInvocationRequested)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			request, err := decodeProductionRequest(entry)
			if err != nil {
				unreadable = errors.Join(unreadable, fmt.Errorf("production intent %q: %w", entry.IdempotencyKey, err))
				continue
			}
			if request.InvocationID != productionInvocationID(request.RunID) {
				continue
			}
			if _, err := tx.GetInbox(ctx, string(request.InvocationID)); err == nil {
				continue
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			running = append(running, request.InvocationID)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("list root implementations: %w", err)
	}
	var (
		cancels  sync.WaitGroup
		mu       sync.Mutex
		canceled error
	)
	for _, id := range running {
		cancels.Go(func() {
			err := e.driver.Cancel(ctx, id)
			if errors.Is(err, exec.ErrUnknownInvocation) {
				e.logger.Info("forced drain skipped an invocation with no stage intent", "invocation", id)
				return
			}
			if err != nil {
				mu.Lock()
				canceled = errors.Join(canceled, fmt.Errorf("cancel %q: %w", id, err))
				mu.Unlock()
			}
		})
	}
	cancels.Wait()
	return errors.Join(unreadable, canceled)
}

func (d UpdateDrain) Cancel(ctx context.Context) (bool, error) {
	var lifted bool
	err := d.write(ctx, DurableTransitionUpdateDrainCancel, func(tx *store.WriteTx) (bool, error) {
		existing, err := tx.UpdateDrainInForce(ctx)
		if err != nil || existing == nil {
			return false, err
		}
		lifted = true
		return true, d.lift(ctx, tx)
	})
	return lifted, err
}

func (d UpdateDrain) LiftForBuild(ctx context.Context) (bool, error) {
	var lifted bool
	err := d.write(ctx, DurableTransitionUpdateDrainLift, func(tx *store.WriteTx) (bool, error) {
		existing, err := tx.UpdateDrainInForce(ctx)
		if err != nil || existing == nil || existing.Build == d.Build {
			return false, err
		}
		lifted = true
		return true, d.lift(ctx, tx)
	})
	return lifted, err
}

func (d UpdateDrain) lift(ctx context.Context, tx *store.WriteTx) error {
	if err := tx.RecordUpdateDrainTransition(ctx, d.transition(domain.UpdateDrainLifted)); err != nil {
		return err
	}
	return tx.ClearUpdateDrainHolds(ctx)
}

func (d UpdateDrain) transition(state domain.UpdateDrainState) domain.UpdateDrainTransition {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	return domain.UpdateDrainTransition{State: state, Build: d.Build, OccurredAt: now().UTC()}
}

var errNoDrainWrite = errors.New("no update drain write")

func (d UpdateDrain) write(
	ctx context.Context, transition DurableTransition, decide func(*store.WriteTx) (bool, error),
) error {
	if err := runDurableTransitionHook(d.TransitionHook, transition, DurableTransitionBefore); err != nil {
		return err
	}
	err := d.Store.Write(ctx, func(tx *store.WriteTx) error {
		wrote, err := decide(tx)
		if err != nil {
			return err
		}
		if !wrote {
			return errNoDrainWrite
		}
		return nil
	})
	if errors.Is(err, errNoDrainWrite) {
		return nil
	}
	if err != nil {
		return err
	}
	return runDurableTransitionHook(d.TransitionHook, transition, DurableTransitionAfter)
}
