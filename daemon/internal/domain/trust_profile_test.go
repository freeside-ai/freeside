package domain_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func validTrustProfileInput() domain.AutomationTrustProfileInput {
	return domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/demo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
		ProtectedPaths: domain.ProtectedPathConfig{
			ExtraAutomationControlPatterns: []string{"deploy/**"},
			ExtraPromptsAndPolicyPatterns:  []string{"prompts/**"},
		},
	}
}

// TestTrustProfileDigest: the profile digest is an authenticated content
// address (plan §5.5 binds runs and publication to it), verified rather than
// trusted at every boundary that re-runs Validate, so a forged digest and
// content altered under a bound digest both fail closed.
func TestTrustProfileDigest(t *testing.T) {
	base, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if base.ProfileDigest == "" {
		t.Fatal("constructor left an empty profile digest")
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("constructed profile rejected: %v", err)
	}

	// A forged digest is rejected on a path that bypasses the constructor
	// (what decode hits on read and a struct literal hits on write).
	forged := base
	forged.ProfileDigest = "sha256:forged"
	if err := forged.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("forged digest error = %v, want ErrProfileDigestMismatch", err)
	}

	// Content altered under the bound digest is drift and fails closed: every
	// posture field participates in the address.
	drifted := base
	drifted.AllowSelfHostedCI = true
	if err := drifted.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("drifted content error = %v, want ErrProfileDigestMismatch", err)
	}

	// The immutable repository identity participates in the address, so a
	// caller cannot retain approval while redirecting a profile to another
	// repository that later occupies the same owner/name.
	rebound := base
	rebound.RepositoryID++
	if err := rebound.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("repository-ID flip error = %v, want ErrProfileDigestMismatch", err)
	}

	// A commit-plan policy flip under the bound digest is the same drift
	// class: the §5.6 gating keys participate in the address, so flipping the
	// mode requires owner re-approval of a new digest.
	planFlipped := base
	planFlipped.CommitPlan = domain.CommitPlanPlanPreferred
	if err := planFlipped.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("commit-plan flip error = %v, want ErrProfileDigestMismatch", err)
	}

	// The issue_comment key and each audited entry participate in the
	// address: accepting a workflow, or a different closure for one, is a new
	// digest the owner has to approve.
	withSet := validTrustProfileInput()
	withSet.AllowIssueCommentWorkflows = true
	withSet.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"},
	}
	accepted, err := domain.NewAutomationTrustProfile(withSet)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile with issue_comment set: %v", err)
	}
	if accepted.ProfileDigest == base.ProfileDigest {
		t.Fatal("accepting an issue_comment workflow left the digest unchanged")
	}
	commentsOnly := validTrustProfileInput()
	commentsOnly.AllowIssueCommentWorkflows = true
	acceptedNone, err := domain.NewAutomationTrustProfile(commentsOnly)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile accepting comments with no workflows: %v", err)
	}
	if acceptedNone.ProfileDigest == base.ProfileDigest || acceptedNone.ProfileDigest == accepted.ProfileDigest {
		t.Fatal("accepting the comment operation over no workflows shares another profile's digest")
	}
	keyFlipped := accepted
	keyFlipped.AllowIssueCommentWorkflows = false
	keyFlipped.IssueCommentWorkflows = nil
	if err := keyFlipped.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("issue_comment key flip error = %v, want ErrProfileDigestMismatch", err)
	}
	entryEdited := accepted
	entryEdited.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/triage.yml", Digest: "sha256:edited-closure"},
	}
	if err := entryEdited.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("issue_comment entry edit error = %v, want ErrProfileDigestMismatch", err)
	}

	// The issues key and each audited entry participate in the address as well.
	withIssues := validTrustProfileInput()
	withIssues.AllowIssueWorkflows = true
	withIssues.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/label.yml", Digest: "sha256:label-closure"},
	}
	acceptedIssues, err := domain.NewAutomationTrustProfile(withIssues)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile with issues set: %v", err)
	}
	if acceptedIssues.ProfileDigest == base.ProfileDigest {
		t.Fatal("accepting an issues workflow left the digest unchanged")
	}
	issuesOnly := validTrustProfileInput()
	issuesOnly.AllowIssueWorkflows = true
	acceptedNoIssues, err := domain.NewAutomationTrustProfile(issuesOnly)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile accepting filings with no workflows: %v", err)
	}
	if acceptedNoIssues.ProfileDigest == base.ProfileDigest || acceptedNoIssues.ProfileDigest == acceptedIssues.ProfileDigest {
		t.Fatal("accepting autonomous filing over no workflows shares another profile's digest")
	}
	issuesKeyFlipped := acceptedIssues
	issuesKeyFlipped.AllowIssueWorkflows = false
	issuesKeyFlipped.IssueWorkflows = nil
	if err := issuesKeyFlipped.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("issues key flip error = %v, want ErrProfileDigestMismatch", err)
	}
	issuesEntryEdited := acceptedIssues
	issuesEntryEdited.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/label.yml", Digest: "sha256:edited-closure"},
	}
	if err := issuesEntryEdited.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("issues entry edit error = %v, want ErrProfileDigestMismatch", err)
	}

	// Pattern order and duplication do not change the address: the
	// constructor canonicalizes, so equal content converges on one digest.
	in := validTrustProfileInput()
	in.ProtectedPaths.ExtraAutomationControlPatterns = []string{"deploy/**", "ci/*.sh"}
	in.ProtectedPaths.ExtraEgressAndTrustPatterns = []string{"egress.yaml", "trust/**"}
	sorted, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile sorted: %v", err)
	}
	in.ProtectedPaths.ExtraAutomationControlPatterns = []string{"ci/*.sh", "deploy/**", "ci/*.sh"}
	in.ProtectedPaths.ExtraEgressAndTrustPatterns = []string{"trust/**", "egress.yaml", "trust/**"}
	reordered, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile reordered: %v", err)
	}
	if sorted.ProfileDigest != reordered.ProfileDigest {
		t.Fatalf("digest depends on pattern order: %q vs %q", sorted.ProfileDigest, reordered.ProfileDigest)
	}
	// Nil and empty widening are one representation: canonicalize collapses
	// an empty list to nil, so "no widening" has a single digest.
	in.ProtectedPaths = domain.ProtectedPathConfig{}
	nilConfig, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile nil config: %v", err)
	}
	in.ProtectedPaths = domain.ProtectedPathConfig{ExtraGitMetadataPatterns: []string{}}
	emptyConfig, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile empty config: %v", err)
	}
	if nilConfig.ProfileDigest != emptyConfig.ProfileDigest {
		t.Fatalf("nil and empty widening diverge: %q vs %q", nilConfig.ProfileDigest, emptyConfig.ProfileDigest)
	}
}

