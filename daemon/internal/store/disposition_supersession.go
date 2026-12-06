package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrSupersessionRouteUnproven = errors.New(
	"disposition supersession is not re-derived by the drift route gate")

const putDispositionSupersessionSQL = `
INSERT INTO finding_disposition_supersessions
    (finding_id, superseded_round, run_id, reversing_round, body_digest, body)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (finding_id, superseded_round) DO NOTHING`

func supersessionBindingFailure(what string, err error) error {
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%s: %s: %w", what, err.Error(), domain.ErrParentKeyMismatch)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (tx *ReadTx) validateDispositionSupersessionScope(
	ctx context.Context, supersession domain.FindingDispositionSupersession,
) error {
	disposition, err := tx.GetFindingDisposition(ctx, supersession.FindingID, supersession.SupersededRound)
	if err != nil {
		return supersessionBindingFailure("superseded disposition", err)
	}
	audit, err := tx.GetDriftAudit(ctx, supersession.DriftAuditDigest)
	if err != nil {
		return supersessionBindingFailure("drift audit", err)
	}
	return checkDispositionSupersessionScope(supersession, disposition, audit)
}

func checkDispositionSupersessionScope(
	supersession domain.FindingDispositionSupersession,
	disposition domain.ReviewDispositionRecord,
	audit domain.DriftAudit,
) error {
	if disposition.FindingID != supersession.FindingID ||
		disposition.Round != supersession.SupersededRound ||
		disposition.RunID != supersession.RunID ||
		disposition.Disposition != domain.ReviewDispositionFixed ||
		disposition.RemediationInvocationID != supersession.RemediationInvocationID {
		return fmt.Errorf("superseded disposition: %w", domain.ErrParentKeyMismatch)
	}
	if audit.Digest != supersession.DriftAuditDigest ||
		audit.RunID != supersession.RunID || audit.Round != supersession.ReversingRound ||
		audit.Verdict != domain.DriftVerdictOverHardened ||
		!slices.ContainsFunc(audit.Reversals, func(reversal domain.DriftReversal) bool {
			return reversal.FindingID == supersession.FindingID
		}) {
		return fmt.Errorf("drift audit: %w", domain.ErrParentKeyMismatch)
	}
	return nil
}

func (tx *ReadTx) validateDispositionSupersessionAuthority(
	ctx context.Context, supersession domain.FindingDispositionSupersession,
) error {
	switch supersession.Authority.Kind {
	case domain.DispositionSupersessionAutoRoute:
		return tx.validateDispositionSupersessionRoute(ctx, supersession, true)
	case domain.DispositionSupersessionHumanCommand:
		reference := supersession.Authority.Command
		decision, err := tx.ReviewDiminishingDecision(ctx, reference.ItemID)
		if err != nil {
			return supersessionBindingFailure("authority item", err)
		}
		if decision.Binding.RunID != supersession.RunID ||
			decision.Binding.Round != supersession.ReversingRound ||
			decision.Binding.Cause != domain.ReviewDiminishingDriftAudit ||
			decision.Command == nil ||
			decision.Command.Action != domain.ActionContinueUnderPolicy ||
			decision.Command.CommandID != reference.CommandID ||
			decision.Command.ItemVersion != reference.ItemVersion {
			return fmt.Errorf("authority command: %w", domain.ErrParentKeyMismatch)
		}
		facts := decision.Item.ReviewDiminishing
		if facts == nil || facts.DriftAudit == nil || !facts.DriftAudit.SimplificationOnContinue ||
			facts.DriftAudit.AuditDigest != supersession.DriftAuditDigest {
			return fmt.Errorf("authority command promised no simplification round: %w",
				ErrSupersessionRouteUnproven)
		}
		return tx.validateDispositionSupersessionRoute(ctx, supersession, false)
	}
	return domain.ErrInvalidSupersessionAuthorityKind
}

