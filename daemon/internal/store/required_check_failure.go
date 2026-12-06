package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *WriteTx) RecordRequiredCheckFailure(
	ctx context.Context, failure domain.RequiredCheckFailure,
) (domain.Digest, error) {
	body, digest, err := failure.Encode()
	if err != nil {
		return "", err
	}
	entry, _, err := tx.EnqueueOutbox(ctx, failure.Key(), domain.RequiredCheckFailureKind, body)
	if err != nil {
		return "", err
	}
	if entry.Kind != domain.RequiredCheckFailureKind || !bytes.Equal(entry.Payload, body) {
		return "", fmt.Errorf("required check failure %s disagrees with its stored record: %w",
			failure.Key(), domain.ErrImmutableTransition)
	}
	if err := tx.MarkOutboxDispatched(ctx, failure.Key()); err != nil {
		return "", err
	}
	return digest, nil
}

func (tx *ReadTx) GetRequiredCheckFailure(
	ctx context.Context, run domain.RunID, digest domain.Digest,
) (domain.RequiredCheckFailure, error) {
	prefix := domain.RequiredCheckFailureKeyPrefix(run)
	entries, err := tx.listOutboxQuery(ctx, `SELECT id, idempotency_key, kind, payload,
		payload_version, payload_digest, status, created_at FROM outbox
		WHERE kind = ? AND status = ? AND payload_digest = ? AND substr(idempotency_key, 1, length(?)) = ? ORDER BY id`,
		domain.RequiredCheckFailureKind, outboxStatusDispatched,
		domain.RequiredCheckFailureKind, outboxStatusDispatched, string(digest), prefix, prefix)
	if err != nil {
		return domain.RequiredCheckFailure{}, err
	}
	if len(entries) != 1 {
		return domain.RequiredCheckFailure{}, fmt.Errorf("required check failure %s of run %s: %w",
			digest, run, errors.Join(ErrNotFound, domain.ErrParentKeyMismatch))
	}
	failure, err := domain.DecodeRequiredCheckFailure(entries[0].Payload)
	if err != nil || failure.RunID != run || failure.Key() != entries[0].IdempotencyKey {
		return domain.RequiredCheckFailure{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	return failure, nil
}