// TestTrustProfileValidation rejects each malformed field with its sentinel.
func TestTrustProfileValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*domain.AutomationTrustProfileInput)
		want   error
	}{
		{"empty repo", func(in *domain.AutomationTrustProfileInput) { in.Repo = "" }, domain.ErrEmptyField},
		{"zero repository id", func(in *domain.AutomationTrustProfileInput) { in.RepositoryID = 0 }, domain.ErrNonPositive},
		{"negative repository id", func(in *domain.AutomationTrustProfileInput) { in.RepositoryID = -1 }, domain.ErrNonPositive},
		{"invalid pr_execution", func(in *domain.AutomationTrustProfileInput) { in.PRExecution = "trusted" }, domain.ErrInvalidPRExecutionMode},
		{"empty pr_execution", func(in *domain.AutomationTrustProfileInput) { in.PRExecution = "" }, domain.ErrInvalidPRExecutionMode},
		{"invalid automation changes", func(in *domain.AutomationTrustProfileInput) { in.CandidateAutomationChanges = "allow" }, domain.ErrInvalidAutomationChanges},
		{"invalid token permissions", func(in *domain.AutomationTrustProfileInput) { in.PRGitHubTokenPermissions = "admin" }, domain.ErrInvalidTokenPermissions},
		{"empty workflow audit digest", func(in *domain.AutomationTrustProfileInput) { in.WorkflowAuditDigest = "" }, domain.ErrEmptyField},
		{"invalid commit plan", func(in *domain.AutomationTrustProfileInput) { in.CommitPlan = "plan_required" }, domain.ErrInvalidCommitPlanMode},
		{"empty commit plan", func(in *domain.AutomationTrustProfileInput) { in.CommitPlan = "" }, domain.ErrInvalidCommitPlanMode},
		{"unregistered message ruleset", func(in *domain.AutomationTrustProfileInput) { in.MessageRuleset = "github/2" }, domain.ErrUnknownMessageRuleset},
		{"empty message ruleset", func(in *domain.AutomationTrustProfileInput) { in.MessageRuleset = "" }, domain.ErrUnknownMessageRuleset},
		{"invalid review mode", func(in *domain.AutomationTrustProfileInput) { in.Review.Mode = "manual" }, domain.ErrInvalidReviewMode},
		{"empty review config digest", func(in *domain.AutomationTrustProfileInput) { in.Review.ConfigDigest = "" }, domain.ErrEmptyField},
		{"empty pattern", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraReviewerInstructionPatterns = []string{""}
		}, domain.ErrEmptyField},
		{"absolute pattern", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraReviewerInstructionPatterns = []string{"/etc/passwd"}
		}, domain.ErrPatternsNotCanonical},
		{"doubled slash", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraAutomationControlPatterns = []string{"deploy//**"}
		}, domain.ErrPatternsNotCanonical},
		{"parent segment", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraAutomationControlPatterns = []string{"tools/../ci/**"}
		}, domain.ErrPatternsNotCanonical},
		{"dot segment", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraVerificationControlPatterns = []string{"./Makefile"}
		}, domain.ErrPatternsNotCanonical},
		{"trailing slash", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraGitMetadataPatterns = []string{"vendor/"}
		}, domain.ErrPatternsNotCanonical},
		{"empty prompts pattern", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraPromptsAndPolicyPatterns = []string{""}
		}, domain.ErrEmptyField},
		{"absolute egress pattern", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraEgressAndTrustPatterns = []string{"/egress.yaml"}
		}, domain.ErrPatternsNotCanonical},
		{"parent segment materiality pattern", func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraMaterialityRulesPatterns = []string{"docs/../plan.md"}
		}, domain.ErrPatternsNotCanonical},
		{"issue_comment key false with a workflow", func(in *domain.AutomationTrustProfileInput) {
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml", Digest: "sha256:a"}}
		}, domain.ErrIssueCommentWorkflowsInvalid},
		{"issue_comment workflow empty path", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueCommentWorkflows = true
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Digest: "sha256:a"}}
		}, domain.ErrEmptyField},
		{"issue_comment workflow empty digest", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueCommentWorkflows = true
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml"}}
		}, domain.ErrEmptyField},
		{"issue_comment workflow outside workflows directory", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueCommentWorkflows = true
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/actions/a.yml", Digest: "sha256:a"}}
		}, domain.ErrIssueCommentWorkflowsInvalid},
		{"issue_comment workflow non-canonical path", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueCommentWorkflows = true
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/../a.yml", Digest: "sha256:a"}}
		}, domain.ErrIssueCommentWorkflowsInvalid},
		{"issue_comment workflow listed twice with different digests", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueCommentWorkflows = true
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
				{Path: ".github/workflows/a.yml", Digest: "sha256:a"},
				{Path: ".github/workflows/a.yml", Digest: "sha256:b"},
			}
		}, domain.ErrIssueCommentWorkflowsInvalid},
		{"issues key false with a workflow", func(in *domain.AutomationTrustProfileInput) {
			in.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml", Digest: "sha256:a"}}
		}, domain.ErrIssueWorkflowsInvalid},
		{"issues workflow empty path", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueWorkflows = true
			in.IssueWorkflows = []domain.IssueCommentWorkflow{{Digest: "sha256:a"}}
		}, domain.ErrEmptyField},
		{"issues workflow empty digest", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueWorkflows = true
			in.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml"}}
		}, domain.ErrEmptyField},
		{"issues workflow outside workflows directory", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueWorkflows = true
			in.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/actions/a.yml", Digest: "sha256:a"}}
		}, domain.ErrIssueWorkflowsInvalid},
		{"issues workflow non-canonical path", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueWorkflows = true
			in.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/../a.yml", Digest: "sha256:a"}}
		}, domain.ErrIssueWorkflowsInvalid},
		{"issues workflow listed twice with different digests", func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueWorkflows = true
			in.IssueWorkflows = []domain.IssueCommentWorkflow{
				{Path: ".github/workflows/a.yml", Digest: "sha256:a"},
				{Path: ".github/workflows/a.yml", Digest: "sha256:b"},
			}
		}, domain.ErrIssueWorkflowsInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validTrustProfileInput()
			tt.mutate(&in)
			if _, err := domain.NewAutomationTrustProfile(in); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}

	// A malformed glob is rejected with path.Match's syntax error.
	in := validTrustProfileInput()
	in.ProtectedPaths.ExtraGitMetadataPatterns = []string{"[unclosed"}
	if _, err := domain.NewAutomationTrustProfile(in); err == nil {
		t.Fatal("malformed glob accepted")
	}

	// A literal that bypasses the constructor with unsorted or duplicated
	// patterns is rejected: canonical order is what makes the stored body
	// carry exactly the content the digest addresses.
	base, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	unsorted := base
	unsorted.ProtectedPaths.ExtraAutomationControlPatterns = []string{"deploy/**", "ci/*.sh"}
	if err := unsorted.Validate(); !errors.Is(err, domain.ErrPatternsNotCanonical) {
		t.Fatalf("unsorted patterns error = %v, want ErrPatternsNotCanonical", err)
	}
	dup := base
	dup.ProtectedPaths.ExtraAutomationControlPatterns = []string{"deploy/**", "deploy/**"}
	if err := dup.Validate(); !errors.Is(err, domain.ErrPatternsNotCanonical) {
		t.Fatalf("duplicate patterns error = %v, want ErrPatternsNotCanonical", err)
	}
	// A non-nil empty list is the nil content in a different encoding; one
	// representation per content is what write-once replay convergence
	// depends on, so the literal path rejects it (the constructor
	// canonicalizes it away).
	emptyList := base
	emptyList.ProtectedPaths.ExtraGitMetadataPatterns = []string{}
	if err := emptyList.Validate(); !errors.Is(err, domain.ErrPatternsNotCanonical) {
		t.Fatalf("empty-list patterns error = %v, want ErrPatternsNotCanonical", err)
	}

	// The issue_comment set has the same one-representation rule.
	withSet := validTrustProfileInput()
	withSet.AllowIssueCommentWorkflows = true
	withSet.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/a.yml", Digest: "sha256:a"},
		{Path: ".github/workflows/b.yml", Digest: "sha256:b"},
	}
	listed, err := domain.NewAutomationTrustProfile(withSet)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile with issue_comment set: %v", err)
	}
	unsortedSet := listed
	unsortedSet.IssueCommentWorkflows = []domain.IssueCommentWorkflow{listed.IssueCommentWorkflows[1], listed.IssueCommentWorkflows[0]}
	if err := unsortedSet.Validate(); !errors.Is(err, domain.ErrIssueCommentWorkflowsInvalid) {
		t.Fatalf("unsorted issue_comment set error = %v, want ErrIssueCommentWorkflowsInvalid", err)
	}
	emptySet := base
	emptySet.IssueCommentWorkflows = []domain.IssueCommentWorkflow{}
	if err := emptySet.Validate(); !errors.Is(err, domain.ErrIssueCommentWorkflowsInvalid) {
		t.Fatalf("empty-list issue_comment set error = %v, want ErrIssueCommentWorkflowsInvalid", err)
	}

	withIssuesSet := validTrustProfileInput()
	withIssuesSet.AllowIssueWorkflows = true
	withIssuesSet.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/a.yml", Digest: "sha256:a"},
		{Path: ".github/workflows/b.yml", Digest: "sha256:b"},
	}
	listedIssues, err := domain.NewAutomationTrustProfile(withIssuesSet)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile with issues set: %v", err)
	}
	unsortedIssues := listedIssues
	unsortedIssues.IssueWorkflows = []domain.IssueCommentWorkflow{listedIssues.IssueWorkflows[1], listedIssues.IssueWorkflows[0]}
	if err := unsortedIssues.Validate(); !errors.Is(err, domain.ErrIssueWorkflowsInvalid) {
		t.Fatalf("unsorted issues set error = %v, want ErrIssueWorkflowsInvalid", err)
	}
	emptyIssues := base
	emptyIssues.IssueWorkflows = []domain.IssueCommentWorkflow{}
	if err := emptyIssues.Validate(); !errors.Is(err, domain.ErrIssueWorkflowsInvalid) {
		t.Fatalf("empty-list issues set error = %v, want ErrIssueWorkflowsInvalid", err)
	}
}

