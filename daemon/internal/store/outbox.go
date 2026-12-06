package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type QueueEntry struct {
	ID             int64
	IdempotencyKey string
	Kind           string
	Payload        []byte
	PayloadVersion int
	PayloadDigest  string
	Status         string
	CreatedAt      time.Time
}

func (e QueueEntry) Dispatched() bool {
	return e.Status == outboxStatusDispatched
}

func (e QueueEntry) Quarantined() bool {
	return e.Status == outboxStatusQuarantined
}

func (e QueueEntry) Settled() bool {
	return e.Status == inboxStatusSettled
}

func (e QueueEntry) validStatus() bool {
	return e.Status == outboxStatusPending ||
		e.Status == outboxStatusDispatching ||
		e.Status == outboxStatusDispatched ||
		e.Status == outboxStatusQuarantined
}

const (
	outboxStatusPending     = "pending"
	outboxStatusDispatching = "dispatching"
	outboxStatusDispatched  = "dispatched"
	outboxStatusQuarantined = "quarantined"
)

const inboxStatusSettled = "settled"

func (e QueueEntry) validInboxStatus() bool {
	return e.Status == outboxStatusPending || e.Status == inboxStatusSettled
}

const (
	enqueueOutboxSQL = `
INSERT INTO outbox (idempotency_key, kind, payload, payload_version, payload_digest, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (idempotency_key) DO NOTHING`
	enqueueDispatchedOutboxSQL = `
INSERT INTO outbox (idempotency_key, kind, payload, payload_version, payload_digest, status, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (idempotency_key) DO NOTHING`
	selectOutboxSQL = `
SELECT id, idempotency_key, kind, payload, payload_version, payload_digest, status, created_at
FROM outbox WHERE idempotency_key = ?`
	listOutboxByStatusSQL = `
SELECT id, idempotency_key, kind, payload, payload_version, payload_digest, status, created_at
FROM outbox WHERE kind = ? AND status = ? ORDER BY id`
	listPendingOutboxSQL = `
SELECT id, idempotency_key, kind, payload, payload_version, payload_digest, status, created_at
FROM outbox WHERE kind = ? AND status IN (?, ?) ORDER BY id`
	markOutboxDispatchedSQL = `
	UPDATE outbox SET status = ?
WHERE idempotency_key = ? AND status IN (?, ?)`
	markOutboxDispatchingSQL = `
	UPDATE outbox SET status = ?
WHERE idempotency_key = ? AND status = ?`
	releaseOutboxDispatchSQL = `
UPDATE outbox SET status = ? WHERE idempotency_key = ? AND status = ?`
	promoteOutboxSQL = `
UPDATE outbox SET kind = ?, payload = ?, payload_version = ?, payload_digest = ?
WHERE idempotency_key = ? AND kind = ? AND payload = ? AND status = ?`

	recordInboxSQL = `
INSERT INTO inbox (idempotency_key, kind, payload, created_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (idempotency_key) DO NOTHING`
	selectInboxSQL = `
SELECT id, idempotency_key, kind, payload, status, created_at
FROM inbox WHERE idempotency_key = ?`
	settleInboxSQL = `
UPDATE inbox SET status = ?
WHERE idempotency_key = ? AND kind = ? AND payload = ? AND status = ?`
)

func (tx *InternalTx) EnqueueOutbox(ctx context.Context, key, kind string, payload []byte) (QueueEntry, bool, error) {
	entry, inserted, err := tx.recordOutbox(ctx, key, kind, payload)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("enqueue outbox %q: %w", key, err)
	}
	return entry, inserted, nil
}

func (tx *WriteTx) RecordDispatchedOutbox(
	ctx context.Context, key, kind string, payload []byte,
) (QueueEntry, bool, error) {
	if key == "" {
		return QueueEntry{}, false, errors.New("record dispatched outbox: empty idempotency key")
	}
	if kind == "" {
		return QueueEntry{}, false, errors.New("record dispatched outbox: empty kind")
	}
	if payload == nil {
		payload = []byte{}
	}
	version := outboxPayloadVersion(kind, payload)
	digest := contentaddr.Sum(payload)
	createdAt := formatTime(time.Now())
	res, err := tx.tx.ExecContext(ctx, enqueueDispatchedOutboxSQL,
		key, kind, payload, version, digest, outboxStatusDispatched, createdAt)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("record dispatched outbox %q: %w", key, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("record dispatched outbox %q: %w", key, err)
	}
	entry, err := tx.GetOutbox(ctx, key)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("record dispatched outbox %q: %w", key, err)
	}
	if entry.Status != outboxStatusDispatched {
		return QueueEntry{}, false, fmt.Errorf(
			"record dispatched outbox %q found status %q: %w",
			key, entry.Status, ErrImmutableConflict)
	}
	return entry, affected > 0, nil
}

