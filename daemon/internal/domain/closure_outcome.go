package domain

import "fmt"

type ClosureReference string

const (
	ClosureReferenceCloses          ClosureReference = "closes"
	ClosureReferenceRefs            ClosureReference = "refs"
	ClosureReferenceDescriptiveLink ClosureReference = "descriptive_link"
)

var AllClosureReferences = []ClosureReference{
	ClosureReferenceCloses, ClosureReferenceRefs, ClosureReferenceDescriptiveLink,
}

func (r ClosureReference) valid() bool {
	switch r {
	case ClosureReferenceCloses, ClosureReferenceRefs, ClosureReferenceDescriptiveLink:
		return true
	default:
		return false
	}
}

type ClosureHold string

const (
	ClosureHoldNone  ClosureHold = "none"
	ClosureHoldDraft ClosureHold = "draft"
)

var AllClosureHolds = []ClosureHold{ClosureHoldNone, ClosureHoldDraft}

func (h ClosureHold) valid() bool {
	switch h {
	case ClosureHoldNone, ClosureHoldDraft:
		return true
	default:
		return false
	}
}

type ClosureItem string

const (
	ClosureItemNone           ClosureItem = "none"
	ClosureItemFallbackNotice ClosureItem = "fallback_notice"
	ClosureItemPlannedGate    ClosureItem = "planned_gate"
)

var AllClosureItems = []ClosureItem{ClosureItemNone, ClosureItemFallbackNotice, ClosureItemPlannedGate}

func (i ClosureItem) valid() bool {
	switch i {
	case ClosureItemNone, ClosureItemFallbackNotice, ClosureItemPlannedGate:
		return true
	default:
		return false
	}
}

type ClosureApprovalState string

const (
	ClosureApprovalStateNone     ClosureApprovalState = "none"
	ClosureApprovalStateDeclined ClosureApprovalState = "declined"
	ClosureApprovalStateHuman    ClosureApprovalState = "human"
	ClosureApprovalStatePolicy   ClosureApprovalState = "policy"
)

var AllClosureApprovalStates = []ClosureApprovalState{
	ClosureApprovalStateNone, ClosureApprovalStateDeclined,
	ClosureApprovalStateHuman, ClosureApprovalStatePolicy,
}

func (s ClosureApprovalState) valid() bool {
	switch s {
	case ClosureApprovalStateNone, ClosureApprovalStateDeclined,
		ClosureApprovalStateHuman, ClosureApprovalStatePolicy:
		return true
	default:
		return false
	}
}

type ClosureOutcome struct {
	Reference   ClosureReference `json:"reference"`
	Hold        ClosureHold      `json:"hold"`
	Item        ClosureItem      `json:"item"`
	Recommended bool             `json:"recommended"`
}

type ClosureOutcomeInput struct {
	Proposal  *SourceIssueClosureParameters
	HumanGate bool
	Approval  ClosureApprovalState
}

func ClosureOutcomeFor(in ClosureOutcomeInput) (ClosureOutcome, error) {
	if !in.Approval.valid() {
		return ClosureOutcome{}, fmt.Errorf("closure outcome approval %q: %w", in.Approval, ErrClosureOutcomeInconsistent)
	}
	if in.Proposal == nil {
		return ClosureOutcome{
			Reference: ClosureReferenceDescriptiveLink, Hold: ClosureHoldNone, Item: ClosureItemNone,
		}, nil
	}
	if err := in.Proposal.Validate(); err != nil {
		return ClosureOutcome{}, err
	}
	proposal := *in.Proposal
	item := closureItem(in.Approval, in.HumanGate, proposal.Origin)
	return ClosureOutcome{
		Reference:   closureReference(in.Approval, proposal.Resolves),
		Hold:        closureHold(item),
		Item:        item,
		Recommended: proposal.Provenance == ClosureProvenanceRecommended,
	}, nil
}

func closureReference(approval ClosureApprovalState, resolves bool) ClosureReference {
	switch approval {
	case ClosureApprovalStateNone, ClosureApprovalStateDeclined:
		return ClosureReferenceRefs
	case ClosureApprovalStateHuman, ClosureApprovalStatePolicy:
		if resolves {
			return ClosureReferenceCloses
		}
		return ClosureReferenceRefs
	}
	return ClosureReferenceRefs
}

func closureItem(approval ClosureApprovalState, gate bool, origin ClosureFlagOrigin) ClosureItem {
	if approval != ClosureApprovalStateNone {
		return ClosureItemNone
	}
	if gate {
		return ClosureItemPlannedGate
	}
	switch origin {
	case ClosureFlagOriginProposeSite, ClosureFlagOriginPolicyDefault:
		return ClosureItemNone
	case ClosureFlagOriginDaemonFallback:
		return ClosureItemFallbackNotice
	}
	return ClosureItemNone
}

func closureHold(item ClosureItem) ClosureHold {
	switch item {
	case ClosureItemPlannedGate:
		return ClosureHoldDraft
	case ClosureItemNone, ClosureItemFallbackNotice:
		return ClosureHoldNone
	}
	return ClosureHoldNone
}