// TestTrustProfileIssueCommentWorkflowsDecode: the key and set round-trip
// through a stored body in every state, and a profile that accepts no comment
// stores neither member, so its body is the one it had before the fields
// existed and decodes back as false and empty.
func TestTrustProfileIssueCommentWorkflowsDecode(t *testing.T) {
	withSet := validTrustProfileInput()
	withSet.AllowIssueCommentWorkflows = true
	withSet.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"},
	}
	commentsOnly := validTrustProfileInput()
	commentsOnly.AllowIssueCommentWorkflows = true
	for name, in := range map[string]domain.AutomationTrustProfileInput{
		"key true with set":   withSet,
		"key true, no set":    commentsOnly,
		"key false and empty": validTrustProfileInput(),
	} {
		t.Run(name, func(t *testing.T) {
			original, err := domain.NewAutomationTrustProfile(in)
			if err != nil {
				t.Fatalf("NewAutomationTrustProfile: %v", err)
			}
			body, err := json.Marshal(original)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var decoded domain.AutomationTrustProfile
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if err := decoded.Validate(); err != nil {
				t.Fatalf("decoded profile rejected: %v", err)
			}
			if !reflect.DeepEqual(decoded, original) {
				t.Fatalf("round trip diverged:\n got %#v\nwant %#v", decoded, original)
			}
		})
	}

	t.Run("members absent", func(t *testing.T) {
		original, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
		if err != nil {
			t.Fatalf("NewAutomationTrustProfile: %v", err)
		}
		body, err := json.Marshal(original)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatalf("unmarshal fields: %v", err)
		}
		for _, member := range []string{"allow_issue_comment_workflows", "issue_comment_workflows"} {
			if _, ok := fields[member]; ok {
				t.Fatalf("profile accepting no comment stores %s: %s", member, body)
			}
		}
		var decoded domain.AutomationTrustProfile
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if decoded.AllowIssueCommentWorkflows || decoded.IssueCommentWorkflows != nil {
			t.Fatalf("absent members decoded as %t, %#v; want false and nil",
				decoded.AllowIssueCommentWorkflows, decoded.IssueCommentWorkflows)
		}
		if err := decoded.Validate(); err != nil {
			t.Fatalf("profile without the members rejected: %v", err)
		}
	})
}

// TestEvaluateIssueCommentWorkflowDrift: the comment precondition approves
// only the set the owner accepted, compared by path and digest, and names the
// first differing path. Its refusal is not publication drift.
func TestEvaluateIssueCommentWorkflowDrift(t *testing.T) {
	triage := domain.IssueCommentWorkflow{Path: ".github/workflows/triage.yml", Digest: "sha256:triage"}
	bot := domain.IssueCommentWorkflow{Path: ".github/workflows/bot.yml", Digest: "sha256:bot"}
	none, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	in := validTrustProfileInput()
	in.AllowIssueCommentWorkflows = true
	acceptedNone, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile accepting no workflows: %v", err)
	}
	in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{triage}
	accepted, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile accepted: %v", err)
	}

	tests := []struct {
		name       string
		profile    domain.AutomationTrustProfile
		observed   []domain.IssueCommentWorkflow
		wantPath   string
		wantChange domain.IssueCommentWorkflowChange
	}{
		// A profile without the key, as every profile reviewed before it
		// existed is, approves no comment even on a repository that runs none.
		{name: "key false, none observed", profile: none, wantChange: domain.IssueCommentWorkflowUnaccepted},
		{
			name: "key false, one observed", profile: none, observed: []domain.IssueCommentWorkflow{triage},
			wantPath: triage.Path, wantChange: domain.IssueCommentWorkflowUnaccepted,
		},
		{name: "key true, no set, none observed", profile: acceptedNone},
		{
			name: "key true, no set, one observed", profile: acceptedNone, observed: []domain.IssueCommentWorkflow{triage},
			wantPath: triage.Path, wantChange: domain.IssueCommentWorkflowAdded,
		},
		{name: "key true, audited set observed", profile: accepted, observed: []domain.IssueCommentWorkflow{triage}},
		{
			name: "added workflow", profile: accepted, observed: []domain.IssueCommentWorkflow{bot, triage},
			wantPath: bot.Path, wantChange: domain.IssueCommentWorkflowAdded,
		},
		{
			name: "removed workflow", profile: accepted,
			wantPath: triage.Path, wantChange: domain.IssueCommentWorkflowRemoved,
		},
		{
			name: "changed digest", profile: accepted,
			observed: []domain.IssueCommentWorkflow{{Path: triage.Path, Digest: "sha256:edited"}},
			wantPath: triage.Path, wantChange: domain.IssueCommentWorkflowChanged,
		},
		{
			name: "added after the audited set", profile: accepted,
			observed: []domain.IssueCommentWorkflow{triage, {Path: ".github/workflows/zz.yml", Digest: "sha256:zz"}},
			wantPath: ".github/workflows/zz.yml", wantChange: domain.IssueCommentWorkflowAdded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := domain.EvaluateIssueCommentWorkflowDrift(tt.profile, tt.observed)
			if tt.wantChange == "" {
				if err != nil {
					t.Fatalf("approved set refused: %v", err)
				}
				return
			}
			if !errors.Is(err, domain.ErrIssueCommentWorkflowsNotApproved) {
				t.Fatalf("error = %v, want ErrIssueCommentWorkflowsNotApproved", err)
			}
			if errors.Is(err, domain.ErrTrustProfileDrift) {
				t.Fatalf("comment refusal %v matches ErrTrustProfileDrift", err)
			}
			var drift *domain.IssueCommentWorkflowDriftError
			if !errors.As(err, &drift) {
				t.Fatalf("error %T is not *IssueCommentWorkflowDriftError", err)
			}
			if drift.Path != tt.wantPath || drift.Change != tt.wantChange {
				t.Fatalf("drift = %s %s, want %s %s", drift.Path, drift.Change, tt.wantPath, tt.wantChange)
			}
		})
	}
}

