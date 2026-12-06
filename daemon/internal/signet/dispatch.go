package signet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errInvocationIntentCorrupt = errors.New("outbox intent payload disagrees with its idempotency key")

func (s *Service) DispatchPendingInvocations(ctx context.Context, driver exec.StageDriver) (int, error) {
	var pending []store.QueueEntry
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		entries, err := tx.ListPendingOutbox(ctx, kindAgentInvocationRequested)
		if err != nil {
			return err
		}
		pending = entries
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("dispatch invocations: %w", err)
	}

	dispatched := 0
	for _, entry := range pending {
		request, err := decodeBoundInvocationRequest(entry)
		if err != nil {
			return dispatched, fmt.Errorf("dispatch invocations: intent %q payload: %w", entry.IdempotencyKey, err)
		}
		if err := driver.Start(ctx, request.InvocationID, exec.StartSpec{}); err != nil && !errors.Is(err, exec.ErrDuplicateStart) {
			return dispatched, fmt.Errorf("dispatch invocations: start %q: %w", request.InvocationID, err)
		}
		err = s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.MarkOutboxDispatched(ctx, entry.IdempotencyKey)
		})
		if err != nil {
			return dispatched, fmt.Errorf("dispatch invocations: mark %q: %w", entry.IdempotencyKey, err)
		}
		dispatched++
	}
	return dispatched, nil
}

func AgentInvocationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	if _, err := decodeBoundInvocationRequest(entry); err != nil {
		return nil, err
	}
	return nil, nil
}

func decodeBoundInvocationRequest(entry store.QueueEntry) (invocationRequest, error) {
	var request invocationRequest
	if err := json.Unmarshal(entry.Payload, &request); err != nil {
		return invocationRequest{}, err
	}
	if entry.Kind != AgentInvocationRequestedKind ||
		request.InvocationID == "" ||
		string(request.InvocationID) != entry.IdempotencyKey {
		return invocationRequest{}, fmt.Errorf(
			"intent %q payload names invocation %q: %w",
			entry.IdempotencyKey, request.InvocationID, errInvocationIntentCorrupt)
	}
	return request, nil
}
