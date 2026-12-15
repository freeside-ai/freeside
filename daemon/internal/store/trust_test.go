package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func trustProfileFixture(t *testing.T) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/candidate-repo",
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
			ExtraVerificationControlPatterns: []string{"Makefile"},
		},
	})
	if err != nil {
		t.Fatalf("trust profile fixture: %v", err)
	}
	return profile
}

func authorizationFixture(t *testing.T, profile domain.AutomationTrustProfile, invocation domain.InvocationID) domain.CandidateAuthorization {
	t.Helper()
	a, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: profile.Repo, BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: "sha256:recipe-approved",
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		Findings: []domain.CandidateFinding{{
			Class: domain.FindingClassRepoChangePolicy, Origin: domain.FindingOriginImport,
			Kind: "size_violation", Path: "assets/big.bin",
			Disposition: domain.DispositionBlocking,
		}},
		TrustProfileDigest: profile.ProfileDigest,
		InvocationID:       invocation,
		CreatedAt:          time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC),
	})
	if err != nil {
		t.Fatalf("authorization fixture: %v", err)
	}
	return a
}

func workflowAuditEvidenceFixture(t *testing.T, repo, marker string) domain.WorkflowAuditEvidence {
	t.Helper()
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/test","repo":"` + repo +
			`","workflows":[{"path":".github/workflows/` + marker + `.yml"}]}`,
	))
	if err != nil {
		t.Fatalf("workflow audit evidence fixture: %v", err)
	}
	return evidence
}

func TestTrustProfileRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	profile := trustProfileFixture(t)
	recordedAt := time.Date(2026, 7, 18, 11, 0, 0, 0, time.FixedZone("PDT", -7*60*60))

	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, recordedAt); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profile, recordedAt)
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}

	revised := profile
	revised.AllowOIDC = true
	revisedInput := domain.AutomationTrustProfileInput{
		Repo:                       revised.Repo,
		RepositoryID:               revised.RepositoryID,
		PRExecution:                revised.PRExecution,
		CandidateAutomationChanges: revised.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   revised.PRGitHubTokenPermissions,
		CommitPlan:                 revised.CommitPlan,
		MessageRuleset:             revised.MessageRuleset,
		AllowOIDC:                  true,
		WorkflowAuditDigest:        revised.WorkflowAuditDigest,
		Review:                     revised.Review,
		ProtectedPaths:             revised.ProtectedPaths,
	}
	revisedProfile, err := domain.NewAutomationTrustProfile(revisedInput)
	if err != nil {
		t.Fatalf("revised profile: %v", err)
	}
	err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, revisedProfile, recordedAt.Add(time.Hour))
	})
	if err != nil {
		t.Fatalf("record revised: %v", err)
	}

	err = s.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetTrustProfile(ctx, profile.ProfileDigest)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, profile) {
			t.Errorf("get round-trip mismatch:\ngot  %+v\nwant %+v", got, profile)
		}
		recs, err := tx.ListTrustProfiles(ctx, profile.Repo)
		if err != nil {
			return err
		}
		if len(recs) != 2 {
			t.Fatalf("listed %d profiles, want 2", len(recs))
		}
		if recs[0].Profile.ProfileDigest != profile.ProfileDigest ||
			recs[1].Profile.ProfileDigest != revisedProfile.ProfileDigest {
			t.Errorf("list order: %q then %q, want original then revised", recs[0].Profile.ProfileDigest, recs[1].Profile.ProfileDigest)
		}
		if !recs[0].RecordedAt.Equal(recordedAt) || recs[0].RecordedAt.Location() != time.UTC {
			t.Errorf("recorded_at %v, want UTC instant %v", recs[0].RecordedAt, recordedAt)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestTrustProfileExternalReviewersRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	base := trustProfileFixture(t)
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       base.Repo,
		RepositoryID:               base.RepositoryID,
		PRExecution:                base.PRExecution,
		CandidateAutomationChanges: base.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   base.PRGitHubTokenPermissions,
		CommitPlan:                 base.CommitPlan,
		MessageRuleset:             base.MessageRuleset,
		WorkflowAuditDigest:        base.WorkflowAuditDigest,
		Review:                     base.Review,
		ProtectedPaths:             base.ProtectedPaths,
		ExternalReviewers: []domain.ExternalReviewer{{
			Forge: domain.ExternalReviewForgeGitHub, AccountID: 41, Login: "codex[bot]",
			Authority: domain.ExternalReviewDriveRound,
		}},
	})
	if err != nil {
		t.Fatalf("profile with allowlist: %v", err)
	}
	recordedAt := time.Date(2026, 10, 2, 11, 0, 0, 0, time.UTC)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, recordedAt); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profile, recordedAt)
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetTrustProfile(ctx, profile.ProfileDigest)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, profile) {
			t.Errorf("round-trip mismatch:\ngot  %+v\nwant %+v", got, profile)
		}
		if _, ok := got.ExternalReviewAuthorityFor(domain.ExternalReviewForgeGitHub, 41, "codex[bot]"); !ok {
			t.Error("stored allowlist no longer admits its reviewer")
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestInspectLatestTrustProfilesReturnsOneCurrentProfilePerRepo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	t0 := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	profileZ := trustProfileForRepo(t, "example/zeta", 2, "sha256:review-zeta")
	profileAOld := trustProfileForRepo(t, "example/alpha", 1, "sha256:review-old")
	profileANew := trustProfileForRepo(t, "example/alpha", 1, "sha256:review-new")
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profileZ, t0); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(ctx, profileAOld, t0); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profileANew, t0.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		inspections, err := tx.InspectLatestTrustProfiles(ctx)
		if err != nil {
			return err
		}
		if len(inspections) != 2 ||
			inspections[0].Repo != profileANew.Repo ||
			inspections[0].Profile.ProfileDigest != profileANew.ProfileDigest ||
			inspections[0].ReconstructionError != nil ||
			inspections[1].Repo != profileZ.Repo ||
			inspections[1].Profile.ProfileDigest != profileZ.ProfileDigest ||
			inspections[1].ReconstructionError != nil {
			t.Fatalf("latest profile inspections = %#v", inspections)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireReviewConfigurationApprovedChecksEveryCurrentProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	effective := domain.Digest("sha256:review-effective")
	t0 := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	profileA := trustProfileForRepo(t, "example/alpha", 1, effective)
	profileB := trustProfileForRepo(t, "example/beta", 2, effective)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profileA, t0); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profileB, t0)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireReviewConfigurationApproved(ctx, effective)
	}); err != nil {
		t.Fatalf("matching current profiles: %v", err)
	}

	drifted := trustProfileForRepo(t, profileA.Repo, profileA.RepositoryID, "sha256:review-drifted")
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, drifted, t0.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireReviewConfigurationApproved(ctx, effective)
	}); !errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("cross-repository drift = %v, want %v",
			err, domain.ErrReviewConfigurationUnapproved)
	}
}

