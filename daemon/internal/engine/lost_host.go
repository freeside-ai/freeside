package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// pendingIntents is every pending dispatch intent, by lane.
type pendingIntents struct {
	agent, production, specification, discussion, remediation, feedback []store.QueueEntry
}

// splitLostHostIntents parts the intents whose recorded attempt is on a host
// the operator declared lost from the rest. It reads no admission while no
// host is lost. An intent's key is its invocation. Such a host can't stop
// being lost or be removed before the attempt ends, so dispatching one never
// starts it.
func splitLostHostIntents(
	ctx context.Context, tx *store.ReadTx, pending pendingIntents,
) (rest, lost pendingIntents, _ error) {
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return rest, lost, err
	}
	on := map[domain.ExecutionHostID]bool{}
	for _, host := range hosts {
		if host.Carries(domain.ExecutionHostLost) {
			on[host.ID] = true
		}
	}
	if len(on) == 0 {
		return pending, lost, nil
	}
	for _, lane := range []struct {
		pending    []store.QueueEntry
		rest, lost *[]store.QueueEntry
	}{
		{pending.agent, &rest.agent, &lost.agent},
		{pending.production, &rest.production, &lost.production},
		{pending.specification, &rest.specification, &lost.specification},
		{pending.discussion, &rest.discussion, &lost.discussion},
		{pending.remediation, &rest.remediation, &lost.remediation},
		{pending.feedback, &rest.feedback, &lost.feedback},
	} {
		for _, entry := range lane.pending {
			admission, err := tx.GetExecutionAdmissionRecord(ctx, domain.InvocationID(entry.IdempotencyKey))
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return pendingIntents{}, pendingIntents{}, err
			}
			if err == nil && on[admission.Host()] {
				*lane.lost = append(*lane.lost, entry)
			} else {
				*lane.rest = append(*lane.rest, entry)
			}
		}
	}
	return rest, lost, nil
}

// lostHostAdmission returns the stored admission of a recorded attempt whose
// host the operator declared lost, and nil for every other attempt. It is
// the authenticated record, without current policy, which such an attempt
// never meets: its start is refused for good, never launched.
func (e *Engine) lostHostAdmission(
	ctx context.Context, invocationID domain.InvocationID,
) (*domain.ExecutionAdmission, error) {
	var lost *domain.ExecutionAdmission
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
		// An attempt with no admission is recordAttempt's to refuse.
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		host, err := tx.ExecutionHost(ctx, admission.Host())
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if host.Carries(domain.ExecutionHostLost) {
			lost = &admission
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read whether invocation %q's host is lost: %w", invocationID, err)
	}
	return lost, nil
}
