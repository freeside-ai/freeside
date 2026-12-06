package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type reviewRoundDiffMetricsRecord struct {
	RunID   domain.RunID                  `json:"run_id"`
	Round   int                           `json:"round"`
	Metrics domain.ReviewRoundDiffMetrics `json:"metrics"`
}

func (r reviewRoundDiffMetricsRecord) Validate() error {
	if r.RunID == "" {
		return fmt.Errorf("review round diff metrics run_id: %w", domain.ErrEmptyID)
	}
	if r.Round < 1 {
		return fmt.Errorf("review round diff metrics round %d: %w", r.Round, domain.ErrNonPositive)
	}
	return r.Metrics.Validate()
}

const putReviewRoundDiffMetricsSQL = `
INSERT INTO review_round_diff_metrics (run_id, round, body_digest, body)
VALUES (?, ?, ?, ?)
ON CONFLICT (run_id, round) DO NOTHING`

func checkReviewRoundDiffMetrics(
	metrics domain.ReviewRoundDiffMetrics, record domain.ReviewRecord, previous *domain.ReviewRecord,
) error {
	roundBase := record.BaseSHA
	if previous != nil {
		roundBase = previous.HeadSHA
	}
	if metrics.Cumulative.BaseSHA != record.BaseSHA || metrics.Cumulative.HeadSHA != record.HeadSHA ||
		metrics.Round.BaseSHA != roundBase || metrics.Round.HeadSHA != record.HeadSHA {
		return fmt.Errorf("round %d diff metrics name other commits than its review records: %w",
			record.Round, domain.ErrParentKeyMismatch)
	}
	return nil
}

func (tx *ReadTx) validateReviewRoundDiffMetricsBinding(
	ctx context.Context, record reviewRoundDiffMetricsRecord,
) error {
	review, err := tx.reviewRecordForRound(ctx, record.RunID, record.Round)
	if err != nil {
		return err
	}
	var previous *domain.ReviewRecord
	var previousID string
	err = tx.tx.QueryRowContext(ctx, `SELECT invocation_id FROM review_records
		WHERE run_id = ? AND round < ? ORDER BY round DESC LIMIT 1`,
		record.RunID, record.Round).Scan(&previousID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		prior, err := tx.GetReviewRecord(ctx, domain.InvocationID(previousID))
		if err != nil {
			return err
		}
		previous = &prior
	}
	return checkReviewRoundDiffMetrics(record.Metrics, review, previous)
}

func (tx *WriteTx) PutReviewRoundDiffMetrics(
	ctx context.Context, runID domain.RunID, round int, metrics domain.ReviewRoundDiffMetrics,
) error {
	record := reviewRoundDiffMetricsRecord{RunID: runID, Round: round, Metrics: metrics}
	body, err := encode(record)
	if err != nil {
		return fmt.Errorf("put review round diff metrics %q round %d: %w", runID, round, err)
	}
	if err := tx.validateReviewRoundDiffMetricsBinding(ctx, record); err != nil {
		return fmt.Errorf("put review round diff metrics %q round %d binding: %w", runID, round, err)
	}
	if _, err := tx.GetReviewRoundDiffMetrics(ctx, runID, round); errors.Is(err, ErrNotFound) {
		var successors int
		if err := tx.tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM review_records WHERE run_id = ? AND round > ?) +
			(SELECT COUNT(*) FROM review_failures WHERE run_id = ? AND round > ?)`,
			runID, round, runID, round).Scan(&successors); err != nil {
			return fmt.Errorf("put review round diff metrics %q round %d: %w", runID, round, err)
		}
		if successors > 0 {
			return fmt.Errorf("put review round diff metrics %q round %d after a later round: %w",
				runID, round, ErrImmutableConflict)
		}
	} else if err != nil {
		return fmt.Errorf("put review round diff metrics %q round %d existing row: %w", runID, round, err)
	}
	if err := tx.putImmutable(ctx, putReviewRoundDiffMetricsSQL,
		[]any{runID, round, reviewBodyDigest(body), body},
		`SELECT body_digest || body FROM review_round_diff_metrics WHERE run_id = ? AND round = ?`,
		[]any{runID, round}, reviewBodyAuthority(body)); err != nil {
		return fmt.Errorf("put review round diff metrics %q round %d: %w", runID, round, err)
	}
	return nil
}

type reviewRoundDiffMetricsRow struct {
	runID      string
	round      int
	bodyDigest string
	body       []byte
}

func scanReviewRoundDiffMetricsRow(sc scanner) (reviewRoundDiffMetricsRow, error) {
	var row reviewRoundDiffMetricsRow
	err := sc.Scan(&row.runID, &row.round, &row.bodyDigest, &row.body)
	return row, err
}

func (tx *ReadTx) reconstructReviewRoundDiffMetrics(
	ctx context.Context, row reviewRoundDiffMetricsRow,
) (reviewRoundDiffMetricsRecord, error) {
	if row.bodyDigest != reviewBodyDigest(string(row.body)) {
		return reviewRoundDiffMetricsRecord{}, errRowInconsistent
	}
	record, err := decode[reviewRoundDiffMetricsRecord](row.body)
	if err != nil {
		return reviewRoundDiffMetricsRecord{}, err
	}
	if string(record.RunID) != row.runID || record.Round != row.round {
		return reviewRoundDiffMetricsRecord{}, errRowInconsistent
	}
	if err := tx.validateReviewRoundDiffMetricsBinding(ctx, record); err != nil {
		return reviewRoundDiffMetricsRecord{}, err
	}
	return record, nil
}

func (tx *ReadTx) GetReviewRoundDiffMetrics(
	ctx context.Context, runID domain.RunID, round int,
) (domain.ReviewRoundDiffMetrics, error) {
	row, err := scanReviewRoundDiffMetricsRow(tx.tx.QueryRowContext(ctx,
		`SELECT run_id, round, body_digest, body FROM review_round_diff_metrics
		WHERE run_id = ? AND round = ?`, runID, round))
	if err != nil {
		return domain.ReviewRoundDiffMetrics{}, fmt.Errorf(
			"get review round diff metrics %q round %d: %w", runID, round, notFoundOr(err))
	}
	record, err := tx.reconstructReviewRoundDiffMetrics(ctx, row)
	if err != nil {
		return domain.ReviewRoundDiffMetrics{}, fmt.Errorf(
			"get review round diff metrics %q round %d: %w", runID, round, err)
	}
	return record.Metrics, nil
}

func (tx *ReadTx) ListReviewRoundDiffMetrics(
	ctx context.Context, runID domain.RunID,
) (map[int]domain.ReviewRoundDiffMetrics, error) {
	raw, err := queryAll(ctx, tx.tx, scanReviewRoundDiffMetricsRow, `SELECT run_id, round, body_digest, body
		FROM review_round_diff_metrics ORDER BY run_id, round`)
	if err != nil {
		return nil, fmt.Errorf("list review round diff metrics %q: %w", runID, err)
	}
	out := make(map[int]domain.ReviewRoundDiffMetrics)
	for i, row := range raw {
		record, err := tx.reconstructReviewRoundDiffMetrics(ctx, row)
		if err != nil {
			return nil, fmt.Errorf("list review round diff metrics %q row %d: %w", runID, i+1, err)
		}
		if record.RunID == runID {
			out[record.Round] = record.Metrics
		}
	}
	return out, nil
}
