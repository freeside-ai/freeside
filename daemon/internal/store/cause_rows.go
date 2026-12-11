package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	listFailureCauseRowsSQL = `
SELECT o.invocation_id, o.cause, a.run_id, o.recorded_at
FROM execution_outcomes o
JOIN execution_admissions a ON a.invocation_id = o.invocation_id
JOIN runs r ON r.id = a.run_id
WHERE o.status = 'failed' AND (? = '' OR r.project_id = ?)
ORDER BY o.invocation_id`
	listTerminalRowsSQL = `
SELECT CAST(m.id AS TEXT), COALESCE(m.terminal, ''), m.run_id, m.recorded_at
FROM run_milestones m
LEFT JOIN runs r ON r.id = m.run_id
WHERE m.kind = 'terminal_recorded' AND (? = '' OR r.project_id = ?)
ORDER BY m.id`
	listPublicationBlockedRowsSQL = `
SELECT CAST(m.id AS TEXT), COALESCE(m.reason, ''), m.run_id, m.recorded_at
FROM run_milestones m
LEFT JOIN runs r ON r.id = m.run_id
WHERE m.kind = 'publication_blocked' AND (? = '' OR r.project_id = ?)
ORDER BY m.id`
	listReviewFailureRowsSQL = `
SELECT f.invocation_id, f.failure_class, f.run_id, f.observed_at
FROM review_failures f
JOIN runs r ON r.id = f.run_id
WHERE (? = '' OR r.project_id = ?)
ORDER BY f.invocation_id`
	listAttentionConclusionRowsSQL = `
SELECT id, subject_run_id, body
FROM attention_items
WHERE (? = '' OR project_id = ?)
ORDER BY id`
	listClosedHoldRowsSQL = `
SELECT CAST(s.id AS TEXT), s.reason, s.run_id, s.first_observed_at, s.cleared_at
FROM run_hold_spans s
LEFT JOIN runs r ON r.id = s.run_id
WHERE (? = '' OR r.project_id = ?)
ORDER BY s.id`
	listOpenHoldRowsSQL = `
SELECT h.run_id, h.reason, h.run_id, h.first_observed_at, NULL
FROM run_hold_observations h
LEFT JOIN runs r ON r.id = h.run_id
WHERE (? = '' OR r.project_id = ?)
ORDER BY h.run_id`
	holdHistoryMigration        = 145
	selectHoldsRecordedSinceSQL = `SELECT applied_at FROM schema_migrations WHERE version = ?`
)

type CauseRow struct {
	Key   string
	Value string
	RunID domain.RunID
	At    time.Time
}

type HoldRow struct {
	Key    string
	Reason string
	RunID  domain.RunID
	Start  time.Time
	End    *time.Time
}

type SkippedCauseRow struct {
	Table string
	Key   string
	Error string
}

type CauseRows struct {
	FailureCauses        []CauseRow
	Terminals            []CauseRow
	PublicationBlocks    []CauseRow
	ReviewFailures       []CauseRow
	AttentionConclusions []CauseRow
	Holds                []HoldRow
	HoldsRecordedSince   time.Time
	Skipped              []SkippedCauseRow
}

func (s *Store) ReadCauseRows(ctx context.Context, project domain.ProjectID) (CauseRows, error) {
	tx, finish, err := s.begin(ctx, TxKindDirectRead, &sql.TxOptions{ReadOnly: true}, 0)
	if err != nil {
		return CauseRows{}, fmt.Errorf("begin cause read: %w", err)
	}
	committed := false
	defer func() { finish(committed) }()
	defer func() { _ = tx.Rollback() }()

	var rows CauseRows
	for _, source := range []struct {
		table, column, query string
		into                 *[]CauseRow
	}{
		{"execution_outcomes", "recorded_at", listFailureCauseRowsSQL, &rows.FailureCauses},
		{"run_milestones", "recorded_at", listTerminalRowsSQL, &rows.Terminals},
		{"run_milestones", "recorded_at", listPublicationBlockedRowsSQL, &rows.PublicationBlocks},
		{"review_failures", "observed_at", listReviewFailureRowsSQL, &rows.ReviewFailures},
	} {
		raw, err := queryAll(ctx, tx, scanRawCauseRow, source.query, project, project)
		if err != nil {
			return CauseRows{}, fmt.Errorf("read %s causes: %w", source.table, err)
		}
		for _, r := range raw {
			row, err := r.decode(source.column)
			if err != nil {
				rows.Skipped = append(rows.Skipped, SkippedCauseRow{Table: source.table, Key: r.key, Error: err.Error()})
				continue
			}
			*source.into = append(*source.into, row)
		}
	}

	items, err := queryAll(ctx, tx, scanRawAttentionConclusion, listAttentionConclusionRowsSQL, project, project)
	if err != nil {
		return CauseRows{}, fmt.Errorf("read attention_items causes: %w", err)
	}
	for _, item := range items {
		row, concluded, err := item.decode()
		switch {
		case err != nil:
			rows.Skipped = append(rows.Skipped, SkippedCauseRow{Table: "attention_items", Key: item.id, Error: err.Error()})
		case concluded:
			rows.AttentionConclusions = append(rows.AttentionConclusions, row)
		}
	}

	for _, source := range []struct{ table, query string }{
		{"run_hold_spans", listClosedHoldRowsSQL},
		{"run_hold_observations", listOpenHoldRowsSQL},
	} {
		raw, err := queryAll(ctx, tx, scanRawHoldRow, source.query, project, project)
		if err != nil {
			return CauseRows{}, fmt.Errorf("read %s holds: %w", source.table, err)
		}
		for _, r := range raw {
			row, err := r.decode()
			if err != nil {
				rows.Skipped = append(rows.Skipped, SkippedCauseRow{Table: source.table, Key: r.key, Error: err.Error()})
				continue
			}
			rows.Holds = append(rows.Holds, row)
		}
	}

	if rows.HoldsRecordedSince, err = holdsRecordedSince(ctx, tx); err != nil {
		return CauseRows{}, err
	}

	if err := tx.Commit(); err != nil {
		return CauseRows{}, fmt.Errorf("commit cause read: %w", err)
	}
	committed = true
	return rows, nil
}

