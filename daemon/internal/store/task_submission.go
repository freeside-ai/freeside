package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) TaskSubmissionRequestDigest(ctx context.Context, commandID string) (domain.Digest, error) {
	var digest sql.NullString
	if err := tx.tx.QueryRowContext(ctx, `SELECT request_digest FROM task_submission_commands WHERE command_id = ?`, commandID).Scan(&digest); err != nil {
		return "", notFoundOr(err)
	}
	if digest.Valid && !contentaddr.Valid(digest.String) {
		return "", errRowInconsistent
	}
	return domain.Digest(digest.String), nil
}

func (tx *WriteTx) PutTaskSubmissionRequest(ctx context.Context, submission domain.TaskSubmission, digest domain.Digest) error {
	if !contentaddr.Valid(string(digest)) {
		return domain.ErrInvalidDigest
	}
	if existing, err := tx.TaskSubmissionRequestDigest(ctx, submission.CommandID); err == nil {
		if existing != digest {
			return ErrImmutableConflict
		}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := tx.PutTaskSubmission(ctx, submission); err != nil {
		return err
	}
	_, err := tx.tx.ExecContext(ctx, `UPDATE task_submission_commands SET request_digest = ? WHERE command_id = ? AND request_digest IS NULL`, digest, submission.CommandID)
	return err
}

const putTaskSubmissionSQL = `
INSERT INTO task_submission_commands
    (command_id, origin, device_id, project_id, task_id, specification_run_id, entity_version, as_of_revision, body)
VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`

var ErrDaemonSubmissionUnsourced = errors.New("daemon-origin task submission names no source its kind accepts")

func (tx *ReadTx) gateDaemonSubmissionSource(ctx context.Context, submission domain.TaskSubmission) error {
	switch submission.Origin {
	case domain.TaskSubmissionOriginDevice:
		return nil
	case domain.TaskSubmissionOriginDaemon:
		if _, _, _, ok := domain.ParseAgentBaseBumpSubmissionIdentity(submission.CommandID); ok {
			return tx.gateAgentBaseBumpSource(ctx, submission)
		}
		if !domain.IsImageUpkeepSubmission(submission.CommandID) {
			return fmt.Errorf("command %q: %w", submission.CommandID, ErrDaemonSubmissionUnsourced)
		}
		refusal, err := tx.GetImageUpkeepRefusal(ctx, submission.SourceDigest)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("source %q: %w", submission.SourceDigest, ErrDaemonSubmissionUnsourced)
		}
		if err != nil {
			return err
		}
		project, err := tx.GetProject(ctx, submission.ProjectID)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("project %q: %w", submission.ProjectID, ErrDaemonSubmissionUnsourced)
		}
		if err != nil {
			return err
		}
		if refusal.Class != domain.ImageUpkeepRefusalRepair || refusal.RepositoryID != project.RepositoryID {
			return fmt.Errorf("source %q class %q repository %d: %w",
				submission.SourceDigest, refusal.Class, refusal.RepositoryID, ErrDaemonSubmissionUnsourced)
		}
		return nil
	}
	return fmt.Errorf("origin %q: %w", submission.Origin, domain.ErrInvalidTaskSubmissionOrigin)
}

func (tx *ReadTx) gateAgentBaseBumpSource(ctx context.Context, submission domain.TaskSubmission) error {
	scheduleID, generation, nominal, _ := domain.ParseAgentBaseBumpSubmissionIdentity(submission.CommandID)
	if _, err := tx.GetScheduleOccurrence(ctx, scheduleID, generation, nominal); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("bump occurrence %s/%d: %w", scheduleID, generation, ErrDaemonSubmissionUnsourced)
		}
		return err
	}
	schedule, _, err := tx.GetScheduleSnapshot(ctx, scheduleID)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("bump schedule %s: %w", scheduleID, ErrDaemonSubmissionUnsourced)
	}
	if err != nil {
		return err
	}
	if schedule.Kind != domain.ScheduleAgentBaseBump {
		return fmt.Errorf("bump schedule %s of kind %q: %w", scheduleID, schedule.Kind, ErrDaemonSubmissionUnsourced)
	}
	return nil
}

