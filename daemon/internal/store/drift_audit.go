package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const putDriftAuditSQL = `
INSERT INTO drift_audits (run_id, round, content_digest, body_digest, body)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (run_id, round) DO NOTHING`

func (tx *ReadTx) validateDriftAuditBinding(ctx context.Context, audit domain.DriftAudit) error {
	record, err := tx.reviewRecordForRound(ctx, audit.RunID, audit.Round)
	if err != nil {
		return err
	}
	if record.Outcome != domain.ReviewFindings ||
		record.BaseSHA != audit.BaseSHA || record.HeadSHA != audit.HeadSHA {
		return domain.ErrParentKeyMismatch
	}
	run, err := tx.GetRun(ctx, audit.RunID)
	if err != nil {
		return err
	}
	if audit.ApprovedSpecDigest != run.SpecDigest || audit.ResolvedPolicyDigest != run.PolicyDigest {
		return domain.ErrParentKeyMismatch
	}
	if len(audit.Reversals) == 0 {
		return nil
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT invocation_id FROM review_records
		WHERE run_id = ? AND round <= ? ORDER BY round`, audit.RunID, audit.Round)
	if err != nil {
		return err
	}
	var ids []domain.InvocationID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, domain.InvocationID(id))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	listed := make(map[domain.FindingID]struct{})
	for _, id := range ids {
		earlier, err := tx.GetReviewRecord(ctx, id)
		if err != nil {
			return err
		}
		if earlier.RunID != audit.RunID || earlier.Round > audit.Round {
			return errRowInconsistent
		}
		for _, findingID := range earlier.FindingIDs {
			listed[findingID] = struct{}{}
		}
	}
	for _, reversal := range audit.Reversals {
		if _, ok := listed[reversal.FindingID]; !ok {
			return fmt.Errorf("reversal names finding %q outside the run's review records: %w",
				reversal.FindingID, domain.ErrParentKeyMismatch)
		}
	}
	return nil
}

func (tx *WriteTx) PutDriftAudit(ctx context.Context, audit domain.DriftAudit) error {
	body, err := encode(audit)
	if err != nil {
		return fmt.Errorf("put drift audit %q round %d: %w", audit.RunID, audit.Round, err)
	}
	if _, err := domain.DecodeDriftAudit([]byte(body)); err != nil {
		return fmt.Errorf("put drift audit %q round %d: %w", audit.RunID, audit.Round, err)
	}
	if err := tx.validateDriftAuditBinding(ctx, audit); err != nil {
		return fmt.Errorf("put drift audit %q round %d binding: %w", audit.RunID, audit.Round, err)
	}
	if _, err := tx.GetDriftAuditForRound(ctx, audit.RunID, audit.Round); errors.Is(err, ErrNotFound) {
		var successors int
		if err := tx.tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM review_records WHERE run_id = ? AND round > ?) +
			(SELECT COUNT(*) FROM review_failures WHERE run_id = ? AND round > ?)`,
			audit.RunID, audit.Round, audit.RunID, audit.Round).Scan(&successors); err != nil {
			return fmt.Errorf("put drift audit %q round %d: %w", audit.RunID, audit.Round, err)
		}
		if successors > 0 {
			return fmt.Errorf("put drift audit %q round %d after a later round: %w",
				audit.RunID, audit.Round, ErrImmutableConflict)
		}
	} else if err != nil {
		return fmt.Errorf("put drift audit %q round %d existing row: %w", audit.RunID, audit.Round, err)
	}
	if err := tx.putImmutable(ctx, putDriftAuditSQL,
		[]any{audit.RunID, audit.Round, audit.Digest, reviewBodyDigest(body), body},
		`SELECT body_digest || body FROM drift_audits WHERE run_id = ? AND round = ?`,
		[]any{audit.RunID, audit.Round}, reviewBodyAuthority(body)); err != nil {
		return fmt.Errorf("put drift audit %q round %d: %w", audit.RunID, audit.Round, err)
	}
	return nil
}

type driftAuditRow struct {
	runID         string
	round         int
	contentDigest string
	bodyDigest    string
	body          []byte
}

const selectDriftAuditColumns = `run_id, round, content_digest, body_digest, body`

func scanDriftAuditRow(sc scanner) (driftAuditRow, error) {
	var row driftAuditRow
	err := sc.Scan(&row.runID, &row.round, &row.contentDigest, &row.bodyDigest, &row.body)
	return row, err
}

func (tx *ReadTx) reconstructDriftAudit(ctx context.Context, row driftAuditRow) (domain.DriftAudit, error) {
	if row.bodyDigest != reviewBodyDigest(string(row.body)) {
		return domain.DriftAudit{}, errRowInconsistent
	}
	audit, err := domain.DecodeDriftAudit(row.body)
	if err != nil {
		return domain.DriftAudit{}, fmt.Errorf("stored row invalid: %w", err)
	}
	if string(audit.RunID) != row.runID || audit.Round != row.round ||
		string(audit.Digest) != row.contentDigest {
		return domain.DriftAudit{}, errRowInconsistent
	}
	if err := tx.validateDriftAuditBinding(ctx, audit); err != nil {
		return domain.DriftAudit{}, err
	}
	return audit, nil
}

func (tx *ReadTx) GetDriftAudit(ctx context.Context, digest domain.Digest) (domain.DriftAudit, error) {
	row, err := scanDriftAuditRow(tx.tx.QueryRowContext(ctx,
		`SELECT `+selectDriftAuditColumns+` FROM drift_audits WHERE content_digest = ?`, digest))
	if err != nil {
		return domain.DriftAudit{}, fmt.Errorf("get drift audit %q: %w", digest, notFoundOr(err))
	}
	audit, err := tx.reconstructDriftAudit(ctx, row)
	if err != nil {
		return domain.DriftAudit{}, fmt.Errorf("get drift audit %q: %w", digest, err)
	}
	return audit, nil
}

func (tx *ReadTx) GetDriftAuditForRound(
	ctx context.Context, runID domain.RunID, round int,
) (domain.DriftAudit, error) {
	row, err := scanDriftAuditRow(tx.tx.QueryRowContext(ctx,
		`SELECT `+selectDriftAuditColumns+` FROM drift_audits WHERE run_id = ? AND round = ?`,
		runID, round))
	if err != nil {
		return domain.DriftAudit{}, fmt.Errorf("get drift audit %q round %d: %w", runID, round, notFoundOr(err))
	}
	audit, err := tx.reconstructDriftAudit(ctx, row)
	if err != nil {
		return domain.DriftAudit{}, fmt.Errorf("get drift audit %q round %d: %w", runID, round, err)
	}
	return audit, nil
}

func (tx *ReadTx) ListDriftAudits(ctx context.Context, runID domain.RunID) ([]domain.DriftAudit, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT `+selectDriftAuditColumns+` FROM drift_audits ORDER BY run_id, round`)
	if err != nil {
		return nil, fmt.Errorf("list drift audits %q: %w", runID, err)
	}
	var raw []driftAuditRow
	for rows.Next() {
		row, err := scanDriftAuditRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list drift audits %q row %d: %w", runID, len(raw)+1, err)
		}
		raw = append(raw, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list drift audits %q: %w", runID, err)
	}
	out := make([]domain.DriftAudit, 0, len(raw))
	for i, row := range raw {
		audit, err := tx.reconstructDriftAudit(ctx, row)
		if err != nil {
			return nil, fmt.Errorf("list drift audits %q row %d: %w", runID, i+1, err)
		}
		if audit.RunID == runID {
			out = append(out, audit)
		}
	}
	return out, nil
}