func (tx *ReadTx) ListPendingOutbox(ctx context.Context, kind string) ([]QueueEntry, error) {
	return tx.listPendingOutbox(ctx, kind)
}

func (tx *ReadTx) listPendingOutbox(ctx context.Context, kind string) ([]QueueEntry, error) {
	if kind == "" {
		return nil, errors.New("list outbox: empty kind")
	}
	return tx.listOutboxQuery(ctx, listPendingOutboxSQL, kind, "pending or dispatching",
		kind, outboxStatusPending, outboxStatusDispatching)
}

func (tx *ReadTx) ListDispatchedOutbox(ctx context.Context, kind string) ([]QueueEntry, error) {
	return tx.listOutboxByStatus(ctx, kind, outboxStatusDispatched)
}

func (tx *ReadTx) ListQuarantinedOutbox(ctx context.Context, kind string) ([]QueueEntry, error) {
	return tx.listOutboxByStatus(ctx, kind, outboxStatusQuarantined)
}

func (tx *ReadTx) listOutboxByStatus(
	ctx context.Context,
	kind, status string,
) ([]QueueEntry, error) {
	if kind == "" {
		return nil, errors.New("list outbox: empty kind")
	}
	return tx.listOutboxQuery(ctx, listOutboxByStatusSQL, kind, status, kind, status)
}

