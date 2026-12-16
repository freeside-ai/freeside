package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrTaskWorkflowClosed = errors.New("task workflow episode is closed")

const abandonedWorkflowReason = "Operator abandoned this workflow episode."

type TaskWorkflowClosure struct {
	TaskID       domain.TaskID  `json:"task_id"`
	StartOrdinal int            `json:"start_ordinal"`
	StartRunID   domain.RunID   `json:"start_run_id"`
	RunIDs       []domain.RunID `json:"run_ids"`
	Revision     int64          `json:"revision"`
	ClosedAt     time.Time      `json:"closed_at"`
	Reason       string         `json:"reason"`
}

func (tx *ReadTx) TaskWorkflowEpisode(ctx context.Context, runID domain.RunID) (domain.TaskID, *domain.TaskLifecycleFact, error) {
	binding, ok := tx.subjectTasks[runID]
	if !ok {
		var body []byte
		if err := tx.tx.QueryRowContext(ctx, `SELECT body FROM runs WHERE id = ?`, runID).Scan(&body); err != nil {
			return "", nil, notFoundOr(err)
		}
		run, err := decode[domain.Run](body)
		if err != nil {
			return "", nil, err
		}
		if err := tx.gateRunTask(ctx, run); err != nil {
			return "", nil, err
		}
		binding = subjectTaskBinding{run.ProjectID, run.TaskID, run.CampaignID}
		if run.ID == runID {
			tx.rememberRunBinding(run)
		}
	}
	task, err := tx.GetTask(ctx, binding.taskID)
	if err != nil {
		return "", nil, err
	}
	ids, err := tx.TaskRunIDs(ctx, binding.taskID)
	if err != nil {
		return "", nil, err
	}
	index := slices.Index(ids, runID)
	if index < 0 {
		return "", nil, errRowInconsistent
	}
	var episode *domain.TaskLifecycleFact
	for _, fact := range task.LifecycleFacts {
		if fact.Kind != domain.TaskLifecycleStarted {
			continue
		}
		startIndex := slices.Index(ids, fact.RunID)
		if startIndex < 0 {
			return "", nil, errRowInconsistent
		}
		migratedCampaign := fact.SourceID == "migration:start" &&
			fact.CampaignID != nil && binding.campaignID == *fact.CampaignID
		if startIndex <= index || migratedCampaign {
			start := fact
			episode = &start
		}
	}
	return binding.taskID, episode, nil
}

func (tx *ReadTx) abandonedWorkflowStart(ctx context.Context, taskID domain.TaskID, ordinal int) (domain.TaskLifecycleFact, error) {
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return domain.TaskLifecycleFact{}, err
	}
	var start domain.TaskLifecycleFact
	for _, fact := range task.LifecycleFacts {
		if fact.Ordinal == ordinal && fact.Kind == domain.TaskLifecycleStarted {
			start = fact
		}
		if start.Ordinal != 0 && fact.Kind == domain.TaskLifecycleAbandoned &&
			fact.RunID == start.RunID && fact.SourceID == domain.AbandonSourceID(start) {
			return start, nil
		}
	}
	return domain.TaskLifecycleFact{}, fmt.Errorf("task %q episode %d has no bound abandonment: %w", taskID, ordinal, domain.ErrParentKeyMismatch)
}

func (tx *ReadTx) GetTaskWorkflowClosure(ctx context.Context, taskID domain.TaskID, ordinal int) (TaskWorkflowClosure, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, `SELECT body
		FROM task_workflow_closures WHERE task_id = ? AND start_ordinal = ?`, taskID, ordinal).
		Scan(&body)
	if err != nil {
		return TaskWorkflowClosure{}, notFoundOr(err)
	}
	var closure TaskWorkflowClosure
	if err := strictjson.Decode(body, &closure, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return TaskWorkflowClosure{}, err
	}
	if closure.TaskID != taskID || closure.StartOrdinal != ordinal ||
		closure.Revision < 1 || closure.ClosedAt.IsZero() || len(closure.RunIDs) == 0 ||
		closure.Reason != abandonedWorkflowReason {
		return TaskWorkflowClosure{}, errRowInconsistent
	}
	start, err := tx.abandonedWorkflowStart(ctx, taskID, ordinal)
	if err != nil {
		return TaskWorkflowClosure{}, err
	}
	if start.RunID != closure.StartRunID {
		return TaskWorkflowClosure{}, errRowInconsistent
	}
	ids, err := tx.workflowEpisodeRuns(ctx, taskID, ordinal)
	if err != nil {
		return TaskWorkflowClosure{}, err
	}
	if !slices.Equal(closure.RunIDs, ids) {
		return TaskWorkflowClosure{}, errRowInconsistent
	}
	return closure, nil
}

