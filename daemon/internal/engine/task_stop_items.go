package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const stoppedTaskItemReason = "This task was stopped."

var errStopItemRetirement = errors.New("retire stopped task items")

func stoppedTaskItems(
	ctx context.Context, tx *store.ReadTx, taskID domain.TaskID, logger *slog.Logger,
) (*domain.TaskCancellation, []domain.AttentionItem, error) {
	open, err := tx.OpenTaskItems(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	var stop *domain.TaskCancellation
	var selected []domain.AttentionItem
	for _, item := range open {
		ending, err := tx.StopEndingItem(ctx, item)
		if err != nil {
			logger.Warn("stopped task item cleanup remains incomplete", "task", taskID, "item", item.ID, "error", err)
			continue
		}
		if ending != nil && ending.Target.TaskID == taskID {
			stop = ending
			selected = append(selected, item)
		}
	}
	return stop, selected, nil
}

func RetireStoppedTaskItems(ctx context.Context, tx *store.WriteTx, taskID domain.TaskID) ([]domain.ItemID, error) {
	c, items, err := stoppedTaskItems(ctx, &tx.ReadTx, taskID, slog.New(slog.DiscardHandler))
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
		reason := stoppedTaskItemReason
		if c.ClosedPRMerged != nil {
			reason = "The published pull request closed and the task stopped."
		}
		expired, err := item.ConcludeByDaemon(domain.ConcludedByExpiry, at, reason, nil)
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
	taskIDs, err := tx.ListOpenAttentionItemTaskIDs(ctx, domain.AllAttentionTypes)
	if err != nil {
		return nil, err
	}
	for _, kind := range []domain.AttentionType{domain.AttentionEffectProposal, domain.AttentionTaskProposal} {
		proposals, err := tx.ListOpenAttentionItems(ctx, kind)
		if err != nil {
			e.logger.Warn("stopped task item cleanup remains incomplete", "error", err)
			return nil, nil
		}
		for _, item := range proposals {
			taskID, err := tx.AttentionItemTask(ctx, item)
			if err != nil {
				e.logger.Warn("stopped task item cleanup remains incomplete", "item", item.ID, "error", err)
				continue
			}
			if taskID != "" {
				taskIDs = append(taskIDs, taskID)
			}
		}
	}
	slices.Sort(taskIDs)
	var candidates []domain.TaskID
	for _, taskID := range slices.Compact(taskIDs) {
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			e.logger.Warn("stopped task item cleanup remains incomplete", "task", taskID, "error", err)
			continue
		}
		if !task.HasConfirmedRunStop() {
			continue
		}
		_, items, err := stoppedTaskItems(ctx, tx, taskID, e.logger)
		if err != nil {
			e.logger.Warn("stopped task item cleanup remains incomplete", "task", taskID, "error", err)
			continue
		}
		if len(items) != 0 {
			candidates = append(candidates, taskID)
		}
	}
	return candidates, nil
}