// TestTrustProfileIssueWorkflowsDecode: the issues key and set round-trip
// through a stored body in every state, and a profile without them omits both
// members so its body and digest stay unchanged.
func TestTrustProfileIssueWorkflowsDecode(t *testing.T) {
	withSet := validTrustProfileInput()
	withSet.AllowIssueWorkflows = true
	withSet.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/label.yml", Digest: "sha256:label-closure"},
	}
	issuesOnly := validTrustProfileInput()
	issuesOnly.AllowIssueWorkflows = true
	for name, in := range map[string]domain.AutomationTrustProfileInput{
		"key true with set":   withSet,
		"key true, no set":    issuesOnly,
		"key false and empty": validTrustProfileInput(),
	} {
		t.Run(name, func(t *testing.T) {
			original, err := domain.NewAutomationTrustProfile(in)
			if err != nil {
				t.Fatalf("NewAutomationTrustProfile: %v", err)
			}
			body, err := json.Marshal(original)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var decoded domain.AutomationTrustProfile
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if err := decoded.Validate(); err != nil {
				t.Fatalf("decoded profile rejected: %v", err)
			}
			if !reflect.DeepEqual(decoded, original) {
				t.Fatalf("round trip diverged:\n got %#v\nwant %#v", decoded, original)
			}
		})
	}

	t.Run("members absent", func(t *testing.T) {
		original, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
		if err != nil {
			t.Fatalf("NewAutomationTrustProfile: %v", err)
		}
		body, err := json.Marshal(original)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatalf("unmarshal fields: %v", err)
		}
		for _, member := range []string{"allow_issue_workflows", "issue_workflows"} {
			if _, ok := fields[member]; ok {
				t.Fatalf("profile without issues acceptance stores %s: %s", member, body)
			}
		}
		var decoded domain.AutomationTrustProfile
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if decoded.AllowIssueWorkflows || decoded.IssueWorkflows != nil {
			t.Fatalf("absent members decoded as %t, %#v; want false and nil",
				decoded.AllowIssueWorkflows, decoded.IssueWorkflows)
		}
		if err := decoded.Validate(); err != nil {
			t.Fatalf("profile without the members rejected: %v", err)
		}
	})
}

// TestEvaluateIssueWorkflowDrift: the autonomous-filing precondition approves
// only the set the owner accepted, compared by path and digest, and names the
// first differing path. Its refusal is distinct from publication drift and
// from an issue_comment refusal.
func TestEvaluateIssueWorkflowDrift(t *testing.T) {
	label := domain.IssueCommentWorkflow{Path: ".github/workflows/label.yml", Digest: "sha256:label"}
	auto := domain.IssueCommentWorkflow{Path: ".github/workflows/auto.yml", Digest: "sha256:auto"}
	none, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	in := validTrustProfileInput()
	in.AllowIssueWorkflows = true
	acceptedNone, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile accepting no workflows: %v", err)
	}
	in.IssueWorkflows = []domain.IssueCommentWorkflow{label}
	accepted, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile accepted: %v", err)
	}

	tests := []struct {
		name       string
		profile    domain.AutomationTrustProfile
		observed   []domain.IssueCommentWorkflow
		wantPath   string
		wantChange domain.IssueCommentWorkflowChange
	}{
		{name: "key false, none observed", profile: none, wantChange: domain.IssueCommentWorkflowUnaccepted},
		{
			name: "key false, one observed", profile: none, observed: []domain.IssueCommentWorkflow{label},
			wantPath: label.Path, wantChange: domain.IssueCommentWorkflowUnaccepted,
		},
		{name: "key true, no set, none observed", profile: acceptedNone},
		{
			name: "key true, no set, one observed", profile: acceptedNone, observed: []domain.IssueCommentWorkflow{label},
			wantPath: label.Path, wantChange: domain.IssueCommentWorkflowAdded,
		},
		{name: "key true, audited set observed", profile: accepted, observed: []domain.IssueCommentWorkflow{label}},
		{
			name: "added workflow", profile: accepted, observed: []domain.IssueCommentWorkflow{auto, label},
			wantPath: auto.Path, wantChange: domain.IssueCommentWorkflowAdded,
		},
		{
			name: "removed workflow", profile: accepted,
			wantPath: label.Path, wantChange: domain.IssueCommentWorkflowRemoved,
		},
		{
			name: "changed digest", profile: accepted,
			observed: []domain.IssueCommentWorkflow{{Path: label.Path, Digest: "sha256:edited"}},
			wantPath: label.Path, wantChange: domain.IssueCommentWorkflowChanged,
		},
		{
			name: "added after the audited set", profile: accepted,
			observed: []domain.IssueCommentWorkflow{label, {Path: ".github/workflows/zz.yml", Digest: "sha256:zz"}},
			wantPath: ".github/workflows/zz.yml", wantChange: domain.IssueCommentWorkflowAdded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := domain.EvaluateIssueWorkflowDrift(tt.profile, tt.observed)
			if tt.wantChange == "" {
				if err != nil {
					t.Fatalf("approved set refused: %v", err)
				}
				return
			}
			if !errors.Is(err, domain.ErrIssueWorkflowsNotApproved) {
				t.Fatalf("error = %v, want ErrIssueWorkflowsNotApproved", err)
			}
			if errors.Is(err, domain.ErrTrustProfileDrift) {
				t.Fatalf("issues refusal %v matches ErrTrustProfileDrift", err)
			}
			if errors.Is(err, domain.ErrIssueCommentWorkflowsNotApproved) {
				t.Fatalf("issues refusal %v matches ErrIssueCommentWorkflowsNotApproved", err)
			}
			var drift *domain.IssueWorkflowDriftError
			if !errors.As(err, &drift) {
				t.Fatalf("error %T is not *IssueWorkflowDriftError", err)
			}
			if drift.Path != tt.wantPath || drift.Change != tt.wantChange {
				t.Fatalf("drift = %s %s, want %s %s", drift.Path, drift.Change, tt.wantPath, tt.wantChange)
			}
		})
	}
}

// TestTrustProfileRoundTrip: a serialized widened profile decodes to the
// same value and passes Validate's digest recompute — the path a store read
// takes (decode re-runs Validate), covered here for every pattern list.
func TestTrustProfileRoundTrip(t *testing.T) {
	in := validTrustProfileInput()
	in.ProtectedPaths = domain.ProtectedPathConfig{
		ExtraAutomationControlPatterns:   []string{"deploy/**"},
		ExtraReviewerInstructionPatterns: []string{"REVIEWING.md"},
		ExtraGitMetadataPatterns:         []string{"vendor/**"},
		ExtraVerificationControlPatterns: []string{"Makefile"},
		ExtraPromptsAndPolicyPatterns:    []string{"prompts/**"},
		ExtraEgressAndTrustPatterns:      []string{"egress.yaml"},
		ExtraMaterialityRulesPatterns:    []string{"docs/plan.md"},
	}
	original, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	body, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded domain.AutomationTrustProfile
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded profile rejected: %v", err)
	}
	if !reflect.DeepEqual(decoded, original) {
		t.Fatalf("round trip diverged:\n got %#v\nwant %#v", decoded, original)
	}
}

// fullyPopulatedTrustProfileInput is the digest-stability fixture: every
// field non-zero where the posture allows it. It is also what the stale-v2
// re-approval test perturbs, so both pins describe one content.
func fullyPopulatedTrustProfileInput() domain.AutomationTrustProfileInput {
	return domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/demo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		AllowOIDC:                  true,
		AllowEnvironmentSecrets:    false,
		AllowSecretBearingPRJobs:   false,
		AllowSelfHostedCI:          true,
		AllowPullRequestTarget:     false,
		AllowReusableWorkflows:     true,
		AllowPackagePublishing:     true,
		AllowArtifactConsumers:     true,
		CommitPlan:                 domain.CommitPlanPlanPreferred,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
		ProtectedPaths: domain.ProtectedPathConfig{
			ExtraAutomationControlPatterns:   []string{"deploy/**"},
			ExtraReviewerInstructionPatterns: []string{"REVIEWING.md"},
			ExtraGitMetadataPatterns:         []string{"vendor/**"},
			ExtraVerificationControlPatterns: []string{"Makefile"},
			ExtraPromptsAndPolicyPatterns:    []string{"prompts/**"},
			ExtraEgressAndTrustPatterns:      []string{"egress.yaml"},
			ExtraMaterialityRulesPatterns:    []string{"docs/plan.md"},
		},
		AllowIssueCommentWorkflows: true,
		IssueCommentWorkflows: []domain.IssueCommentWorkflow{
			{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"},
		},
	}
}

