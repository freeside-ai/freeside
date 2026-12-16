package signet

import (
	"context"
	"errors"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func SettledRunConclusion(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
	conclusion domain.RunConclusion,
) (domain.RunConclusion, error) {
	if conclusion.Outcome == domain.RunOutcomePublished || conclusion.Outcome == domain.RunOutcomeBlocked {
		task, err := tx.GetTask(ctx, run.TaskID)
		if err != nil {
			return domain.RunConclusion{}, err
		}
		if c := task.Cancellation; c != nil && c.ClosedPRMerged != nil && c.State == domain.TaskCancellationConfirmed &&
			len(c.Target.Runs) > 0 && c.Target.Runs[len(c.Target.Runs)-1].RunID == run.ID {
			return domain.RunConclusion{Outcome: domain.RunOutcomeStopped, Final: true}, nil
		}
	}
	if conclusion.Final {
		return conclusion, nil
	}
	ending, err := readRunEnding(ctx, tx, run)
	if err != nil {
		return domain.RunConclusion{}, err
	}
	return domain.SettleRunConclusion(run, conclusion, observation, ending), nil
}

func readRunEnding(ctx context.Context, tx *store.ReadTx, run domain.Run) (domain.RunEnding, error) {
	var ending domain.RunEnding
	if run.CampaignID != "" {
		attempt, err := tx.GetProductionAttempt(ctx, run.CampaignID, run.AttemptNumber)
		if err != nil {
			return domain.RunEnding{}, err
		}
		if _, ending.HandedOff = boundImplementationRun(run, attempt); ending.HandedOff {
			return ending, nil
		}
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.RunEnding{}, err
	}
	if cancellation := task.Cancellation; cancellation != nil &&
		cancellation.State == domain.TaskCancellationConfirmed {
		if cancellation.ClosedPRMerged != nil {
			stop, err := tx.StopEndingRun(ctx, run.ID)
			if err != nil {
				return domain.RunEnding{}, err
			}
			ending.Stopped = stop != nil
		} else {
			ending.Stopped = slices.ContainsFunc(cancellation.Target.Runs, func(target domain.TaskCancellationRun) bool {
				return target.RunID == run.ID
			})
		}
		if ending.Stopped {
			return ending, nil
		}
	}
	switch err := tx.RequireRunWorkflowOpen(ctx, run.ID); {
	case errors.Is(err, store.ErrTaskWorkflowClosed):
		ending.Abandoned = true
	case err != nil:
		return domain.RunEnding{}, err
	}
	return ending, nil
}