func TestInspectLatestTrustProfilesPropagatesQueryFailure(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := tx.InspectLatestTrustProfiles(ctx)
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("inspect latest profiles with canceled query = %v, want context.Canceled", err)
	}
}

func trustProfileForRepo(
	t *testing.T, repo string, repositoryID int64, reviewDigest domain.Digest,
) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: reviewDigest,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestTrustProfileExactReactivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	profileA := trustProfileFixture(t)
	inB := domain.AutomationTrustProfileInput{
		Repo: profileA.Repo, RepositoryID: profileA.RepositoryID, PRExecution: profileA.PRExecution,
		CandidateAutomationChanges: profileA.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   profileA.PRGitHubTokenPermissions,
		AllowOIDC:                  true,
		CommitPlan:                 profileA.CommitPlan,
		MessageRuleset:             profileA.MessageRuleset,
		WorkflowAuditDigest:        profileA.WorkflowAuditDigest,
		Review:                     profileA.Review,
		ProtectedPaths:             profileA.ProtectedPaths,
	}
	profileB, err := domain.NewAutomationTrustProfile(inB)
	if err != nil {
		t.Fatalf("profile B: %v", err)
	}
	t0 := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profileA, t0); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profileB, t0.Add(time.Minute))
	}); err != nil {
		t.Fatalf("record A then B: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, profileA, t0)
	}); err != nil {
		t.Fatalf("replay A: %v", err)
	}
	assertCurrent := func(want domain.Digest) {
		t.Helper()
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			got, err := tx.LatestTrustProfile(ctx, profileA.Repo)
			if err == nil && got.ProfileDigest != want {
				t.Errorf("current digest = %q, want %q", got.ProfileDigest, want)
			}
			return err
		}); err != nil {
			t.Fatalf("read current: %v", err)
		}
	}
	assertCurrent(profileB.ProfileDigest)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ActivateTrustProfile(ctx, profileA.Repo, profileA.ProfileDigest, t0.Add(2*time.Minute))
	}); err != nil {
		t.Fatalf("reactivate A: %v", err)
	}
	assertCurrent(profileA.ProfileDigest)
}

func TestWorkflowAuditAppendOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	evidence := workflowAuditEvidenceFixture(t, "freeside-ai/candidate-repo", "ci")
	audit := domain.WorkflowAudit{
		Repo:                "freeside-ai/candidate-repo",
		AuditedCommitSHA:    "cafebabe",
		AuditedAt:           time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
		WorkflowAuditDigest: evidence.Digest(),
		Evidence:            &evidence,
		EffectiveTokenPerms: domain.TokenPermissionsReadWrite,
		SelfHostedRunners:   true,
	}

	var recorded []store.WorkflowAuditRecord
	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for range 2 {
			rec, err := tx.RecordWorkflowAudit(ctx, audit)
			if err != nil {
				return err
			}
			recorded = append(recorded, rec)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if recorded[0].ID <= 0 || recorded[1].ID <= recorded[0].ID {
		t.Fatalf("assigned IDs not ascending: %d, %d", recorded[0].ID, recorded[1].ID)
	}

	err = s.Read(ctx, func(tx *store.ReadTx) error {
		recs, err := tx.ListWorkflowAudits(ctx, audit.Repo)
		if err != nil {
			return err
		}
		if len(recs) != 2 {
			t.Fatalf("listed %d audits, want 2", len(recs))
		}
		for i, rec := range recs {
			if rec.ID != recorded[i].ID {
				t.Errorf("audit %d: ID %d, want %d", i, rec.ID, recorded[i].ID)
			}
			if !rec.Audit.AuditedAt.Equal(audit.AuditedAt) {
				t.Errorf("audit %d: audited_at %v, want %v", i, rec.Audit.AuditedAt, audit.AuditedAt)
			}
			got, want := rec.Audit, audit
			got.Evidence, want.Evidence = nil, nil
			got.AuditedAt, want.AuditedAt = time.Time{}, time.Time{}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("audit %d round-trip mismatch:\ngot  %+v\nwant %+v", i, got, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestPullRequestChecksReadsTheProfilesAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openStore(t, store.Options{})
	approved := workflowAuditEvidenceFixture(t, "freeside-ai/candidate-repo", "approved")
	another := workflowAuditEvidenceFixture(t, "freeside-ai/candidate-repo", "another")
	base := trustProfileFixture(t)
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: base.Repo, RepositoryID: base.RepositoryID, PRExecution: base.PRExecution,
		CandidateAutomationChanges: base.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   base.PRGitHubTokenPermissions,
		CommitPlan:                 base.CommitPlan, MessageRuleset: base.MessageRuleset,
		WorkflowAuditDigest: approved.Digest(), Review: base.Review,
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func() *bool {
		t.Helper()
		var checks *bool
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			checks, err = tx.PullRequestChecks(ctx, profile.Repo, profile.ProfileDigest)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return checks
	}
	record := func(evidence domain.WorkflowAuditEvidence, checks *bool) {
		t.Helper()
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.RecordWorkflowAudit(ctx, domain.WorkflowAudit{
				Repo: profile.Repo, AuditedCommitSHA: "cafebabe",
				AuditedAt:           time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
				WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
				EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
				PullRequestChecks:   checks,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	found, none := true, false
	record(approved, &none)
	if got := read(); got != nil {
		t.Fatalf("a profile never activated answered %t", *got)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, profile, time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatal(err)
	}
	record(another, &found)
	record(approved, nil)
	if got := read(); got == nil || *got {
		t.Fatalf("checks = %v, want the profile's own audit to say none", got)
	}
	record(approved, &found)
	if got := read(); got == nil || !*got {
		t.Fatalf("checks = %v, want the newest audit's answer", got)
	}
}

func TestWorkflowAuditReviewRetentionAndDeletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	const (
		repo   = "freeside-ai/candidate-repo"
		needle = "workflow-review-only-needle"
	)
	approvedEvidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
			`","workflows":[{"path":".github/workflows/ci.yml","content":"` + needle +
			`"}],"dynamic_workflows":[],"branch_protection":{"enforced":true}}`,
	))
	if err != nil {
		t.Fatalf("approved evidence: %v", err)
	}
	intermediateEvidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
			`","workflows":[{"path":".github/workflows/ci.yml","content":"` + needle +
			`"}],"dynamic_workflows":[{"path":"dynamic/old","state":"active"}],"branch_protection":{"enforced":true}}`,
	))
	if err != nil {
		t.Fatalf("intermediate evidence: %v", err)
	}
	observedEvidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
			`","workflows":[{"path":".github/workflows/ci.yml","content":"` + needle +
			`"}],"dynamic_workflows":[{"path":"dynamic/codeql","state":"active"}],"branch_protection":{"enforced":false}}`,
	))
	if err != nil {
		t.Fatalf("observed evidence: %v", err)
	}
	audit := func(at time.Time, evidence *domain.WorkflowAuditEvidence) domain.WorkflowAudit {
		return domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: fmt.Sprintf("commit-%d", at.Minute()),
			AuditedAt: at, WorkflowAuditDigest: evidence.Digest(), Evidence: evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		}
	}
	t0 := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	approvedAudit := audit(t0, &approvedEvidence)
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: 123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        approvedEvidence.Digest(),
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, approvedAudit)
		return err
	}); err != nil {
		t.Fatalf("record proposed-profile audit: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		proposed, err := tx.WorkflowAuditReviewForProfile(ctx, profile)
		if err == nil && (proposed.Approved.Audit.ID != proposed.Observed.Audit.ID ||
			len(proposed.ChangedFields) != 0) {
			t.Fatalf("proposed review = %+v, want one unchanged digest-bound observation", proposed)
		}
		return err
	}); err != nil {
		t.Fatalf("proposed profile review: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		if _, err := tx.RecordWorkflowAudit(ctx, audit(t0.Add(time.Minute), &intermediateEvidence)); err != nil {
			return err
		}
		_, err := tx.RecordWorkflowAudit(ctx, audit(t0.Add(2*time.Minute), &observedEvidence))
		return err
	}); err != nil {
		t.Fatalf("seed review: %v", err)
	}

	var review store.WorkflowAuditReview
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		review, err = tx.WorkflowAuditReview(ctx, repo)
		return err
	}); err != nil {
		t.Fatalf("WorkflowAuditReview: %v", err)
	}
	if review.Approved.Audit.Audit.WorkflowAuditDigest != approvedEvidence.Digest() ||
		review.Observed.Audit.Audit.WorkflowAuditDigest != observedEvidence.Digest() {
		t.Fatalf("review selected wrong sides: %+v", review)
	}
	if want := []string{"branch_protection", "dynamic_workflows"}; !reflect.DeepEqual(review.ChangedFields, want) {
		t.Fatalf("changed fields = %v, want %v", review.ChangedFields, want)
	}
	projected, err := json.Marshal(review)
	if err != nil {
		t.Fatalf("marshal review: %v", err)
	}
	if !strings.Contains(string(projected), needle) {
		t.Fatalf("review JSON omitted evidence: %s", projected)
	}
	if rendered := fmt.Sprintf("%+v", review); strings.Contains(rendered, needle) {
		t.Fatalf("ordinary review formatting leaked evidence: %s", rendered)
	}

	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.DeleteWorkflowAuditEvidence(ctx, repo)
	}); err != nil {
		t.Fatalf("delete evidence: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.WorkflowAuditReview(ctx, repo)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("review after deletion error = %v, want ErrNotFound", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		audits, err := tx.ListWorkflowAudits(ctx, repo)
		if err == nil && len(audits) != 3 {
			t.Fatalf("audit ledger rows = %d, want 3 after evidence deletion", len(audits))
		}
		return err
	}); err != nil {
		t.Fatalf("audit ledger after deletion: %v", err)
	}
}

func TestCandidateAuthorizationRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	profile := trustProfileFixture(t)
	auth := authorizationFixture(t, profile, "inv-1")

	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, auth.CreatedAt); err != nil {
			return err
		}
		if err := tx.RecordCandidateAuthorization(ctx, auth); err != nil {
			return err
		}
		return tx.RecordCandidateAuthorization(ctx, auth)
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}

	err = s.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetCandidateAuthorization(ctx, auth.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, auth) {
			t.Errorf("get round-trip mismatch:\ngot  %+v\nwant %+v", got, auth)
		}
		listed, err := tx.ListCandidateAuthorizations(ctx, auth.Repo, auth.HeadSHA)
		if err != nil {
			return err
		}
		if len(listed) != 1 || !reflect.DeepEqual(listed[0], auth) {
			t.Errorf("list = %+v, want exactly the recorded authorization", listed)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestAuthorizationRequiresProfileRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	profile := trustProfileFixture(t)
	auth := authorizationFixture(t, profile, "inv-1")

	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCandidateAuthorization(ctx, auth)
	})
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("authorization without profile row: error = %v, want foreign-key failure", err)
	}

	crossRepo, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: "freeside-ai/other-repo", BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: "sha256:recipe-approved",
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		TrustProfileDigest:       profile.ProfileDigest,
		InvocationID:             "inv-1",
		CreatedAt:                time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("cross-repo authorization fixture: %v", err)
	}
	err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, crossRepo.CreatedAt); err != nil {
			return err
		}
		return tx.RecordCandidateAuthorization(ctx, crossRepo)
	})
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("authorization against another repo's profile: error = %v, want foreign-key failure", err)
	}
}

