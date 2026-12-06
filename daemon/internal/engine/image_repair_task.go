package engine

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func repairTaskRefusal(ctx context.Context, tx *store.ReadTx, run domain.Run) (*domain.ImageUpkeepRefusal, error) {
	if run.TaskID == "" {
		return nil, nil
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return nil, err
	}
	if task.Source == nil || task.Source.Kind != domain.SpecificationSourceWorkItemArtifact {
		return nil, nil
	}
	source, err := tx.GetArtifact(ctx, task.Source.WorkItemArtifactID)
	if err != nil {
		return nil, err
	}
	refusal, err := tx.GetImageUpkeepRefusal(ctx, source.Digest)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	project, err := tx.GetProject(ctx, run.ProjectID)
	if err != nil {
		return nil, err
	}
	if refusal.Class != domain.ImageUpkeepRefusalRepair || refusal.RepositoryID != project.RepositoryID {
		return nil, nil
	}
	submission, err := tx.GetTaskSubmission(ctx, domain.ImageUpkeepSubmissionIdentity(refusal.ID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if submission.Origin != domain.TaskSubmissionOriginDaemon || submission.TaskID != run.TaskID {
		return nil, nil
	}
	return &refusal, nil
}

func readRepairTaskRefusal(ctx context.Context, st *store.Store, run domain.Run) (*domain.ImageUpkeepRefusal, error) {
	var refusal *domain.ImageUpkeepRefusal
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		refusal, err = repairTaskRefusal(ctx, tx, run)
		return err
	})
	return refusal, err
}