func (tx *ReadTx) workflowEpisodeRuns(ctx context.Context, taskID domain.TaskID, ordinal int) ([]domain.RunID, error) {
	ids, err := tx.TaskRunIDs(ctx, taskID)
	if err != nil {
		return nil, err
	}
	result := []domain.RunID{}
	for _, id := range ids {
		owner, start, err := tx.TaskWorkflowEpisode(ctx, id)
		if err != nil {
			return nil, err
		}
		if owner != taskID {
			return nil, errRowInconsistent
		}
		if start != nil && start.Ordinal == ordinal {
			result = append(result, id)
		}
	}
	return result, nil
}

func (tx *WriteTx) CloseTaskWorkflow(ctx context.Context, taskID domain.TaskID, ordinal int, now time.Time) (TaskWorkflowClosure, bool, error) {
	existing, err := tx.GetTaskWorkflowClosure(ctx, taskID, ordinal)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return TaskWorkflowClosure{}, false, err
	}
	start, err := tx.abandonedWorkflowStart(ctx, taskID, ordinal)
	if err != nil {
		return TaskWorkflowClosure{}, false, err
	}
	ids, err := tx.workflowEpisodeRuns(ctx, taskID, ordinal)
	if err != nil {
		return TaskWorkflowClosure{}, false, err
	}
	items, err := tx.ListOpenAttentionItemRecordsForTask(ctx, taskID)
	if err != nil {
		return TaskWorkflowClosure{}, false, err
	}
	for _, item := range items {
		if item.Subject.Type != domain.SubjectTask {
			continue
		}
		if _, _, err := tx.AttentionItemWorkflowEpisode(ctx, item); err != nil {
			return TaskWorkflowClosure{}, false, err
		}
	}
	closure := TaskWorkflowClosure{
		TaskID: taskID, StartOrdinal: ordinal, StartRunID: start.RunID,
		RunIDs: ids, Revision: tx.asOfRevision, ClosedAt: now.UTC(), Reason: abandonedWorkflowReason,
	}
	body, err := json.Marshal(closure)
	if err != nil {
		return TaskWorkflowClosure{}, false, err
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_workflow_closures
		(task_id, start_ordinal, start_run_id, revision, body) VALUES (?, ?, ?, ?, ?)`,
		taskID, ordinal, start.RunID, tx.asOfRevision, string(body)); err != nil {
		return TaskWorkflowClosure{}, false, err
	}
	closure, err = tx.GetTaskWorkflowClosure(ctx, taskID, ordinal)
	return closure, true, err
}

func (tx *ReadTx) RequireRunWorkflowOpen(ctx context.Context, runID domain.RunID) error {
	if err := tx.requireRunTaskNotDeleted(ctx, runID); err != nil {
		return err
	}
	return tx.requireRunEpisodeOpen(ctx, runID)
}

func (tx *ReadTx) requireRunEpisodeOpen(ctx context.Context, runID domain.RunID) error {
	closures := tx.checkedClosures
	if closures == nil {
		var err error
		closures, err = tx.ListTaskWorkflowClosures(ctx)
		if err != nil || len(closures) == 0 {
			return err
		}
		if tx.taskReads != nil {
			tx.checkedClosures = closures
		}
	}
	taskID, start, err := tx.TaskWorkflowEpisode(ctx, runID)
	if err != nil || start == nil {
		return err
	}
	for _, closure := range closures {
		if closure.TaskID == taskID && closure.StartOrdinal == start.Ordinal {
			return ErrTaskWorkflowClosed
		}
	}
	return nil
}

type taskAttentionWorkflowOrigin struct {
	ItemID domain.ItemID `json:"item_id"`
	TaskID domain.TaskID `json:"task_id"`
	RunID  domain.RunID  `json:"run_id"`
}

func (tx *WriteTx) PutTaskAttentionItem(ctx context.Context, item domain.AttentionItem, runID domain.RunID) error {
	taskID, _, err := tx.TaskWorkflowEpisode(ctx, runID)
	if err != nil {
		return err
	}
	if item.Subject.Type != domain.SubjectTask || item.Subject.TaskID == nil ||
		*item.Subject.TaskID != taskID {
		return domain.ErrParentKeyMismatch
	}
	if err := tx.RequireRunWorkflowOpen(ctx, runID); err != nil {
		return err
	}
	return tx.putAttentionItem(ctx, item, false, runID)
}

func (tx *WriteTx) bindTaskAttentionWorkflow(ctx context.Context, item domain.AttentionItem, runID domain.RunID) error {
	taskID, _, err := tx.TaskWorkflowEpisode(ctx, runID)
	if err != nil {
		return err
	}
	origin := taskAttentionWorkflowOrigin{ItemID: item.ID, TaskID: taskID, RunID: runID}
	body, err := json.Marshal(origin)
	if err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO task_attention_workflow_origins
		(item_id, task_id, run_id, body) VALUES (?, ?, ?, ?) ON CONFLICT (item_id) DO NOTHING`,
		item.ID, taskID, runID, string(body))
	if err != nil {
		return err
	}
	stored, err := tx.taskAttentionWorkflowRun(ctx, item)
	if err != nil {
		return err
	}
	if stored != runID {
		return ErrImmutableConflict
	}
	return nil
}