func (tx *ReadTx) HoldsRecordedSince(ctx context.Context) (time.Time, error) {
	return holdsRecordedSince(ctx, tx.tx)
}

func holdsRecordedSince(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var appliedAt string
	if err := tx.QueryRowContext(ctx, selectHoldsRecordedSinceSQL, holdHistoryMigration).Scan(&appliedAt); err != nil {
		return time.Time{}, fmt.Errorf("read hold history start (migration %04d): %w", holdHistoryMigration, err)
	}
	at, err := parseTime(appliedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("read hold history start (migration %04d): applied_at: %w", holdHistoryMigration, err)
	}
	return at, nil
}

type rawCauseRow struct {
	key, value, runID, at string
}

func scanRawCauseRow(row scanner) (rawCauseRow, error) {
	var r rawCauseRow
	err := row.Scan(&r.key, &r.value, &r.runID, &r.at)
	return r, err
}

func (r rawCauseRow) decode(timeColumn string) (CauseRow, error) {
	if r.value == "" {
		return CauseRow{}, errors.New("empty cause")
	}
	at, err := parseTime(r.at)
	if err != nil {
		return CauseRow{}, fmt.Errorf("%s: %w", timeColumn, err)
	}
	return CauseRow{Key: r.key, Value: r.value, RunID: domain.RunID(r.runID), At: at}, nil
}

type rawAttentionConclusion struct {
	id    string
	runID sql.NullString
	body  []byte
}

func scanRawAttentionConclusion(row scanner) (rawAttentionConclusion, error) {
	var r rawAttentionConclusion
	err := row.Scan(&r.id, &r.runID, &r.body)
	return r, err
}

func (r rawAttentionConclusion) decode() (row CauseRow, concluded bool, err error) {
	var body struct {
		Conclusion *struct {
			Cause       string    `json:"cause"`
			ConcludedAt time.Time `json:"concluded_at"`
		} `json:"conclusion"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		return CauseRow{}, false, fmt.Errorf("body: %w", err)
	}
	conclusion := body.Conclusion
	switch {
	case conclusion == nil:
		return CauseRow{}, false, nil
	case conclusion.Cause == "":
		return CauseRow{}, false, errors.New("empty cause")
	case conclusion.ConcludedAt.IsZero():
		return CauseRow{}, false, errors.New("conclusion has no concluded_at")
	}
	return CauseRow{
		Key: r.id, Value: conclusion.Cause, RunID: domain.RunID(r.runID.String), At: conclusion.ConcludedAt.UTC(),
	}, true, nil
}

type rawHoldRow struct {
	key, reason, runID, start string
	end                       sql.NullString
}

func scanRawHoldRow(row scanner) (rawHoldRow, error) {
	var r rawHoldRow
	err := row.Scan(&r.key, &r.reason, &r.runID, &r.start, &r.end)
	return r, err
}

func (r rawHoldRow) decode() (HoldRow, error) {
	if r.reason == "" {
		return HoldRow{}, errors.New("empty reason")
	}
	start, err := parseTime(r.start)
	if err != nil {
		return HoldRow{}, fmt.Errorf("first_observed_at: %w", err)
	}
	row := HoldRow{Key: r.key, Reason: r.reason, RunID: domain.RunID(r.runID), Start: start}
	if !r.end.Valid {
		return row, nil
	}
	end, err := parseTime(r.end.String)
	if err != nil {
		return HoldRow{}, fmt.Errorf("cleared_at: %w", err)
	}
	if end.Before(start) {
		return HoldRow{}, errors.New("cleared_at is before first_observed_at")
	}
	row.End = &end
	return row, nil
}