func TestAuthorizationBindingAdmitsReevaluationsUntilOnePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	profile := trustProfileFixture(t)
	verdict := func(p domain.AutomationTrustProfile, invocation domain.InvocationID, outcome domain.VerificationOutcome) domain.CandidateAuthorization {
		t.Helper()
		a, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
			Repo: p.Repo, BaseSHA: "beefcafe", HeadSHA: "cafebabe",
			ImportResultDigest:       "sha256:import-result",
			VerificationRecipeDigest: "sha256:recipe-approved",
			EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
			VerificationOutcome:      outcome,
			TrustProfileDigest:       p.ProfileDigest,
			InvocationID:             invocation,
			CreatedAt:                time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	record := func(a domain.CandidateAuthorization) error {
		return s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordCandidateAuthorization(ctx, a)
		})
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, profile, time.Date(2026, 7, 18, 11, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatal(err)
	}

	original := verdict(profile, "verify-production-run-1", domain.VerificationFailed)
	failedAgain := verdict(profile,
		domain.ReevaluationVerificationInvocationID(original.InvocationID, "cmd-1"), domain.VerificationFailed)
	passed := verdict(profile,
		domain.ReevaluationVerificationInvocationID(original.InvocationID, "cmd-2"), domain.VerificationPassed)
	for _, admitted := range []domain.CandidateAuthorization{original, original, failedAgain, passed} {
		if err := record(admitted); err != nil {
			t.Fatalf("record %s: %v", admitted.InvocationID, err)
		}
	}
	for _, refused := range []domain.CandidateAuthorization{
		verdict(profile, "verify-remediation-1-run-1", domain.VerificationFailed),
		verdict(profile,
			domain.ReevaluationVerificationInvocationID(original.InvocationID, "cmd-3"), domain.VerificationFailed),
	} {
		if err := record(refused); !errors.Is(err, store.ErrImmutableConflict) {
			t.Fatalf("record %s: error = %v, want ErrImmutableConflict", refused.InvocationID, err)
		}
	}

	revised, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       profile.Repo,
		RepositoryID:               profile.RepositoryID,
		PRExecution:                profile.PRExecution,
		CandidateAutomationChanges: profile.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   profile.PRGitHubTokenPermissions,
		CommitPlan:                 profile.CommitPlan,
		MessageRuleset:             profile.MessageRuleset,
		AllowOIDC:                  true,
		WorkflowAuditDigest:        profile.WorkflowAuditDigest,
		Review:                     profile.Review,
		ProtectedPaths:             profile.ProtectedPaths,
	})
	if err != nil {
		t.Fatal(err)
	}
	reauthorized := verdict(revised, "verify-production-run-1/reevaluation/cmd-4", domain.VerificationPassed)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, revised, time.Date(2026, 7, 18, 13, 0, 0, 0, time.UTC)); err != nil {
			return err
		}
		return tx.RecordCandidateAuthorization(ctx, reauthorized)
	}); err != nil {
		t.Fatalf("re-authorization under revised profile: %v", err)
	}

	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		listed, err := tx.ListCandidateAuthorizations(ctx, original.Repo, original.HeadSHA)
		if err != nil {
			return err
		}
		want := []domain.Digest{original.ID, failedAgain.ID, passed.ID, reauthorized.ID}
		got := make([]domain.Digest, 0, len(listed))
		for _, a := range listed {
			got = append(got, a.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("listed %v, want insertion order %v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTrustProfileListKeepsInsertionOrderWhenSubSecondTextSortsFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	first := trustProfileFixture(t)
	second, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: first.Repo, RepositoryID: first.RepositoryID, PRExecution: first.PRExecution,
		CandidateAutomationChanges: first.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   first.PRGitHubTokenPermissions,
		AllowOIDC:                  true,
		CommitPlan:                 first.CommitPlan,
		MessageRuleset:             first.MessageRuleset,
		WorkflowAuditDigest:        first.WorkflowAuditDigest,
		Review:                     first.Review,
		ProtectedPaths:             first.ProtectedPaths,
	})
	if err != nil {
		t.Fatalf("second profile: %v", err)
	}
	whole := time.Date(2026, 7, 21, 12, 0, 5, 0, time.UTC)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, first, whole); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, second, whole.Add(500*time.Millisecond))
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		recs, err := tx.ListTrustProfiles(ctx, first.Repo)
		if err != nil {
			return err
		}
		if len(recs) != 2 || recs[0].Profile.ProfileDigest != first.ProfileDigest ||
			recs[1].Profile.ProfileDigest != second.ProfileDigest {
			t.Fatalf("list = %+v, want the whole-second record then the half-second one", recs)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestRecordInactiveTrustProfileLeavesTheCurrentProfileUntilActivated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	current := trustProfileFixture(t)
	reviewed, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: current.Repo, RepositoryID: current.RepositoryID, PRExecution: current.PRExecution,
		CandidateAutomationChanges: current.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   current.PRGitHubTokenPermissions,
		AllowOIDC:                  true,
		CommitPlan:                 current.CommitPlan,
		MessageRuleset:             current.MessageRuleset,
		WorkflowAuditDigest:        current.WorkflowAuditDigest,
		Review:                     current.Review,
		ProtectedPaths:             current.ProtectedPaths,
	})
	if err != nil {
		t.Fatalf("reviewed profile: %v", err)
	}
	t0 := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	assertCurrent := func(want domain.Digest) {
		t.Helper()
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			got, err := tx.LatestTrustProfile(ctx, current.Repo)
			if err != nil {
				return err
			}
			if got.ProfileDigest != want {
				t.Fatalf("current digest = %q, want %q", got.ProfileDigest, want)
			}
			return nil
		}); err != nil {
			t.Fatalf("read current: %v", err)
		}
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, current, t0); err != nil {
			return err
		}
		if err := tx.RecordInactiveTrustProfile(ctx, reviewed, t0.Add(time.Minute)); err != nil {
			return err
		}
		return tx.RecordInactiveTrustProfile(ctx, reviewed, t0.Add(time.Minute))
	}); err != nil {
		t.Fatalf("record current then inactive twice: %v", err)
	}
	assertCurrent(current.ProfileDigest)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ActivateTrustProfile(ctx, reviewed.Repo, reviewed.ProfileDigest, t0.Add(2*time.Minute))
	}); err != nil {
		t.Fatalf("activate reviewed: %v", err)
	}
	assertCurrent(reviewed.ProfileDigest)
}

