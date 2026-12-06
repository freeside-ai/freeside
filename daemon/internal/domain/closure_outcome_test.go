package domain_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func closureOutcomeParams(
	provenance domain.ClosureProvenance, resolves bool, origin domain.ClosureFlagOrigin,
) domain.SourceIssueClosureParameters {
	return domain.SourceIssueClosureParameters{
		SubjectHandle: "subject-opaque-1",
		Target:        domain.IssueSubjectRef{Repo: "octo/repo", RepositoryID: 42, IssueNumber: 7},
		Resolves:      resolves,
		Provenance:    provenance,
		Origin:        origin,
	}
}

type coreCell struct {
	resolves bool
	origin   domain.ClosureFlagOrigin
	gate     bool
	approval domain.ClosureApprovalState
}

const (
	ps = domain.ClosureFlagOriginProposeSite
	df = domain.ClosureFlagOriginDaemonFallback
	pd = domain.ClosureFlagOriginPolicyDefault

	none     = domain.ClosureApprovalStateNone
	declined = domain.ClosureApprovalStateDeclined
	human    = domain.ClosureApprovalStateHuman
	policy   = domain.ClosureApprovalStatePolicy
)

var closureOutcomeCells = map[coreCell]struct {
	reference domain.ClosureReference
	hold      domain.ClosureHold
	item      domain.ClosureItem
}{
	{true, ps, false, none}:      {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, ps, false, declined}:  {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, ps, false, human}:     {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, ps, false, policy}:    {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, false, none}:     {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, false, declined}: {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, false, human}:    {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, false, policy}:   {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},

	{true, ps, true, none}:      {domain.ClosureReferenceRefs, domain.ClosureHoldDraft, domain.ClosureItemPlannedGate},
	{true, ps, true, declined}:  {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, ps, true, human}:     {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, ps, true, policy}:    {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, true, none}:     {domain.ClosureReferenceRefs, domain.ClosureHoldDraft, domain.ClosureItemPlannedGate},
	{false, ps, true, declined}: {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, true, human}:    {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, ps, true, policy}:   {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},

	{false, df, false, none}:     {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemFallbackNotice},
	{false, df, false, declined}: {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, df, false, human}:    {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, df, false, policy}:   {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},

	{false, df, true, none}:     {domain.ClosureReferenceRefs, domain.ClosureHoldDraft, domain.ClosureItemPlannedGate},
	{false, df, true, declined}: {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, df, true, human}:    {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{false, df, true, policy}:   {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},

	{true, pd, false, none}:     {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, pd, false, declined}: {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, pd, false, human}:    {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, pd, false, policy}:   {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},

	{true, pd, true, none}:     {domain.ClosureReferenceRefs, domain.ClosureHoldDraft, domain.ClosureItemPlannedGate},
	{true, pd, true, declined}: {domain.ClosureReferenceRefs, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, pd, true, human}:    {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
	{true, pd, true, policy}:   {domain.ClosureReferenceCloses, domain.ClosureHoldNone, domain.ClosureItemNone},
}

func TestClosureOutcomeForCells(t *testing.T) {
	seenRef := map[domain.ClosureReference]bool{}
	seenHold := map[domain.ClosureHold]bool{}
	seenItem := map[domain.ClosureItem]bool{}

	for cell, want := range closureOutcomeCells {
		for _, provenance := range domain.AllClosureProvenances {
			params := closureOutcomeParams(provenance, cell.resolves, cell.origin)
			got, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
				Proposal: &params, HumanGate: cell.gate, Approval: cell.approval,
			})
			if err != nil {
				t.Fatalf("cell %+v provenance %q: unexpected error %v", cell, provenance, err)
			}
			wantOutcome := domain.ClosureOutcome{
				Reference: want.reference, Hold: want.hold, Item: want.item,
				Recommended: provenance == domain.ClosureProvenanceRecommended,
			}
			if got != wantOutcome {
				t.Fatalf("cell %+v provenance %q: outcome = %+v, want %+v", cell, provenance, got, wantOutcome)
			}
			seenRef[got.Reference] = true
			seenHold[got.Hold] = true
			seenItem[got.Item] = true
		}
	}

	for _, approval := range domain.AllClosureApprovalStates {
		got, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{Proposal: nil, Approval: approval})
		if err != nil {
			t.Fatalf("nil proposal approval %q: unexpected error %v", approval, err)
		}
		want := domain.ClosureOutcome{
			Reference: domain.ClosureReferenceDescriptiveLink, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone,
		}
		if got != want {
			t.Fatalf("nil proposal approval %q: outcome = %+v, want %+v", approval, got, want)
		}
		seenRef[got.Reference] = true
		seenHold[got.Hold] = true
		seenItem[got.Item] = true
	}

	for _, r := range domain.AllClosureReferences {
		if !seenRef[r] {
			t.Errorf("reference %q produced by no cell", r)
		}
	}
	for _, h := range domain.AllClosureHolds {
		if !seenHold[h] {
			t.Errorf("hold %q produced by no cell", h)
		}
	}
	for _, i := range domain.AllClosureItems {
		if !seenItem[i] {
			t.Errorf("item %q produced by no cell", i)
		}
	}
}

func TestClosureOutcomeForCompleteness(t *testing.T) {
	for _, provenance := range domain.AllClosureProvenances {
		for _, resolves := range []bool{true, false} {
			for _, origin := range domain.AllClosureFlagOrigins {
				for _, gate := range []bool{true, false} {
					for _, approval := range domain.AllClosureApprovalStates {
						params := closureOutcomeParams(provenance, resolves, origin)
						if params.Validate() != nil {
							continue
						}
						cell := coreCell{resolves: resolves, origin: origin, gate: gate, approval: approval}
						if _, ok := closureOutcomeCells[cell]; !ok {
							t.Errorf("valid input has no listed cell: %+v provenance %q", cell, provenance)
						}
					}
				}
			}
		}
	}
}

func TestClosureOutcomeForErrors(t *testing.T) {
	params := closureOutcomeParams(domain.ClosureProvenanceVerified, true, ps)
	if _, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
		Proposal: &params, Approval: "bogus",
	}); !errors.Is(err, domain.ErrClosureOutcomeInconsistent) {
		t.Fatalf("invalid approval error = %v, want ErrClosureOutcomeInconsistent", err)
	}
	if _, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{}); !errors.Is(err, domain.ErrClosureOutcomeInconsistent) {
		t.Fatalf("zero approval with no closable source error = %v, want ErrClosureOutcomeInconsistent", err)
	}

	resolvingFallback := closureOutcomeParams(domain.ClosureProvenanceVerified, true, df)
	if _, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
		Proposal: &resolvingFallback, Approval: none,
	}); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("resolving fallback error = %v, want ErrEffectProposalInconsistent", err)
	}
}

func TestClosureOutcomeGolden(t *testing.T) {
	params := closureOutcomeParams(domain.ClosureProvenanceRecommended, true, ps)
	outcome, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
		Proposal: &params, HumanGate: false, Approval: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.MarshalIndent(outcome, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "closure_outcome", append(body, '\n'))
}
