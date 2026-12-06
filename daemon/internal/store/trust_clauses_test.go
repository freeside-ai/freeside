package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRecordTrustProfileRefusesAForgedProfileOnEitherWritePath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	forged := trustProfileFixture(t)
	forged.AllowSelfHostedCI = !forged.AllowSelfHostedCI
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, record := range map[string]func(*store.InternalTx) error{
		"active": func(tx *store.InternalTx) error {
			return tx.RecordTrustProfile(ctx, forged, t0)
		},
		"inactive": func(tx *store.InternalTx) error {
			return tx.RecordInactiveTrustProfile(ctx, forged, t0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openStore(t, store.Options{})
			err := s.WriteInternal(ctx, record)
			if !errors.Is(err, domain.ErrProfileDigestMismatch) {
				t.Fatalf("record forged profile: error = %v, want ErrProfileDigestMismatch", err)
			}
			err = s.Read(ctx, func(tx *store.ReadTx) error {
				listed, err := tx.ListTrustProfiles(ctx, forged.Repo)
				if err != nil {
					return err
				}
				if len(listed) != 0 {
					t.Errorf("forged write left %d profile rows, want none", len(listed))
				}
				return nil
			})
			if err != nil {
				t.Fatalf("list profiles: %v", err)
			}
		})
	}
}

func TestWorkflowAuditReviewRecoversWhenAFreshAuditReintroducesDeletedEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	const repo = "freeside-ai/candidate-repo"
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
			`","workflows":[{"path":".github/workflows/ci.yml","content":"on: push"}],` +
			`"dynamic_workflows":[],"branch_protection":{"enforced":true}}`,
	))
	if err != nil {
		t.Fatalf("evidence: %v", err)
	}
	t0 := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	audit := func(at time.Time) domain.WorkflowAudit {
		return domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: "commit-a", AuditedAt: at,
			WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		}
	}
	in := domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: 123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        evidence.Digest(),
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	}
	profile, err := domain.NewAutomationTrustProfile(in)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, err := tx.RecordWorkflowAudit(ctx, audit(t0)); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		return tx.DeleteWorkflowAuditEvidence(ctx, repo)
	}); err != nil {
		t.Fatalf("seed and delete evidence: %v", err)
	}
	review := func() error {
		return s.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.WorkflowAuditReview(ctx, repo)
			return err
		})
	}
	if err := review(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("review after deletion error = %v, want ErrNotFound", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, audit(t0.Add(time.Minute)))
		return err
	}); err != nil {
		t.Fatalf("record fresh audit: %v", err)
	}
	if err := review(); err != nil {
		t.Fatalf("review after a fresh audit reintroduced the evidence: %v", err)
	}
}

func TestRequireReviewConfigurationApprovedRefusesDriftInALaterRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	effective := domain.Digest("sha256:review-effective")
	t0 := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, trustProfileForRepo(t, "example/alpha", 1, effective), t0); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, trustProfileForRepo(t, "example/zeta", 2, "sha256:review-drifted"), t0)
	}); err != nil {
		t.Fatal(err)
	}
	err := s.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireReviewConfigurationApproved(ctx, effective)
	})
	if !errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("drift in the later repository = %v, want ErrReviewConfigurationUnapproved", err)
	}
}

func TestWorkflowAuditReviewForProfileRefusesADigestNamingNoRetainedAudit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	const repo = "freeside-ai/candidate-repo"
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo + `","workflows":[]}`,
	))
	if err != nil {
		t.Fatalf("evidence: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: "commit-a",
			AuditedAt:           time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC),
			WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		})
		return err
	}); err != nil {
		t.Fatalf("record audit: %v", err)
	}
	proposed := trustProfileFixture(t)
	if proposed.Repo != repo || proposed.WorkflowAuditDigest == evidence.Digest() {
		t.Fatalf("fixture must name %s and an unrecorded audit digest", repo)
	}
	err = s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.WorkflowAuditReviewForProfile(ctx, proposed)
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("review of a digest naming no audit = %v, want ErrNotFound", err)
	}
}

func TestGetTrustProfileKeepsAQueryFaultApartFromUnreadableAndMissing(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	profile := trustProfileFixture(t)
	err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := tx.GetTrustProfile(canceled, profile.ProfileDigest)
		return err
	})
	if !errors.Is(err, context.Canceled) ||
		errors.Is(err, store.ErrTrustProfileUnreadable) || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("query fault error = %v, want context.Canceled only", err)
	}
}