// TestTrustProfileDigestStability pins the v6 canonical form: a fixed,
// fully-populated profile resolves to this digest on every build. A mismatch
// means the canonical encoding changed without a version bump (or a bump
// without repinning), either of which would read unchanged profiles as drift
// across a daemon upgrade (plan §5.5).
func TestTrustProfileDigestStability(t *testing.T) {
	p, err := domain.NewAutomationTrustProfile(fullyPopulatedTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	const want = domain.Digest("sha256:72738dfa0acb0d73d866c1fd98031d69fec08d71064c46783b794c8bc4bfc5b5")
	if p.ProfileDigest != want {
		t.Fatalf("v6 canonical digest = %q, want %q", p.ProfileDigest, want)
	}
}

// TestTrustProfileAdvisoryAutomationChanges: the advisory stance joined the
// profile without an encoding bump. A block profile keeps the v6 pin above,
// an advisory profile is a different digest (so approving it is a fresh
// profile review), flipping a stored block profile to advisory under its old
// digest fails the digest recompute, and a stance value this build does not
// know fails Validate before any digest is trusted.
func TestTrustProfileAdvisoryAutomationChanges(t *testing.T) {
	in := fullyPopulatedTrustProfileInput()
	if in.CandidateAutomationChanges != domain.AutomationChangesBlocked {
		t.Fatalf("fixture stance = %q, want block", in.CandidateAutomationChanges)
	}
	blocked, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatal(err)
	}
	in.CandidateAutomationChanges = domain.AutomationChangesAdvisory
	advisory, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("advisory profile refused: %v", err)
	}
	if advisory.ProfileDigest == blocked.ProfileDigest {
		t.Fatal("advisory and block profiles share a digest")
	}
	if err := advisory.Validate(); err != nil {
		t.Fatalf("advisory profile fails Validate: %v", err)
	}

	flipped := blocked
	flipped.CandidateAutomationChanges = domain.AutomationChangesAdvisory
	if err := flipped.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("flipped stance under the block digest error = %v, want ErrProfileDigestMismatch", err)
	}
	unknown := advisory
	unknown.CandidateAutomationChanges = "allow"
	if err := unknown.Validate(); !errors.Is(err, domain.ErrInvalidAutomationChanges) {
		t.Fatalf("unknown stance error = %v, want ErrInvalidAutomationChanges", err)
	}
}

// TestTrustProfileDigestStableWithoutIssueCommentWorkflows: the issue_comment
// key and set joined the profile without an encoding bump, which is sound
// only while a profile without them encodes to the bytes it always had. The
// fully populated fixture without them resolves to the pin it had before
// they existed, so every stored profile keeps its approved digest and every
// in-flight publication can still read the profile it was admitted under;
// such a profile approves no comment (TestEvaluateIssueCommentWorkflowDrift).
func TestTrustProfileDigestStableWithoutIssueCommentWorkflows(t *testing.T) {
	in := fullyPopulatedTrustProfileInput()
	in.AllowIssueCommentWorkflows, in.IssueCommentWorkflows = false, nil
	p, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	const want = domain.Digest("sha256:b94adf427ed789a207d3e42b2e10022575defc54f3317fa739a5e7704eb2dd47")
	if p.ProfileDigest != want {
		t.Fatalf("digest without issue_comment workflows = %q, want the pre-field pin %q", p.ProfileDigest, want)
	}
}

// TestTrustProfileV4DigestRequiresReapproval pins the v5 repository-ID
// binding: approval under v4 named only owner/repo, so it cannot authorize a
// canonical repository ID without owner re-approval.
func TestTrustProfileV4DigestRequiresReapproval(t *testing.T) {
	p, err := domain.NewAutomationTrustProfile(fullyPopulatedTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	const v4Digest = domain.Digest("sha256:5dda565a91631a7058152f2aacf85a6ab7870ee12f70f5e5da6fbeea4bdb83f5")
	stale := p
	stale.ProfileDigest = v4Digest
	if err := stale.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("v4-approved digest error = %v, want ErrProfileDigestMismatch", err)
	}
}

// TestTrustProfileV3DigestRequiresReapproval pins the earlier v4 allow-axis
// expansion: approval under v3 did not cover the three new privileges.
func TestTrustProfileV3DigestRequiresReapproval(t *testing.T) {
	p, err := domain.NewAutomationTrustProfile(fullyPopulatedTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	const v3Digest = domain.Digest("sha256:9c5e7c171d229057d8f75fcf844c51901c181a0f740cf0d142461b0a66cc696d")
	stale := p
	stale.ProfileDigest = v3Digest
	if err := stale.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("v3-approved digest error = %v, want ErrProfileDigestMismatch", err)
	}
}

// TestTrustProfileV2DigestRequiresReapproval is a migration-path proof for
// profile encoding bumps: a digest a human approved under v2 (the pinned v2
// stability digest, computed over this same content before commit_plan and
// message_ruleset existed) no longer validates, so every stored profile
// fails closed until an owner records a re-approved current profile. The
// conservative single_commit default therefore arrives only through that
// re-approval, never by silent injection into an already-approved digest.
func TestTrustProfileV2DigestRequiresReapproval(t *testing.T) {
	p, err := domain.NewAutomationTrustProfile(fullyPopulatedTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	// The v2 pin from TestTrustProfileDigestStability before the bump.
	const v2Digest = domain.Digest("sha256:47ea9bd9d11adf9daf2f5861b87a54feb1d6a47829fef78bc32c7bef9e5d9ea3")
	stale := p
	stale.ProfileDigest = v2Digest
	if err := stale.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("v2-approved digest error = %v, want ErrProfileDigestMismatch", err)
	}
}

// TestTrustProfileDigestStableWithoutExternalReviewers: the allowlist joined
// the profile without an encoding bump, which is sound only while a profile
// without one encodes to the bytes it always had. The fully populated
// fixture has no allowlist, so its digest is still the v6 pin above; nil and
// empty input are the same content; and the serialized body carries no
// external_reviewers member, so a stored row is byte-identical too.
func TestTrustProfileDigestStableWithoutExternalReviewers(t *testing.T) {
	in := fullyPopulatedTrustProfileInput()
	in.ExternalReviewers = []domain.ExternalReviewer{}
	p, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if p.ExternalReviewers != nil {
		t.Fatalf("empty allowlist = %#v, want nil", p.ExternalReviewers)
	}
	const want = domain.Digest("sha256:72738dfa0acb0d73d866c1fd98031d69fec08d71064c46783b794c8bc4bfc5b5")
	if p.ProfileDigest != want {
		t.Fatalf("digest without an allowlist = %q, want the v6 pin %q", p.ProfileDigest, want)
	}
	body, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), "external_reviewers") {
		t.Fatalf("profile without an allowlist serializes the member: %s", body)
	}
}

func externalReviewer(accountID int64, login string) domain.ExternalReviewer {
	return domain.ExternalReviewer{
		Forge: domain.ExternalReviewForgeGitHub, AccountID: accountID, Login: login,
		Authority: domain.ExternalReviewDriveRound,
	}
}

