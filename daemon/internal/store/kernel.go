package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrNotFound = errors.New("not found")

var errRowInconsistent = ErrRowInconsistent

var ErrRowInconsistent = errors.New("stored row body inconsistent with its key columns")

var ErrImmutableConflict = errors.New("immutable row already exists with different content")

var ErrProjectAuthorityMissing = errors.New("project authority binding missing")

var ErrClosureApprovalActorConflict = errors.New("closure approval already recorded by the other actor")

var ErrStaleWrite = errors.New("write is stale: stored state is newer")

var ErrStaleCommand = errors.New("command bindings no longer match the item")

var ErrActionNotOffered = errors.New("command action is not offered by the item")

type StaleCommandError struct {
	CommandID   string
	Replacement domain.AttentionItem
}

func (e *StaleCommandError) Error() string {
	return fmt.Sprintf("command %q is stale: item %q is at version %d",
		e.CommandID, e.Replacement.ID, e.Replacement.ItemVersion)
}

func (e *StaleCommandError) Is(target error) bool { return target == ErrStaleCommand }

var ErrClosedItem = errors.New("item is no longer open for decisions")

type ClosedItemError struct {
	CommandID string
	Item      domain.AttentionItem
}

func (e *ClosedItemError) Error() string {
	return fmt.Sprintf("command %q rejected: item %q is %s at version %d",
		e.CommandID, e.Item.ID, e.Item.Status, e.Item.ItemVersion)
}

func (e *ClosedItemError) Is(target error) bool { return target == ErrClosedItem }

type validator interface{ Validate() error }

func mapTransition(err error) error {
	switch {
	case errors.Is(err, domain.ErrImmutableTransition):
		return fmt.Errorf("%w: %w", ErrImmutableConflict, err)
	case errors.Is(err, domain.ErrStaleTransition):
		return fmt.Errorf("%w: %w", ErrStaleWrite, err)
	default:
		return err
	}
}

func encode(v validator) (string, error) {
	if err := v.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type storedRowCanonicalizer interface{ CanonicalizeStoredRow() }

func decode[T validator](body []byte) (T, error) {
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		return v, err
	}
	if c, ok := any(&v).(storedRowCanonicalizer); ok {
		c.CanonicalizeStoredRow()
	}
	if err := v.Validate(); err != nil {
		return v, fmt.Errorf("stored row invalid: %w", err)
	}
	return v, nil
}

type scanner interface{ Scan(dest ...any) error }

func queryAll[T any](ctx context.Context, tx *sql.Tx, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []T
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("row %d: %w", len(out)+1, err)
		}
		out = append(out, value)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return out, nil
}

func (tx *InternalTx) putImmutable(ctx context.Context, insertSQL string, insertArgs []any, selectBodySQL string, keyArgs []any, body string) error {
	_, err := tx.putImmutableInserted(ctx, insertSQL, insertArgs, selectBodySQL, keyArgs, body)
	return err
}

func (tx *InternalTx) putImmutableInserted(ctx context.Context, insertSQL string, insertArgs []any, selectBodySQL string, keyArgs []any, body string) (bool, error) {
	res, err := tx.tx.ExecContext(ctx, insertSQL, insertArgs...)
	if err != nil {
		return false, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if inserted > 0 {
		return true, nil
	}
	var existing string
	if err := tx.tx.QueryRowContext(ctx, selectBodySQL, keyArgs...).Scan(&existing); err != nil {
		return false, err
	}
	if existing != body {
		return false, ErrImmutableConflict
	}
	return false, nil
}

func (tx *InternalTx) existingBody(ctx context.Context, selectSQL string, keyArgs ...any) ([]byte, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, selectSQL, keyArgs...).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return body, nil
}

type Snapshot struct {
	EntityVersion int64
	AsOfRevision  int64
}

func notFoundOr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
