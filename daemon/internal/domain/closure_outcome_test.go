package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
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

const (
	ps = domain.ClosureFlagOriginProposeSite
	df = domain.ClosureFlagOriginDaemonFallback
	pd = domain.ClosureFlagOriginPolicyDefault

	none     = domain.ClosureApprovalStateNone
	declined = domain.ClosureApprovalStateDeclined
	human    = domain.ClosureApprovalStateHuman
	policy   = domain.ClosureApprovalStatePolicy
)

func TestClosureOutcomeForOutcomes(t *testing.T) {
	cases := []struct {
		name       string
		provenance domain.ClosureProvenance
		resolves   bool
		origin     domain.ClosureFlagOrigin
		gate       bool
		approval   domain.ClosureApprovalState
		want       domain.ClosureOutcome
	}{
		{
			"approved resolving closes",
			domain.ClosureProvenanceVerified, true, ps, true, human,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone},
		},
		{
			"policy approved recommended closes with recommended flag",
			domain.ClosureProvenanceRecommended, true, pd, false, policy,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone, Recommended: true},
		},
		{
			"unapproved under human gate holds draft for planned gate",
			domain.ClosureProvenanceVerified, true, ps, true, none,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs, Hold: domain.ClosureHoldDraft, Item: domain.ClosureItemPlannedGate},
		},
		{
			"declined under human gate refs with no hold",
			domain.ClosureProvenanceVerified, true, ps, true, declined,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone},
		},
		{
			"daemon fallback without human gate emits fallback notice",
			domain.ClosureProvenanceVerified, false, df, false, none,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemFallbackNotice},
		},
		{
			"propose-site flag without human gate emits no item",
			domain.ClosureProvenanceVerified, true, ps, false, none,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone},
		},
		{
			"non-resolving even when approved stays refs",
			domain.ClosureProvenanceVerified, false, ps, false, human,
			domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := closureOutcomeParams(tc.provenance, tc.resolves, tc.origin)
			got, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
				Proposal: &params, HumanGate: tc.gate, Approval: tc.approval,
			})
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if got != tc.want {
				t.Fatalf("outcome = %+v, want %+v", got, tc.want)
			}
		})
	}

	got, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{Proposal: nil, Approval: none})
	if err != nil {
		t.Fatalf("nil proposal: unexpected error %v", err)
	}
	want := domain.ClosureOutcome{
		Reference: domain.ClosureReferenceDescriptiveLink, Hold: domain.ClosureHoldNone, Item: domain.ClosureItemNone,
	}
	if got != want {
		t.Fatalf("nil proposal outcome = %+v, want %+v", got, want)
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
