package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (e *Engine) unstartedLaunch(
	ctx context.Context, invocation domain.InvocationID,
) (*domain.ExecutionAdmission, error) {
	var admission domain.ExecutionAdmission
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, invocation)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return nil, err
	}
	if admission.InvocationID == "" {
		return nil, nil
	}
	if _, err := e.driver.Inspect(ctx, invocation); !errors.Is(err, exec.ErrUnknownInvocation) {
		return nil, nil
	}
	return &admission, nil
}

func (e *Engine) endClosedUnlaunchedAttempts(ctx context.Context) error {
	var dispatched []domain.InvocationID
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		dispatched, err = tx.ListUnstartedDispatchedExecutions(ctx)
		return err
	}); err != nil {
		return err
	}
	for _, id := range dispatched {
		var admission domain.ExecutionAdmission
		closed := false
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			admission, closed, err = closedWorkflowAdmission(ctx, tx, id)
			return err
		}); err != nil {
			return fmt.Errorf("end closed workflow's unlaunched attempt %q: %w", id, err)
		}
		if !closed {
			continue
		}
		if _, err := e.driver.Inspect(ctx, id); !errors.Is(err, exec.ErrUnknownInvocation) {
			continue
		}
		err := e.store.Write(ctx, func(tx *store.WriteTx) error {
			current, closed, err := closedWorkflowAdmission(ctx, &tx.ReadTx, id)
			if err != nil {
				return err
			}
			if !closed || current.ID != admission.ID {
				return errReplay
			}
			unstarted, err := tx.ListUnstartedDispatchedExecutions(ctx)
			if err != nil {
				return err
			}
			if !slices.Contains(unstarted, id) {
				return errReplay
			}
			return cancelUnlaunchedAttempt(ctx, tx, current)
		})
		if err != nil && !errors.Is(err, errReplay) {
			return fmt.Errorf("end closed workflow's unlaunched attempt %q: %w", id, err)
		}
	}
	return nil
}

func closedWorkflowAdmission(
	ctx context.Context, tx *store.ReadTx, id domain.InvocationID,
) (domain.ExecutionAdmission, bool, error) {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err != nil {
		return domain.ExecutionAdmission{}, false, err
	}
	switch err := tx.RequireRunWorkflowOpen(ctx, admission.RunID); {
	case errors.Is(err, store.ErrTaskWorkflowClosed):
		return admission, true, nil
	case err == nil, errors.Is(err, store.ErrTaskDeleted):
		return admission, false, nil
	default:
		return domain.ExecutionAdmission{}, false, err
	}
}
