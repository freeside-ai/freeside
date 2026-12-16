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

	forged := base
	forged.ProfileDigest = "sha256:forged"
	if err := forged.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("forged digest error = %v, want ErrProfileDigestMismatch", err)
	}

	drifted := base
	drifted.AllowSelfHostedCI = true
	if err := drifted.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("drifted content error = %v, want ErrProfileDigestMismatch", err)
	}

	rebound := base
	rebound.RepositoryID++
	if err := rebound.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("repository-ID flip error = %v, want ErrProfileDigestMismatch", err)
	}

	planFlipped := base
	planFlipped.CommitPlan = domain.CommitPlanPlanPreferred
	if err := planFlipped.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("commit-plan flip error = %v, want ErrProfileDigestMismatch", err)
	}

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

	in := validTrustProfileInput()
	in.ProtectedPaths.ExtraGitMetadataPatterns = []string{"[unclosed"}
	if _, err := domain.NewAutomationTrustProfile(in); err == nil {
		t.Fatal("malformed glob accepted")
	}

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
	emptyList := base
	emptyList.ProtectedPaths.ExtraGitMetadataPatterns = []string{}
	if err := emptyList.Validate(); !errors.Is(err, domain.ErrPatternsNotCanonical) {
		t.Fatalf("empty-list patterns error = %v, want ErrPatternsNotCanonical", err)
	}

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

func TestTrustProfileV2DigestRequiresReapproval(t *testing.T) {
	p, err := domain.NewAutomationTrustProfile(fullyPopulatedTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	const v2Digest = domain.Digest("sha256:47ea9bd9d11adf9daf2f5861b87a54feb1d6a47829fef78bc32c7bef9e5d9ea3")
	stale := p
	stale.ProfileDigest = v2Digest
	if err := stale.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("v2-approved digest error = %v, want ErrProfileDigestMismatch", err)
	}
}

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
	in.ExternalReviewers[1].Login = "someone-else"
	if listed.ExternalReviewers[0].Login != "codex[bot]" {
		t.Fatal("profile allowlist aliases the caller's slice")
	}

	smuggled := base
	smuggled.ExternalReviewers = want
	if err := smuggled.Validate(); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("allowlist under a bound digest error = %v, want ErrProfileDigestMismatch", err)
	}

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

func TestEvaluateTrustLimits(t *testing.T) {
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}

	conformant := conformantWorkflowAudit()
	conformant.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/label.yml", Digest: "sha256:label"},
	}
	if err := domain.EvaluateTrustLimits(profile, conformant); err != nil {
		t.Fatalf("conformant audit reported drift: %v", err)
	}

	rwInput := validTrustProfileInput()
	rwInput.PRGitHubTokenPermissions = domain.TokenPermissionsReadWrite
	rwProfile, err := domain.NewAutomationTrustProfile(rwInput)
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile read_write: %v", err)
	}
	if err := domain.EvaluateTrustLimits(rwProfile, conformantWorkflowAudit()); err != nil {
		t.Fatalf("read_only observation under read_write profile reported drift: %v", err)
	}

	for _, changed := range []domain.Digest{"sha256:workflow-file-changed", "sha256:branch-protection-relaxed"} {
		audit := conformantWorkflowAudit()
		audit.WorkflowAuditDigest = changed
		if err := domain.EvaluateTrustLimits(profile, audit); err != nil {
			t.Fatalf("surface change %s inside every limit refused: %v", changed, err)
		}
	}

	tests := []struct {
		name     string
		mutate   func(*domain.WorkflowAudit)
		wantAxis string
	}{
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
			err := domain.EvaluateTrustLimits(profile, audit)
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
	if err := domain.EvaluateTrustLimits(allowed, allowedAudit); err != nil {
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

func TestEvaluateTrustLimitsLeavesWorkflowSetsAndChecksToTheirOwnGates(t *testing.T) {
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
		if err := domain.EvaluateTrustLimits(profile, audit); err != nil {
			t.Fatalf("pull_request_checks %t with unaccepted workflow sets reported publication drift: %v", checks, err)
		}
	}
}

func TestEvaluateTrustLimitsReportsTheFirstAxisInAStableOrder(t *testing.T) {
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
		if err := domain.EvaluateTrustLimits(profile, audit); !errors.As(err, &drift) || drift.Axis != step.axis {
			t.Fatalf("first drift = %v, want axis %s", err, step.axis)
		}
		step.fix(&audit)
	}
	if err := domain.EvaluateTrustLimits(profile, audit); err != nil {
		t.Fatalf("audit with every axis restored reported drift: %v", err)
	}
}

