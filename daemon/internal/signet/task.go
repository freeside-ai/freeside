package signet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type TaskSnapshot struct {
	AsOfRevision  int64          `json:"as_of_revision"`
	EntityVersion int64          `json:"entity_version"`
	ContentDigest *domain.Digest `json:"content_digest,omitempty"`
	Task          Task           `json:"task"`
}

type Task struct {
	ID              domain.TaskID            `json:"id"`
	ProjectID       domain.ProjectID         `json:"project_id"`
	DisplayNames    domain.DisplayNames      `json:"display_names"`
	Source          *TaskSource              `json:"source"`
	Issue           *domain.IssueSubjectRef  `json:"issue"`
	CreatedAt       time.Time                `json:"created_at"`
	LastActivityAt  time.Time                `json:"last_activity_at"`
	Lifecycle       *domain.TaskLifecycle    `json:"lifecycle"`
	CurrentPosition *TaskPosition            `json:"current_position"`
	CampaignIDs     []domain.CampaignID      `json:"campaign_ids"`
	RunIDs          []domain.RunID           `json:"run_ids"`
	WIP             bool                     `json:"wip"`
	LifecycleFacts  []TaskLifecycleFact      `json:"lifecycle_facts"`
	Cancellation    *domain.TaskCancellation `json:"cancellation"`
	TaskLines       []TaskLine               `json:"task_lines"`
	Attachments     []domain.TaskAttachment  `json:"attachments"`
}

type TaskLifecycleFact struct {
	Kind          domain.TaskLifecycleFactKind `json:"kind"`
	RunID         domain.RunID                 `json:"run_id"`
	BindingUnitID *domain.WorkUnitID           `json:"binding_unit_id"`
	RecordedAt    time.Time                    `json:"recorded_at"`
}

func projectTaskLifecycleFacts(facts []domain.TaskLifecycleFact) []TaskLifecycleFact {
	out := make([]TaskLifecycleFact, 0, len(facts))
	for _, f := range facts {
		out = append(out, TaskLifecycleFact{Kind: f.Kind, RunID: f.RunID, BindingUnitID: f.BindingUnitID, RecordedAt: f.RecordedAt})
	}
	return out
}

type TaskPosition struct {
	RunID      domain.RunID          `json:"run_id"`
	Stage      *string               `json:"stage"`
	Round      *int                  `json:"round"`
	HoldReason *domain.RunHoldReason `json:"hold_reason"`
}

type TaskSource struct {
	Kind                   domain.SpecificationSourceKind `json:"kind"`
	WorkItemArtifactID     *domain.ArtifactID             `json:"work_item_artifact_id"`
	WorkItemArtifactDigest *domain.Digest                 `json:"work_item_artifact_digest"`
	IssueSubject           *domain.IssueSubjectRef        `json:"issue_subject"`
}

func projectTaskSource(source *domain.SpecificationSource) *TaskSource {
	if source == nil {
		return nil
	}
	out := &TaskSource{Kind: source.Kind, IssueSubject: source.IssueSubject}
	if source.WorkItemArtifactID != "" {
		out.WorkItemArtifactID = &source.WorkItemArtifactID
	}
	return out
}

