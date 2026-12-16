package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) gateRunTask(ctx context.Context, run domain.Run) error {
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if task.ProjectID != run.ProjectID || (run.CampaignID != "" && !slices.Contains(task.CampaignIDs, run.CampaignID)) {
		return errRowInconsistent
	}
	var taskID domain.TaskID
	if err := tx.tx.QueryRowContext(ctx, `SELECT task_id FROM task_runs WHERE run_id = ?`, run.ID).Scan(&taskID); err != nil {
		return err
	}
	if taskID != run.TaskID {
		return errRowInconsistent
	}
	expected, _, err := tx.campaignTask(ctx, run)
	if err != nil {
		return err
	}
	if expected != "" && expected != run.TaskID {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *ReadTx) campaignTask(ctx context.Context, run domain.Run) (domain.TaskID, domain.Digest, error) {
	if run.CampaignID == "" {
		return "", "", nil
	}
	attempt, err := tx.scanProductionAttempt(tx.tx.QueryRowContext(ctx,
		`SELECT `+productionAttemptColumns+` FROM production_attempts WHERE campaign_id = ? AND attempt_number = ?`, run.CampaignID, run.AttemptNumber))
	if err != nil {
		return "", "", notFoundOr(err)
	}
	if run.ID != attempt.SpecificationRunID && run.ID != attempt.ImplementationRunID {
		return "", "", domain.ErrParentKeyMismatch
	}
	var expected domain.TaskID
	for _, parentID := range []domain.RunID{attempt.ParentRunID, attempt.SpecificationRunID} {
		if parentID == "" || parentID == run.ID {
			continue
		}
		var body []byte
		if err := tx.tx.QueryRowContext(ctx, `SELECT body FROM runs WHERE id = ?`, parentID).Scan(&body); err != nil {
			return "", "", notFoundOr(err)
		}
		parent, err := decode[domain.Run](body)
		if err != nil {
			return "", "", err
		}
		if parent.TaskID == "" {
			return "", "", errRowInconsistent
		}
		if parent.ProjectID != run.ProjectID || parent.CampaignID != run.CampaignID || (expected != "" && expected != parent.TaskID) {
			return "", "", domain.ErrParentKeyMismatch
		}
		expected = parent.TaskID
	}
	if attempt.RevisesRunID != nil {
		var body []byte
		if err := tx.tx.QueryRowContext(ctx, `SELECT body FROM runs WHERE id = ?`, *attempt.RevisesRunID).Scan(&body); err != nil {
			return "", "", notFoundOr(err)
		}
		revised, err := decode[domain.Run](body)
		if err != nil {
			return "", "", err
		}
		if revised.TaskID == "" {
			return "", "", errRowInconsistent
		}
		if revised.ProjectID != run.ProjectID || (expected != "" && expected != revised.TaskID) {
			return "", "", domain.ErrParentKeyMismatch
		}
		expected = revised.TaskID
	}
	return expected, attempt.SourceDigest, nil
}

type subjectTaskBinding struct {
	projectID  domain.ProjectID
	taskID     domain.TaskID
	campaignID domain.CampaignID
}

func (tx *ReadTx) rememberRunBinding(run domain.Run) {
	if tx.subjectTasks != nil {
		tx.subjectTasks[run.ID] = subjectTaskBinding{run.ProjectID, run.TaskID, run.CampaignID}
	}
}

func (tx *ReadTx) subjectTask(ctx context.Context, projectID domain.ProjectID, subject domain.Subject) (*domain.TaskID, error) {
	if subject.Type == domain.SubjectTask {
		task, err := tx.GetTask(ctx, domain.TaskID(subject.ID))
		if err != nil {
			return nil, err
		}
		if task.ProjectID != projectID {
			return nil, domain.ErrParentKeyMismatch
		}
		return &task.ID, nil
	}
	if subject.Type == domain.SubjectProject || subject.Type == domain.SubjectSystem {
		return nil, nil
	}
	var runID domain.RunID
	if subject.RunID != nil {
		runID = *subject.RunID
	} else if subject.Type == domain.SubjectRun {
		runID = domain.RunID(subject.ID)
	}
	if runID == "" {
		return nil, nil
	}
	if binding, ok := tx.subjectTasks[runID]; ok {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if binding.projectID != projectID {
			return nil, domain.ErrParentKeyMismatch
		}
		return &binding.taskID, nil
	}
	var body []byte
	if err := tx.tx.QueryRowContext(ctx, `SELECT body FROM runs WHERE id = ?`, runID).Scan(&body); err != nil {
		return nil, notFoundOr(err)
	}
	run, err := decode[domain.Run](body)
	if err != nil {
		return nil, err
	}
	if run.TaskID == "" {
		return nil, errRowInconsistent
	}
	if run.ProjectID != projectID {
		return nil, domain.ErrParentKeyMismatch
	}
	if err := tx.gateRunTask(ctx, run); err != nil {
		return nil, err
	}
	if run.ID == runID {
		tx.rememberRunBinding(run)
	}
	return &run.TaskID, nil
}

func (tx *ReadTx) bindSubjectTask(ctx context.Context, projectID domain.ProjectID, subject *domain.Subject) error {
	id, err := tx.subjectTask(ctx, projectID, *subject)
	if err != nil {
		return err
	}
	if subject.TaskID != nil && (id == nil || *subject.TaskID != *id) {
		return fmt.Errorf("subject task: %w", domain.ErrParentKeyMismatch)
	}
	subject.TaskID = id
	return nil
}

func (tx *ReadTx) gateSubjectTask(ctx context.Context, projectID domain.ProjectID, subject domain.Subject) error {
	want, err := tx.subjectTask(ctx, projectID, subject)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errRowInconsistent
		}
		return err
	}
	if (want == nil) != (subject.TaskID == nil) || (want != nil && *want != *subject.TaskID) {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) projectTaskName(ctx context.Context, item *domain.AttentionItem) error {
	if item.Subject.TaskID == nil {
		return nil
	}
	names, err := tx.DisplayNamesFor(ctx, item.ProjectID, item.Subject)
	if err != nil {
		return err
	}
	if item.DisplayNames != nil {
		names.Project = item.DisplayNames.Project
	}
	item.DisplayNames = names
	return nil
}