// TestTrustProfileExternalReviewers: the allowlist is part of the content
// address, canonical by construction, and admits only an exact identity.
func TestTrustProfileExternalReviewers(t *testing.T) {
	base, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	in := validTrustProfileInput()
	in.ExternalReviewers = []domain.ExternalReviewer{
		externalReviewer(900, "maintainer"),
		externalReviewer(41, "codex[bot]"),
		externalReviewer(900, "maintainer"),
	}
	listed, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile with allowlist: %v", err)
	}
	want := []domain.ExternalReviewer{externalReviewer(41, "codex[bot]"), externalReviewer(900, "maintainer")}
	if !reflect.DeepEqual(listed.ExternalReviewers, want) {
		t.Fatalf("allowlist = %#v, want sorted and deduplicated %#v", listed.ExternalReviewers, want)
	}
	if listed.ProfileDigest == base.ProfileDigest {
		t.Fatal("adding external reviewers left the profile digest unchanged")
	}
	// The constructor detaches the list from the caller's backing array.
	in.ExternalReviewers[1].Login = "someone-else"
	if listed.ExternalReviewers[0].Login != "codex[bot]" {
		t.Fatal("profile allowlist aliases the caller's slice")
	}

	// Entries added under a bound digest are drift, like any posture field:
	// nobody is admitted without the owner approving a new digest.
	smuggled := base
	smuggled.ExternalReviewers = want
	if err := smuggled.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("allowlist under a bound digest error = %v, want ErrProfileDigestMismatch", err)
	}

	// A serialized profile with entries decodes to the same value and passes
	// the digest recompute, which is the store's read path.
	body, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded domain.AutomationTrustProfile
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded profile rejected: %v", err)
	}
	if !reflect.DeepEqual(decoded, listed) {
		t.Fatalf("round trip diverged:\n got %#v\nwant %#v", decoded, listed)
	}

	admitted := []struct {
		name      string
		forge     domain.ExternalReviewForge
		accountID int64
		login     string
		want      bool
	}{
		{"exact identity", domain.ExternalReviewForgeGitHub, 41, "codex[bot]", true},
		{"renamed login", domain.ExternalReviewForgeGitHub, 41, "codex-renamed[bot]", false},
		{"reused login on another account", domain.ExternalReviewForgeGitHub, 42, "codex[bot]", false},
		{"login in another case", domain.ExternalReviewForgeGitHub, 41, "Codex[bot]", false},
		{"another forge", "gitlab", 41, "codex[bot]", false},
		{"unlisted reviewer", domain.ExternalReviewForgeGitHub, 7, "stranger", false},
	}
	for _, tt := range admitted {
		t.Run(tt.name, func(t *testing.T) {
			authority, ok := listed.ExternalReviewAuthorityFor(tt.forge, tt.accountID, tt.login)
			if ok != tt.want {
				t.Fatalf("admitted = %v, want %v", ok, tt.want)
			}
			if ok && authority != domain.ExternalReviewDriveRound {
				t.Fatalf("authority = %q, want drive_round", authority)
			}
			if !ok && authority != "" {
				t.Fatalf("unadmitted reviewer got authority %q", authority)
			}
		})
	}
	if _, ok := base.ExternalReviewAuthorityFor(domain.ExternalReviewForgeGitHub, 41, "codex[bot]"); ok {
		t.Fatal("a profile without an allowlist admitted a reviewer")
	}
}

