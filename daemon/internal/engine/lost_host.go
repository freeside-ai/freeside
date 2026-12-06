package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type pendingIntents struct {
	agent, production, specification, discussion, remediation, feedback []store.QueueEntry
}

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

func (e *Engine) lostHostAdmission(
	ctx context.Context, invocationID domain.InvocationID,
) (*domain.ExecutionAdmission, error) {
	var lost *domain.ExecutionAdmission
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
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