func (tx *ReadTx) taskAttentionWorkflowRun(ctx context.Context, item domain.AttentionItem) (domain.RunID, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, `SELECT body
		FROM task_attention_workflow_origins WHERE item_id = ?`, item.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	var origin taskAttentionWorkflowOrigin
	if err := strictjson.Decode(body, &origin, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return "", err
	}
	if origin.ItemID != item.ID || item.Subject.TaskID == nil || *item.Subject.TaskID != origin.TaskID {
		return "", errRowInconsistent
	}
	owner, _, err := tx.TaskWorkflowEpisode(ctx, origin.RunID)
	if err != nil {
		return "", err
	}
	if owner != origin.TaskID {
		return "", errRowInconsistent
	}
	return origin.RunID, nil
}

var errNoProducingRun = errors.New("item records no producing run")

func (tx *ReadTx) attentionItemRun(ctx context.Context, item domain.AttentionItem) (domain.RunID, error) {
	switch {
	case item.Type == domain.AttentionEffectProposal || item.Type == domain.AttentionTaskProposal:
		_, proposal, err := tx.ProposalForItem(ctx, item.ID)
		if err != nil {
			return "", err
		}
		subject, err := tx.gateProposalSubject(ctx, proposal)
		if err != nil || subject.declaration == nil {
			return "", err
		}
		return subject.declaration.RunID, nil
	case item.Subject.Type == domain.SubjectRun:
		return domain.RunID(item.Subject.ID), nil
	case item.Subject.RunID != nil:
		return *item.Subject.RunID, nil
	case item.Subject.Type == domain.SubjectTask:
		runID, err := tx.taskAttentionWorkflowRun(ctx, item)
		if errors.Is(err, ErrNotFound) {
			return "", fmt.Errorf("task item %q: %w: %w", item.ID, errNoProducingRun, domain.ErrParentKeyMismatch)
		}
		return runID, err
	}
	return "", nil
}

func (tx *ReadTx) AttentionItemWorkflowEpisode(ctx context.Context, item domain.AttentionItem) (domain.TaskID, int, error) {
	runID, err := tx.attentionItemRun(ctx, item)
	if err != nil || runID == "" {
		return "", 0, err
	}
	taskID, start, err := tx.TaskWorkflowEpisode(ctx, runID)
	if err != nil || start == nil {
		return taskID, 0, err
	}
	return taskID, start.Ordinal, nil
}

func (tx *ReadTx) RequireItemWorkflowOpen(ctx context.Context, item domain.AttentionItem) error {
	if err := tx.requireItemTaskNotDeleted(ctx, item); err != nil {
		return err
	}
	return tx.requireItemEpisodeOpen(ctx, item)
}