// TestTrustProfileExternalReviewersValidation rejects each malformed entry
// through the constructor and each non-canonical list on the literal path
// that decode and exported structs take.
func TestTrustProfileExternalReviewersValidation(t *testing.T) {
	entries := []struct {
		name   string
		mutate func(*domain.ExternalReviewer)
		want   error
	}{
		{"unknown forge", func(r *domain.ExternalReviewer) { r.Forge = "gitlab" }, domain.ErrInvalidExternalReviewForge},
		{"empty forge", func(r *domain.ExternalReviewer) { r.Forge = "" }, domain.ErrInvalidExternalReviewForge},
		{"unknown authority", func(r *domain.ExternalReviewer) { r.Authority = "advise" }, domain.ErrInvalidExternalReviewAuthority},
		{"empty authority", func(r *domain.ExternalReviewer) { r.Authority = "" }, domain.ErrInvalidExternalReviewAuthority},
		{"zero account id", func(r *domain.ExternalReviewer) { r.AccountID = 0 }, domain.ErrNonPositive},
		{"negative account id", func(r *domain.ExternalReviewer) { r.AccountID = -41 }, domain.ErrNonPositive},
		{"empty login", func(r *domain.ExternalReviewer) { r.Login = "" }, domain.ErrEmptyField},
		{"login with a space", func(r *domain.ExternalReviewer) { r.Login = "codex bot" }, domain.ErrExternalReviewerLoginInvalid},
		{"login with a newline", func(r *domain.ExternalReviewer) { r.Login = "codex\nbot" }, domain.ErrExternalReviewerLoginInvalid},
		{"login with a control character", func(r *domain.ExternalReviewer) { r.Login = "codex\x1b[0m" }, domain.ErrExternalReviewerLoginInvalid},
		{"login not UTF-8", func(r *domain.ExternalReviewer) { r.Login = "codex\xff" }, domain.ErrExternalReviewerLoginInvalid},
	}
	for _, tt := range entries {
		t.Run(tt.name, func(t *testing.T) {
			in := validTrustProfileInput()
			r := externalReviewer(41, "codex[bot]")
			tt.mutate(&r)
			in.ExternalReviewers = []domain.ExternalReviewer{r}
			if _, err := domain.NewAutomationTrustProfile(in); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}

	// One account with two logins is a contradiction the constructor refuses
	// to settle: it cannot know which spelling the owner approved.
	in := validTrustProfileInput()
	in.ExternalReviewers = []domain.ExternalReviewer{
		externalReviewer(41, "codex[bot]"), externalReviewer(41, "codex-renamed[bot]"),
	}
	if _, err := domain.NewAutomationTrustProfile(in); !errors.Is(err, domain.ErrExternalReviewersNotCanonical) {
		t.Fatalf("two logins for one account error = %v, want ErrExternalReviewersNotCanonical", err)
	}

	in = validTrustProfileInput()
	in.ExternalReviewers = []domain.ExternalReviewer{externalReviewer(41, "codex[bot]"), externalReviewer(900, "maintainer")}
	base, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	literals := []struct {
		name string
		list []domain.ExternalReviewer
	}{
		{"unsorted", []domain.ExternalReviewer{externalReviewer(900, "maintainer"), externalReviewer(41, "codex[bot]")}},
		{"duplicate account", []domain.ExternalReviewer{externalReviewer(41, "codex[bot]"), externalReviewer(41, "codex[bot]")}},
		{"empty non-nil", []domain.ExternalReviewer{}},
	}
	for _, tt := range literals {
		t.Run(tt.name, func(t *testing.T) {
			p := base
			p.ExternalReviewers = tt.list
			if err := p.Validate(); !errors.Is(err, domain.ErrExternalReviewersNotCanonical) {
				t.Fatalf("error = %v, want ErrExternalReviewersNotCanonical", err)
			}
		})
	}
}

// TestWorkflowAuditValidation: the audit snapshot is an observation record;
// every attested fact must be present and well-formed.
func TestWorkflowAuditValidation(t *testing.T) {
	valid := domain.WorkflowAudit{
		Repo:                "freeside-ai/demo",
		AuditedCommitSHA:    "cafebabe",
		AuditedAt:           time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		WorkflowAuditDigest: "sha256:workflow-audit",
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid audit rejected: %v", err)
	}
	// read_write is representable: an audit records a drifted, more
	// permissive reality rather than failing to express it.
	drifted := valid
	drifted.EffectiveTokenPerms = domain.TokenPermissionsReadWrite
	if err := drifted.Validate(); err != nil {
		t.Fatalf("drifted-permissions audit rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*domain.WorkflowAudit)
		want   error
	}{
		{"empty repo", func(a *domain.WorkflowAudit) { a.Repo = "" }, domain.ErrEmptyField},
		{"empty commit sha", func(a *domain.WorkflowAudit) { a.AuditedCommitSHA = "" }, domain.ErrEmptyField},
		{"zero audited_at", func(a *domain.WorkflowAudit) { a.AuditedAt = time.Time{} }, domain.ErrMissingTimestamp},
		{"empty digest", func(a *domain.WorkflowAudit) { a.WorkflowAuditDigest = "" }, domain.ErrEmptyField},
		{"invalid permissions", func(a *domain.WorkflowAudit) { a.EffectiveTokenPerms = "" }, domain.ErrInvalidTokenPermissions},
		{"issue_comment workflow without digest", func(a *domain.WorkflowAudit) {
			a.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml"}}
		}, domain.ErrEmptyField},
		{"issue_comment workflows unsorted", func(a *domain.WorkflowAudit) {
			a.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
				{Path: ".github/workflows/b.yml", Digest: "sha256:b"},
				{Path: ".github/workflows/a.yml", Digest: "sha256:a"},
			}
		}, domain.ErrIssueCommentWorkflowsInvalid},
		{"issue_comment workflows empty non-nil", func(a *domain.WorkflowAudit) {
			a.IssueCommentWorkflows = []domain.IssueCommentWorkflow{}
		}, domain.ErrIssueCommentWorkflowsInvalid},
		{"issues workflow without digest", func(a *domain.WorkflowAudit) {
			a.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml"}}
		}, domain.ErrEmptyField},
		{"issues workflows unsorted", func(a *domain.WorkflowAudit) {
			a.IssueWorkflows = []domain.IssueCommentWorkflow{
				{Path: ".github/workflows/b.yml", Digest: "sha256:b"},
				{Path: ".github/workflows/a.yml", Digest: "sha256:a"},
			}
		}, domain.ErrIssueWorkflowsInvalid},
		{"issues workflows empty non-nil", func(a *domain.WorkflowAudit) {
			a.IssueWorkflows = []domain.IssueCommentWorkflow{}
		}, domain.ErrIssueWorkflowsInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := valid
			tt.mutate(&a)
			if err := a.Validate(); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// conformantWorkflowAudit returns an audit that matches validTrustProfileInput
// on every axis: the approved surface digest, read_only token permissions, and
// no privilege the profile does not allow.
func conformantWorkflowAudit() domain.WorkflowAudit {
	return domain.WorkflowAudit{
		Repo:                "freeside-ai/demo",
		AuditedCommitSHA:    "cafebabe",
		AuditedRef:          "main",
		AuditedAt:           time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		WorkflowAuditDigest: "sha256:workflow-audit",
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
}

// TestEvaluateTrustDrift: the publication decision-point comparison (plan
// §5.5) passes a conformant observation and fails closed on each axis where
// the observed audit exceeds the approved profile, naming the drifted axis.
func TestEvaluateTrustDrift(t *testing.T) {
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}

	// A conformant audit is not drift, even when it lists issues workflows the
	// profile has not accepted: EvaluateTrustDrift never gates publication on
	// the issues set.
	conformant := conformantWorkflowAudit()
	conformant.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/label.yml", Digest: "sha256:label"},
	}
	if err := domain.EvaluateTrustDrift(profile, conformant); err != nil {
		t.Fatalf("conformant audit reported drift: %v", err)
	}

	// A less-permissive-than-allowed observation is not drift: a profile that
	// approves read_write tolerates a read_only reality. WorkflowAuditDigest is
	// unchanged by the token-mode field, so the surface digest still matches.
	rwInput := validTrustProfileInput()
	rwInput.PRGitHubTokenPermissions = domain.TokenPermissionsReadWrite
	rwProfile, err := domain.NewAutomationTrustProfile(rwInput)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile read_write: %v", err)
	}
	if err := domain.EvaluateTrustDrift(rwProfile, conformantWorkflowAudit()); err != nil {
		t.Fatalf("read_only observation under read_write profile reported drift: %v", err)
	}

	// The file surface and repository settings folded into it (workflows,
	// branch protection, rulesets) have no attested bool, so they are guarded
	// by the WorkflowAuditDigest equality check. Every attested privilege is
	// compared explicitly, including reusable workflows, package publishing,
	// and artifact consumers.
	tests := []struct {
		name     string
		mutate   func(*domain.WorkflowAudit)
		wantAxis string
	}{
		{"workflow surface drift", func(a *domain.WorkflowAudit) { a.WorkflowAuditDigest = "sha256:workflow-file-changed" }, "workflow_audit_digest"},
		{"branch/ruleset drift", func(a *domain.WorkflowAudit) { a.WorkflowAuditDigest = "sha256:branch-protection-relaxed" }, "workflow_audit_digest"},
		{"token permission drift", func(a *domain.WorkflowAudit) { a.EffectiveTokenPerms = domain.TokenPermissionsReadWrite }, "token_permissions"},
		{"oidc drift", func(a *domain.WorkflowAudit) { a.OIDCAvailable = true }, "oidc"},
		{"environment secrets drift", func(a *domain.WorkflowAudit) { a.EnvironmentSecrets = true }, "environment_secrets"},
		{"secret-bearing PR jobs drift", func(a *domain.WorkflowAudit) { a.SecretBearingPRJobs = true }, "secret_bearing_pr_jobs"},
		{"self-hosted runner drift", func(a *domain.WorkflowAudit) { a.SelfHostedRunners = true }, "self_hosted_runners"},
		{"pull_request_target drift", func(a *domain.WorkflowAudit) { a.PullRequestTarget = true }, "pull_request_target"},
		{"reusable workflows drift", func(a *domain.WorkflowAudit) { a.ReusableWorkflows = true }, "reusable_workflows"},
		{"package publishing drift", func(a *domain.WorkflowAudit) { a.PackagePublishing = true }, "package_publishing"},
		{"artifact consumers drift", func(a *domain.WorkflowAudit) { a.ArtifactConsumers = true }, "artifact_consumers"},
		{"repo mismatch", func(a *domain.WorkflowAudit) { a.Repo = "attacker/demo" }, "repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			audit := conformantWorkflowAudit()
			tt.mutate(&audit)
			err := domain.EvaluateTrustDrift(profile, audit)
			if !errors.Is(err, domain.ErrTrustProfileDrift) {
				t.Fatalf("error = %v, want ErrTrustProfileDrift", err)
			}
			var de *domain.TrustDriftError
			if !errors.As(err, &de) {
				t.Fatalf("error = %v, want *TrustDriftError", err)
			}
			if de.Axis != tt.wantAxis {
				t.Fatalf("drift axis = %q, want %q", de.Axis, tt.wantAxis)
			}
		})
	}

	allowedInput := validTrustProfileInput()
	allowedInput.AllowReusableWorkflows = true
	allowedInput.AllowPackagePublishing = true
	allowedInput.AllowArtifactConsumers = true
	allowed, err := domain.NewAutomationTrustProfile(allowedInput)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile allowed privileges: %v", err)
	}
	allowedAudit := conformantWorkflowAudit()
	allowedAudit.ReusableWorkflows = true
	allowedAudit.PackagePublishing = true
	allowedAudit.ArtifactConsumers = true
	if err := domain.EvaluateTrustDrift(allowed, allowedAudit); err != nil {
		t.Fatalf("explicitly allowed privileges reported drift: %v", err)
	}
}

func TestTrustProfilePatternListsDetachFromCallerSlices(t *testing.T) {
	in := validTrustProfileInput()
	patterns := []string{"ci/*.sh", "deploy/**"}
	in.ProtectedPaths.ExtraAutomationControlPatterns = patterns
	p, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	patterns[0] = "other/**"
	if got := p.ProtectedPaths.ExtraAutomationControlPatterns; got[0] != "ci/*.sh" {
		t.Fatalf("profile patterns alias the caller's slice: %v", got)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("profile changed by a caller's later write: %v", err)
	}
}

func TestTrustProfileCanonicalizesWorkflowSets(t *testing.T) {
	a := domain.IssueCommentWorkflow{Path: ".github/workflows/a.yml", Digest: "sha256:a"}
	b := domain.IssueCommentWorkflow{Path: ".github/workflows/b.yml", Digest: "sha256:b"}
	in := validTrustProfileInput()
	in.AllowIssueCommentWorkflows = true
	in.AllowIssueWorkflows = true
	comments := []domain.IssueCommentWorkflow{b, a, b}
	in.IssueCommentWorkflows = comments
	in.IssueWorkflows = []domain.IssueCommentWorkflow{}
	p, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	want := []domain.IssueCommentWorkflow{a, b}
	if !reflect.DeepEqual(p.IssueCommentWorkflows, want) {
		t.Fatalf("issue_comment set = %#v, want sorted and deduplicated %#v", p.IssueCommentWorkflows, want)
	}
	if p.IssueWorkflows != nil {
		t.Fatalf("empty issues set = %#v, want nil", p.IssueWorkflows)
	}
	comments[0].Digest = "sha256:edited"
	if !reflect.DeepEqual(p.IssueCommentWorkflows, want) {
		t.Fatal("profile issue_comment set aliases the caller's slice")
	}
}

func TestTrustProfileComputeDigestIsAContentAddressForAnyOrder(t *testing.T) {
	a := domain.IssueCommentWorkflow{Path: ".github/workflows/a.yml", Digest: "sha256:a"}
	b := domain.IssueCommentWorkflow{Path: ".github/workflows/b.yml", Digest: "sha256:b"}
	in := validTrustProfileInput()
	in.ProtectedPaths.ExtraAutomationControlPatterns = []string{"ci/*.sh", "deploy/**"}
	in.AllowIssueCommentWorkflows = true
	in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{a, b}
	in.AllowIssueWorkflows = true
	in.IssueWorkflows = []domain.IssueCommentWorkflow{a, b}
	in.ExternalReviewers = []domain.ExternalReviewer{externalReviewer(41, "codex[bot]"), externalReviewer(900, "maintainer")}
	canonical, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	literal := canonical
	literal.ProtectedPaths.ExtraAutomationControlPatterns = []string{"deploy/**", "ci/*.sh", "deploy/**"}
	literal.IssueCommentWorkflows = []domain.IssueCommentWorkflow{b, a, a}
	literal.IssueWorkflows = []domain.IssueCommentWorkflow{b, a}
	literal.ExternalReviewers = []domain.ExternalReviewer{externalReviewer(900, "maintainer"), externalReviewer(41, "codex[bot]")}
	got, err := literal.ComputeDigest()
	if err != nil {
		t.Fatalf("ComputeDigest: %v", err)
	}
	if got != canonical.ProfileDigest {
		t.Fatalf("reordered content digest = %q, want the canonical %q", got, canonical.ProfileDigest)
	}
}

func TestEvaluateTrustDriftLeavesWorkflowSetsAndChecksToTheirOwnGates(t *testing.T) {
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if profile.AllowIssueCommentWorkflows || profile.AllowIssueWorkflows {
		t.Fatal("fixture profile accepts a workflow set")
	}
	for _, checks := range []bool{false, true} {
		audit := conformantWorkflowAudit()
		audit.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
			{Path: ".github/workflows/triage.yml", Digest: "sha256:triage"},
		}
		audit.IssueWorkflows = []domain.IssueCommentWorkflow{
			{Path: ".github/workflows/label.yml", Digest: "sha256:label"},
		}
		audit.PullRequestChecks = &checks
		if err := domain.EvaluateTrustDrift(profile, audit); err != nil {
			t.Fatalf("pull_request_checks %t with unaccepted workflow sets reported publication drift: %v", checks, err)
		}
	}
}

