package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	daemonLossRerunReason   = "Lost to a daemon restart; re-run from its base."
	daemonCancelRerunReason = "Canceled by a daemon shutdown or forced drain; re-run from its base."
	daemonRerunLimit        = 2
)

func daemonRerunCandidate(run domain.Run, terminal productionTerminalRecord) bool {
	return terminal.InvocationID == productionInvocationID(run.ID) &&
		(terminal.Status == exec.StatusGone || terminal.Status == exec.StatusCanceled)
}

func daemonRerunReason(
	ctx context.Context, tx *store.WriteTx, run domain.Run, terminal productionTerminalRecord, startedHere bool,
) (string, error) {
	if !daemonRerunCandidate(run, terminal) {
		return "", nil
	}
	if terminal.Status == exec.StatusGone && startedHere {
		return "", nil
	}
	if terminal.Status == exec.StatusGone {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, terminal.InvocationID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		if err == nil && admission.Host() != domain.DaemonHostID {
			return "", nil
		}
	}
	if allocatable, err := productionAttemptParkable(ctx, tx, run); err != nil || !allocatable {
		return "", err
	}
	if terminal.Status == exec.StatusCanceled {
		return daemonCancelRerunReason, nil
	}
	losses, err := daemonRerunLosses(ctx, &tx.ReadTx, run)
	if err != nil {
		return "", err
	}
	if losses+1 > daemonRerunLimit {
		return "", nil
	}
	return daemonLossRerunReason, nil
}

func daemonRerunLosses(ctx context.Context, tx *store.ReadTx, run domain.Run) (int, error) {
	losses := 0
	for current := run; isDaemonRerunReason(current.AttemptReason); {
		if current.AttemptReason == daemonLossRerunReason {
			losses++
		}
		parent, err := tx.GetRun(ctx, current.ParentRunID)
		if err != nil {
			return 0, fmt.Errorf("daemon re-run chain of %q: %w", run.ID, err)
		}
		current = parent
	}
	return losses, nil
}

func isDaemonRerunReason(reason string) bool {
	return reason == daemonLossRerunReason || reason == daemonCancelRerunReason
}

func rerunProductionAttempt(ctx context.Context, tx *store.WriteTx, run domain.Run, reason string) error {
	if _, _, err := reattemptProductionRunTx(ctx, tx, ProductionReattemptSpec{
		ParentRunID: run.ID, Reason: reason,
	}); err != nil {
		return fmt.Errorf("daemon re-run of %q: %w", run.ID, err)
	}
	return nil
}

func (e *Engine) transitionHook() DurableTransitionHook {
	if e.specification == nil {
		return nil
	}
	return e.specification.transitionHook
}
