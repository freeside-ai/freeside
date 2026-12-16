package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrCancellationBinding = errors.New("task cancellation binding changed")

func (tx *ReadTx) cancellationTarget(ctx context.Context, task domain.Task) (domain.TaskCancellationTarget, error) {
	target := domain.TaskCancellationTarget{TaskID: task.ID, ProjectID: task.ProjectID, Runs: []domain.TaskCancellationRun{}}
	if start := task.CurrentStart(); start != nil {
		target.EpisodeOrdinal = start.Ordinal
	}
	ids, err := tx.TaskRunIDs(ctx, task.ID)
	if err != nil {
		return target, err
	}
	for _, id := range ids {
		run, err := tx.GetRun(ctx, id)
		if err != nil {
			return target, err
		}
		target.Runs = append(target.Runs, domain.TaskCancellationRun{RunID: id, CampaignID: cancellationCampaign(run.CampaignID)})
	}
	return target, target.Validate()
}

func (tx *WriteTx) StopTask(ctx context.Context, request domain.StopTaskRequest, now time.Time) (domain.StopTaskReceipt, Snapshot, error) {
	var empty domain.StopTaskReceipt
	if err := request.Validate(); err != nil {
		return empty, Snapshot{}, err
	}
	if old, snap, err := tx.GetStopTaskReceipt(ctx, request.CommandID); err == nil {
		if old.StopTaskRequest != request {
			return empty, Snapshot{}, ErrImmutableConflict
		}
		return old, snap, nil
	} else if !errors.Is(err, ErrNotFound) {
		return empty, Snapshot{}, err
	}
	for _, query := range []string{`SELECT body FROM commands WHERE command_id = ?`, `SELECT body FROM task_submission_commands WHERE command_id = ?`} {
		body, err := tx.existingBody(ctx, query, request.CommandID)
		if err != nil {
			return empty, Snapshot{}, err
		}
		if body != nil {
			return empty, Snapshot{}, ErrImmutableConflict
		}
	}
	if err := tx.rejectRecordedCommandID(ctx, request.CommandID); err != nil {
		return empty, Snapshot{}, err
	}
	if err := tx.rejectTaskCommandID(ctx, request.CommandID); err != nil {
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
	cancellation, err := tx.requestOrJoinTaskCancellation(ctx, task, state.SyncEpoch, now)
	if err != nil {
		return empty, Snapshot{}, err
	}
	receipt := domain.StopTaskReceipt{StopTaskRequest: request, Cancellation: cancellation}
	if err := receipt.Validate(); err != nil {
		return empty, Snapshot{}, err
	}
	body, err := encode(receipt)
	if err != nil {
		return empty, Snapshot{}, err
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO task_stop_commands VALUES (?, ?, ?, ?)`, request.CommandID, cancellation.RequestID, tx.asOfRevision, body)
	return receipt, Snapshot{EntityVersion: 1, AsOfRevision: tx.asOfRevision}, err
}

func (tx *WriteTx) EndClosedPull(ctx context.Context, runID domain.RunID, pull domain.PullMergeFact, now time.Time) (bool, error) {
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
	if err != nil {
		return false, err
	}
	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, declaration.ID)
	if err != nil {
		return false, err
	}
	if binding.Repo != pull.Repo || binding.RepositoryID != pull.RepositoryID || binding.PRNumber != pull.PRNumber {
		return false, domain.ErrParentKeyMismatch
	}
	current, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
	if err != nil {
		return false, err
	}
	if current.State != domain.PullRequestClosed || current.MaterialChangeFrom(pull) {
		return false, nil
	}
	id, episode, err := tx.TaskWorkflowEpisode(ctx, runID)
	if err != nil || episode == nil {
		return false, err
	}
	if deleted, err := tx.TaskDeleted(ctx, id); err != nil || deleted {
		return false, err
	}
	task, err := tx.GetTask(ctx, id)
	if err != nil {
		return false, err
	}
	if !domain.TaskWIP(task) || task.CurrentStart().Ordinal != episode.Ordinal ||
		(task.Cancellation != nil && task.Cancellation.Target.EpisodeOrdinal == episode.Ordinal) {
		return false, nil
	}
	runs, err := tx.TaskRunIDs(ctx, id)
	if err != nil || len(runs) == 0 || runs[len(runs)-1] != runID {
		return false, err
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return false, err
	}
	_, err = tx.requestTaskCancellation(ctx, task, state.SyncEpoch, now, &current.Merged)
	return err == nil, err
}

func (tx *WriteTx) requestOrJoinTaskCancellation(
	ctx context.Context, task domain.Task, syncEpoch string, now time.Time,
) (domain.TaskCancellation, error) {
	return tx.requestTaskCancellation(ctx, task, syncEpoch, now, nil)
}

func (tx *WriteTx) requestTaskCancellation(
	ctx context.Context, task domain.Task, syncEpoch string, now time.Time, closedPRMerged *bool,
) (domain.TaskCancellation, error) {
	target, err := tx.cancellationTarget(ctx, task)
	if err != nil {
		return domain.TaskCancellation{}, err
	}
	var requestID string
	err = tx.tx.QueryRowContext(ctx, `SELECT request_id FROM task_cancellations WHERE task_id = ? AND target_digest = ?`, task.ID, target.Digest(syncEpoch)).Scan(&requestID)
	if errors.Is(notFoundOr(err), ErrNotFound) {
		cancellation := domain.TaskCancellation{
			RequestID: "cancel-" + rand.Text(), Target: target, TargetDigest: target.Digest(syncEpoch),
			SyncEpoch: syncEpoch, FenceRevision: tx.asOfRevision, RequestedAt: now,
			State: domain.TaskCancellationRequested, ClosedPRMerged: closedPRMerged,
		}
		if err := cancellation.Validate(); err != nil {
			return domain.TaskCancellation{}, err
		}
		body, err := encode(cancellation)
		if err != nil {
			return domain.TaskCancellation{}, err
		}
		if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_cancellations VALUES (?, ?, ?, ?, ?)`,
			cancellation.RequestID, task.ID, cancellation.TargetDigest, tx.asOfRevision, body); err != nil {
			return domain.TaskCancellation{}, err
		}
		return cancellation, nil
	}
	if err != nil {
		return domain.TaskCancellation{}, err
	}
	return tx.GetTaskCancellation(ctx, requestID)
}