func TestEvaluateTrustDriftReportsTheFirstAxisInAStableOrder(t *testing.T) {
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	conformant := conformantWorkflowAudit()
	audit := conformantWorkflowAudit()
	audit.Repo = "attacker/demo"
	audit.WorkflowAuditDigest = "sha256:changed"
	audit.EffectiveTokenPerms = domain.TokenPermissionsReadWrite
	audit.OIDCAvailable = true
	audit.EnvironmentSecrets = true
	audit.SecretBearingPRJobs = true
	audit.SelfHostedRunners = true
	audit.PullRequestTarget = true
	audit.ReusableWorkflows = true
	audit.PackagePublishing = true
	audit.ArtifactConsumers = true
	for _, step := range []struct {
		axis string
		fix  func(*domain.WorkflowAudit)
	}{
		{"repo", func(a *domain.WorkflowAudit) { a.Repo = conformant.Repo }},
		{"workflow_audit_digest", func(a *domain.WorkflowAudit) { a.WorkflowAuditDigest = conformant.WorkflowAuditDigest }},
		{"token_permissions", func(a *domain.WorkflowAudit) { a.EffectiveTokenPerms = conformant.EffectiveTokenPerms }},
		{"oidc", func(a *domain.WorkflowAudit) { a.OIDCAvailable = false }},
		{"environment_secrets", func(a *domain.WorkflowAudit) { a.EnvironmentSecrets = false }},
		{"secret_bearing_pr_jobs", func(a *domain.WorkflowAudit) { a.SecretBearingPRJobs = false }},
		{"self_hosted_runners", func(a *domain.WorkflowAudit) { a.SelfHostedRunners = false }},
		{"pull_request_target", func(a *domain.WorkflowAudit) { a.PullRequestTarget = false }},
		{"reusable_workflows", func(a *domain.WorkflowAudit) { a.ReusableWorkflows = false }},
		{"package_publishing", func(a *domain.WorkflowAudit) { a.PackagePublishing = false }},
		{"artifact_consumers", func(a *domain.WorkflowAudit) { a.ArtifactConsumers = false }},
	} {
		var drift *domain.TrustDriftError
		if err := domain.EvaluateTrustDrift(profile, audit); !errors.As(err, &drift) || drift.Axis != step.axis {
			t.Fatalf("first drift = %v, want axis %s", err, step.axis)
		}
		step.fix(&audit)
	}
	if err := domain.EvaluateTrustDrift(profile, audit); err != nil {
		t.Fatalf("audit with every axis restored reported drift: %v", err)
	}
}

func TestTrustDriftErrorKeepsApprovedAndObservedApart(t *testing.T) {
	t.Parallel()
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	tests := []struct {
		name         string
		mutate       func(*domain.WorkflowAudit)
		wantApproved string
		wantObserved string
	}{
		{"repo", func(a *domain.WorkflowAudit) { a.Repo = "attacker/demo" }, "freeside-ai/demo", "attacker/demo"},
		{"attested privilege", func(a *domain.WorkflowAudit) { a.PackagePublishing = true }, "false", "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			audit := conformantWorkflowAudit()
			tt.mutate(&audit)
			var de *domain.TrustDriftError
			if err := domain.EvaluateTrustDrift(profile, audit); !errors.As(err, &de) {
				t.Fatalf("error = %v, want *TrustDriftError", err)
			}
			if de.Approved != tt.wantApproved || de.Observed != tt.wantObserved {
				t.Fatalf("approved, observed = %q, %q, want %q, %q", de.Approved, de.Observed, tt.wantApproved, tt.wantObserved)
			}
		})
	}
}

func TestWorkflowAuditRecordedBeforeIssueWorkflowsDecodesNilAndValidates(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(conformantWorkflowAudit())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("Unmarshal fields: %v", err)
	}
	if _, ok := fields["issue_workflows"]; !ok {
		t.Fatal("encoded audit has no issue_workflows member to remove")
	}
	delete(fields, "issue_workflows")
	legacy, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("Marshal legacy: %v", err)
	}
	var decoded domain.WorkflowAudit
	if err := json.Unmarshal(legacy, &decoded); err != nil {
		t.Fatalf("Unmarshal legacy: %v", err)
	}
	if decoded.IssueWorkflows != nil {
		t.Fatalf("legacy audit IssueWorkflows = %#v, want nil", decoded.IssueWorkflows)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("legacy audit refused: %v", err)
	}
}
