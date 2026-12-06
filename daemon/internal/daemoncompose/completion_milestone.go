package daemoncompose

import (
	"context"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func appendWorkUnitCompletedMilestone(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID, completion domain.WorkUnitCompletion,
) error {
	observation, err := tx.ObserveRun(ctx, runID)
	if err != nil {
		return err
	}
	publication, err := tx.PublishedPublicationInvocationID(ctx, runID)
	if err != nil {
		return err
	}
	published, err := signet.PublicationCycleObservation(ctx, &tx.ReadTx, observation, publication)
	if err != nil {
		return err
	}
	if !domain.PublicationReadyStands(published) {
		return nil
	}
	milestone, err := CurrentWorkUnitCompletedMilestone(ctx, &tx.ReadTx, runID, completion)
	if err != nil {
		return err
	}
	return tx.AppendRunMilestone(ctx, milestone)
}

func CurrentWorkUnitCompletedMilestone(ctx context.Context, tx *store.ReadTx, runID domain.RunID, completion domain.WorkUnitCompletion) (domain.RunMilestone, error) {
	invocation, err := tx.PublishedPublicationInvocationID(ctx, runID)
	if err != nil {
		return domain.RunMilestone{}, err
	}
	milestone := workUnitCompletedMilestone(runID, completion)
	milestone.InvocationID = &invocation
	return milestone, nil
}

func workUnitCompletedMilestone(runID domain.RunID, completion domain.WorkUnitCompletion) domain.RunMilestone {
	invocation := domain.ProductionPublicationInvocationID(runID)
	return domain.RunMilestone{
		RunID: runID, Kind: domain.MilestoneWorkUnitCompleted,
		InvocationID: &invocation, RecordedAt: completion.RecordedAt,
	}
}
