package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func commitReservedIntent(
	ctx context.Context,
	tx *store.InternalTx,
	key, kind string,
	payload []byte,
	claim *Reservation,
) (prior []byte, recorded bool, err error) {
	if kind == IntentKindPublication {
		var marker struct {
			ProducingInvocationID domain.InvocationID `json:"producing_invocation_id"`
		}
		if err := json.Unmarshal(payload, &marker); err == nil &&
			marker.ProducingInvocationID != "" {
			settling, err := DecodeIntent(payload)
			if err != nil {
				return nil, false, fmt.Errorf("decode execution publication intent %q: %w", key, err)
			}
			if claim == nil || settling.ReservationRunID != claim.RunID {
				return nil, false, fmt.Errorf(
					"execution publication intent %q has no matching reservation owner: %w",
					key, ErrInvocationReserved,
				)
			}
			if _, err := validateExecutionReservation(
				ctx, tx, key, claim, settling.ProducingInvocationID,
			); err != nil {
				return nil, false, err
			}
		}
	}
	entry, inserted, err := tx.EnqueueOutbox(ctx, key, kind, payload)
	if err != nil {
		return nil, false, err
	}
	if entry.IdempotencyKey != key {
		return nil, false, fmt.Errorf("key %q read back key %q", key, entry.IdempotencyKey)
	}
	if entry.Quarantined() {
		return nil, false, fmt.Errorf("intent %q is quarantined: %w", key, ErrUnauthorizedPublication)
	}
	switch {
	case entry.Kind == kind:
		if kind == IntentKindPublication {
			if _, err := DecodeStoredIntent(entry); err != nil {
				return nil, false, fmt.Errorf("authenticate publication intent %q: %w", key, err)
			}
			if inserted {
				if err := bindIdentityBranch(ctx, tx, payload); err != nil {
					return nil, false, err
				}
			}
		}
		return entry.Payload, inserted, nil
	case entry.Kind == IntentKindReservation && kind == IntentKindPublication:
		if err := bindIdentityBranch(ctx, tx, payload); err != nil {
			return nil, false, err
		}
		return promoteReservedIntent(ctx, tx, key, payload, entry, claim)
	}
	return nil, false, fmt.Errorf("key %q holds kind %q", entry.IdempotencyKey, entry.Kind)
}

func bindIdentityBranch(ctx context.Context, tx *store.InternalTx, payload []byte) error {
	intent, err := DecodeIntent(payload)
	if err != nil {
		return err
	}
	for _, list := range []func(context.Context, string) ([]store.QueueEntry, error){
		tx.ListPendingOutbox, tx.ListDispatchedOutbox, tx.ListQuarantinedOutbox,
	} {
		entries, err := list(ctx, IntentKindPublication)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			prior, err := DecodeStoredIntent(entry)
			if err != nil {
				if entry.Quarantined() {
					continue
				}
				return err
			}
			if prior.Identity == intent.Identity &&
				publicationrecord.ExpectedBranch(prior) != publicationrecord.ExpectedBranch(intent) {
				return fmt.Errorf("identity %s is bound to branch %q, cannot publish branch %q: %w",
					intent.Identity, publicationrecord.ExpectedBranch(prior), publicationrecord.ExpectedBranch(intent), ErrPublicationConflict)
			}
		}
	}
	return nil
}

func promoteReservedIntent(
	ctx context.Context,
	tx *store.InternalTx,
	key string,
	payload []byte,
	entry store.QueueEntry,
	claim *Reservation,
) (prior []byte, recorded bool, err error) {
	held, err := DecodeReservation(entry.Payload)
	if err != nil {
		return nil, false, fmt.Errorf("reserved intent %q: %w", key, err)
	}
	if claim == nil || !held.Same(*claim) {
		return nil, false, fmt.Errorf(
			"publication invocation %q is reserved by run %q: %w",
			key, held.RunID, ErrInvocationReserved,
		)
	}
	claimKey, err := claim.Key()
	if err != nil {
		return nil, false, err
	}
	if claimKey != key {
		return nil, false, fmt.Errorf(
			"reservation claim for %q presented at %q", claimKey, key)
	}
	settling, err := DecodeIntent(payload)
	if err != nil {
		return nil, false, fmt.Errorf("settle reserved intent %q: %w", key, err)
	}
	if settling.InvocationID != claim.InvocationID {
		return nil, false, fmt.Errorf(
			"settling intent at %q names invocation %q: %w",
			key, settling.InvocationID, domain.ErrParentKeyMismatch,
		)
	}
	settled, promoted, err := tx.PromoteOutbox(
		ctx, key, IntentKindReservation, IntentKindPublication, entry.Payload, payload,
	)
	if err != nil {
		return nil, false, fmt.Errorf("settle reserved intent %q: %w", key, err)
	}
	if _, err := DecodeStoredIntent(settled); err != nil {
		return nil, false, fmt.Errorf("authenticate settled publication intent %q: %w", key, err)
	}
	if !promoted {
		if settled.Kind != IntentKindPublication || !bytes.Equal(settled.Payload, payload) {
			return nil, false, fmt.Errorf(
				"reserved intent %q settled as kind %q: %w",
				key, settled.Kind, ErrPublicationConflict,
			)
		}
		return settled.Payload, false, nil
	}
	return settled.Payload, true, nil
}

func isPublicationRefusal(err error) bool {
	return errors.Is(err, ErrUnauthorizedPublication) || errors.Is(err, ErrInvocationReserved)
}