func (tx *WriteTx) PutTaskSubmission(ctx context.Context, submission domain.TaskSubmission) error {
	if err := tx.rejectStopCommandID(ctx, submission.CommandID); err != nil {
		return err
	}
	if err := tx.rejectRecordedCommandID(ctx, submission.CommandID); err != nil {
		return err
	}
	if err := submission.Validate(); err != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, err)
	}
	body, err := encode(submission)
	if err != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, err)
	}
	existing, err := tx.existingBody(ctx,
		`SELECT body FROM task_submission_commands WHERE command_id = ?`, submission.CommandID)
	if err != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, err)
	}
	if existing != nil {
		if string(existing) == body {
			return nil
		}
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, ErrImmutableConflict)
	}
	if conflict, err := tx.existingBody(ctx,
		`SELECT body FROM commands WHERE command_id = ?`, submission.CommandID); err != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, err)
	} else if conflict != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, ErrImmutableConflict)
	}
	if err := tx.gateDaemonSubmissionSource(ctx, submission); err != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, err)
	}
	if _, _, _, bump := domain.ParseAgentBaseBumpSubmissionIdentity(submission.CommandID); bump &&
		submission.Origin == domain.TaskSubmissionOriginDaemon &&
		submission.SourceDigest != domain.AgentBaseBumpSourceDigest() {
		return fmt.Errorf("put task submission %q: bump source %q: %w",
			submission.CommandID, submission.SourceDigest, ErrDaemonSubmissionUnsourced)
	}
	if _, err := tx.tx.ExecContext(ctx, putTaskSubmissionSQL,
		submission.CommandID, submission.Origin, submission.DeviceID, submission.ProjectID,
		submission.TaskID, submission.SpecificationRunID, tx.asOfRevision, body); err != nil {
		return fmt.Errorf("put task submission %q: %w", submission.CommandID, err)
	}
	return nil
}

func (tx *ReadTx) ListAgentBaseBumpSubmissions(
	ctx context.Context, projectID domain.ProjectID,
) ([]domain.TaskSubmission, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT command_id FROM task_submission_commands
WHERE origin = ? AND project_id = ? AND substr(command_id, 1, ?) = ?
ORDER BY command_id`,
		domain.TaskSubmissionOriginDaemon, projectID,
		len(domain.AgentBaseBumpSubmissionPrefix), domain.AgentBaseBumpSubmissionPrefix)
	if err != nil {
		return nil, fmt.Errorf("list agent base bump submissions: %w", err)
	}
	var commandIDs []string
	for rows.Next() {
		var commandID string
		if err := rows.Scan(&commandID); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list agent base bump submissions: %w", err)
		}
		commandIDs = append(commandIDs, commandID)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list agent base bump submissions: %w", err)
	}
	submissions := make([]domain.TaskSubmission, 0, len(commandIDs))
	for _, commandID := range commandIDs {
		submission, err := tx.GetTaskSubmission(ctx, commandID)
		if err != nil {
			return nil, err
		}
		submissions = append(submissions, submission)
	}
	return submissions, nil
}

func (tx *ReadTx) GetTaskSubmission(ctx context.Context, commandID string) (domain.TaskSubmission, error) {
	submission, _, err := tx.GetTaskSubmissionSnapshot(ctx, commandID)
	return submission, err
}

func (tx *ReadTx) GetTaskSubmissionSnapshot(
	ctx context.Context, commandID string,
) (domain.TaskSubmission, Snapshot, error) {
	var (
		origin             string
		deviceID           sql.NullString
		projectID          string
		taskID             string
		specificationRunID string
		snap               Snapshot
		body               []byte
	)
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT origin, device_id, project_id, task_id, specification_run_id, entity_version, as_of_revision, body FROM task_submission_commands WHERE command_id = ?`, commandID).
		Scan(&origin, &deviceID, &projectID, &taskID, &specificationRunID, &snap.EntityVersion, &snap.AsOfRevision, &body); err != nil {
		return domain.TaskSubmission{}, Snapshot{}, fmt.Errorf("get task submission %q: %w", commandID, notFoundOr(err))
	}
	submission, err := decode[domain.TaskSubmission](body)
	if err != nil {
		return domain.TaskSubmission{}, Snapshot{}, fmt.Errorf("get task submission %q: %w", commandID, err)
	}
	if err := submission.Validate(); err != nil {
		return domain.TaskSubmission{}, Snapshot{}, fmt.Errorf("get task submission %q: %w", commandID, errRowInconsistent)
	}
	var bodyDeviceID string
	if submission.DeviceID != nil {
		bodyDeviceID = string(*submission.DeviceID)
	}
	if submission.CommandID != commandID ||
		string(submission.Origin) != origin ||
		!optionalStringEqual(deviceID, bodyDeviceID) ||
		submission.ProjectID != domain.ProjectID(projectID) ||
		submission.TaskID != domain.TaskID(taskID) ||
		submission.SpecificationRunID != domain.RunID(specificationRunID) ||
		snap.EntityVersion != 1 || snap.AsOfRevision < 1 {
		return domain.TaskSubmission{}, Snapshot{}, fmt.Errorf("get task submission %q: %w", commandID, errRowInconsistent)
	}
	if err := tx.gateDaemonSubmissionSource(ctx, submission); errors.Is(err, ErrDaemonSubmissionUnsourced) {
		return domain.TaskSubmission{}, Snapshot{}, fmt.Errorf("get task submission %q: %w",
			commandID, errors.Join(err, errRowInconsistent))
	} else if err != nil {
		return domain.TaskSubmission{}, Snapshot{}, fmt.Errorf("get task submission %q: %w", commandID, err)
	}
	return submission, snap, nil
}
