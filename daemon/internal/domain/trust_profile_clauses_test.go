package domain_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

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

func TestTrustDriftComparesEveryAttestedAuditPrivilege(t *testing.T) {
	t.Parallel()
	profile, err := domain.NewAutomationTrustProfile(validTrustProfileInput())
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if err := domain.EvaluateTrustDrift(profile, conformantWorkflowAudit()); err != nil {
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
		if err := domain.EvaluateTrustDrift(profile, audit); !errors.Is(err, domain.ErrTrustProfileDrift) {
			t.Errorf("observing %s under a profile that allows none = %v, want ErrTrustProfileDrift", field.Name, err)
		}
	}
	if privileges == 0 {
		t.Fatal("WorkflowAudit has no attested privilege fields")
	}
}
