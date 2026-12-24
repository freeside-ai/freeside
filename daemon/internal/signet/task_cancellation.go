package signet

import (
	"context"
	"errors"
	"reflect"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type StopTaskPayload struct {
	TaskID            domain.TaskID    `json:"task_id"`
	ProjectID         domain.ProjectID `json:"project_id"`
	ExpectedSyncEpoch string           `json:"expected_sync_epoch"`
}

var ErrInvalidStopTaskPayload = errors.New("invalid stop_task payload")

type StaleTaskError struct {
	ReplacementTask TaskSnapshot `json:"replacement_task"`
	SyncEpoch       string       `json:"sync_epoch"`
}

func (*StaleTaskError) Error() string { return "task cancellation binding changed" }

func (s *Service) stopTask(ctx context.Context, in ClientCommand) (CommandResult, error) {
	request := domain.StopTaskRequest{CommandID: in.CommandID, DeviceID: in.DeviceID, TaskID: in.StopTask.TaskID, ProjectID: in.StopTask.ProjectID, ExpectedSyncEpoch: in.StopTask.ExpectedSyncEpoch, ExpectedEntityVersion: in.ExpectedEntityVersion}
	if request.Validate() != nil || !reflect.ValueOf(in.SubmitTask).IsZero() || !reflect.ValueOf(in.Payload).IsZero() || !reflect.ValueOf(in.CompleteTask).IsZero() || !reflect.ValueOf(in.DeleteTask).IsZero() {
		return CommandResult{}, ErrInvalidStopTaskPayload
	}
	var result CommandResult
	commit := func() error {
		return s.store.Write(ctx, func(tx *store.WriteTx) error {
			if err := gateActiveCommandSender(ctx, &tx.ReadTx, in.DeviceID, domain.CommandKindStopTask); err != nil {
				return err
			}
			if old, snap, err := tx.GetStopTaskReceipt(ctx, in.CommandID); err == nil {
				if old.StopTaskRequest != request {
					return store.ErrImmutableConflict
				}
				result = CommandResult{Stop: &old, Revision: snap.AsOfRevision}
				return errReplay
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			task, err := visibleTask(ctx, &tx.ReadTx, request.TaskID)
			if err != nil {
				return err
			}
			if task.ProjectID != request.ProjectID {
				return store.ErrNotFound
			}
			receipt, snap, err := tx.StopTask(ctx, request, s.now().UTC())
			if errors.Is(err, store.ErrCancellationBinding) {
				state, err := tx.ServerState(ctx)
				if err != nil {
					return err
				}
				snapshot, err := currentTaskSnapshot(ctx, &tx.ReadTx, state, task)
				if err != nil {
					return err
				}
				return &StaleTaskError{ReplacementTask: snapshot, SyncEpoch: state.SyncEpoch}
			}
			if err != nil {
				return err
			}
			result = CommandResult{Stop: &receipt, Revision: snap.AsOfRevision}
			return nil
		})
	}
	var err error
	if s.taskStopGuard != nil {
		err = s.taskStopGuard(ctx, request.TaskID, commit)
	} else {
		err = commit()
	}
	if err != nil && !errors.Is(err, errReplay) {
		return CommandResult{}, err
	}
	return result, nil
}

func currentTaskSnapshot(
	ctx context.Context, tx *store.ReadTx, state store.ServerState, task domain.Task,
) (TaskSnapshot, error) {
	ids, err := tx.TaskRunIDs(ctx, task.ID)
	if err != nil {
		return TaskSnapshot{}, err
	}
	taskRuns := make(map[domain.RunID]store.Snapshotted[domain.Run], len(ids))
	itemsByRun := make(map[domain.RunID][]store.Snapshotted[domain.AttentionItem], len(ids))
	runs := make(map[domain.RunID]Run, len(ids))
	loadedRuns := make(map[domain.RunID]loadedRun, len(ids))
	for _, id := range ids {
		run, err := tx.GetRunSnapshot(ctx, id)
		if err != nil {
			return TaskSnapshot{}, err
		}
		if err := validateSnapshot(state, run.Snapshot); err != nil {
			return TaskSnapshot{}, err
		}
		items, err := tx.ListAttentionItemsForRun(ctx, id)
		if err != nil {
			return TaskSnapshot{}, err
		}
		loaded, err := loadRun(ctx, tx, state, run, items, nil)
		if err != nil {
			return TaskSnapshot{}, err
		}
		projected, err := projectLoadedRunSnapshot(ctx, tx, state, loaded)
		if err != nil {
			return TaskSnapshot{}, err
		}
		taskRuns[id] = run
		itemsByRun[id] = items
		runs[id] = projected.Run
		loadedRuns[id] = loaded
	}
	return projectTaskSnapshot(ctx, tx, state, task, runs, taskTimelineContext{
		runsByID:   taskRuns,
		loadedRuns: loadedRuns,
		itemsByRun: itemsByRun,
	})
}