func projectTaskSnapshot(
	ctx context.Context, tx *store.ReadTx, state store.ServerState, task domain.Task, runs map[domain.RunID]Run,
	timelineCtx taskTimelineContext,
) (TaskSnapshot, error) {
	ids, err := tx.TaskRunIDs(ctx, task.ID)
	if err != nil {
		return TaskSnapshot{}, err
	}
	names, err := tx.DisplayNamesFor(ctx, task.ProjectID, domain.Subject{Type: domain.SubjectTask, ID: domain.SubjectID(task.ID), TaskID: &task.ID})
	if err != nil {
		return TaskSnapshot{}, err
	}
	value := Task{
		ID: task.ID, ProjectID: task.ProjectID, DisplayNames: *names, Source: projectTaskSource(task.Source), Issue: task.Issue(),
		CreatedAt: task.CreatedAt, LastActivityAt: task.CreatedAt, CampaignIDs: task.CampaignIDs, RunIDs: ids,
		WIP: domain.TaskWIP(task), LifecycleFacts: projectTaskLifecycleFacts(task.LifecycleFacts), Cancellation: task.Cancellation,
	}
	if value.Source != nil && value.Source.WorkItemArtifactID != nil {
		artifact, err := tx.GetArtifact(ctx, *value.Source.WorkItemArtifactID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrRowInconsistent) {
				return TaskSnapshot{}, fmt.Errorf("task %s source: %w: %w", task.ID, ErrRunObservationIntegrity, err)
			}
			return TaskSnapshot{}, err
		}
		value.Source.WorkItemArtifactDigest = &artifact.Digest
	}
	current, err := tx.CurrentTaskLines(ctx, task.ID)
	if err != nil {
		if errors.Is(err, store.ErrRowInconsistent) {
			return TaskSnapshot{}, fmt.Errorf("task %s lines: %w: %w", task.ID, ErrRunObservationIntegrity, err)
		}
		return TaskSnapshot{}, err
	}
	value.TaskLines = make([]TaskLine, 0, len(current))
	for _, role := range domain.TaskLineRoles {
		if line, ok := current[role]; ok {
			value.TaskLines = append(value.TaskLines, wireTaskLine(line))
		}
	}
	attachments, err := tx.TaskAttachments(ctx, task.ID)
	if err != nil {
		if errors.Is(err, store.ErrRowInconsistent) {
			return TaskSnapshot{}, fmt.Errorf("task %s attachments: %w: %w", task.ID, ErrRunObservationIntegrity, err)
		}
		return TaskSnapshot{}, err
	}
	value.Attachments = append(make([]domain.TaskAttachment, 0, len(attachments)), attachments...)
	campaigns := []domain.CampaignID{}
	for _, id := range ids {
		run, ok := runs[id]
		if !ok {
			return TaskSnapshot{}, fmt.Errorf("task %s run %s is unavailable: %w", task.ID, id, ErrRunObservationIntegrity)
		}
		if run.TaskID != task.ID || run.ProjectID != task.ProjectID {
			return TaskSnapshot{}, ErrRunObservationIntegrity
		}
		if run.CampaignID != nil && !slices.Contains(campaigns, *run.CampaignID) {
			campaigns = append(campaigns, *run.CampaignID)
		}
		if run.LastActivityAt != nil && run.LastActivityAt.After(value.LastActivityAt) {
			value.LastActivityAt = *run.LastActivityAt
		}
	}
	if !slices.Equal(campaigns, task.CampaignIDs) {
		return TaskSnapshot{}, ErrRunObservationIntegrity
	}
	if len(ids) > 0 {
		newest := runs[ids[len(ids)-1]]
		value.Lifecycle = task.DisplayLifecycle(&newest.Lifecycle)
		position := &TaskPosition{RunID: newest.ID, HoldReason: newest.HoldReason}
		if len(newest.Stages) > 0 {
			position.Stage = &newest.Stages[len(newest.Stages)-1].Name
		}
		loaded, ok := timelineCtx.loadedRuns[newest.ID]
		if !ok {
			return TaskSnapshot{}, fmt.Errorf("task %s run %s is unavailable: %w", task.ID, newest.ID, ErrRunObservationIntegrity)
		}
		if loaded.reviewErr != nil {
			return TaskSnapshot{}, fmt.Errorf("task %s review position: %w", task.ID, loaded.reviewErr)
		}
		review := loaded.facts.review
		if review != nil && len(review.Rounds) > 0 {
			position.Round = &review.Rounds[len(review.Rounds)-1].Round
		}
		value.CurrentPosition = position
	} else {
		value.Lifecycle = task.DisplayLifecycle(nil)
	}
	pendingDeletion, err := tx.TaskDeletionPending(ctx, task)
	if err != nil {
		return TaskSnapshot{}, err
	}
	pendingCompletion, err := tx.TaskCompletionPending(ctx, task)
	if err != nil {
		return TaskSnapshot{}, err
	}
	if pendingCompletion {
		completing := domain.TaskCompleting
		value.Lifecycle = &completing
	}
	if pendingDeletion {
		deleting := domain.TaskDeleting
		value.Lifecycle = &deleting
	}
	for _, fact := range task.LifecycleFacts {
		if fact.RecordedAt.After(value.LastActivityAt) {
			value.LastActivityAt = fact.RecordedAt
		}
	}
	if c := task.Cancellation; c != nil && c.Acknowledgement != nil && c.Acknowledgement.RecordedAt.After(value.LastActivityAt) {
		value.LastActivityAt = c.Acknowledgement.RecordedAt
	}
	snapshot := TaskSnapshot{AsOfRevision: state.Revision, EntityVersion: state.Revision, Task: value}
	taskWithName := task
	taskWithName.Name = names.Task
	timeline, err := taskTimelineFor(ctx, tx, state, taskWithName, ids, timelineCtx, time.Time{})
	if err != nil {
		if !errors.Is(err, ErrRunObservationIntegrity) {
			return TaskSnapshot{}, err
		}
		return snapshot, nil
	}
	digest, err := taskContentDigest(value, timeline)
	if err != nil {
		return TaskSnapshot{}, fmt.Errorf("task %s content digest: %w", task.ID, err)
	}
	snapshot.ContentDigest = &digest
	return snapshot, nil
}