func TestTrustLimitCrossingNamesItsSource(t *testing.T) {
	t.Parallel()
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	audit := conformantWorkflowAudit()
	audit.OIDCAvailable = true
	audit.PrivilegeSources = []domain.PrivilegeSource{
		{Axis: domain.PrivilegeAxisArtifactConsumers, Workflow: ".github/workflows/other.yml", Job: "other"},
		{Axis: domain.PrivilegeAxisOIDC, Workflow: ".github/workflows/deploy.yml", Job: "release"},
	}
	var crossing *domain.TrustDriftError
	if err := domain.EvaluateTrustLimits(profile, audit); !errors.As(err, &crossing) {
		t.Fatalf("error = %v, want *TrustDriftError", err)
	}
	if crossing.Axis != "oidc" || crossing.Workflow != ".github/workflows/deploy.yml" || crossing.Job != "release" {
		t.Fatalf("crossing = %+v, want oidc from deploy.yml job release", *crossing)
	}
	if msg := crossing.Error(); !strings.Contains(msg, `workflow ".github/workflows/deploy.yml" job "release"`) {
		t.Fatalf("message %q does not name the workflow and job", msg)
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
			if err := domain.EvaluateTrustLimits(profile, audit); !errors.As(err, &de) {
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

func TestTrustProfileDigestCoversEveryPostureField(t *testing.T) {
	t.Parallel()
	singleValued := map[string]bool{"MessageRuleset": true}
	flips := map[string]func(*domain.AutomationTrustProfileInput){
		"Repo":         func(in *domain.AutomationTrustProfileInput) { in.Repo = "freeside-ai/other" },
		"RepositoryID": func(in *domain.AutomationTrustProfileInput) { in.RepositoryID++ },
		"PRExecution":  func(in *domain.AutomationTrustProfileInput) { in.PRExecution = domain.PRExecutionLocalOnly },
		"CandidateAutomationChanges": func(in *domain.AutomationTrustProfileInput) {
			in.CandidateAutomationChanges = domain.AutomationChangesAdvisory
		},
		"PRGitHubTokenPermissions": func(in *domain.AutomationTrustProfileInput) {
			in.PRGitHubTokenPermissions = domain.TokenPermissionsReadWrite
		},
		"AllowOIDC":                  func(in *domain.AutomationTrustProfileInput) { in.AllowOIDC = true },
		"AllowEnvironmentSecrets":    func(in *domain.AutomationTrustProfileInput) { in.AllowEnvironmentSecrets = true },
		"AllowSecretBearingPRJobs":   func(in *domain.AutomationTrustProfileInput) { in.AllowSecretBearingPRJobs = true },
		"AllowSelfHostedCI":          func(in *domain.AutomationTrustProfileInput) { in.AllowSelfHostedCI = true },
		"AllowPullRequestTarget":     func(in *domain.AutomationTrustProfileInput) { in.AllowPullRequestTarget = true },
		"AllowReusableWorkflows":     func(in *domain.AutomationTrustProfileInput) { in.AllowReusableWorkflows = true },
		"AllowPackagePublishing":     func(in *domain.AutomationTrustProfileInput) { in.AllowPackagePublishing = true },
		"AllowArtifactConsumers":     func(in *domain.AutomationTrustProfileInput) { in.AllowArtifactConsumers = true },
		"AllowIssueCommentWorkflows": func(in *domain.AutomationTrustProfileInput) { in.AllowIssueCommentWorkflows = true },
		"AllowIssueWorkflows":        func(in *domain.AutomationTrustProfileInput) { in.AllowIssueWorkflows = true },
		"CommitPlan":                 func(in *domain.AutomationTrustProfileInput) { in.CommitPlan = domain.CommitPlanPlanPreferred },
		"WorkflowAuditDigest":        func(in *domain.AutomationTrustProfileInput) { in.WorkflowAuditDigest = "sha256:other-audit" },
		"Review":                     func(in *domain.AutomationTrustProfileInput) { in.Review.ConfigDigest = "sha256:other-review" },
		"ProtectedPaths": func(in *domain.AutomationTrustProfileInput) {
			in.ProtectedPaths.ExtraMaterialityRulesPatterns = []string{"docs/plan.md"}
		},
		"IssueCommentWorkflows": func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueCommentWorkflows = true
			in.IssueCommentWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml", Digest: "sha256:a"}}
		},
		"IssueWorkflows": func(in *domain.AutomationTrustProfileInput) {
			in.AllowIssueWorkflows = true
			in.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: ".github/workflows/a.yml", Digest: "sha256:a"}}
		},
		"ExternalReviewers": func(in *domain.AutomationTrustProfileInput) {
			in.ExternalReviewers = []domain.ExternalReviewer{externalReviewer(41, "codex[bot]")}
		},
	}
	fields := reflect.TypeFor[domain.AutomationTrustProfileInput]()
	for i := range fields.NumField() {
		name := fields.Field(i).Name
		if _, ok := flips[name]; !ok && !singleValued[name] {
			t.Fatalf("input field %s has no digest case", name)
		}
	}
	base, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	seen := map[domain.Digest]string{base.ProfileDigest: "base"}
	for name, flip := range flips {
		in := validTrustProfileInput()
		flip(&in)
		p, err := domain.NewAutomationTrustProfile(in)
		if err != nil {
			t.Fatalf("%s: NewAutomationTrustProfile: %v", name, err)
		}
		if other, ok := seen[p.ProfileDigest]; ok {
			t.Fatalf("changing %s gives the digest of %s", name, other)
		}
		seen[p.ProfileDigest] = name
	}
}

func TestTrustLimitsCompareEveryAttestedAuditPrivilege(t *testing.T) {
	t.Parallel()
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if err := domain.EvaluateTrustLimits(profile, conformantWorkflowAudit()); err != nil {
		t.Fatalf("conformant audit reported drift: %v", err)
	}
	fields := reflect.TypeFor[domain.WorkflowAudit]()
	privileges := 0
	for i := range fields.NumField() {
		field := fields.Field(i)
		if field.Type.Kind() != reflect.Bool {
			continue
		}
		privileges++
		audit := conformantWorkflowAudit()
		reflect.ValueOf(&audit).Elem().Field(i).SetBool(true)
		if err := domain.EvaluateTrustLimits(profile, audit); !errors.Is(err, domain.ErrTrustProfileDrift) {
			t.Errorf("observing %s under a profile that allows none = %v, want ErrTrustProfileDrift", field.Name, err)
		}
	}
	if privileges == 0 {
		t.Fatal("WorkflowAudit has no attested privilege fields")
	}
}
