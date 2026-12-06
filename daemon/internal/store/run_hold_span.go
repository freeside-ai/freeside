package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	selectEndingRunHoldsSQL = `SELECT run_id, reason, invocation_id,
			first_observed_at, last_observed_at
		FROM run_hold_observations WHERE `
	selectEndingRunHoldSQL         = selectEndingRunHoldsSQL + `run_id = ?`
	selectEndingRunHoldOfReasonSQL = selectEndingRunHoldsSQL + `run_id = ? AND reason = ?`
	selectEndingHoldsOfReasonSQL   = selectEndingRunHoldsSQL + `reason = ? ORDER BY run_id`
	insertRunHoldSpanSQL           = `INSERT INTO run_hold_spans
		(run_id, invocation_id, reason, first_observed_at, last_observed_at, cleared_at)
		VALUES (?, ?, ?, ?, ?, ?)`
	listRunHoldSpansSQL = `SELECT run_id, invocation_id, reason,
			first_observed_at, last_observed_at, cleared_at
		FROM run_hold_spans WHERE run_id = ? ORDER BY id`
	listOpenRunHoldSpanSQL = `SELECT run_id, invocation_id, reason,
			first_observed_at, last_observed_at, NULL
		FROM run_hold_observations WHERE run_id = ?`
	listAllRunHoldSpansSQL = `SELECT run_id, invocation_id, reason,
			first_observed_at, last_observed_at, cleared_at
		FROM run_hold_spans ORDER BY id`
	listAllOpenRunHoldSpansSQL = `SELECT run_id, invocation_id, reason,
			first_observed_at, last_observed_at, NULL
		FROM run_hold_observations ORDER BY run_id`
)

type endedRunHold struct {
	runID               domain.RunID
	reason, first, last string
	invocation          sql.NullString
}

func (tx *WriteTx) recordRunHoldSpan(
	ctx context.Context, ended endedRunHold, clearedAt time.Time,
) error {
	first, firstErr := parseTime(ended.first)
	last, lastErr := parseTime(ended.last)
	if firstErr != nil || lastErr != nil {
		return nil
	}
	clearedAt = clearedAt.UTC()
	if clearedAt.Before(last) {
		clearedAt = last
	}
	span := domain.RunHoldSpan{
		RunID:           ended.runID,
		Reason:          domain.RunHoldReason(ended.reason),
		FirstObservedAt: first,
		LastObservedAt:  last,
		ClearedAt:       &clearedAt,
	}
	if ended.invocation.Valid {
		id := domain.InvocationID(ended.invocation.String)
		span.InvocationID = &id
	}
	if span.Validate() != nil {
		return nil
	}
	if _, err := tx.tx.ExecContext(ctx, insertRunHoldSpanSQL,
		span.RunID, ended.invocation, span.Reason,
		formatTime(first), formatTime(last), formatTime(clearedAt)); err != nil {
		return fmt.Errorf("record run hold span %s: %w", ended.runID, err)
	}
	return nil
}

func (tx *WriteTx) recordEndedRunHolds(
	ctx context.Context, clearedAt time.Time, query string, args ...any,
) error {
	ended, err := queryAll(ctx, tx.tx, func(row scanner) (endedRunHold, error) {
		var h endedRunHold
		err := row.Scan(&h.runID, &h.reason, &h.invocation, &h.first, &h.last)
		return h, err
	}, query, args...)
	if err != nil {
		return fmt.Errorf("read ending run holds: %w", err)
	}
	for _, h := range ended {
		if err := tx.recordRunHoldSpan(ctx, h, clearedAt); err != nil {
			return err
		}
	}
	return nil
}

func (tx *ReadTx) ListRunHoldSpans(
	ctx context.Context, runID domain.RunID,
) ([]domain.RunHoldSpan, error) {
	if runID == "" {
		return nil, fmt.Errorf("list run hold spans: %w", domain.ErrEmptyID)
	}
	scan := func(row scanner) (domain.RunHoldSpan, error) {
		s, err := scanRunHoldSpan(row)
		if err != nil {
			return domain.RunHoldSpan{}, err
		}
		if s.RunID != runID {
			return domain.RunHoldSpan{}, fmt.Errorf("row names run %q: %w",
				s.RunID, domain.ErrParentKeyMismatch)
		}
		return s, nil
	}
	closed, err := queryAll(ctx, tx.tx, scan, listRunHoldSpansSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list run hold spans %s: %w", runID, err)
	}
	open, err := queryAll(ctx, tx.tx, scan, listOpenRunHoldSpanSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list run hold spans %s current hold: %w", runID, err)
	}
	return append(closed, open...), nil
}

func (tx *ReadTx) ListRunHoldSpansBetween(
	ctx context.Context, from, to time.Time,
) ([]domain.RunHoldSpan, error) {
	if !from.Before(to) {
		return nil, fmt.Errorf("list run hold spans between %s and %s: %w",
			formatTime(from), formatTime(to), domain.ErrTimestampOutOfOrder)
	}
	closed, err := queryAll(ctx, tx.tx, scanRunHoldSpan, listAllRunHoldSpansSQL)
	if err != nil {
		return nil, fmt.Errorf("list run hold spans: %w", err)
	}
	open, err := queryAll(ctx, tx.tx, scanRunHoldSpan, listAllOpenRunHoldSpansSQL)
	if err != nil {
		return nil, fmt.Errorf("list run hold spans current holds: %w", err)
	}
	var spans []domain.RunHoldSpan
	for _, s := range append(closed, open...) {
		if s.FirstObservedAt.Before(to) && (s.ClearedAt == nil || s.ClearedAt.After(from)) {
			spans = append(spans, s)
		}
	}
	slices.SortStableFunc(spans, func(a, b domain.RunHoldSpan) int {
		return cmp.Or(a.FirstObservedAt.Compare(b.FirstObservedAt), cmp.Compare(a.RunID, b.RunID))
	})
	return spans, nil
}

func scanRunHoldSpan(row scanner) (domain.RunHoldSpan, error) {
	var (
		run, reason, first, last string
		invocation, cleared      sql.NullString
	)
	if err := row.Scan(&run, &invocation, &reason, &first, &last, &cleared); err != nil {
		return domain.RunHoldSpan{}, err
	}
	s := domain.RunHoldSpan{RunID: domain.RunID(run), Reason: domain.RunHoldReason(reason)}
	var err error
	if s.FirstObservedAt, err = parseTime(first); err != nil {
		return domain.RunHoldSpan{}, fmt.Errorf("run hold span %s first_observed_at: %w", run, err)
	}
	if s.LastObservedAt, err = parseTime(last); err != nil {
		return domain.RunHoldSpan{}, fmt.Errorf("run hold span %s last_observed_at: %w", run, err)
	}
	if cleared.Valid {
		at, err := parseTime(cleared.String)
		if err != nil {
			return domain.RunHoldSpan{}, fmt.Errorf("run hold span %s cleared_at: %w", run, err)
		}
		s.ClearedAt = &at
	}
	if invocation.Valid {
		id := domain.InvocationID(invocation.String)
		s.InvocationID = &id
	}
	if err := s.Validate(); err != nil {
		return domain.RunHoldSpan{}, err
	}
	return s, nil
}
