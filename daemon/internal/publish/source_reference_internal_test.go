package publish

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func testDigest(b byte) domain.Digest {
	return domain.Digest("sha256:" + strings.Repeat(string(rune('a'+b%16)), 64))
}

// validClosureProposal builds a valid resolving source-issue-closure proposal and
// a matching policy approval for a given merge, so AuthorizesClose accepts it.
func validClosureProposal(t *testing.T, merge domain.ProspectiveMerge, resolves bool) (domain.EffectProposal, domain.ClosureApproval) {
	t.Helper()
	policy, err := domain.NewResolvedPolicy("run-closure", []domain.PolicyKey{{
		Key: "gates.spec_approval", Value: "false",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: testDigest(1)},
	}})
	if err != nil {
		t.Fatalf("resolved policy: %v", err)
	}
	proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle: "workunit-run-closure",
		Source: domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceVerified,
			Repo: "owner/name", RepositoryID: 42, IssueNumber: 7,
		},
		Origin: domain.ClosureFlagOriginProposeSite, Resolves: resolves,
	}, policy)
	if err != nil {
		t.Fatalf("new effect proposal: %v", err)
	}
	approval := domain.ClosureApproval{
		ProposalDigest: proposal.Digest, PublicationIdentity: merge.PublicationIdentity,
		CandidateHeadSHA: merge.CandidateHeadSHA, BaseRef: merge.BaseRef, BaseSHA: merge.BaseSHA,
		Actor: domain.ClosureApprovalActorPolicy,
	}
	return proposal, approval
}

func TestParseSourceIssueClosureHumanGate(t *testing.T) {
	t.Parallel()
	key := func(value string) domain.ResolvedPolicy {
		p, err := domain.NewResolvedPolicy("run-x", []domain.PolicyKey{{
			Key: policySourceIssueClosureGate, Value: value,
			Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: testDigest(2)},
		}})
		if err != nil {
			t.Fatalf("policy: %v", err)
		}
		return p
	}
	absent, err := domain.NewResolvedPolicy("run-x", []domain.PolicyKey{{
		Key: "gates.spec_approval", Value: "true",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: testDigest(3)},
	}})
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	cases := []struct {
		name   string
		policy domain.ResolvedPolicy
		want   bool
	}{
		{"absent defaults to policy approval", absent, false},
		{"true is the human gate", key("true"), true},
		{"false is policy approval", key("false"), false},
		{"malformed fails closed to the human gate", key("maybe"), true},
	}
	for _, tc := range cases {
		if got := parseSourceIssueClosureHumanGate(tc.policy); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestContainsSourceReferenceMarker(t *testing.T) {
	t.Parallel()
	reject := []string{
		sourceReferenceOpenMarker,
		"prose\n\n## Source issue\n\nCloses #7",
		"prose\n\n## Source Issue\n\nCloses #7",
		"<!-- freeside:source-reference -->",
	}
	for _, body := range reject {
		if !containsSourceReferenceMarker(body) {
			t.Errorf("marker not detected in %q", body)
		}
	}
	// A v1 record keeps its prose "Source issue:" line; that must not be
	// mistaken for the publisher-owned heading.
	accept := []string{
		"Source issue: https://github.com/owner/name/issues/7",
		"prose about the source issue and closing it",
		"",
	}
	for _, body := range accept {
		if containsSourceReferenceMarker(body) {
			t.Errorf("false marker detection in %q", body)
		}
	}
}

func TestRenderSourceReference(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		res       closureResolution
		wantEmpty bool
		contains  []string
		absent    []string
	}{
		{
			name:     "closes verified",
			res:      closureResolution{outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses}, target: 7},
			contains: []string{sourceReferenceOpenMarker, "\n\nCloses #7\n\n", sourceReferenceCloseMarker},
			absent:   []string{"recommended"},
		},
		{
			name: "closes recommended renders the same bare line as a verified close",
			res: closureResolution{
				outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses, Recommended: true}, target: 9,
			},
			contains: []string{"\n\nCloses #9\n\n"},
			absent:   []string{"recommended", "approver"},
		},
		{
			name:     "refs",
			res:      closureResolution{outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs}, target: 3},
			contains: []string{"Refs #3"},
			absent:   []string{"Closes"},
		},
		{
			name:     "descriptive link names the source url",
			res:      closureResolution{outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceDescriptiveLink}, sourceURL: "https://github.com/o/r/issues/5"},
			contains: []string{"Source issue: https://github.com/o/r/issues/5"},
			absent:   []string{"Closes", "Refs"},
		},
		{
			name:      "descriptive link with no url renders nothing",
			res:       closureResolution{outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceDescriptiveLink}},
			wantEmpty: true,
		},
		{
			name:      "zero value renders nothing",
			res:       closureResolution{},
			wantEmpty: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			section, err := renderSourceReference(tc.res)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if tc.wantEmpty {
				if section != "" {
					t.Fatalf("want empty section, got %q", section)
				}
				return
			}
			// The section is an unheaded lead paragraph (#1553).
			if strings.Contains(section, "## ") {
				t.Errorf("section carries a heading:\n%s", section)
			}
			for _, want := range tc.contains {
				if !strings.Contains(section, want) {
					t.Errorf("section lacks %q:\n%s", want, section)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(section, absent) {
					t.Errorf("section unexpectedly contains %q:\n%s", absent, section)
				}
			}
		})
	}
}

