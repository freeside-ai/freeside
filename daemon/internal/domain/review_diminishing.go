package domain

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

func ParseReviewDiminishingCause(value string) (ReviewDiminishingCause, error) {
	cause := ReviewDiminishingCause(value)
	if !cause.valid() {
		return "", fmt.Errorf("review diminishing cause %q: %w", value, ErrInvalidReviewDiminishingCause)
	}
	return cause, nil
}

type ReviewDiminishingFacts struct {
	Cause      ReviewDiminishingCause `json:"cause"`
	DriftAudit *DriftAuditFacts       `json:"drift_audit"`
}

type DriftAuditFacts struct {
	AuditDigest              Digest                 `json:"audit_digest"`
	Verdict                  DriftVerdict           `json:"verdict"`
	Confidence               AdjudicationConfidence `json:"confidence"`
	Explanation              string                 `json:"explanation"`
	Reversals                []DriftReversal        `json:"reversals"`
	SimplificationOnContinue bool                   `json:"simplification_on_continue"`
}

func (f ReviewDiminishingFacts) Validate() error {
	if !f.Cause.valid() {
		return fmt.Errorf("review diminishing cause %q: %w", f.Cause, ErrInvalidReviewDiminishingCause)
	}
	if (f.Cause == ReviewDiminishingDriftAudit) != (f.DriftAudit != nil) {
		return fmt.Errorf("review diminishing cause %q drift facts present=%t: %w",
			f.Cause, f.DriftAudit != nil, ErrCardFactInconsistent)
	}
	if f.DriftAudit != nil {
		return f.DriftAudit.Validate()
	}
	return nil
}

func (f DriftAuditFacts) Validate() error {
	if !contentaddr.Valid(string(f.AuditDigest)) {
		return fmt.Errorf("drift facts audit_digest %q: %w", f.AuditDigest, ErrCardFactInconsistent)
	}
	if !f.Verdict.valid() {
		return fmt.Errorf("drift facts verdict %q: %w", f.Verdict, ErrInvalidDriftVerdict)
	}
	if !f.Confidence.valid() {
		return fmt.Errorf("drift facts confidence %q: %w", f.Confidence, ErrInvalidAdjudicationConfidence)
	}
	if strings.TrimSpace(f.Explanation) == "" {
		return fmt.Errorf("drift facts explanation: %w", ErrEmptyField)
	}
	if !utf8.ValidString(f.Explanation) {
		return fmt.Errorf("drift facts explanation: %w", ErrCardFactInconsistent)
	}
	if f.Reversals == nil {
		return fmt.Errorf("drift facts reversals absent: %w", ErrCardFactInconsistent)
	}
	switch f.Verdict {
	case DriftVerdictOverHardened:
		if len(f.Reversals) == 0 {
			return fmt.Errorf("drift facts verdict %q without reversals: %w", f.Verdict, ErrCardFactInconsistent)
		}
	case DriftVerdictConverged, DriftVerdictStuck:
		if len(f.Reversals) != 0 {
			return fmt.Errorf("drift facts verdict %q with %d reversals: %w",
				f.Verdict, len(f.Reversals), ErrCardFactInconsistent)
		}
		if f.SimplificationOnContinue {
			return fmt.Errorf("drift facts verdict %q promises a simplification round: %w",
				f.Verdict, ErrCardFactInconsistent)
		}
	}
	for i, reversal := range f.Reversals {
		if err := reversal.Validate(); err != nil {
			return err
		}
		if i > 0 && reversal.FindingID <= f.Reversals[i-1].FindingID {
			return fmt.Errorf("drift facts reversal %q order: %w", reversal.FindingID, ErrFindingsNotCanonical)
		}
	}
	return nil
}

func cloneReviewDiminishingFacts(in *ReviewDiminishingFacts) *ReviewDiminishingFacts {
	if in == nil {
		return nil
	}
	out := *in
	if in.DriftAudit != nil {
		audit := *in.DriftAudit
		audit.Reversals = slices.Clone(in.DriftAudit.Reversals)
		out.DriftAudit = &audit
	}
	return &out
}
