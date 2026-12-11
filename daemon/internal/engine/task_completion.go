package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	unroutedFindingsNote        = " Any review findings it lists were never routed; they stay on this card and in the task record."
	operatorCompletedItemReason = "Superseded when an operator marked the task complete."
)

func completedEpisode(task domain.Task) (start, completion *domain.TaskLifecycleFact) {
	start = task.CurrentStart()
	if start == nil {
		return nil, nil
	}
	for i := range task.LifecycleFacts {
		fact := task.LifecycleFacts[i]
		if fact.Ordinal > start.Ordinal &&
			(fact.Kind == domain.TaskLifecycleCompleted || fact.Kind == domain.TaskLifecycleOperatorCompleted) &&
			sameCampaignID(fact.CampaignID, start.CampaignID) &&
			(fact.EpisodeOrdinal == 0 || fact.EpisodeOrdinal == start.Ordinal) {
			return start, &fact
		}
	}
	return nil, nil
}

func sameCampaignID(a, b *domain.CampaignID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func completionSupersedes(kind domain.AttentionType) bool {
	switch kind {
	case domain.AttentionReadyForFinalReview, domain.AttentionTaskProposal, domain.AttentionEffectProposal:
		return false
	case domain.AttentionSpecApproval, domain.AttentionExecutionFailure, domain.AttentionAgentQuestion,
		domain.AttentionReviewDiminishing, domain.AttentionReviewDispute, domain.AttentionReviewContradiction,
		domain.AttentionReviewConfiguration, domain.AttentionFindingAdjudication, domain.AttentionPublishBlocked,
		domain.AttentionSystemHealth, domain.AttentionBlocked:
		return true
	}
	return false
}

func operatorCompletionSupersedes(kind domain.AttentionType) bool {
	switch kind {
	case domain.AttentionTaskProposal, domain.AttentionEffectProposal:
		return false
	case domain.AttentionReadyForFinalReview, domain.AttentionSpecApproval, domain.AttentionExecutionFailure,
		domain.AttentionAgentQuestion, domain.AttentionReviewDiminishing, domain.AttentionReviewDispute,
		domain.AttentionReviewContradiction, domain.AttentionReviewConfiguration,
		domain.AttentionFindingAdjudication, domain.AttentionPublishBlocked,
		domain.AttentionSystemHealth, domain.AttentionBlocked:
		return true
	}
	return false
}

var supersededByAnyCompletion = func() []domain.AttentionType {
	var kinds []domain.AttentionType
	for _, kind := range domain.AllAttentionTypes {
		if completionSupersedes(kind) || operatorCompletionSupersedes(kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}()

func openAtCompletion(item domain.AttentionItem, completion domain.TaskLifecycleFact) bool {
	return item.CreatedAt == nil || !item.CreatedAt.After(completion.RecordedAt)
}

func RetireCompletedTaskItems(ctx context.Context, tx *store.WriteTx, taskID domain.TaskID) ([]domain.ItemID, error) {
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	start, completion := completedEpisode(task)
	if completion == nil {
		return []domain.ItemID{}, nil
	}
	var supersedes func(domain.AttentionType) bool
	switch completion.Kind {
	case domain.TaskLifecycleCompleted:
		supersedes = completionSupersedes
	case domain.TaskLifecycleOperatorCompleted:
		supersedes = operatorCompletionSupersedes
	case domain.TaskLifecycleStarted, domain.TaskLifecycleAbandoned:
		return []domain.ItemID{}, nil
	}
	if supersedes == nil {
		return []domain.ItemID{}, nil
	}
	open, err := tx.ListOpenAttentionItemRecordsForTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	var owned []domain.AttentionItem
	for _, item := range open {
		if !supersedes(item.Type) || !openAtCompletion(item, *completion) {
			continue
		}
		owner, episode, err := tx.AttentionItemWorkflowEpisode(ctx, item)
		if err != nil {
			return nil, err
		}
		if owner == taskID && episode == start.Ordinal {
			owned = append(owned, item)
		}
	}
	if len(owned) == 0 {
		return []domain.ItemID{}, nil
	}
	var reason string
	switch completion.Kind {
	case domain.TaskLifecycleCompleted:
		unit, err := tx.GetWorkUnitCompletion(ctx, *completion.BindingUnitID)
		if err != nil {
			return nil, err
		}
		reason = fmt.Sprintf("Superseded when the task completed: pull request #%d was merged.", unit.PRNumber)
	case domain.TaskLifecycleOperatorCompleted:
		reason = operatorCompletedItemReason
	case domain.TaskLifecycleStarted, domain.TaskLifecycleAbandoned:
		return []domain.ItemID{}, nil
	}
	retired := []domain.ItemID{}
	for _, item := range owned {
		itemReason := reason
		if item.Type == domain.AttentionReviewDispute {
			itemReason += unroutedFindingsNote
		}
		item.ItemVersion++
		superseded, err := item.ConcludeByDaemon(domain.ConcludedBySupersession, completion.RecordedAt.UTC(), itemReason, nil)
		if err != nil {
			return nil, fmt.Errorf("supersede completed-task item %q: %w", item.ID, err)
		}
		if err := tx.PutAttentionItem(ctx, superseded); err != nil {
			return nil, fmt.Errorf("supersede completed-task item %q: %w", item.ID, err)
		}
		retired = append(retired, item.ID)
	}
	sort.Slice(retired, func(i, j int) bool { return retired[i] < retired[j] })
	return retired, nil
}

func (e *Engine) reconcileCompletedTaskItems(ctx context.Context) error {
	var candidates []domain.TaskID
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		taskIDs, err := tx.ListOpenAttentionItemTaskIDs(ctx, supersededByAnyCompletion)
		if err != nil {
			return err
		}
		for _, taskID := range taskIDs {
			task, err := tx.GetTask(ctx, taskID)
			if err != nil {
				e.logger.Warn("completed task item cleanup remains incomplete", "task", taskID, "error", err)
				continue
			}
			if _, completion := completedEpisode(task); completion != nil {
				candidates = append(candidates, taskID)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, taskID := range candidates {
		err := e.store.Write(ctx, func(tx *store.WriteTx) error {
			items, err := RetireCompletedTaskItems(ctx, tx, taskID)
			if err != nil {
				return err
			}
			if len(items) == 0 {
				return errReplay
			}
			return nil
		})
		if err != nil && !errors.Is(err, errReplay) {
			e.logger.Warn("completed task item cleanup remains incomplete", "task", taskID, "error", err)
		}
	}
	return nil
}
