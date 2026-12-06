package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type DriftRouteGate struct {
	Audit        domain.DriftAudit
	ListValid    bool
	RoundRemains bool
	Auto         bool
	Superseded   []domain.ReviewDispositionRecord
}

type DriftRouteInput struct {
	Audit               domain.DriftAudit
	Record              domain.ReviewRecord
	Policy              ReviewConvergencePolicy
	EarlierOverHardened bool
	Findings            map[domain.FindingID]domain.Finding
	Effective           []EffectiveFindingDisposition
}

func EvaluateDriftAuditRoute(input DriftRouteInput) DriftRouteGate {
	gate := DriftRouteGate{
		Audit:        input.Audit,
		RoundRemains: input.Audit.Round < input.Policy.HardRoundLimit,
	}
	if input.Audit.Verdict != domain.DriftVerdictOverHardened || len(input.Audit.Reversals) == 0 ||
		input.Record.RunID != input.Audit.RunID || input.Record.Round != input.Audit.Round {
		return gate
	}
	batch := make(map[domain.FindingID]struct{}, len(input.Record.FindingIDs))
	for _, findingID := range input.Record.FindingIDs {
		batch[findingID] = struct{}{}
	}
	effective := make(map[domain.FindingID]EffectiveFindingDisposition, len(input.Effective))
	for _, disposition := range input.Effective {
		effective[disposition.Stored.FindingID] = disposition
	}
	superseded := make([]domain.ReviewDispositionRecord, 0, len(input.Audit.Reversals))
	blocker := false
	for _, reversal := range input.Audit.Reversals {
		finding, known := input.Findings[reversal.FindingID]
		if !known || finding.ID != reversal.FindingID || finding.RunID != input.Audit.RunID {
			return gate
		}
		if _, own := batch[reversal.FindingID]; own {
			return gate
		}
		disposition, dispositioned := effective[reversal.FindingID]
		if !dispositioned || disposition.Effective != domain.ReviewDispositionFixed ||
			disposition.Stored.RunID != input.Audit.RunID ||
			disposition.Stored.Round >= input.Audit.Round {
			return gate
		}
		if finding.Severity != domain.FindingSeverityP2 && finding.Severity != domain.FindingSeverityP3 {
			blocker = true
		}
		superseded = append(superseded, disposition.Stored)
	}
	gate.ListValid = true
	gate.Superseded = superseded
	gate.Auto = gate.RoundRemains && !blocker && !input.EarlierOverHardened &&
		input.Policy.DriftAuditRoute == domain.DriftAuditRouteAuto &&
		driftConfidenceMeets(input.Audit.Confidence, input.Policy.AdjudicationConfidenceThreshold)
	return gate
}

func driftConfidenceMeets(
	confidence domain.AdjudicationConfidence, threshold domain.DispatchThreshold,
) bool {
	switch threshold {
	case domain.DispatchThresholdMedium:
		return confidence == domain.ConfidenceMedium || confidence == domain.ConfidenceHigh
	case domain.DispatchThresholdHigh:
		return confidence == domain.ConfidenceHigh
	}
	return false
}

func (tx *ReadTx) DriftAuditRouteGate(
	ctx context.Context, runID domain.RunID, round int,
) (DriftRouteGate, error) {
	fail := func(err error) (DriftRouteGate, error) {
		return DriftRouteGate{}, fmt.Errorf("drift route gate %q round %d: %w", runID, round, err)
	}
	audit, err := tx.GetDriftAuditForRound(ctx, runID, round)
	if err != nil {
		return fail(err)
	}
	bound := func(what string, err error) (DriftRouteGate, error) {
		return fail(supersessionBindingFailure(what, err))
	}
	record, err := tx.reviewRecordForRound(ctx, runID, round)
	if err != nil {
		return bound("review record", err)
	}
	policy, err := tx.ReviewConvergencePolicy(ctx, runID)
	if err != nil {
		return bound("policy", err)
	}
	audits, err := tx.ListDriftAudits(ctx, runID)
	if err != nil {
		return fail(err)
	}
	input := DriftRouteInput{
		Audit: audit, Record: record, Policy: policy,
		Findings: make(map[domain.FindingID]domain.Finding, len(audit.Reversals)),
	}
	for _, earlier := range audits {
		if earlier.Round < round && earlier.Verdict == domain.DriftVerdictOverHardened {
			input.EarlierOverHardened = true
		}
	}
	for _, reversal := range audit.Reversals {
		finding, err := tx.GetFinding(ctx, reversal.FindingID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return fail(err)
		}
		input.Findings[reversal.FindingID] = finding
	}
	dispositions, err := tx.loadFindingDispositionsAtDecision(ctx, runID, round)
	if err != nil {
		return fail(err)
	}
	supersessions, err := tx.loadDispositionSupersessionsAtDecision(ctx, runID, round, dispositions)
	if err != nil {
		return fail(err)
	}
	input.Effective = resolveEffectiveDispositions(dispositions, supersessions, round-1)
	return EvaluateDriftAuditRoute(input), nil
}