// TestSourceReferenceGolden pins each rendered form byte for byte: the
// reference keyword starts its own line, outside any heading or code fence,
// where GitHub reads a Closes as closing the issue (#1553).
func TestSourceReferenceGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		res  closureResolution
	}{
		{"source-reference-closes", closureResolution{
			outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses}, target: 114,
		}},
		{"source-reference-closes-recommended", closureResolution{
			outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses, Recommended: true}, target: 114,
		}},
		{"source-reference-refs", closureResolution{
			outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs}, target: 114,
		}},
		{"source-reference-descriptive-link", closureResolution{
			outcome:   domain.ClosureOutcome{Reference: domain.ClosureReferenceDescriptiveLink},
			sourceURL: "https://github.com/other/repo/issues/114",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			section, err := renderSourceReference(tc.res)
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, tc.name, append([]byte(section), '\n'))
		})
	}
}

// TestDesiredPRContentPlacesSourceReference: the source-reference section
// closes an opening Why section (#3022) and otherwise heads the body (#1540),
// above Verification either way; its first paragraph is the close reference,
// with no heading between them (#1553). With no reference the prose leads.
func TestDesiredPRContentPlacesSourceReference(t *testing.T) {
	t.Parallel()
	c, _ := verificationFixture(t)
	identity, err := DeriveIdentity(IdentityInput{
		Repo: "freeside-ai/repo", BaseRef: "main", SourceHeadSHA: c.HeadSHA,
		ArtifactDigests: []domain.Digest{c.Artifacts[0].Digest},
	})
	if err != nil {
		t.Fatal(err)
	}
	closes := closureResolution{outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses}, target: 7}
	section := sourceReferenceOpenMarker + "\n\nCloses #7\n\n" + sourceReferenceCloseMarker
	for name, tt := range map[string]struct{ prose, opening string }{
		"inside Why": {
			prose:   "## Why\n\nAuthored prose.\n\n## What\n\nChange.",
			opening: "## Why\n\nAuthored prose.\n\n" + section + "\n\n## What\n\nChange.\n\n",
		},
		"at the head": {
			prose:   "Authored prose.",
			opening: section + "\n\nAuthored prose.\n\n",
		},
	} {
		c.Title, c.Body = "Placement", tt.prose
		_, body, err := desiredPRContent(identity, c, closes, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(body, tt.opening) {
			t.Fatalf("%s: body does not open with %q:\n%s", name, tt.opening, body)
		}
		if strings.Contains(body, "## Source Issue") {
			t.Fatalf("%s: body carries the retired source-reference heading:\n%s", name, body)
		}
		verification := strings.Index(body, "## Verification")
		if verification < strings.Index(body, sourceReferenceCloseMarker) || verification > strings.Index(body, identity.Marker()) {
			t.Fatalf("%s: sections out of order:\n%s", name, body)
		}
		_, plain, err := desiredPRContent(identity, c, closureResolution{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(plain, c.Body) || strings.Contains(plain, sourceReferenceMarkerName) {
			t.Fatalf("%s: reference-free body does not lead with the prose:\n%s", name, plain)
		}
	}
}

// TestDesiredPRContentReferenceChangesOnlyTheSection: switching a held Refs to
// a Closes rewrites only the text between the section markers, so the rest of
// the body the person merging has read stays put.
func TestDesiredPRContentReferenceChangesOnlyTheSection(t *testing.T) {
	t.Parallel()
	c, _ := verificationFixture(t)
	c.Title, c.Body = "Reference switch", "## Why\n\nAuthored prose."
	identity, err := DeriveIdentity(IdentityInput{
		Repo: "freeside-ai/repo", BaseRef: "main", SourceHeadSHA: c.HeadSHA,
		ArtifactDigests: []domain.Digest{c.Artifacts[0].Digest},
	})
	if err != nil {
		t.Fatal(err)
	}
	split := func(res closureResolution) (section, rest string) {
		t.Helper()
		_, body, err := desiredPRContent(identity, c, res, nil)
		if err != nil {
			t.Fatal(err)
		}
		open := strings.Index(body, sourceReferenceOpenMarker) + len(sourceReferenceOpenMarker)
		end := strings.Index(body, sourceReferenceCloseMarker)
		if open < len(sourceReferenceOpenMarker) || end < open {
			t.Fatalf("body lacks a source-reference section:\n%s", body)
		}
		return body[open:end], body[:open] + body[end:]
	}
	refsSection, refsRest := split(closureResolution{
		outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceRefs}, target: 7,
	})
	closesSection, closesRest := split(closureResolution{
		outcome: domain.ClosureOutcome{Reference: domain.ClosureReferenceCloses}, target: 7,
	})
	if refsRest != closesRest {
		t.Errorf("bodies differ outside the section:\nrefs:\n%s\ncloses:\n%s", refsRest, closesRest)
	}
	if refsSection == closesSection {
		t.Errorf("sections are equal, want Refs and Closes to differ: %q", refsSection)
	}
}

func TestReduceClosureApproval(t *testing.T) {
	t.Parallel()
	merge := domain.ProspectiveMerge{
		PublicationIdentity: testDigest(4), CandidateHeadSHA: "head-000", BaseRef: "main", BaseSHA: "base-000",
	}
	other := merge
	other.BaseSHA = "base-999"
	proposal, approval := validClosureProposal(t, merge, true)

	t.Run("policy approval authorizes close", func(t *testing.T) {
		got := reduceClosureApproval(&approval, proposal, merge, false, nil)
		if got != domain.ClosureApprovalStatePolicy {
			t.Fatalf("got %q, want policy", got)
		}
	})
	t.Run("human approval authorizes close", func(t *testing.T) {
		human := approval
		human.Actor = domain.ClosureApprovalActorHuman
		got := reduceClosureApproval(&human, proposal, merge, false, nil)
		if got != domain.ClosureApprovalStateHuman {
			t.Fatalf("got %q, want human", got)
		}
	})
	t.Run("stale approval with an open item is undecided", func(t *testing.T) {
		// AuthorizesClose rejects the approval against the moved merge; the open
		// item bound to the current merge means the decision is still pending.
		got := reduceClosureApproval(&approval, proposal, other, true, &other)
		if got != domain.ClosureApprovalStateNone {
			t.Fatalf("got %q, want none", got)
		}
	})
	t.Run("no approval and no open item is declined", func(t *testing.T) {
		got := reduceClosureApproval(nil, proposal, merge, false, nil)
		if got != domain.ClosureApprovalStateDeclined {
			t.Fatalf("got %q, want declined", got)
		}
	})
	t.Run("open item for a different merge is declined", func(t *testing.T) {
		got := reduceClosureApproval(nil, proposal, merge, true, &other)
		if got != domain.ClosureApprovalStateDeclined {
			t.Fatalf("got %q, want declined", got)
		}
	})
	t.Run("open item for the current merge is undecided", func(t *testing.T) {
		got := reduceClosureApproval(nil, proposal, merge, true, &merge)
		if got != domain.ClosureApprovalStateNone {
			t.Fatalf("got %q, want none", got)
		}
	})
}
