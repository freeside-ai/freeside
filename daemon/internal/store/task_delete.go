package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrTaskDeleted = fmt.Errorf("task is deleted: %w", ErrTaskWorkflowClosed)

var ErrTaskDeletionIncomplete = errors.New("commit task deletion")

const taskDeletedItemReason = "Closed because the task was deleted."

func (tx *ReadTx) TaskDeleted(ctx context.Context, taskID domain.TaskID) (bool, error) {
	return tx.deletionExists(ctx, `SELECT 1 FROM task_deletions WHERE task_id = ?`, taskID)
}

func (tx *ReadTx) RequireTaskNotDeleted(ctx context.Context, taskID domain.TaskID) error {
	deleted, err := tx.TaskDeleted(ctx, taskID)
	if err != nil {
		return err
	}
	if deleted {
		return fmt.Errorf("task %q: %w", taskID, ErrTaskDeleted)
	}
	return nil
}

func (tx *ReadTx) DeletedTaskIDs(ctx context.Context) (map[domain.TaskID]bool, error) {
	ids, err := queryAll(ctx, tx.tx, scanTaskID, `SELECT task_id FROM task_deletions`)
	if err != nil {
		return nil, fmt.Errorf("list deleted tasks: %w", err)
	}
	deleted := make(map[domain.TaskID]bool, len(ids))
	for _, id := range ids {
		deleted[id] = true
	}
	return deleted, nil
}

func scanTaskID(sc scanner) (domain.TaskID, error) {
	var id domain.TaskID
	err := sc.Scan(&id)
	return id, err
}

