package publish_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

const (
	reviewedSettingsEvidence = `"dynamic_workflows":[{"path":"dynamic/github-code-scanning/codeql","state":"active"},{"path":"dynamic/dependabot/dependabot-updates","state":"disabled_manually"}],` +
		`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[{"type":"required_reviewers"}],"deployment_branch_policy":null}],` +
		`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]}]`
)

func settingsProfile(t *testing.T, reviewed domain.WorkflowAudit, environmentSecrets, selfHosted bool) domain.AutomationTrustProfile {
	t.Helper()
	p, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       testTrustRepo,
		RepositoryID:               fixtureRepositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		AllowEnvironmentSecrets:    environmentSecrets,
		AllowSelfHostedCI:          selfHosted,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        reviewed.WorkflowAuditDigest,
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: testRecipe},
	})
	if err != nil {
		t.Fatalf("settings profile: %v", err)
	}
	return p
}

func TestTrustLimitsCheckTheSettingsNoLimitDescribes(t *testing.T) {
	t.Parallel()
	const requiredWorkflowRuleset = `,"rulesets":[{"id":7,"enforcement":%q,"target":"branch",` +
		`"conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}},` +
		`"rules":[{"type":"workflows","parameters":{"workflows":[{"path":".github/workflows/scan.yml","repository_id":9}]}}]}]`
	cases := map[string]struct {
		reviewedRulesets   string
		fresh              string
		environmentSecrets bool
		selfHosted         bool
		wantSetting        string
	}{
		"unchanged settings": {
			fresh: reviewedSettingsEvidence + `,"workflows":[{"path":".github/workflows/ci.yml"}]`,
		},
		"platform workflow enabled": {
			fresh: `"dynamic_workflows":[{"path":"dynamic/github-code-scanning/codeql","state":"active"},{"path":"dynamic/dependabot/dependabot-updates","state":"active"}],` +
				`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[{"type":"required_reviewers"}],"deployment_branch_policy":null}],` +
				`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]}]`,
			wantSetting: "platform_workflows",
		},
		"platform workflow disabled or removed": {
			fresh: `"dynamic_workflows":[{"path":"dynamic/dependabot/dependabot-updates","state":"disabled_manually"}],` +
				`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[{"type":"required_reviewers"}],"deployment_branch_policy":null}],` +
				`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]}]`,
		},
		"environment protection changed while environment secrets are allowed": {
			fresh: `"dynamic_workflows":[{"path":"dynamic/github-code-scanning/codeql","state":"active"}],` +
				`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[],"deployment_branch_policy":null}],` +
				`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]}]`,
			environmentSecrets: true,
			wantSetting:        "environment_protection",
		},
		"environment protection changed while environment secrets are refused": {
			fresh: `"dynamic_workflows":[{"path":"dynamic/github-code-scanning/codeql","state":"active"}],` +
				`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[],"deployment_branch_policy":null}],` +
				`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]}]`,
		},
		"ruleset rule changed that runs no workflow": {
			fresh: reviewedSettingsEvidence + `,"rulesets":[{"id":7,"rules":[{"type":"pull_request","parameters":{"required_approving_review_count":0}}]}]`,
		},
		"required workflow added by a ruleset": {
			fresh:       reviewedSettingsEvidence + `,"rulesets":[{"id":7,"rules":[{"type":"workflows","parameters":{"workflows":[{"path":".github/workflows/scan.yml","repository_id":9}]}}]}]`,
			wantSetting: "required_workflows",
		},
		"required workflow ruleset reviewed as it runs": {
			reviewedRulesets: fmt.Sprintf(requiredWorkflowRuleset, "active"),
			fresh:            reviewedSettingsEvidence + fmt.Sprintf(requiredWorkflowRuleset, "active"),
		},
		"required workflow ruleset enforced after review": {
			reviewedRulesets: fmt.Sprintf(requiredWorkflowRuleset, "disabled"),
			fresh:            reviewedSettingsEvidence + fmt.Sprintf(requiredWorkflowRuleset, "active"),
			wantSetting:      "required_workflows",
		},
		"runner added while self-hosted CI is allowed": {
			fresh: `"dynamic_workflows":[{"path":"dynamic/github-code-scanning/codeql","state":"active"}],` +
				`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[{"type":"required_reviewers"}],"deployment_branch_policy":null}],` +
				`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]},{"name":"borrowed","labels":["self-hosted"]}]`,
			selfHosted:  true,
			wantSetting: "self_hosted_runners",
		},
		"runner added while self-hosted CI is refused": {
			fresh: `"dynamic_workflows":[{"path":"dynamic/github-code-scanning/codeql","state":"active"}],` +
				`"environments":[{"name":"release","secrets":["TOKEN"],"protection_rules":[{"type":"required_reviewers"}],"deployment_branch_policy":null}],` +
				`"runners":[{"name":"mac-1","labels":["macOS","self-hosted"]},{"name":"borrowed","labels":["self-hosted"]}]`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reviewed := revisedWorkflowAudit(t, reviewedSettingsEvidence+tc.reviewedRulesets)
			profile := settingsProfile(t, reviewed, tc.environmentSecrets, tc.selfHosted)
			candidate := testCandidate(t)
			candidate.TrustProfileDigest = &profile.ProfileDigest
			err := publish.ValidateTrustLimitsForTest(candidate, profile, revisedWorkflowAudit(t, tc.fresh), reviewed)
			if tc.wantSetting == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			var crossing *domain.TrustDriftError
			if !errors.As(err, &crossing) || crossing.Setting != tc.wantSetting {
				t.Fatalf("err = %v, want a crossing of setting %s", err, tc.wantSetting)
			}
		})
	}
}

func TestPublishRefusesWhenTheReviewedEvidenceCannotBeRead(t *testing.T) {
	t.Parallel()
	profile := testTrustProfile(t)
	withoutEvidence := ordinaryWorkflowChangeAudit(t)
	withoutEvidence.Evidence = nil
	changed := ordinaryWorkflowChangeAudit(t)
	cases := map[string]publish.TrustSource{
		"reviewed evidence missing":  memoryTrustSource{profile: &profile, audit: &changed},
		"fresh audit lacks evidence": memoryTrustSource{profile: &profile, audit: &withoutEvidence},
	}
	for name, trust := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ledger := newMemoryLedger()
			p := newTestPublisherWithTrust(t, newFakeGitHub(t), ledger, trust)
			if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); !errors.Is(err, publish.ErrTrustProfileDrift) {
				t.Fatalf("err = %v, want ErrTrustProfileDrift", err)
			}
			if len(ledger.keys) != 0 {
				t.Fatal("refusal recorded an intent")
			}
		})
	}
}
