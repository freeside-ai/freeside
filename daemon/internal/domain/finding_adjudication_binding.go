package domain

import (
	"fmt"
	"slices"
	"unicode/utf8"
)

type FindingAdjudicationBinding struct {
	RunID              RunID                         `json:"run_id"`
	Round              int                           `json:"round"`
	AdjudicationDigest Digest                        `json:"adjudication_digest"`
	Proposals          []FindingAdjudicationProposal `json:"proposals"`
}

type FindingAdjudicationProposal struct {
	FindingID           FindingID               `json:"finding_id"`
	FindingMessage      string                  `json:"finding_message"`
	FindingLocation     *FindingLocation        `json:"finding_location"`
	Producer            AdjudicationProducer    `json:"producer"`
	GoalRelationship    GoalRelationship        `json:"goal_relationship"`
	Compatibility       *WorkUnitCompatibility  `json:"compatibility"`
	Route               AdjudicationRoute       `json:"route"`
	Rationale           string                  `json:"rationale"`
	Evidence            []string                `json:"evidence"`
	CitedRules          []string                `json:"cited_rules"`
	Assumptions         []string                `json:"assumptions"`
	OpenQuestions       []string                `json:"open_questions"`
	Confidence          *AdjudicationConfidence `json:"confidence"`
	OfferedAlternatives []OfferedAlternative    `json:"offered_alternatives"`
}

type OfferedAlternative struct {
	Route       AdjudicationRoute `json:"route"`
	Consequence string            `json:"consequence"`
}

func (b FindingAdjudicationBinding) Validate() error {
	if b.RunID == "" {
		return fmt.Errorf("finding adjudication binding run_id: %w", ErrEmptyID)
	}
	if b.Round < 1 {
		return fmt.Errorf("finding adjudication binding round %d: %w", b.Round, ErrNonPositive)
	}
	if b.AdjudicationDigest == "" {
		return fmt.Errorf("finding adjudication binding digest: %w", ErrEmptyField)
	}
	if len(b.Proposals) == 0 {
		return fmt.Errorf("finding adjudication binding proposals: %w", ErrEmptyField)
	}
	seenFindings := make(map[FindingID]struct{}, len(b.Proposals))
	for _, proposal := range b.Proposals {
		if _, duplicate := seenFindings[proposal.FindingID]; duplicate {
			return fmt.Errorf("finding adjudication proposal %q: %w", proposal.FindingID, ErrDuplicate)
		}
		seenFindings[proposal.FindingID] = struct{}{}
		entry := FindingAdjudicationEntry{
			FindingID: proposal.FindingID, Producer: proposal.Producer,
			GoalRelationship: proposal.GoalRelationship, Compatibility: proposal.Compatibility,
			Route: proposal.Route, Rationale: proposal.Rationale, Evidence: proposal.Evidence,
			CitedRules: proposal.CitedRules, Assumptions: proposal.Assumptions,
			OpenQuestions: proposal.OpenQuestions, Confidence: proposal.Confidence,
			OfferedAlternatives: proposal.OfferedAlternatives,
		}
		if err := entry.Validate(); err != nil {
			return fmt.Errorf("finding adjudication proposal %q: %w", proposal.FindingID, err)
		}
		if !utf8.ValidString(proposal.FindingMessage) {
			return fmt.Errorf("finding adjudication proposal %q message: %w",
				proposal.FindingID, ErrFindingAdjudicationInconsistent)
		}
		if proposal.FindingLocation != nil {
			if err := proposal.FindingLocation.Validate(); err != nil {
				return fmt.Errorf("finding adjudication proposal %q: %w", proposal.FindingID, err)
			}
		}
	}
	return nil
}

func (b FindingAdjudicationBinding) hasOfferedAlternative() bool {
	for _, proposal := range b.Proposals {
		if len(proposal.OfferedAlternatives) > 0 {
			return true
		}
	}
	return false
}

func cloneFindingAdjudicationBinding(binding *FindingAdjudicationBinding) *FindingAdjudicationBinding {
	if binding == nil {
		return nil
	}
	cloned := *binding
	cloned.Proposals = make([]FindingAdjudicationProposal, len(binding.Proposals))
	for idx, proposal := range binding.Proposals {
		cloned.Proposals[idx] = proposal
		cloned.Proposals[idx].FindingLocation = clonePtr(proposal.FindingLocation)
		cloned.Proposals[idx].Evidence = slices.Clone(proposal.Evidence)
		cloned.Proposals[idx].Compatibility = clonePtr(proposal.Compatibility)
		cloned.Proposals[idx].Confidence = clonePtr(proposal.Confidence)
		cloned.Proposals[idx].CitedRules = slices.Clone(proposal.CitedRules)
		cloned.Proposals[idx].Assumptions = slices.Clone(proposal.Assumptions)
		cloned.Proposals[idx].OpenQuestions = slices.Clone(proposal.OpenQuestions)
		cloned.Proposals[idx].OfferedAlternatives = slices.Clone(proposal.OfferedAlternatives)
	}
	return &cloned
}