func TestListWorkflowAuditsKeepsInsertionOrderOverAuditedTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openStore(t, store.Options{})
	const repo = "freeside-ai/candidate-repo"
	evidence := workflowAuditEvidenceFixture(t, repo, "order")
	t0 := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	var recorded []store.WorkflowAuditRecord
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, at := range []time.Time{t0.Add(time.Hour), t0} {
			rec, err := tx.RecordWorkflowAudit(ctx, domain.WorkflowAudit{
				Repo: repo, AuditedCommitSHA: "cafebabe", AuditedAt: at,
				WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
				EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
			})
			if err != nil {
				return err
			}
			recorded = append(recorded, rec)
		}
		return nil
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	var listed []store.WorkflowAuditRecord
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		listed, err = tx.ListWorkflowAudits(ctx, repo)
		return err
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != 2 || listed[0].ID != recorded[0].ID || listed[1].ID != recorded[1].ID {
		t.Fatalf("listed %+v, want the later-audited row first, as inserted", listed)
	}
}

func TestGetWorkflowAuditReadsItsRowAndReportsAMissingIDAsNotFound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openStore(t, store.Options{})
	const repo = "freeside-ai/candidate-repo"
	evidence := workflowAuditEvidenceFixture(t, repo, "lookup")
	var recorded store.WorkflowAuditRecord
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		recorded, err = tx.RecordWorkflowAudit(ctx, domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: "cafebabe",
			AuditedAt:           time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
			WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		})
		return err
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetWorkflowAudit(ctx, recorded.ID)
		if err != nil {
			return err
		}
		if got.ID != recorded.ID || got.Audit.AuditedCommitSHA != "cafebabe" || got.Audit.WorkflowAuditDigest != evidence.Digest() {
			t.Fatalf("GetWorkflowAudit(%d) = %+v, want the recorded audit", recorded.ID, got)
		}
		if _, err := tx.GetWorkflowAudit(ctx, recorded.ID+1); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetWorkflowAudit of a missing id = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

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