func (tx *ReadTx) requireItemEpisodeOpen(ctx context.Context, item domain.AttentionItem) error {
	closures, err := tx.ListTaskWorkflowClosures(ctx)
	if err != nil || len(closures) == 0 {
		return err
	}
	taskID, ordinal, err := tx.AttentionItemWorkflowEpisode(ctx, item)
	if err != nil || ordinal == 0 {
		return err
	}
	for _, closure := range closures {
		if closure.TaskID == taskID && closure.StartOrdinal == ordinal {
			return ErrTaskWorkflowClosed
		}
	}
	return nil
}

func (tx *WriteTx) captureClosedWorkflowMembership(ctx context.Context) error {
	if tx.workflowMembershipCaptured {
		return nil
	}
	var err error
	tx.workflowClosures, err = tx.ListTaskWorkflowClosures(ctx)
	tx.workflowMembershipCaptured = err == nil
	return err
}

func (tx *WriteTx) validateClosedWorkflowMembership(ctx context.Context) error {
	for _, closure := range tx.workflowClosures {
		ids, err := tx.workflowEpisodeRuns(ctx, closure.TaskID, closure.StartOrdinal)
		if err != nil {
			return err
		}
		if !slices.Equal(closure.RunIDs, ids) {
			return ErrTaskWorkflowClosed
		}
	}
	return nil
}

func (tx *ReadTx) RequireProposalWorkflowOpen(ctx context.Context, id domain.ProposalInstanceID) error {
	instance, err := tx.GetProposalInstance(ctx, id)
	if err != nil {
		return err
	}
	subject, err := tx.gateProposalSubject(ctx, instance.Proposal)
	if err != nil {
		return err
	}
	if subject.declaration == nil {
		return nil
	}
	return tx.RequireRunWorkflowOpen(ctx, subject.declaration.RunID)
}

func (tx *ReadTx) ListTaskWorkflowClosures(ctx context.Context) ([]TaskWorkflowClosure, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT task_id, start_ordinal FROM task_workflow_closures ORDER BY revision, task_id, start_ordinal`)
	if err != nil {
		return nil, err
	}
	var keys []TaskWorkflowClosure
	for rows.Next() {
		var key TaskWorkflowClosure
		if err := rows.Scan(&key.TaskID, &key.StartOrdinal); err != nil {
			_ = rows.Close()
			return nil, err
		}
		keys = append(keys, key)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i, key := range keys {
		closure, err := tx.GetTaskWorkflowClosure(ctx, key.TaskID, key.StartOrdinal)
		if err != nil {
			return nil, err
		}
		keys[i] = closure
	}
	return keys, nil
}

func (tx *ReadTx) StopEndingItem(ctx context.Context, item domain.AttentionItem) (*domain.TaskCancellation, error) {
	taskID, err := tx.AttentionItemTask(ctx, item)
	if err != nil || taskID == "" {
		return nil, err
	}
	task, err := tx.GetTask(ctx, taskID)
	if err != nil || !task.HasConfirmedRunStop() {
		return nil, err
	}
	runID, err := tx.attentionItemRun(ctx, item)
	if errors.Is(err, errNoProducingRun) || err == nil && runID == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return tx.StopEndingRun(ctx, runID)
}

func (tx *ReadTx) StopEndingRun(ctx context.Context, runID domain.RunID) (*domain.TaskCancellation, error) {
	owner, episode, err := tx.TaskWorkflowEpisode(ctx, runID)
	if err != nil {
		return nil, err
	}
	task, err := tx.GetTask(ctx, owner)
	if err != nil || !task.HasConfirmedRunStop() {
		return nil, err
	}
	stop := *task.Cancellation
	if !slices.ContainsFunc(stop.Target.Runs, func(r domain.TaskCancellationRun) bool { return r.RunID == runID }) {
		return nil, nil
	}
	if stop.ClosedPRMerged != nil && (episode == nil || episode.Ordinal != stop.Target.EpisodeOrdinal) {
		var explicitStop bool
		err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM task_stop_commands WHERE request_id = ?)`,
			stop.RequestID).Scan(&explicitStop)
		if err != nil || !explicitStop {
			return nil, err
		}
	}
	return &stop, nil
}
