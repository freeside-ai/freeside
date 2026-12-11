package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var errRetiredIntakeKeyWithoutDeletion = errors.New("task intake key is retired but names no deletion of its task")

func (tx *WriteTx) PutTaskDeleteCommand(ctx context.Context, receipt domain.DeleteTaskReceipt) (Snapshot, error) {
	if err := receipt.Validate(); err != nil {
		return Snapshot{}, fmt.Errorf("put task delete command: %w", err)
	}
	if old, snap, err := tx.GetTaskDeleteCommand(ctx, receipt.CommandID); err == nil {
		if !deleteTaskReceiptsEqual(old, receipt) {
			return Snapshot{}, fmt.Errorf("task delete command %q: %w", receipt.CommandID, ErrImmutableConflict)
		}
		return snap, nil
	} else if !errors.Is(err, ErrNotFound) {
		return Snapshot{}, err
	}
	if err := tx.RequireCommandIDFree(ctx, receipt.CommandID); err != nil {
		return Snapshot{}, fmt.Errorf("put task delete command: %w", err)
	}
	task, err := tx.GetTask(ctx, receipt.TaskID)
	if err != nil {
		return Snapshot{}, fmt.Errorf("put task delete command %q: %w", receipt.CommandID, err)
	}
	if task.ProjectID != receipt.ProjectID {
		return Snapshot{}, fmt.Errorf("put task delete command %q: %w", receipt.CommandID, domain.ErrParentKeyMismatch)
	}
	if receipt.CancellationRequestID != nil {
		cancellation, err := tx.GetTaskCancellation(ctx, *receipt.CancellationRequestID)
		if err != nil {
			return Snapshot{}, fmt.Errorf("put task delete command %q: %w", receipt.CommandID, err)
		}
		if cancellation.Target.TaskID != receipt.TaskID {
			return Snapshot{}, fmt.Errorf("put task delete command %q: cancellation names task %q: %w",
				receipt.CommandID, cancellation.Target.TaskID, domain.ErrParentKeyMismatch)
		}
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_delete_commands
		(command_id, device_id, task_id, project_id, expected_sync_epoch, expected_entity_version, request_id, as_of_revision)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.CommandID, receipt.DeviceID, receipt.TaskID, receipt.ProjectID, receipt.ExpectedSyncEpoch,
		receipt.ExpectedEntityVersion, receipt.CancellationRequestID, tx.asOfRevision); err != nil {
		return Snapshot{}, fmt.Errorf("put task delete command %q: %w", receipt.CommandID, err)
	}
	return Snapshot{EntityVersion: 1, AsOfRevision: tx.asOfRevision}, nil
}

func (tx *ReadTx) GetTaskDeleteCommand(ctx context.Context, commandID string) (domain.DeleteTaskReceipt, Snapshot, error) {
	var receipt domain.DeleteTaskReceipt
	var requestID sql.NullString
	snap := Snapshot{EntityVersion: 1}
	if err := tx.tx.QueryRowContext(ctx, `SELECT command_id, device_id, task_id, project_id, expected_sync_epoch,
			expected_entity_version, request_id, as_of_revision
		FROM task_delete_commands WHERE command_id = ?`, commandID).Scan(
		&receipt.CommandID, &receipt.DeviceID, &receipt.TaskID, &receipt.ProjectID, &receipt.ExpectedSyncEpoch,
		&receipt.ExpectedEntityVersion, &requestID, &snap.AsOfRevision); err != nil {
		return domain.DeleteTaskReceipt{}, Snapshot{}, notFoundOr(err)
	}
	if requestID.Valid {
		receipt.CancellationRequestID = &requestID.String
	}
	if err := receipt.Validate(); err != nil {
		return domain.DeleteTaskReceipt{}, Snapshot{}, fmt.Errorf("task delete command %q: %w", commandID, err)
	}
	return receipt, snap, nil
}