func (tx *ReadTx) GetStopTaskReceipt(ctx context.Context, commandID string) (domain.StopTaskReceipt, Snapshot, error) {
	var body []byte
	snap := Snapshot{EntityVersion: 1}
	if err := tx.tx.QueryRowContext(ctx, `SELECT as_of_revision, body FROM task_stop_commands WHERE command_id = ?`, commandID).Scan(&snap.AsOfRevision, &body); err != nil {
		return domain.StopTaskReceipt{}, Snapshot{}, notFoundOr(err)
	}
	r, err := decode[domain.StopTaskReceipt](body)
	if err != nil {
		return r, snap, fmt.Errorf("%w: %w", errRowInconsistent, err)
	}
	if err := r.Validate(); err != nil {
		return r, snap, errRowInconsistent
	}
	return r, snap, nil
}

func (tx *ReadTx) GetTaskCancellation(ctx context.Context, requestID string) (domain.TaskCancellation, error) {
	return tx.cancellationAtRevision(ctx, requestID, 1<<63-1)
}

func (tx *ReadTx) cancellationAtRevision(ctx context.Context, requestID string, revision int64) (domain.TaskCancellation, error) {
	var body []byte
	var taskID domain.TaskID
	var digest domain.Digest
	var fenceRevision int64
	if err := tx.tx.QueryRowContext(ctx, `SELECT task_id, target_digest, as_of_revision, body FROM task_cancellations WHERE request_id = ?`, requestID).Scan(&taskID, &digest, &fenceRevision, &body); err != nil {
		return domain.TaskCancellation{}, notFoundOr(err)
	}
	c, err := decode[domain.TaskCancellation](body)
	if err != nil {
		return c, fmt.Errorf("%w: %w", errRowInconsistent, err)
	}
	if c.Validate() != nil || c.Target.TaskID != taskID || c.TargetDigest != digest || c.FenceRevision != fenceRevision || c.State != domain.TaskCancellationRequested || fenceRevision > revision {
		return c, errRowInconsistent
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT body FROM task_cancellation_acknowledgements WHERE request_id = ? AND as_of_revision <= ? ORDER BY as_of_revision, rowid`, requestID, revision)
	if err != nil {
		return c, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return c, err
		}
		a, err := decode[domain.TaskCancellationAcknowledgement](b)
		if err != nil {
			return c, fmt.Errorf("%w: %w", errRowInconsistent, err)
		}
		c.State, c.Acknowledgement = a.State, &a
		if c.Validate() != nil {
			return c, errRowInconsistent
		}
	}
	return c, rows.Err()
}

func (tx *ReadTx) currentTaskCancellation(ctx context.Context, taskID domain.TaskID) (*domain.TaskCancellation, error) {
	var id string
	err := tx.tx.QueryRowContext(ctx, `SELECT request_id FROM task_cancellations WHERE task_id = ? ORDER BY as_of_revision DESC LIMIT 1`, taskID).Scan(&id)
	if err != nil {
		if errors.Is(notFoundOr(err), ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	c, err := tx.GetTaskCancellation(ctx, id)
	return &c, err
}

func (tx *WriteTx) AcknowledgeTaskCancellation(ctx context.Context, ack domain.TaskCancellationAcknowledgement) (bool, error) {
	if err := ack.Validate(); err != nil {
		return false, err
	}
	body, err := encode(ack)
	if err != nil {
		return false, err
	}
	old, err := tx.existingBody(ctx, `SELECT body FROM task_cancellation_acknowledgements WHERE id = ?`, ack.ID)
	if err != nil {
		return false, err
	}
	if old != nil {
		if string(old) != body {
			return false, ErrImmutableConflict
		}
		_, err := tx.GetTaskCancellation(ctx, ack.RequestID)
		return false, err
	}
	c, err := tx.GetTaskCancellation(ctx, ack.RequestID)
	if err != nil {
		return false, err
	}
	task, err := tx.GetTask(ctx, c.Target.TaskID)
	if err != nil {
		return false, err
	}
	target, err := tx.cancellationTarget(ctx, task)
	if err != nil {
		return false, err
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return false, err
	}
	if ack.TargetDigest != c.TargetDigest || target.Digest(state.SyncEpoch) != c.TargetDigest {
		return false, ErrCancellationBinding
	}
	if c.State == domain.TaskCancellationConfirmed || (c.Acknowledgement != nil && ack.RecordedAt.Before(c.Acknowledgement.RecordedAt)) {
		return false, domain.ErrImmutableTransition
	}
	c.State, c.Acknowledgement = ack.State, &ack
	if err := c.Validate(); err != nil {
		return false, err
	}
	if ack.State == domain.TaskCancellationConfirmed {
		deleteCommand, err := tx.pendingTaskDeleteCommand(ctx, task)
		if err != nil {
			return false, err
		}
		completing, err := tx.TaskCompletionPending(ctx, task)
		if err != nil {
			return false, err
		}
		episode := task
		episode.Cancellation = nil
		if completing {
			if err := tx.recordOperatorCompletion(ctx, task, *task.CurrentStart(), ack.RecordedAt); err != nil {
				return false, err
			}
		} else if domain.TaskWIP(episode) {
			if _, err := tx.AbandonTask(ctx, task.ID, ack.RecordedAt); err != nil {
				return false, err
			}
		}
		if deleteCommand != "" {
			if err := tx.commitTaskDeletion(ctx, task, deleteCommand, ack.RecordedAt); err != nil {
				return false, fmt.Errorf("%w: %w", ErrTaskDeletionIncomplete, err)
			}
		}
		if _, err := tx.tx.ExecContext(ctx, releaseTaskVerificationReservationsSQL,
			formatTime(ack.RecordedAt), task.ID); err != nil {
			return false, err
		}
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO task_cancellation_acknowledgements VALUES (?, ?, ?, ?)`, ack.ID, ack.RequestID, tx.asOfRevision, body)
	if err == nil {
		_, err = tx.tx.ExecContext(ctx, `UPDATE tasks SET entity_version = entity_version + 1, as_of_revision = ? WHERE id = ?`, tx.asOfRevision, task.ID)
	}
	return err == nil, err
}

func (tx *WriteTx) rejectTaskCommandID(ctx context.Context, id string) error {
	for _, query := range []string{
		`SELECT command_id FROM task_stop_commands WHERE command_id = ?`,
		`SELECT command_id FROM task_complete_commands WHERE command_id = ?`,
	} {
		if held, err := tx.existingBody(ctx, query, id); err != nil {
			return err
		} else if held != nil {
			return fmt.Errorf("command %q: %w", id, ErrImmutableConflict)
		}
	}
	return nil
}

func cancellationCampaign(id domain.CampaignID) *domain.CampaignID {
	if id == "" {
		return nil
	}
	return &id
}
