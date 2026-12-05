package operations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestOnboardCallsOnlyTheDependenciesItsRequestKindServes(t *testing.T) {
	t.Run("no-image request", func(t *testing.T) {
		f := newNoImageFixture(t)
		builder := &imageBuilderStub{onBuild: func() error { return errors.New("builder called") }}
		baseInputsCalls := 0
		f.onboard.Builder = builder
		f.onboard.BaseInputs = func(
			context.Context, string, domain.ProjectImageInputLayout,
		) (domain.ProjectImageBaseInputs, error) {
			baseInputsCalls++
			return domain.ProjectImageBaseInputs{}, errors.New("base inputs called")
		}
		review, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || review.Status != "review_required" {
			t.Fatalf("review = %+v, %v", review, err)
		}
		f.req.ApprovalDigest = review.ApprovalDigest
		complete, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || complete.Status != "complete" {
			t.Fatalf("approval = %+v, %v", complete, err)
		}
		if builder.calls != 0 || baseInputsCalls != 0 {
			t.Fatalf("no-image onboarding called the builder %d time(s) and the base-inputs reader %d time(s)",
				builder.calls, baseInputsCalls)
		}
	})
	t.Run("image request", func(t *testing.T) {
		f := newReviewFixture(t)
		bindingsCalls := 0
		f.onboard.Bindings = func(context.Context, *store.WriteTx, domain.ProjectID, domain.RecipeBinding) error {
			bindingsCalls++
			return errors.New("bindings called")
		}
		review, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || review.Status != "review_required" {
			t.Fatalf("review = %+v, %v", review, err)
		}
		f.req.ApprovalDigest = review.ApprovalDigest
		complete, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || complete.Status != "complete" {
			t.Fatalf("approval = %+v, %v", complete, err)
		}
		f.req.ApprovalDigest = ""
		f.req.Image.CommitSHA = carryCommitB
		f.moveTip(carryCommitB)
		carried, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || !carried.Carried {
			t.Fatalf("carried review = %+v, %v", carried, err)
		}
		if bindingsCalls != 0 {
			t.Fatalf("image onboarding called the recipe-binding writer %d time(s)", bindingsCalls)
		}
	})
}

type auditedPrivileges struct {
	tokenPerms         domain.TokenPermissionsMode
	oidc               bool
	environmentSecrets bool
	secretBearingJobs  bool
	selfHosted         bool
	pullRequestTarget  bool
	reusable           bool
	packagePublishing  bool
	artifactConsumers  bool
}

func privilegesOfProfile(p domain.AutomationTrustProfile) auditedPrivileges {
	return auditedPrivileges{
		tokenPerms: p.PRGitHubTokenPermissions, oidc: p.AllowOIDC,
		environmentSecrets: p.AllowEnvironmentSecrets, secretBearingJobs: p.AllowSecretBearingPRJobs,
		selfHosted: p.AllowSelfHostedCI, pullRequestTarget: p.AllowPullRequestTarget,
		reusable: p.AllowReusableWorkflows, packagePublishing: p.AllowPackagePublishing,
		artifactConsumers: p.AllowArtifactConsumers,
	}
}

func privilegesOfAudit(a domain.WorkflowAudit) auditedPrivileges {
	return auditedPrivileges{
		tokenPerms: a.EffectiveTokenPerms, oidc: a.OIDCAvailable,
		environmentSecrets: a.EnvironmentSecrets, secretBearingJobs: a.SecretBearingPRJobs,
		selfHosted: a.SelfHostedRunners, pullRequestTarget: a.PullRequestTarget,
		reusable: a.ReusableWorkflows, packagePublishing: a.PackagePublishing,
		artifactConsumers: a.ArtifactConsumers,
	}
}