func (tx *ReadTx) validateDispositionSupersessionRoute(
	ctx context.Context, supersession domain.FindingDispositionSupersession, automatic bool,
) error {
	gate, err := tx.DriftAuditRouteGate(ctx, supersession.RunID, supersession.ReversingRound)
	if err != nil {
		return supersessionBindingFailure("route gate", err)
	}
	if gate.Audit.Digest != supersession.DriftAuditDigest {
		return fmt.Errorf("route gate audit: %w", domain.ErrParentKeyMismatch)
	}
	if !gate.ListValid || (automatic && !gate.Auto) {
		return ErrSupersessionRouteUnproven
	}
	return nil
}

func (tx *ReadTx) validateDispositionSupersession(
	ctx context.Context, supersession domain.FindingDispositionSupersession,
) error {
	if err := tx.validateDispositionSupersessionScope(ctx, supersession); err != nil {
		return err
	}
	return tx.validateDispositionSupersessionAuthority(ctx, supersession)
}

func (tx *WriteTx) PutFindingDispositionSupersession(
	ctx context.Context, supersession domain.FindingDispositionSupersession,
) error {
	fail := func(stage string, err error) error {
		return fmt.Errorf("put disposition supersession %q round %d%s: %w",
			supersession.FindingID, supersession.SupersededRound, stage, err)
	}
	body, err := encode(supersession)
	if err != nil {
		return fail("", err)
	}
	if err := tx.validateDispositionSupersession(ctx, supersession); err != nil {
		return fail(" binding", err)
	}
	if _, err := tx.GetFindingDispositionSupersession(
		ctx, supersession.FindingID, supersession.SupersededRound,
	); errors.Is(err, ErrNotFound) {
		var successors int
		if err := tx.tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM review_records WHERE run_id = ? AND round > ?) +
			(SELECT COUNT(*) FROM review_failures WHERE run_id = ? AND round > ?)`,
			supersession.RunID, supersession.ReversingRound,
			supersession.RunID, supersession.ReversingRound).Scan(&successors); err != nil {
			return fail("", err)
		}
		if successors > 0 {
			return fail(" after a later round", ErrImmutableConflict)
		}
	} else if err != nil {
		return fail(" existing row", err)
	}
	if err := tx.putImmutable(ctx, putDispositionSupersessionSQL,
		[]any{
			supersession.FindingID, supersession.SupersededRound,
			supersession.RunID, supersession.ReversingRound, reviewBodyDigest(body), body,
		},
		`SELECT body_digest || body FROM finding_disposition_supersessions
			WHERE finding_id = ? AND superseded_round = ?`,
		[]any{supersession.FindingID, supersession.SupersededRound},
		reviewBodyAuthority(body)); err != nil {
		return fail("", err)
	}
	return nil
}

type dispositionSupersessionRow struct {
	findingID       string
	supersededRound int
	runID           string
	reversingRound  int
	bodyDigest      string
	body            []byte
}

const selectDispositionSupersessionColumns = `finding_id, superseded_round, run_id, reversing_round,
	body_digest, body`

func scanDispositionSupersessionRow(sc scanner) (dispositionSupersessionRow, error) {
	var row dispositionSupersessionRow
	err := sc.Scan(&row.findingID, &row.supersededRound, &row.runID, &row.reversingRound,
		&row.bodyDigest, &row.body)
	return row, err
}

func decodeDispositionSupersessionRow(
	row dispositionSupersessionRow,
) (domain.FindingDispositionSupersession, error) {
	if row.bodyDigest != reviewBodyDigest(string(row.body)) {
		return domain.FindingDispositionSupersession{}, errRowInconsistent
	}
	supersession, err := decode[domain.FindingDispositionSupersession](row.body)
	if err != nil {
		return domain.FindingDispositionSupersession{}, err
	}
	if string(supersession.FindingID) != row.findingID ||
		supersession.SupersededRound != row.supersededRound ||
		string(supersession.RunID) != row.runID || supersession.ReversingRound != row.reversingRound {
		return domain.FindingDispositionSupersession{}, errRowInconsistent
	}
	return supersession, nil
}

func (tx *ReadTx) reconstructDispositionSupersession(
	ctx context.Context, row dispositionSupersessionRow,
) (domain.FindingDispositionSupersession, error) {
	supersession, err := decodeDispositionSupersessionRow(row)
	if err != nil {
		return domain.FindingDispositionSupersession{}, err
	}
	if err := tx.validateDispositionSupersession(ctx, supersession); err != nil {
		return domain.FindingDispositionSupersession{}, err
	}
	return supersession, nil
}

func (tx *ReadTx) GetFindingDispositionSupersession(
	ctx context.Context, findingID domain.FindingID, supersededRound int,
) (domain.FindingDispositionSupersession, error) {
	row, err := scanDispositionSupersessionRow(tx.tx.QueryRowContext(ctx,
		`SELECT `+selectDispositionSupersessionColumns+` FROM finding_disposition_supersessions
			WHERE finding_id = ? AND superseded_round = ?`, findingID, supersededRound))
	if err != nil {
		return domain.FindingDispositionSupersession{}, fmt.Errorf(
			"get disposition supersession %q round %d: %w", findingID, supersededRound, notFoundOr(err))
	}
	supersession, err := tx.reconstructDispositionSupersession(ctx, row)
	if err != nil {
		return domain.FindingDispositionSupersession{}, fmt.Errorf(
			"get disposition supersession %q round %d: %w", findingID, supersededRound, err)
	}
	return supersession, nil
}

func (tx *ReadTx) ListFindingDispositionSupersessions(
	ctx context.Context, runID domain.RunID,
) ([]domain.FindingDispositionSupersession, error) {
	raw, err := tx.dispositionSupersessionRows(ctx)
	if err != nil {
		return nil, fmt.Errorf("list disposition supersessions %q: %w", runID, err)
	}
	out := make([]domain.FindingDispositionSupersession, 0, len(raw))
	for i, row := range raw {
		supersession, err := tx.reconstructDispositionSupersession(ctx, row)
		if err != nil {
			return nil, fmt.Errorf("list disposition supersessions %q row %d: %w", runID, i+1, err)
		}
		if supersession.RunID == runID {
			out = append(out, supersession)
		}
	}
	return out, nil
}

func (tx *ReadTx) dispositionSupersessionRows(ctx context.Context) ([]dispositionSupersessionRow, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT `+selectDispositionSupersessionColumns+` FROM finding_disposition_supersessions
			ORDER BY run_id, reversing_round, finding_id, superseded_round`)
	if err != nil {
		return nil, err
	}
	var raw []dispositionSupersessionRow
	for rows.Next() {
		row, err := scanDispositionSupersessionRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("row %d: %w", len(raw)+1, err)
		}
		raw = append(raw, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return raw, nil
}