func (tx *ReadTx) deletionExists(ctx context.Context, query string, args ...any) (bool, error) {
	migrated, err := tx.tableExists(ctx, "task_deletions")
	if err != nil || !migrated {
		return false, err
	}
	var found int
	err = tx.tx.QueryRowContext(ctx, query, args...).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (tx *ReadTx) requireRunTaskNotDeleted(ctx context.Context, runID domain.RunID) error {
	deleted, err := tx.deletionExists(ctx, `SELECT 1 FROM task_deletions d
		JOIN runs r ON r.task_id = d.task_id WHERE r.id = ?`, runID)
	if err != nil {
		return err
	}
	if deleted {
		return fmt.Errorf("run %q: %w", runID, ErrTaskDeleted)
	}
	return nil
}

func (tx *ReadTx) requireItemTaskNotDeleted(ctx context.Context, item domain.AttentionItem) error {
	deletions, err := tx.deletionExists(ctx, `SELECT 1 FROM task_deletions LIMIT 1`)
	if err != nil || !deletions {
		return err
	}
	taskID, err := tx.AttentionItemTask(ctx, item)
	if err != nil || taskID == "" {
		return err
	}
	return tx.RequireTaskNotDeleted(ctx, taskID)
}

func (tx *ReadTx) AttentionItemTask(ctx context.Context, item domain.AttentionItem) (domain.TaskID, error) {
	if item.Type == domain.AttentionTaskProposal || item.Type == domain.AttentionEffectProposal {
		var taskID domain.TaskID
		err := tx.tx.QueryRowContext(ctx, `SELECT r.task_id FROM effect_proposal_items p
			JOIN effect_proposal_instances i ON i.instance_id = p.instance_id
			JOIN runs r ON r.id = i.resolved_policy_run_id WHERE p.item_id = ?`, item.ID).Scan(&taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("task of proposal item %q: %w", item.ID, err)
		}
		return taskID, nil
	}
	if item.Subject.TaskID != nil {
		return *item.Subject.TaskID, nil
	}
	taskID, err := tx.subjectTask(ctx, item.ProjectID, item.Subject)
	if err != nil {
		return "", fmt.Errorf("task of item %q: %w", item.ID, err)
	}
	if taskID == nil {
		return "", nil
	}
	return *taskID, nil
}

func (tx *ReadTx) ListConversationItems(ctx context.Context, id domain.ConversationID) ([]domain.AttentionItem, error) {
	ids, err := queryAll(ctx, tx.tx, func(sc scanner) (domain.ItemID, error) {
		var itemID domain.ItemID
		err := sc.Scan(&itemID)
		return itemID, err
	}, `SELECT id FROM attention_items WHERE conversation_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("list items of conversation %q: %w", id, err)
	}
	items := make([]domain.AttentionItem, 0, len(ids))
	for _, itemID := range ids {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (tx *ReadTx) ScheduleTask(ctx context.Context, schedule domain.Schedule) (domain.TaskID, error) {
	if schedule.RunID != nil {
		var taskID domain.TaskID
		err := tx.tx.QueryRowContext(ctx, `SELECT task_id FROM runs WHERE id = ?`, *schedule.RunID).Scan(&taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("task of schedule %q: %w", schedule.ID, err)
		}
		return taskID, nil
	}
	if schedule.Subject.ItemID == nil {
		return "", nil
	}
	item, err := tx.GetAttentionItem(ctx, *schedule.Subject.ItemID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("task of schedule %q: %w", schedule.ID, err)
	}
	return tx.AttentionItemTask(ctx, item)
}

func (tx *WriteTx) DeleteTask(ctx context.Context, request domain.DeleteTaskRequest, now time.Time) (domain.DeleteTaskReceipt, Snapshot, error) {
	var empty domain.DeleteTaskReceipt
	if err := request.Validate(); err != nil {
		return empty, Snapshot{}, err
	}
	if old, snap, err := tx.GetTaskDeleteCommand(ctx, request.CommandID); err == nil {
		if old.DeleteTaskRequest != request {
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
	completing, err := tx.TaskCompletionPending(ctx, task)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if completing {
		return empty, Snapshot{}, fmt.Errorf("task %q has a pending completion: %w", task.ID, ErrCancellationBinding)
	}
	deleting, err := tx.TaskDeletionPending(ctx, task)
	if err != nil {
		return empty, Snapshot{}, err
	}
	receipt := domain.DeleteTaskReceipt{DeleteTaskRequest: request}
	if !deleting && !domain.TaskWIP(task) {
		snap, err := tx.PutTaskDeleteCommand(ctx, receipt)
		if err != nil {
			return empty, Snapshot{}, err
		}
		return receipt, snap, tx.commitTaskDeletion(ctx, task, request.CommandID, now)
	}
	cancellation, err := tx.requestOrJoinTaskCancellation(ctx, task, state.SyncEpoch, now)
	if err != nil {
		return empty, Snapshot{}, err
	}
	receipt.CancellationRequestID = &cancellation.RequestID
	snap, err := tx.PutTaskDeleteCommand(ctx, receipt)
	if err != nil {
		return empty, Snapshot{}, err
	}
	if _, err := tx.tx.ExecContext(ctx, `UPDATE tasks SET entity_version = entity_version + 1, as_of_revision = ? WHERE id = ?`,
		tx.asOfRevision, task.ID); err != nil {
		return empty, Snapshot{}, fmt.Errorf("advance task after delete command: %w", err)
	}
	return receipt, snap, nil
}

func (tx *ReadTx) undeletedTask(ctx context.Context, id domain.TaskID) (domain.Task, error) {
	deleted, err := tx.TaskDeleted(ctx, id)
	if err != nil {
		return domain.Task{}, err
	}
	if deleted {
		return domain.Task{}, fmt.Errorf("task %q is deleted: %w", id, ErrNotFound)
	}
	return tx.GetTask(ctx, id)
}

func (tx *ReadTx) TaskDeletionPending(ctx context.Context, task domain.Task) (bool, error) {
	commandID, err := tx.pendingTaskDeleteCommand(ctx, task)
	return commandID != "", err
}

func (tx *ReadTx) pendingTaskDeleteCommand(ctx context.Context, task domain.Task) (string, error) {
	start := task.CurrentStart()
	if start == nil {
		return "", nil
	}
	for _, fact := range task.LifecycleFacts {
		if fact.Ordinal > start.Ordinal && fact.Kind == domain.TaskLifecycleAbandoned {
			return "", nil
		}
	}
	type request struct{ commandID, cancellationID string }
	requests, err := queryAll(ctx, tx.tx, func(sc scanner) (request, error) {
		var r request
		err := sc.Scan(&r.commandID, &r.cancellationID)
		return r, err
	}, `SELECT c.command_id, c.request_id FROM task_delete_commands c
		WHERE c.task_id = ? AND c.request_id IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM task_deletions d WHERE d.task_id = c.task_id)
		ORDER BY c.as_of_revision, c.rowid`, task.ID)
	if err != nil {
		return "", fmt.Errorf("pending delete of task %q: %w", task.ID, err)
	}
	for _, r := range requests {
		cancellation, err := tx.GetTaskCancellation(ctx, r.cancellationID)
		if err != nil {
			return "", fmt.Errorf("pending delete of task %q: %w", task.ID, err)
		}
		if cancellation.Target.EpisodeOrdinal == start.Ordinal {
			return r.commandID, nil
		}
	}
	return "", nil
}

func (tx *WriteTx) commitTaskDeletion(ctx context.Context, task domain.Task, commandID string, at time.Time) error {
	at = at.UTC()
	if err := tx.expireDeletedTaskFencedItems(ctx, task.ID, at); err != nil {
		return err
	}
	if err := tx.releaseTaskIntakeOccurrences(ctx, task, at); err != nil {
		return err
	}
	items, err := tx.openTaskItems(ctx, task.ID)
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := tx.concludeDeletedTaskItem(ctx, item, domain.ConcludedBySupersession, at); err != nil {
			return err
		}
	}
	if err := tx.concludeTaskSchedules(ctx, task.ID, at); err != nil {
		return err
	}
	return tx.RecordTaskDeletion(ctx, domain.TaskDeletion{TaskID: task.ID, CommandID: commandID, DeletedAt: at})
}

func (tx *ReadTx) openTaskItems(ctx context.Context, taskID domain.TaskID) ([]domain.AttentionItem, error) {
	items, err := tx.ListOpenAttentionItemRecordsForTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	listed := make(map[domain.ItemID]bool, len(items))
	for _, item := range items {
		listed[item.ID] = true
	}
	proposals, err := queryAll(ctx, tx.tx, func(sc scanner) (domain.ItemID, error) {
		var id domain.ItemID
		err := sc.Scan(&id)
		return id, err
	}, `SELECT p.item_id FROM effect_proposal_items p
		JOIN effect_proposal_instances i ON i.instance_id = p.instance_id
		JOIN runs r ON r.id = i.resolved_policy_run_id
		JOIN attention_items a ON a.id = p.item_id
		WHERE r.task_id = ? AND a.status = 'open' ORDER BY p.item_id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("list open proposals of task %q: %w", taskID, err)
	}
	for _, id := range proposals {
		if listed[id] {
			continue
		}
		item, err := tx.GetAttentionItem(ctx, id)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (tx *WriteTx) expireDeletedTaskFencedItems(ctx context.Context, taskID domain.TaskID, at time.Time) error {
	items, err := tx.openTaskItems(ctx, taskID)
	if err != nil {
		return err
	}
	for _, item := range items {
		err := tx.requireItemEpisodeOpen(ctx, item)
		if err == nil {
			continue
		}
		originless := errors.Is(err, domain.ErrParentKeyMismatch)
		if !originless && !errors.Is(err, ErrTaskWorkflowClosed) {
			return err
		}
		if err := tx.concludeDeletedTaskItem(ctx, item, domain.ConcludedByExpiry, at); err != nil {
			return err
		}
	}
	return nil
}

func (tx *WriteTx) concludeDeletedTaskItem(ctx context.Context, item domain.AttentionItem, cause domain.ConclusionCause, at time.Time) error {
	if item.CreatedAt != nil && item.CreatedAt.After(at) {
		at = item.CreatedAt.UTC()
	}
	item.ItemVersion++
	concluded, err := item.ConcludeByDaemon(cause, at, taskDeletedItemReason, nil)
	if err != nil {
		return fmt.Errorf("conclude deleted task's item %q: %w", item.ID, err)
	}
	if err := tx.PutAttentionItem(ctx, concluded); err != nil {
		return fmt.Errorf("conclude deleted task's item %q: %w", item.ID, err)
	}
	return nil
}

func (tx *WriteTx) releaseTaskIntakeOccurrences(ctx context.Context, task domain.Task, at time.Time) error {
	issue := task.Issue()
	if issue == nil {
		return nil
	}
	occurrences, err := tx.listPresentIntakeOccurrencesForIssue(ctx, issue.RepositoryID, issue.IssueNumber)
	if err != nil {
		return err
	}
	for _, o := range occurrences {
		if o.Admission == nil {
			if _, err := tx.RecordIntakeObservation(ctx, o.RepositoryID, o.IssueNumber, o.Label, o.Ordinal,
				domain.IntakeOccurrenceReleased, at); err != nil {
				return err
			}
			continue
		}
		run, err := tx.GetRun(ctx, o.Admission.Subject.SpecificationRunID)
		if err != nil {
			return fmt.Errorf("release intake of task %q: %w", task.ID, err)
		}
		if run.TaskID != task.ID {
			continue
		}
		if _, err := tx.SupersedeIntakeProposal(ctx, o.RepositoryID, o.IssueNumber, o.Label, o.Ordinal,
			domain.IntakeSupersededTaskDeleted, domain.IntakeOccurrenceReleased, at); err != nil {
			return err
		}
	}
	return nil
}

func (tx *WriteTx) concludeTaskSchedules(ctx context.Context, taskID domain.TaskID, at time.Time) error {
	schedules, err := tx.ListSchedules(ctx)
	if err != nil {
		return err
	}
	canceled := map[domain.ScheduleID]bool{}
	for _, snapshot := range schedules {
		schedule := snapshot.Value
		if schedule.Status.Terminal() {
			continue
		}
		owner, err := tx.ScheduleTask(ctx, schedule)
		if err != nil {
			return err
		}
		if owner != taskID {
			continue
		}
		concluded, err := schedule.Concluded(domain.ScheduleResolved, domain.ResolutionSubjectConcluded, at)
		if err != nil {
			return err
		}
		if err := tx.PutSchedule(ctx, concluded); err != nil {
			return err
		}
		if err := tx.DeleteScheduleTimer(ctx, schedule.ID); err != nil {
			return err
		}
		canceled[schedule.ID] = true
	}
	if len(canceled) == 0 {
		return nil
	}
	pending, err := tx.ListPendingScheduleOccurrences(ctx)
	if err != nil {
		return err
	}
	for _, occurrence := range pending {
		if !canceled[occurrence.ScheduleID] {
			continue
		}
		if _, err := tx.ConsumeScheduleOccurrence(ctx, occurrence.ScheduleID, occurrence.Generation,
			occurrence.NominalFireAt, domain.OutcomeConditionNoLongerApplies, at); err != nil {
			return err
		}
	}
	return nil
}
