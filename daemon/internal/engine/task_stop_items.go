package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const stoppedTaskItemReason = "Expired when the task's Stop was confirmed: this execution was canceled by that Stop."

var errStopItemRetirement = errors.New("retire stopped task items")

func stopCanceledCandidate(c domain.TaskCancellation, item domain.AttentionItem) bool {
	facts := item.ExecutionFailure
	if item.Type != domain.AttentionExecutionFailure || facts == nil ||
		facts.Outcome != domain.ExecutionOutcomeCanceled || item.Subject.RunID == nil {
		return false
	}
	return slices.ContainsFunc(c.Target.Runs, func(r domain.TaskCancellationRun) bool {
		return r.RunID == *item.Subject.RunID
	})
}

func canceledByStop(c domain.TaskCancellation, owner domain.TaskID, episode int, outcome domain.ExecutionOutcome) bool {
	return owner == c.Target.TaskID && episode == c.Target.EpisodeOrdinal &&
		outcome.Status == domain.ExecutionOutcomeCanceled && !outcome.RecordedAt.Before(c.RequestedAt)
}

func stoppedTaskItems(ctx context.Context, tx *store.ReadTx, taskID domain.TaskID) (*domain.TaskCancellation, []domain.AttentionItem, error) {
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	c := task.Cancellation
	if c == nil || c.State != domain.TaskCancellationConfirmed {
		return c, nil, nil
	}
	open, err := tx.ListOpenAttentionItemRecordsForTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	var selected []domain.AttentionItem
	for _, item := range open {
		retires, err := retiredByStop(ctx, tx, *c, item)
		if err != nil {
			return nil, nil, err
		}
		if retires {
			selected = append(selected, item)
		}
	}
	return c, selected, nil
}

func retiredByStop(ctx context.Context, tx *store.ReadTx, c domain.TaskCancellation, item domain.AttentionItem) (bool, error) {
	if !stopCanceledCandidate(c, item) {
		return false, nil
	}
	owner, episode, err := tx.AttentionItemWorkflowEpisode(ctx, item)
	if err != nil {
		return false, err
	}
	outcome, err := tx.GetExecutionOutcomeRecord(ctx, item.ExecutionFailure.InvocationID)
	if err != nil {
		return false, err
	}
	return canceledByStop(c, owner, episode, outcome), nil
}

func RetireStoppedTaskItems(ctx context.Context, tx *store.WriteTx, taskID domain.TaskID) ([]domain.ItemID, error) {
	c, items, err := stoppedTaskItems(ctx, &tx.ReadTx, taskID)
	if err != nil {
		return nil, err
	}
	retired := []domain.ItemID{}
	for _, item := range items {
		at := c.Acknowledgement.RecordedAt.UTC()
		if item.CreatedAt != nil && item.CreatedAt.After(at) {
			at = item.CreatedAt.UTC()
		}
		item.ItemVersion++
		expired, err := item.ConcludeByDaemon(domain.ConcludedByExpiry, at, stoppedTaskItemReason, nil)
		if err != nil {
			return nil, fmt.Errorf("expire stopped-task item %q: %w", item.ID, err)
		}
		if err := tx.PutAttentionItem(ctx, expired); err != nil {
			return nil, fmt.Errorf("expire stopped-task item %q: %w", item.ID, err)
		}
		retired = append(retired, item.ID)
	}
	return retired, nil
}

func (e *Engine) reconcileStoppedTaskItems(ctx context.Context) error {
	var candidates []domain.TaskID
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		candidates, err = e.stoppedTaskCandidates(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	for _, taskID := range candidates {
		err := e.store.Write(ctx, func(tx *store.WriteTx) error {
			items, err := RetireStoppedTaskItems(ctx, tx, taskID)
			if err != nil {
				return err
			}
			if len(items) == 0 {
				return errReplay
			}
			return nil
		})
		if err != nil && !errors.Is(err, errReplay) {
			e.logger.Warn("stopped task item cleanup remains incomplete", "task", taskID, "error", err)
		}
	}
	return nil
}

func (e *Engine) stoppedTaskCandidates(ctx context.Context, tx *store.ReadTx) ([]domain.TaskID, error) {
	taskIDs, err := tx.ListOpenAttentionItemTaskIDs(ctx, []domain.AttentionType{domain.AttentionExecutionFailure})
	if err != nil {
		return nil, err
	}
	stops := map[domain.TaskID]domain.TaskCancellation{}
	for _, taskID := range taskIDs {
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			e.logger.Warn("stopped task item cleanup remains incomplete", "task", taskID, "error", err)
			continue
		}
		if c := task.Cancellation; c != nil && c.State == domain.TaskCancellationConfirmed {
			stops[taskID] = *c
		}
	}
	if len(stops) == 0 {
		return nil, nil
	}
	open, err := tx.ListOpenAttentionItems(ctx, domain.AttentionExecutionFailure)
	if err != nil {
		e.logger.Warn("stopped task item cleanup remains incomplete", "error", err)
		return nil, nil
	}
	selected := map[domain.TaskID]bool{}
	for _, item := range open {
		if item.Subject.TaskID == nil || selected[*item.Subject.TaskID] {
			continue
		}
		taskID := *item.Subject.TaskID
		c, stopped := stops[taskID]
		if !stopped {
			continue
		}
		retires, err := retiredByStop(ctx, tx, c, item)
		if err != nil {
			e.logger.Warn("stopped task item cleanup remains incomplete", "task", taskID, "item", item.ID, "error", err)
			continue
		}
		if retires {
			selected[taskID] = true
		}
	}
	var candidates []domain.TaskID
	for _, taskID := range taskIDs {
		if selected[taskID] {
			candidates = append(candidates, taskID)
		}
	}
	return candidates, nil
}