func (tx *ReadTx) loadDispositionSupersessionsAtDecision(
	ctx context.Context,
	runID domain.RunID,
	boundaryRound int,
	dispositions []domain.ReviewDispositionRecord,
) ([]domain.FindingDispositionSupersession, error) {
	raw, err := tx.dispositionSupersessionRows(ctx)
	if err != nil {
		return nil, fmt.Errorf("disposition supersessions %q before round %d: %w", runID, boundaryRound, err)
	}
	var out []domain.FindingDispositionSupersession
	for i, row := range raw {
		fail := func(err error) error {
			return fmt.Errorf("disposition supersessions %q before round %d row %d: %w",
				runID, boundaryRound, i+1, err)
		}
		supersession, err := decodeDispositionSupersessionRow(row)
		if err != nil {
			return nil, fail(err)
		}
		if supersession.RunID != runID || supersession.ReversingRound >= boundaryRound {
			continue
		}
		index := slices.IndexFunc(dispositions, func(disposition domain.ReviewDispositionRecord) bool {
			return disposition.FindingID == supersession.FindingID &&
				disposition.Round == supersession.SupersededRound
		})
		if index < 0 {
			return nil, fail(fmt.Errorf("superseded disposition: %w", domain.ErrParentKeyMismatch))
		}
		audit, err := tx.GetDriftAudit(ctx, supersession.DriftAuditDigest)
		if err != nil {
			return nil, fail(supersessionBindingFailure("drift audit", err))
		}
		if err := checkDispositionSupersessionScope(supersession, dispositions[index], audit); err != nil {
			return nil, fail(err)
		}
		out = append(out, supersession)
	}
	return out, nil
}
