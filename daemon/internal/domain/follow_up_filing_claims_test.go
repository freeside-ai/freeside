package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

func TestFollowUpFilingBodyAtItsBoundPassesTheIssueScreen(t *testing.T) {
	line := "The sync client retries without a budget.\n"
	body := strings.Repeat(line, domain.MaxFollowUpFilingBodyBytes/len(line))
	body += strings.Repeat("x", domain.MaxFollowUpFilingBodyBytes-len(body))
	if err := publicationtext.ScreenIssueBody(
		domain.IssueTextRulesetGitHubIssue1, body, domain.MaxFollowUpFilingBodyBytes,
	); err != nil {
		t.Fatalf("a body at the filing bound was refused by the screen: %v", err)
	}
}

func TestFollowUpFilingTextRefusesInvalidUTF8WithoutEchoingIt(t *testing.T) {
	input := filingInput(domain.FollowUpSourceDeferredDisposition)
	input.Body = screenedIssueText("agent-marker-7f3a \xff tail")
	_, err := domain.NewEffectProposal(domain.EffectFollowUpFiling, input, proposalPolicy(t))
	if !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("error = %v, want ErrEffectProposalInconsistent", err)
	}
	if strings.Contains(err.Error(), "agent-marker-7f3a") {
		t.Fatalf("error echoes the agent text: %v", err)
	}
}

func followUpFilingClaimsForge(
	t *testing.T, proposal domain.EffectProposal, mutate func(*domain.FollowUpFilingParameters),
) []byte {
	t.Helper()
	filing := *proposal.FilingProposal
	filing.Labels = slices.Clone(filing.Labels)
	mutate(&filing)
	proposal.FilingProposal = &filing
	digest, err := proposal.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	proposal.Digest = digest
	body, err := json.Marshal(proposal)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestDecodedFollowUpFilingRefusesUnscreenedOrNonCanonicalFields(t *testing.T) {
	proposal := filingProposal(t, filingInput(domain.FollowUpSourceDeferredDisposition))
	cases := []struct {
		name   string
		mutate func(*domain.FollowUpFilingParameters)
		want   error
	}{
		{"body verdict rejected", func(p *domain.FollowUpFilingParameters) {
			p.Body.Verdict = domain.ScreeningVerdictRejected
		}, domain.ErrFollowUpFilingTextUnscreened},
		{"title ruleset unregistered", func(p *domain.FollowUpFilingParameters) {
			p.Title.Ruleset = "github-issue/0"
		}, domain.ErrFollowUpFilingTextUnscreened},
		{"labels null", func(p *domain.FollowUpFilingParameters) {
			p.Labels = nil
		}, domain.ErrEffectProposalInconsistent},
		{"labels unsorted", func(p *domain.FollowUpFilingParameters) {
			p.Labels = []string{"lane:spine", "deferral"}
		}, domain.ErrEffectProposalInconsistent},
		{"oversized title", func(p *domain.FollowUpFilingParameters) {
			p.Title.Text = strings.Repeat("x", domain.MaxFollowUpFilingTitleBytes+1)
		}, domain.ErrProposalParameterTooLarge},
		{"oversized milestone", func(p *domain.FollowUpFilingParameters) {
			milestone := strings.Repeat("m", domain.MaxFollowUpFilingMilestoneBytes+1)
			p.Milestone = &milestone
		}, domain.ErrProposalParameterTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := followUpFilingClaimsForge(t, proposal, tc.mutate)
			if _, err := domain.DecodeEffectProposal(body); !errors.Is(err, tc.want) {
				t.Fatalf("decode error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFollowUpFilingTargetRefusesNonCanonicalNames(t *testing.T) {
	tooMany := make([]string, domain.MaxFollowUpFilingLabels+1)
	for i := range tooMany {
		tooMany[i] = "label-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	cases := []struct {
		name   string
		mutate func(*domain.FollowUpFilingTarget)
		want   error
	}{
		{"label with leading space", func(target *domain.FollowUpFilingTarget) {
			target.Labels = []string{" deferral"}
		}, domain.ErrEffectProposalInconsistent},
		{"label with a control character", func(target *domain.FollowUpFilingTarget) {
			target.Labels = []string{"defer\x00ral"}
		}, domain.ErrEffectProposalInconsistent},
		{"milestone with invalid UTF-8", func(target *domain.FollowUpFilingTarget) {
			target.Milestone = "1B\xff"
		}, domain.ErrEffectProposalInconsistent},
		{"label holding the policy separator", func(target *domain.FollowUpFilingTarget) {
			target.Labels = []string{"deferral,lane:spine"}
		}, domain.ErrEffectProposalInconsistent},
		{"duplicate labels", func(target *domain.FollowUpFilingTarget) {
			target.Labels = []string{"deferral", "deferral"}
		}, domain.ErrEffectProposalInconsistent},
		{"one label over the count bound", func(target *domain.FollowUpFilingTarget) {
			target.Labels = tooMany
		}, domain.ErrProposalParameterTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := filingTarget()
			tc.mutate(&target)
			err := target.Validate()
			if !errors.Is(err, domain.ErrFollowUpFilingTargetInconsistent) || !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want ErrFollowUpFilingTargetInconsistent and %v", err, tc.want)
			}
		})
	}
	atBound := filingTarget()
	atBound.Labels = tooMany[:domain.MaxFollowUpFilingLabels]
	if err := atBound.Validate(); err != nil {
		t.Fatalf("a label set at the count bound: %v", err)
	}
}

func TestFollowUpFilingLabelsLeaveTheCallersTargetUnchanged(t *testing.T) {
	backing := make([]string, 2, 8)
	copy(backing, []string{"lane:spine", "zeta"})
	input := filingInput(domain.FollowUpSourceDeferredDisposition)
	input.Target.Labels = backing
	input.Kind = domain.FollowUpFilingKindFix
	proposal := filingProposal(t, input)
	if err := domain.GateFollowUpFiling(proposal, input.Target); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if !slices.Equal(backing, []string{"lane:spine", "zeta"}) {
		t.Fatalf("the caller's target labels = %v, want them unchanged", backing)
	}
	if want := []string{"kind:fix", "lane:spine", "zeta"}; !slices.Equal(proposal.FilingProposal.Labels, want) {
		t.Fatalf("labels = %v, want %v", proposal.FilingProposal.Labels, want)
	}
}

func TestFollowUpFilingLabelBoundIsGitHubsFiftyCharacterLabelLimit(t *testing.T) {
	project := domain.Project{ID: "project-1", Repo: closureRepo, RepositoryID: closureRepositoryID}
	digest := domain.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	provenance := domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: digest}
	for length, wantRefused := range map[int]bool{50: false, 51: true} {
		policy, err := domain.NewResolvedPolicy("run-policy", []domain.PolicyKey{
			{Key: "paths", Value: "daemon/", Provenance: provenance},
			{Key: domain.PolicyFollowUpFilingLabels, Value: strings.Repeat("x", length), Provenance: provenance},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = domain.DeriveFollowUpFilingTarget(project, policy)
		if refused := errors.Is(err, domain.ErrFollowUpFilingPolicyInvalid); refused != wantRefused {
			t.Errorf("%d-byte label: error = %v, want refused %v", length, err, wantRefused)
		}
	}
}
