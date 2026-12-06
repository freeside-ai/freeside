package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const KindProductionClosureWait = "production_publication_closure_wait"

const (
	productionClosureWaitVersion   = "freeside.production-closure-wait/v1"
	productionClosureWaitKeyPrefix = "production-closure-wait/"
)

type productionClosureWait struct {
	Version     string                    `json:"version"`
	TaskKey     string                    `json:"task_key"`
	ReadyItemID domain.ItemID             `json:"ready_item_id"`
	InstanceID  domain.ProposalInstanceID `json:"instance_id"`
}

func productionClosureWaitKey(taskKey string) string {
	return productionClosureWaitKeyPrefix + taskKey
}

func decodeProductionClosureWait(entry store.QueueEntry) (productionClosureWait, error) {
	var wait productionClosureWait
	if entry.Kind != KindProductionClosureWait {
		return wait, domain.ErrParentKeyMismatch
	}
	if err := json.Unmarshal(entry.Payload, &wait); err != nil {
		return wait, err
	}
	if wait.Version != productionClosureWaitVersion || wait.TaskKey == "" ||
		wait.ReadyItemID == "" || wait.InstanceID == "" ||
		entry.IdempotencyKey != productionClosureWaitKey(wait.TaskKey) {
		return wait, fmt.Errorf("closure wait %q: %w", entry.IdempotencyKey, domain.ErrParentKeyMismatch)
	}
	return wait, nil
}

func ProductionClosureWaitBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	if _, err := decodeProductionClosureWait(entry); err != nil {
		return nil, err
	}
	return nil, nil
}

func (w *productionPublicationWorkflow) closureHoldInstance(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
) (domain.ProposalInstanceID, bool, error) {
	if !authoredPublicationRecipe(task.Publication.Recipe) ||
		!parseSourceIssueClosureHumanGate(binding.resolvedPolicy) {
		return "", false, nil
	}
	key := productionClosureCheckpointKey(task.RunID, task.PublicationID)
	want := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
	}
	closure, found, err := w.loadClosureCheckpoint(ctx, key, want)
	if err != nil || !found || !closure.HasProposal {
		return "", false, err
	}
	var state closureWaitState
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		state, err = readClosureWaitState(ctx, tx, task.readyItemID(), closure.InstanceID)
		return err
	}); err != nil || state != closureWaitHeld {
		return "", false, err
	}
	return closure.InstanceID, true, nil
}

type closureWaitState int

const (
	closureWaitHeld closureWaitState = iota + 1
	closureWaitDecided
	closureWaitConcluded
)

func readClosureWaitState(
	ctx context.Context, tx *store.ReadTx, readyItemID domain.ItemID, instance domain.ProposalInstanceID,
) (closureWaitState, error) {
	ready, err := tx.GetAttentionItemRecord(ctx, readyItemID)
	if errors.Is(err, store.ErrNotFound) {
		return closureWaitConcluded, nil
	}
	if err != nil {
		return 0, err
	}
	if ready.Status != domain.StatusOpen {
		return closureWaitConcluded, nil
	}
	_, _, open, err := tx.OpenEffectItemForInstance(ctx, instance)
	if err != nil {
		return 0, err
	}
	if open {
		return closureWaitHeld, nil
	}
	return closureWaitDecided, nil
}

func (w *productionPublicationWorkflow) finishPublishedTask(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) error {
	taskKey := task.intentKey()
	instance, held, err := w.closureHoldInstance(ctx, task, binding)
	if err != nil {
		return err
	}
	if !held || task.reevaluation != nil || task.continuation != nil {
		return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			if err := tx.MarkOutboxDispatched(ctx, productionClosureWaitKey(taskKey)); err != nil {
				return err
			}
			return tx.MarkOutboxDispatched(ctx, taskKey)
		})
	}
	payload, err := json.Marshal(productionClosureWait{
		Version: productionClosureWaitVersion, TaskKey: taskKey,
		ReadyItemID: task.readyItemID(), InstanceID: instance,
	})
	if err != nil {
		return err
	}
	return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		entry, _, err := tx.EnqueueOutbox(ctx, productionClosureWaitKey(taskKey), KindProductionClosureWait, payload)
		if err != nil {
			return err
		}
		if entry.Kind != KindProductionClosureWait || !bytes.Equal(entry.Payload, payload) {
			return fmt.Errorf("closure wait %q disagrees with stored row: %w",
				entry.IdempotencyKey, domain.ErrImmutableTransition)
		}
		return tx.MarkOutboxDispatched(ctx, taskKey)
	})
}

func (w *productionPublicationWorkflow) retireClosureWaits(ctx context.Context, taskKeys []string) error {
	if len(taskKeys) == 0 {
		return nil
	}
	return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, taskKey := range taskKeys {
			if err := tx.MarkOutboxDispatched(ctx, productionClosureWaitKey(taskKey)); err != nil {
				return err
			}
		}
		return nil
	})
}

func releasedClosureWaitTasks(
	ctx context.Context, tx *store.ReadTx, pending []store.QueueEntry,
) (released []store.QueueEntry, concluded []string, err error) {
	waits, err := tx.ListPendingOutbox(ctx, KindProductionClosureWait)
	if err != nil {
		return nil, nil, err
	}
	listed := make(map[string]bool, len(pending))
	for _, entry := range pending {
		listed[entry.IdempotencyKey] = true
	}
	for _, entry := range waits {
		wait, err := decodeProductionClosureWait(entry)
		if err != nil {
			continue
		}
		state, err := readClosureWaitState(ctx, tx, wait.ReadyItemID, wait.InstanceID)
		if err != nil {
			return nil, nil, err
		}
		switch state {
		case closureWaitHeld:
			continue
		case closureWaitConcluded:
			concluded = append(concluded, wait.TaskKey)
			continue
		case closureWaitDecided:
		}
		if listed[wait.TaskKey] {
			continue
		}
		task, err := tx.GetOutbox(ctx, wait.TaskKey)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if task.Kind != KindProductionPublicationRequested {
			continue
		}
		listed[wait.TaskKey] = true
		released = append(released, task)
	}
	return released, concluded, nil
}
