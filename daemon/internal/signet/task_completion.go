package signet

import (
	"context"
	"errors"
	"reflect"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type CompleteTaskPayload struct {
	TaskID            domain.TaskID    `json:"task_id"`
	ProjectID         domain.ProjectID `json:"project_id"`
	ExpectedSyncEpoch string           `json:"expected_sync_epoch"`
}

var ErrInvalidCompleteTaskPayload = errors.New("invalid complete_task payload")

func (s *Service) completeTask(ctx context.Context, in ClientCommand) (CommandResult, error) {
	request := domain.CompleteTaskRequest{
		CommandID:             in.CommandID,
		DeviceID:              in.DeviceID,
		TaskID:                in.CompleteTask.TaskID,
		ProjectID:             in.CompleteTask.ProjectID,
		ExpectedSyncEpoch:     in.CompleteTask.ExpectedSyncEpoch,
		ExpectedEntityVersion: in.ExpectedEntityVersion,
	}
	if request.Validate() != nil || !reflect.ValueOf(in.SubmitTask).IsZero() || !reflect.ValueOf(in.Payload).IsZero() || !reflect.ValueOf(in.StopTask).IsZero() || !reflect.ValueOf(in.DeleteTask).IsZero() {
		return CommandResult{}, ErrInvalidCompleteTaskPayload
	}
	var result CommandResult
	commit := func() error {
		return s.store.Write(ctx, func(tx *store.WriteTx) error {
			if err := gateActiveCommandSender(ctx, &tx.ReadTx, in.DeviceID, domain.CommandKindCompleteTask); err != nil {
				return err
			}
			if old, snap, err := tx.GetCompleteTaskReceipt(ctx, in.CommandID); err == nil {
				if old.CompleteTaskRequest != request {
					return store.ErrImmutableConflict
				}
				result = CommandResult{Complete: &old, Revision: snap.AsOfRevision}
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
			receipt, snap, err := tx.CompleteTask(ctx, request, s.now().UTC())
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
			if receipt.Cancellation == nil && s.taskCompletionRetirement != nil {
				if err := s.taskCompletionRetirement(ctx, tx, request.TaskID); err != nil {
					return err
				}
			}
			result = CommandResult{Complete: &receipt, Revision: snap.AsOfRevision}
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