func TestOnboardProposesEveryPrivilegeTheAuditAttests(t *testing.T) {
	for name, grant := range map[string]func(*domain.WorkflowAudit){
		"token permissions":     func(a *domain.WorkflowAudit) { a.EffectiveTokenPerms = domain.TokenPermissionsReadWrite },
		"oidc":                  func(a *domain.WorkflowAudit) { a.OIDCAvailable = true },
		"environment secrets":   func(a *domain.WorkflowAudit) { a.EnvironmentSecrets = true },
		"secret-bearing PR job": func(a *domain.WorkflowAudit) { a.SecretBearingPRJobs = true },
		"self-hosted runners":   func(a *domain.WorkflowAudit) { a.SelfHostedRunners = true },
		"pull_request_target":   func(a *domain.WorkflowAudit) { a.PullRequestTarget = true },
		"reusable workflows":    func(a *domain.WorkflowAudit) { a.ReusableWorkflows = true },
		"package publishing":    func(a *domain.WorkflowAudit) { a.PackagePublishing = true },
		"artifact consumers":    func(a *domain.WorkflowAudit) { a.ArtifactConsumers = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newReviewFixture(t)
			grant(&f.audit)
			f.onboard.Auditor = workflowAuditorStub{audit: f.audit}
			review, err := f.onboard.Run(t.Context(), f.req)
			if err != nil || review.Status != "review_required" {
				t.Fatalf("review = %+v, %v", review, err)
			}
			if got, want := privilegesOfProfile(review.Profile), privilegesOfAudit(f.audit); got != want {
				t.Fatalf("proposed privileges = %+v, want the audit's %+v", got, want)
			}
		})
	}
}

func TestOnboardReusesAnImageOnlyByTheRequestedCommitsInputs(t *testing.T) {
	driftedLock := strings.Repeat("3", 64)
	for name, test := range map[string]struct {
		driftAt string
		carried bool
	}{
		"inputs at the requested commit are the baked ones": {driftAt: carryCommitA, carried: true},
		"inputs at the requested commit drifted":            {driftAt: carryCommitB, carried: false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCarryFixture(t)
			f.onboard.BaseInputs = func(
				ctx context.Context, commit string, layout domain.ProjectImageInputLayout,
			) (domain.ProjectImageBaseInputs, error) {
				inputs, err := bakedBaseInputs(ctx, commit, layout)
				if commit == test.driftAt {
					inputs.PackageLockSHA256 = driftedLock
				}
				return inputs, err
			}
			review, err := f.onboard.Run(t.Context(), f.req)
			if err != nil {
				t.Fatalf("review: %v", err)
			}
			if review.Carried != test.carried {
				t.Fatalf("review carried = %t, want %t (changes %+v)", review.Carried, test.carried, review.Changes)
			}
		})
	}
}

func TestOnboardMovedTipApprovalReadsTheRecipeAtTheTip(t *testing.T) {
	reviewed := []byte(`{"commands":[["npm","test"]],"capture":"none"}`)
	other := []byte(`{"commands":[["npm","run","check"]],"capture":"none"}`)
	for name, test := range map[string]struct {
		atReviewed, atTip []byte
		applies           bool
	}{
		"tip keeps the reviewed recipe": {atReviewed: other, atTip: reviewed, applies: true},
		"tip changed the recipe":        {atReviewed: reviewed, atTip: other, applies: false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReviewFixture(t)
			review, err := f.onboard.Run(t.Context(), f.req)
			if err != nil || review.Status != "review_required" {
				t.Fatalf("review = %+v, %v", review, err)
			}
			f.req.ApprovalDigest = review.ApprovalDigest
			f.moveTip(carryCommitB)
			f.onboard.Recipe = func(_ context.Context, commit string) ([]byte, error) {
				switch commit {
				case carryCommitA:
					return test.atReviewed, nil
				case carryCommitB:
					return test.atTip, nil
				}
				return nil, errors.New("no such commit")
			}
			_, err = f.onboard.Run(t.Context(), f.req)
			var moved *operations.MovedTipError
			if applied := err == nil; applied != test.applies || (!test.applies && !errors.As(err, &moved)) {
				t.Fatalf("approval at a moved tip: err = %v, want applied=%t", err, test.applies)
			}
		})
	}
}
