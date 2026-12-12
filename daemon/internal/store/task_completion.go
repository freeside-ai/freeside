package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	ErrTaskNotStarted         = errors.New("task has not started")
	ErrTaskCompletionRecorded = errors.New("task completion is already recorded")
)

func (tx *WriteTx) CompleteTask(ctx context.Context, request domain.CompleteTaskRequest, now time.Time) (domain.CompleteTaskReceipt, Snapshot, error) {
	var empty domain.CompleteTaskReceipt
	if err := request.Validate(); err != nil {
		return empty, Snapshot{}, err
	}
	if old, snap, err := tx.GetCompleteTaskReceipt(ctx, request.CommandID); err == nil {
		if old.CompleteTaskRequest != request {
			return empty, Snapshot{}, ErrImmutableConflict
		}
		return old, snap, nil
	} else if !errors.Is(err, ErrNotFound) {
		return empty, Snapshot{}, err
	}
	if err := tx.RequireCommandIDFree(ctx, request.CommandID); err != nil {
		return empty, Snapshot{}, err
	}
	task, err := tx.undeletedTask(ctx, request.TaskID)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if task.ProjectID != request.ProjectID {
		return empty, Snapshot{}, domain.ErrParentKeyMismatch
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if state.SyncEpoch != request.ExpectedSyncEpoch || request.ExpectedEntityVersion > state.Revision {
		return empty, Snapshot{}, ErrCancellationBinding
	}
	deleting, err := tx.TaskDeletionPending(ctx, task)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if deleting {
		return empty, Snapshot{}, fmt.Errorf("task %q has a pending delete: %w", task.ID, ErrCancellationBinding)
	}
	start := task.CurrentStart()
	if start == nil {
		return empty, Snapshot{}, ErrTaskNotStarted
	}
	_, live, err := tx.completionForStart(ctx, task)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if live {
		return empty, Snapshot{}, ErrTaskCompletionRecorded
	}
	receipt := domain.CompleteTaskReceipt{
		CompleteTaskRequest: request,
		EpisodeOrdinal:      start.Ordinal,
		AcceptedAt:          now,
	}
	if domain.TaskWIP(task) {
		cancellation, err := tx.requestOrJoinTaskCancellation(ctx, task, state.SyncEpoch, now)
		if err != nil {
			return empty, Snapshot{}, err
		}
		receipt.Cancellation = &cancellation
		snap, err := tx.RecordCompleteTaskCommand(ctx, receipt)
		if err != nil {
			return empty, Snapshot{}, err
		}
		if _, err := tx.tx.ExecContext(ctx, `UPDATE tasks SET entity_version = entity_version + 1, as_of_revision = ? WHERE id = ?`,
			tx.asOfRevision, task.ID); err != nil {
			return empty, Snapshot{}, fmt.Errorf("advance task after complete command: %w", err)
		}
		return receipt, snap, nil
	}
	snap, err := tx.RecordCompleteTaskCommand(ctx, receipt)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if err := tx.recordOperatorCompletion(ctx, task, *start, now); err != nil {
		return empty, Snapshot{}, err
	}
	return receipt, snap, nil
}

func (tx *WriteTx) recordOperatorCompletion(ctx context.Context, task domain.Task, start domain.TaskLifecycleFact, at time.Time) error {
	return tx.RecordTaskLifecycleFact(ctx, task.ID, domain.TaskLifecycleFact{
		Kind:       domain.TaskLifecycleOperatorCompleted,
		RunID:      start.RunID,
		CampaignID: start.CampaignID,
		SourceID:   domain.OperatorCompleteSourceID(start),
		RecordedAt: at.UTC(),
	})
}

func sameCampaignID(a, b *domain.CampaignID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func operatorCompletedEpisode(fact, start domain.TaskLifecycleFact) bool {
	return fact.Kind == domain.TaskLifecycleOperatorCompleted &&
		fact.Ordinal > start.Ordinal &&
		sameCampaignID(fact.CampaignID, start.CampaignID) &&
		(fact.EpisodeOrdinal == 0 || fact.EpisodeOrdinal == start.Ordinal)
}

func taskOperatorCompleted(task domain.Task) bool {
	start := task.CurrentStart()
	if start == nil {
		return false
	}
	for _, fact := range task.LifecycleFacts {
		if operatorCompletedEpisode(fact, *start) {
			return true
		}
	}
	return false
}

func (tx *ReadTx) completionForStart(ctx context.Context, task domain.Task) (pending, live bool, err error) {
	start := task.CurrentStart()
	if start == nil {
		return false, false, nil
	}
	if taskOperatorCompleted(task) {
		return false, true, nil
	}
	for _, fact := range task.LifecycleFacts {
		if fact.Ordinal > start.Ordinal && fact.Kind == domain.TaskLifecycleAbandoned {
			return false, false, nil
		}
	}
	var found int
	err = tx.tx.QueryRowContext(ctx,
		`SELECT 1 FROM task_complete_commands WHERE task_id = ? AND start_ordinal = ? LIMIT 1`,
		task.ID, start.Ordinal).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, true, nil
}

func (tx *ReadTx) TaskCompletionPending(ctx context.Context, task domain.Task) (bool, error) {
	pending, _, err := tx.completionForStart(ctx, task)
	return pending, err
}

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
