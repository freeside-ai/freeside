package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *WriteTx) RecordCompleteTaskCommand(ctx context.Context, receipt domain.CompleteTaskReceipt) (Snapshot, error) {
	if err := receipt.Validate(); err != nil {
		return Snapshot{}, fmt.Errorf("record complete task command: %w", err)
	}
	if err := tx.RequireCommandIDFree(ctx, receipt.CommandID); err != nil {
		return Snapshot{}, fmt.Errorf("record complete task command: %w", err)
	}
	task, err := tx.GetTask(ctx, receipt.TaskID)
	if err != nil {
		return Snapshot{}, err
	}
	if task.ProjectID != receipt.ProjectID || !startsEpisode(task, receipt.EpisodeOrdinal) {
		return Snapshot{}, fmt.Errorf("record complete task command %q: %w", receipt.CommandID, domain.ErrParentKeyMismatch)
	}
	var requestID sql.NullString
	if receipt.Cancellation != nil {
		held, err := tx.cancellationAtRevision(ctx, receipt.Cancellation.RequestID, tx.asOfRevision)
		if err != nil {
			return Snapshot{}, err
		}
		if same, err := sameCancellation(held, *receipt.Cancellation); err != nil {
			return Snapshot{}, err
		} else if !same {
			return Snapshot{}, fmt.Errorf("record complete task command %q: %w", receipt.CommandID, domain.ErrParentKeyMismatch)
		}
		requestID = sql.NullString{String: held.RequestID, Valid: true}
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_complete_commands
		(command_id, device_id, task_id, start_ordinal, expected_sync_epoch, expected_entity_version,
		 request_id, as_of_revision, accepted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.CommandID, receipt.DeviceID, receipt.TaskID, receipt.EpisodeOrdinal, receipt.ExpectedSyncEpoch,
		receipt.ExpectedEntityVersion, requestID, tx.asOfRevision, formatTime(receipt.AcceptedAt)); err != nil {
		return Snapshot{}, fmt.Errorf("record complete task command %q: %w", receipt.CommandID, err)
	}
	return Snapshot{EntityVersion: 1, AsOfRevision: tx.asOfRevision}, nil
}

func (tx *ReadTx) GetCompleteTaskReceipt(ctx context.Context, commandID string) (domain.CompleteTaskReceipt, Snapshot, error) {
	var (
		r          domain.CompleteTaskReceipt
		requestID  sql.NullString
		acceptedAt string
	)
	snap := Snapshot{EntityVersion: 1}
	if err := tx.tx.QueryRowContext(ctx, `SELECT c.command_id, c.device_id, c.task_id, t.project_id, c.start_ordinal,
			c.expected_sync_epoch, c.expected_entity_version, c.request_id, c.as_of_revision, c.accepted_at
		FROM task_complete_commands c JOIN tasks t ON t.id = c.task_id WHERE c.command_id = ?`, commandID).
		Scan(&r.CommandID, &r.DeviceID, &r.TaskID, &r.ProjectID, &r.EpisodeOrdinal, &r.ExpectedSyncEpoch,
			&r.ExpectedEntityVersion, &requestID, &snap.AsOfRevision, &acceptedAt); err != nil {
		return domain.CompleteTaskReceipt{}, Snapshot{}, notFoundOr(err)
	}
	at, err := parseTime(acceptedAt)
	if err != nil {
		return domain.CompleteTaskReceipt{}, Snapshot{}, fmt.Errorf("complete command %q: %w", commandID, err)
	}
	r.AcceptedAt = at
	if requestID.Valid {
		c, err := tx.cancellationAtRevision(ctx, requestID.String, snap.AsOfRevision)
		if err != nil {
			return domain.CompleteTaskReceipt{}, Snapshot{}, err
		}
		r.Cancellation = &c
	}
	if err := r.Validate(); err != nil {
		return domain.CompleteTaskReceipt{}, Snapshot{}, fmt.Errorf("complete command %q: %w", commandID, err)
	}
	return r, snap, nil
}

func startsEpisode(task domain.Task, ordinal int) bool {
	for _, f := range task.LifecycleFacts {
		if f.Ordinal == ordinal {
			return f.Kind == domain.TaskLifecycleStarted
		}
	}
	return false
}

func sameCancellation(a, b domain.TaskCancellation) (bool, error) {
	left, err := encode(a)
	if err != nil {
		return false, err
	}
	right, err := encode(b)
	if err != nil {
		return false, err
	}
	return left == right, nil
}