func (tx *WriteTx) RecordTaskDeletion(ctx context.Context, deletion domain.TaskDeletion) error {
	if err := deletion.Validate(); err != nil {
		return fmt.Errorf("record task deletion: %w", err)
	}
	command, _, err := tx.GetTaskDeleteCommand(ctx, deletion.CommandID)
	if err != nil {
		return fmt.Errorf("record task deletion of %q: command %q: %w", deletion.TaskID, deletion.CommandID, err)
	}
	if command.TaskID != deletion.TaskID {
		return fmt.Errorf("record task deletion of %q: command %q names task %q: %w",
			deletion.TaskID, deletion.CommandID, command.TaskID, domain.ErrParentKeyMismatch)
	}
	if _, err := tx.GetTaskDeletion(ctx, deletion.TaskID); err == nil {
		return fmt.Errorf("record task deletion of %q: %w", deletion.TaskID, ErrImmutableConflict)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	var key string
	if err := tx.tx.QueryRowContext(ctx, `SELECT intake_key FROM task_intake_keys WHERE task_id = ?`,
		deletion.TaskID).Scan(&key); err != nil {
		return fmt.Errorf("record task deletion of %q: intake key: %w", deletion.TaskID, notFoundOr(err))
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_deletions (task_id, command_id, deleted_at, as_of_revision)
		VALUES (?, ?, ?, ?)`, deletion.TaskID, deletion.CommandID, formatTime(deletion.DeletedAt), tx.asOfRevision); err != nil {
		return fmt.Errorf("record task deletion of %q: %w", deletion.TaskID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, `UPDATE task_intake_keys SET intake_key = ? WHERE task_id = ?`,
		retiredIntakeKey(deletion.TaskID, key), deletion.TaskID); err != nil {
		return fmt.Errorf("record task deletion of %q: retire intake key: %w", deletion.TaskID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, `UPDATE tasks SET entity_version = entity_version + 1, as_of_revision = ? WHERE id = ?`,
		tx.asOfRevision, deletion.TaskID); err != nil {
		return fmt.Errorf("record task deletion of %q: %w", deletion.TaskID, err)
	}
	return nil
}

func (tx *ReadTx) GetTaskDeletion(ctx context.Context, taskID domain.TaskID) (domain.TaskDeletion, error) {
	deletion := domain.TaskDeletion{TaskID: taskID}
	var deletedAt string
	if err := tx.tx.QueryRowContext(ctx, `SELECT command_id, deleted_at FROM task_deletions WHERE task_id = ?`, taskID).
		Scan(&deletion.CommandID, &deletedAt); err != nil {
		return domain.TaskDeletion{}, notFoundOr(err)
	}
	at, err := parseTime(deletedAt)
	if err != nil {
		return domain.TaskDeletion{}, fmt.Errorf("task deletion of %q: %w", taskID, err)
	}
	deletion.DeletedAt = at
	if err := deletion.Validate(); err != nil {
		return domain.TaskDeletion{}, fmt.Errorf("task deletion of %q: %w", taskID, err)
	}
	return deletion, nil
}

func (tx *ReadTx) requireTaskDeletionForRetiredKey(ctx context.Context, id, retiredFor domain.TaskID) error {
	if retiredFor != id {
		return fmt.Errorf("task %q: key retired for %q: %w", id, retiredFor, errRetiredIntakeKeyWithoutDeletion)
	}
	if _, err := tx.GetTaskDeletion(ctx, id); errors.Is(err, ErrNotFound) {
		return fmt.Errorf("task %q: %w", id, errRetiredIntakeKeyWithoutDeletion)
	} else if err != nil {
		return err
	}
	return nil
}

func deleteTaskReceiptsEqual(a, b domain.DeleteTaskReceipt) bool {
	if a.DeleteTaskRequest != b.DeleteTaskRequest || (a.CancellationRequestID == nil) != (b.CancellationRequestID == nil) {
		return false
	}
	return a.CancellationRequestID == nil || *a.CancellationRequestID == *b.CancellationRequestID
}