func (tx *ReadTx) listOutboxQuery(ctx context.Context, query, kind, status string, args ...any) ([]QueueEntry, error) {
	rows, err := tx.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list outbox %q status %q: %w", kind, status, err)
	}
	defer func() { _ = rows.Close() }()
	var entries []QueueEntry
	for rows.Next() {
		var (
			entry  QueueEntry
			stored string
		)
		if err := rows.Scan(
			&entry.ID, &entry.IdempotencyKey, &entry.Kind, &entry.Payload,
			&entry.PayloadVersion, &entry.PayloadDigest, &entry.Status, &stored,
		); err != nil {
			return nil, fmt.Errorf("list outbox %q status %q: %w", kind, status, err)
		}
		entry.CreatedAt, err = parseTime(stored)
		if err != nil {
			return nil, fmt.Errorf("list outbox %q status %q: stored created_at invalid: %w", kind, status, err)
		}
		if err := validateOutboxPayload(entry); err != nil {
			return nil, fmt.Errorf("list outbox %q status %q: %w", kind, status, err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list outbox %q status %q: %w", kind, status, err)
	}
	return entries, nil
}

func (tx *ReadTx) GetOutbox(ctx context.Context, key string) (QueueEntry, error) {
	if key == "" {
		return QueueEntry{}, errors.New("get outbox: empty idempotency key")
	}
	var (
		entry  QueueEntry
		stored string
	)
	err := tx.tx.QueryRowContext(ctx, selectOutboxSQL, key).Scan(
		&entry.ID, &entry.IdempotencyKey, &entry.Kind, &entry.Payload,
		&entry.PayloadVersion, &entry.PayloadDigest, &entry.Status, &stored,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueEntry{}, fmt.Errorf("get outbox %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return QueueEntry{}, fmt.Errorf("get outbox %q: %w", key, err)
	}
	entry.CreatedAt, err = parseTime(stored)
	if err != nil {
		return QueueEntry{}, fmt.Errorf("get outbox %q: stored created_at invalid: %w", key, err)
	}
	if !entry.validStatus() {
		return QueueEntry{}, fmt.Errorf("get outbox %q: invalid status %q", key, entry.Status)
	}
	if err := validateOutboxPayload(entry); err != nil {
		return QueueEntry{}, fmt.Errorf("get outbox %q: %w", key, err)
	}
	return entry, nil
}

func (tx *ReadTx) GetInbox(ctx context.Context, key string) (QueueEntry, error) {
	if key == "" {
		return QueueEntry{}, errors.New("get inbox: empty idempotency key")
	}
	var (
		entry  QueueEntry
		stored string
	)
	err := tx.tx.QueryRowContext(ctx, selectInboxSQL, key).Scan(
		&entry.ID, &entry.IdempotencyKey, &entry.Kind, &entry.Payload,
		&entry.Status, &stored,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueEntry{}, fmt.Errorf("get inbox %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return QueueEntry{}, fmt.Errorf("get inbox %q: %w", key, err)
	}
	entry.CreatedAt, err = parseTime(stored)
	if err != nil {
		return QueueEntry{}, fmt.Errorf("get inbox %q: stored created_at invalid: %w", key, err)
	}
	return entry, nil
}

func (tx *InternalTx) MarkOutboxDispatched(ctx context.Context, key string) error {
	if key == "" {
		return errors.New("mark outbox dispatched: empty idempotency key")
	}
	if _, err := tx.tx.ExecContext(ctx, markOutboxDispatchedSQL,
		outboxStatusDispatched, key, outboxStatusPending, outboxStatusDispatching); err != nil {
		return fmt.Errorf("mark outbox dispatched %q: %w", key, err)
	}
	return nil
}

func (tx *InternalTx) MarkOutboxDispatching(ctx context.Context, key string) error {
	_, err := tx.TryMarkOutboxDispatching(ctx, key)
	return err
}

func (tx *InternalTx) TryMarkOutboxDispatching(ctx context.Context, key string) (bool, error) {
	if key == "" {
		return false, errors.New("mark outbox dispatching: empty idempotency key")
	}
	result, err := tx.tx.ExecContext(ctx, markOutboxDispatchingSQL,
		outboxStatusDispatching, key, outboxStatusPending)
	if err != nil {
		return false, fmt.Errorf("mark outbox dispatching %q: %w", key, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark outbox dispatching %q rows affected: %w", key, err)
	}
	return changed == 1, nil
}

func (tx *InternalTx) ReleaseOutboxDispatch(ctx context.Context, key string) error {
	if key == "" {
		return errors.New("release outbox dispatch: empty idempotency key")
	}
	if _, err := tx.tx.ExecContext(ctx, releaseOutboxDispatchSQL,
		outboxStatusPending, key, outboxStatusDispatching); err != nil {
		return fmt.Errorf("release outbox dispatch %q: %w", key, err)
	}
	return nil
}

func (tx *InternalTx) PromoteOutbox(
	ctx context.Context,
	key, fromKind, toKind string,
	expectPayload, payload []byte,
) (QueueEntry, bool, error) {
	if key == "" {
		return QueueEntry{}, false, errors.New("promote outbox: empty idempotency key")
	}
	if fromKind == "" || toKind == "" {
		return QueueEntry{}, false, fmt.Errorf("promote outbox %q: empty kind", key)
	}
	if fromKind == toKind {
		return QueueEntry{}, false, fmt.Errorf("promote outbox %q: kind %q is unchanged", key, toKind)
	}
	if expectPayload == nil {
		expectPayload = []byte{}
	}
	if payload == nil {
		payload = []byte{}
	}
	version := outboxPayloadVersion(toKind, payload)
	digest := contentaddr.Sum(payload)
	res, err := tx.tx.ExecContext(ctx, promoteOutboxSQL,
		toKind, payload, version, digest,
		key, fromKind, expectPayload, outboxStatusPending)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("promote outbox %q: %w", key, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("promote outbox %q: %w", key, err)
	}
	entry, err := tx.GetOutbox(ctx, key)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("promote outbox %q: %w", key, err)
	}
	if affected > 0 && (entry.Kind != toKind || !bytes.Equal(entry.Payload, payload) ||
		entry.Status != outboxStatusPending) {
		return QueueEntry{}, false, fmt.Errorf(
			"promote outbox %q: row holds kind %q after promotion", key, entry.Kind)
	}
	return entry, affected > 0, nil
}

func (tx *InternalTx) recordOutbox(
	ctx context.Context, key, kind string, payload []byte,
) (QueueEntry, bool, error) {
	if key == "" {
		return QueueEntry{}, false, errors.New("empty idempotency key")
	}
	if kind == "" {
		return QueueEntry{}, false, errors.New("empty kind")
	}
	if payload == nil {
		payload = []byte{}
	}
	version := outboxPayloadVersion(kind, payload)
	digest := contentaddr.Sum(payload)
	createdAt := formatTime(time.Now())
	res, err := tx.tx.ExecContext(
		ctx, enqueueOutboxSQL, key, kind, payload, version, digest, createdAt,
	)
	if err != nil {
		return QueueEntry{}, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return QueueEntry{}, false, err
	}
	entry, err := tx.GetOutbox(ctx, key)
	if err != nil {
		return QueueEntry{}, false, err
	}
	return entry, affected > 0, nil
}

func outboxPayloadVersion(kind string, payload []byte) int {
	if kind == readyPublicationIntentKind {
		var envelope struct {
			FormatVersion int `json:"format_version"`
		}
		if json.Unmarshal(payload, &envelope) == nil && envelope.FormatVersion == 4 {
			return 4
		}
		return 3
	}
	return 1
}

func validateOutboxPayload(entry QueueEntry) error {
	valid := entry.PayloadVersion == 1
	if entry.Kind == readyPublicationIntentKind {
		valid = entry.PayloadVersion == 3 || entry.PayloadVersion == 4
	}
	if !valid {
		return fmt.Errorf("stored payload version %d is invalid", entry.PayloadVersion)
	}
	if !contentaddr.Valid(entry.PayloadDigest) {
		return fmt.Errorf("stored payload digest %q is invalid", entry.PayloadDigest)
	}
	if got := contentaddr.Sum(entry.Payload); got != entry.PayloadDigest {
		return fmt.Errorf(
			"stored payload digest %s, computed %s: %w",
			entry.PayloadDigest, got, domain.ErrParentKeyMismatch,
		)
	}
	return nil
}

func (tx *InternalTx) RecordInbox(ctx context.Context, key, kind string, payload []byte) (QueueEntry, bool, error) {
	entry, inserted, err := tx.record(ctx, recordInboxSQL, selectInboxSQL, key, kind, payload)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("record inbox %q: %w", key, err)
	}
	return entry, inserted, nil
}

func (tx *InternalTx) SettleInbox(ctx context.Context, key, kind string, payload []byte) error {
	if key == "" {
		return errors.New("settle inbox: empty idempotency key")
	}
	if kind == "" {
		return fmt.Errorf("settle inbox %q: empty kind", key)
	}
	if payload == nil {
		payload = []byte{}
	}
	res, err := tx.tx.ExecContext(ctx, settleInboxSQL,
		inboxStatusSettled, key, kind, payload, outboxStatusPending)
	if err != nil {
		return fmt.Errorf("settle inbox %q: %w", key, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("settle inbox %q: %w", key, err)
	}
	if affected > 0 {
		return nil
	}
	entry, err := tx.GetInbox(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("settle inbox %q: no row: %w", key, ErrImmutableConflict)
	}
	if err != nil {
		return fmt.Errorf("settle inbox %q: %w", key, err)
	}
	if !entry.Settled() || entry.Kind != kind || !bytes.Equal(entry.Payload, payload) {
		return fmt.Errorf("settle inbox %q: row (kind %q, status %q) is not the pending row with this kind and payload: %w",
			key, entry.Kind, entry.Status, ErrImmutableConflict)
	}
	return nil
}

func (tx *InternalTx) record(ctx context.Context, insertSQL, selectSQL, key, kind string, payload []byte) (QueueEntry, bool, error) {
	if key == "" {
		return QueueEntry{}, false, errors.New("empty idempotency key")
	}
	if kind == "" {
		return QueueEntry{}, false, errors.New("empty kind")
	}
	if payload == nil {
		payload = []byte{}
	}
	createdAt := formatTime(time.Now())
	res, err := tx.tx.ExecContext(ctx, insertSQL, key, kind, payload, createdAt)
	if err != nil {
		return QueueEntry{}, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return QueueEntry{}, false, err
	}

	var (
		entry  QueueEntry
		stored string
	)
	err = tx.tx.QueryRowContext(ctx, selectSQL, key).
		Scan(&entry.ID, &entry.IdempotencyKey, &entry.Kind, &entry.Payload, &entry.Status, &stored)
	if err != nil {
		return QueueEntry{}, false, err
	}
	entry.CreatedAt, err = parseTime(stored)
	if err != nil {
		return QueueEntry{}, false, fmt.Errorf("stored created_at invalid: %w", err)
	}
	if !entry.validInboxStatus() {
		return QueueEntry{}, false, fmt.Errorf("stored status %q is invalid", entry.Status)
	}
	return entry, affected > 0, nil
}
