package signet

import (
	"context"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type deletedTasks map[domain.TaskID]bool

func loadDeletedTasks(ctx context.Context, tx *store.ReadTx) (deletedTasks, error) {
	return tx.DeletedTaskIDs(ctx)
}

func (d deletedTasks) ownItem(ctx context.Context, tx *store.ReadTx, item domain.AttentionItem) (bool, error) {
	if len(d) == 0 {
		return false, nil
	}
	taskID, err := tx.AttentionItemTask(ctx, item)
	return d[taskID], err
}

func (d deletedTasks) ownSchedule(ctx context.Context, tx *store.ReadTx, schedule domain.Schedule) (bool, error) {
	if len(d) == 0 {
		return false, nil
	}
	taskID, err := tx.ScheduleTask(ctx, schedule)
	return d[taskID], err
}

func (d deletedTasks) visibleRuns(runs []store.Snapshotted[domain.Run]) []store.Snapshotted[domain.Run] {
	return slices.DeleteFunc(runs, func(run store.Snapshotted[domain.Run]) bool { return d[run.Value.TaskID] })
}

func (d deletedTasks) visibleItems(
	ctx context.Context, tx *store.ReadTx, items []store.Snapshotted[domain.AttentionItem],
) (visible []store.Snapshotted[domain.AttentionItem], hidden []domain.AttentionItem, err error) {
	visible = make([]store.Snapshotted[domain.AttentionItem], 0, len(items))
	for _, item := range items {
		owned, err := d.ownItem(ctx, tx, item.Value)
		if err != nil {
			return nil, nil, err
		}
		if owned {
			hidden = append(hidden, item.Value)
			continue
		}
		visible = append(visible, item)
	}
	return visible, hidden, nil
}

func (d deletedTasks) visibleSchedules(
	ctx context.Context, tx *store.ReadTx, schedules []store.Snapshotted[domain.Schedule],
) ([]store.Snapshotted[domain.Schedule], error) {
	visible := make([]store.Snapshotted[domain.Schedule], 0, len(schedules))
	for _, schedule := range schedules {
		owned, err := d.ownSchedule(ctx, tx, schedule.Value)
		if err != nil {
			return nil, err
		}
		if !owned {
			visible = append(visible, schedule)
		}
	}
	return visible, nil
}

func requireVisibleTask(ctx context.Context, tx *store.ReadTx, id domain.TaskID) error {
	deleted, err := tx.TaskDeleted(ctx, id)
	if err != nil {
		return err
	}
	if deleted {
		return fmt.Errorf("task %q is deleted: %w", id, store.ErrNotFound)
	}
	return nil
}

func visibleTask(ctx context.Context, tx *store.ReadTx, id domain.TaskID) (domain.Task, error) {
	if err := requireVisibleTask(ctx, tx, id); err != nil {
		return domain.Task{}, err
	}
	return tx.GetTask(ctx, id)
}

func visibleRun(ctx context.Context, tx *store.ReadTx, id domain.RunID) (domain.Run, error) {
	run, err := tx.GetRun(ctx, id)
	if err != nil {
		return domain.Run{}, err
	}
	return run, requireVisibleTask(ctx, tx, run.TaskID)
}

func visibleRunSnapshot(ctx context.Context, tx *store.ReadTx, id domain.RunID) (store.Snapshotted[domain.Run], error) {
	run, err := tx.GetRunSnapshot(ctx, id)
	if err != nil {
		return store.Snapshotted[domain.Run]{}, err
	}
	return run, requireVisibleTask(ctx, tx, run.Value.TaskID)
}

func visibleItem(
	ctx context.Context, tx *store.ReadTx, id domain.ItemID,
) (domain.AttentionItem, store.Snapshot, error) {
	item, snapshot, err := tx.GetAttentionItemSnapshot(ctx, id)
	if err != nil {
		return domain.AttentionItem{}, store.Snapshot{}, err
	}
	taskID, err := tx.AttentionItemTask(ctx, item)
	if err != nil {
		return domain.AttentionItem{}, store.Snapshot{}, err
	}
	return item, snapshot, requireVisibleTask(ctx, tx, taskID)
}

func requireVisibleConversation(ctx context.Context, tx *store.ReadTx, id domain.ConversationID) error {
	deleted, err := loadDeletedTasks(ctx, tx)
	if err != nil || len(deleted) == 0 {
		return err
	}
	items, err := tx.ListConversationItems(ctx, id)
	if err != nil {
		return err
	}
	for _, item := range items {
		owned, err := deleted.ownItem(ctx, tx, item)
		if err != nil {
			return err
		}
		if owned {
			return fmt.Errorf("conversation %q belongs to a deleted task: %w", id, store.ErrNotFound)
		}
	}
	return nil
}
