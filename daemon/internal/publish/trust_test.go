package publish_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	testTrustRepo       = "freeside-ai/evidence-repo"
	fixtureRepositoryID = int64(990011)
)

func trustProfileForRepo(t *testing.T, repo string) domain.AutomationTrustProfile {
	t.Helper()
	return trustProfileForRepoID(t, repo, fixtureRepositoryID)
}

func trustProfileForRepoID(t *testing.T, repo string, repositoryID int64) domain.AutomationTrustProfile {
	t.Helper()
	return trustProfileWithStance(t, repo, repositoryID, domain.AutomationChangesBlocked)
}

func trustProfileWithStance(
	t *testing.T, repo string, repositoryID int64, stance domain.AutomationChangePolicy,
) domain.AutomationTrustProfile {
	t.Helper()
	evidence := workflowAuditEvidenceForRepo(t, repo)
	p, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       repo,
		RepositoryID:               repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: stance,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        evidence.Digest(),
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: testRecipe},
	})
	if err != nil {
		t.Fatalf("trustProfileForRepo: %v", err)
	}
	return p
}

func workflowAuditForRepo(t *testing.T, repo string) domain.WorkflowAudit {
	t.Helper()
	evidence := workflowAuditEvidenceForRepo(t, repo)
	return domain.WorkflowAudit{
		Repo:                repo,
		AuditedCommitSHA:    testHeadSHA,
		AuditedAt:           time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		WorkflowAuditDigest: evidence.Digest(),
		Evidence:            &evidence,
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
}

func workflowAuditEvidenceForRepo(t *testing.T, repo string) domain.WorkflowAuditEvidence {
	t.Helper()
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/test","repo":"` + repo + `","workflows":[]}`,
	))
	if err != nil {
		t.Fatalf("workflow audit evidence: %v", err)
	}
	return evidence
}

func revisedWorkflowAudit(t *testing.T, evidenceFields string) domain.WorkflowAudit {
	t.Helper()
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/test","repo":"` + testTrustRepo + `",` + evidenceFields + `}`,
	))
	if err != nil {
		t.Fatalf("revised workflow audit evidence: %v", err)
	}
	audit := testWorkflowAudit(t)
	audit.WorkflowAuditDigest = evidence.Digest()
	audit.Evidence = &evidence
	return audit
}

func ordinaryWorkflowChangeAudit(t *testing.T) domain.WorkflowAudit {
	t.Helper()
	return revisedWorkflowAudit(t, `"workflows":[{"path":".github/workflows/ci.yml","form":"content","state":"active","content":"b246"}]`)
}

func testTrustProfile(t *testing.T) domain.AutomationTrustProfile {
	t.Helper()
	return trustProfileForRepo(t, testTrustRepo)
}

func testTrustProfileDigest(t *testing.T) domain.Digest {
	t.Helper()
	return testTrustProfile(t).ProfileDigest
}

func testWorkflowAudit(t *testing.T) domain.WorkflowAudit {
	t.Helper()
	return workflowAuditForRepo(t, testTrustRepo)
}

type memoryTrustSource struct {
	profile  *domain.AutomationTrustProfile
	audit    *domain.WorkflowAudit
	reviewed *domain.WorkflowAudit
	err      error
}

func (s memoryTrustSource) ReviewedWorkflowAuditEvidence(
	_ context.Context, repo string, digest domain.Digest,
) (domain.WorkflowAuditEvidence, bool, error) {
	if s.err != nil {
		return domain.WorkflowAuditEvidence{}, false, s.err
	}
	for _, a := range []*domain.WorkflowAudit{s.reviewed, s.audit} {
		if a != nil && a.Repo == repo && a.WorkflowAuditDigest == digest && a.Evidence != nil {
			return *a.Evidence, true, nil
		}
	}
	return domain.WorkflowAuditEvidence{}, false, nil
}

func (s memoryTrustSource) CurrentTrust(context.Context, string) (publish.CurrentTrust, error) {
	if s.err != nil {
		return publish.CurrentTrust{}, s.err
	}
	return publish.CurrentTrust{Profile: s.profile, Audit: s.audit}, nil
}

var _ publish.TrustSource = memoryTrustSource{}

type sourceWorkflowAuditor struct{ source publish.TrustSource }

func (a sourceWorkflowAuditor) Audit(ctx context.Context, repo, _ string) (domain.WorkflowAudit, error) {
	current, err := a.source.CurrentTrust(ctx, repo)
	if err != nil {
		return domain.WorkflowAudit{}, err
	}
	if current.Audit == nil {
		return domain.WorkflowAudit{}, fmt.Errorf("no current workflow audit for %s: %w", repo, publish.ErrTrustProfileDrift)
	}
	return *current.Audit, nil
}

func (sourceWorkflowAuditor) AuditDefaultBranch(context.Context, string, string, string) (*domain.WorkflowAudit, error) {
	return nil, nil
}

func (a sourceWorkflowAuditor) AuditCandidateBase(ctx context.Context, repo, ref, sha, _ string) (domain.WorkflowAudit, error) {
	audit, err := a.Audit(ctx, repo, ref)
	audit.AuditedRef, audit.AuditedCommitSHA = ref, sha
	return audit, err
}

var _ publish.WorkflowAuditor = sourceWorkflowAuditor{}

func conformantTrust(t *testing.T) memoryTrustSource {
	t.Helper()
	p := testTrustProfile(t)
	a := testWorkflowAudit(t)
	return memoryTrustSource{profile: &p, audit: &a}
}

func seedTrust(t *testing.T, s *store.Store, repo string) domain.Digest {
	t.Helper()
	profile := trustProfileForRepo(t, repo)
	return seedTrustProfile(t, s, profile)
}

func seedTrustProfile(t *testing.T, s *store.Store, profile domain.AutomationTrustProfile) domain.Digest {
	t.Helper()
	ctx := context.Background()
	repo := profile.Repo
	audit := workflowAuditForRepo(t, repo)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, audit.AuditedAt); err != nil {
			return err
		}
		_, err := tx.RecordWorkflowAudit(ctx, audit)
		return err
	}); err != nil {
		t.Fatalf("seedTrust: %v", err)
	}
	return profile.ProfileDigest
}

func TestStoreTrustSourceReturnsLatest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	src, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatalf("NewStoreTrustSource: %v", err)
	}

	ct, err := src.CurrentTrust(ctx, testTrustRepo)
	if err != nil {
		t.Fatalf("CurrentTrust empty: %v", err)
	}
	if ct.Profile != nil || ct.Audit != nil {
		t.Fatalf("empty store returned profile=%v audit=%v, want both nil", ct.Profile, ct.Audit)
	}

	digest := seedTrust(t, s, testTrustRepo)
	ct, err = src.CurrentTrust(ctx, testTrustRepo)
	if err != nil {
		t.Fatalf("CurrentTrust seeded: %v", err)
	}
	if ct.Profile == nil || ct.Profile.ProfileDigest != digest {
		t.Fatalf("current profile = %v, want digest %s", ct.Profile, digest)
	}
	if ct.Audit == nil || ct.Audit.WorkflowAuditDigest != workflowAuditForRepo(t, testTrustRepo).WorkflowAuditDigest {
		t.Fatalf("current audit = %v, want the seeded audit", ct.Audit)
	}
}

func TestTrustCandidateAdoptionClaimNeedsTransition(t *testing.T) {
	t.Parallel()
	authorized := testTrustProfile(t)
	adopted, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       testTrustRepo,
		RepositoryID:               fixtureRepositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        authorized.WorkflowAuditDigest,
		Review: domain.ReviewSettings{
			Mode:         domain.ReviewFreesideInvoked,
			ConfigDigest: domain.Digest("sha256:" + strings.Repeat("1", 64)),
		},
	})
	if err != nil {
		t.Fatalf("adopted profile: %v", err)
	}
	audit := testWorkflowAudit(t)
	lookup := func(digest domain.Digest) (domain.AutomationTrustProfile, bool, error) {
		if digest == authorized.ProfileDigest {
			return authorized, true, nil
		}
		return domain.AutomationTrustProfile{}, false, nil
	}
	matching := domain.ReviewConfigurationRecoveryTransition{
		RunID: "run-adopted", Repo: testTrustRepo,
		SupersededProfileDigest:  authorized.ProfileDigest,
		SupersedingProfileDigest: adopted.ProfileDigest,
	}
	mismatched := matching
	mismatched.SupersededProfileDigest = domain.Digest("sha256:" + strings.Repeat("f", 64))
	adoptionOf := func(tr *domain.ReviewConfigurationRecoveryTransition) func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
		return func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
			if tr == nil {
				return domain.ReviewConfigurationRecoveryTransition{}, false, nil
			}
			return *tr, true, nil
		}
	}
	candidate := func(mutate func(*publish.Candidate)) publish.Candidate {
		c := publish.Candidate{
			Repo: testTrustRepo, RunID: "run-adopted",
			TrustProfileDigest:        &authorized.ProfileDigest,
			AdoptedTrustProfileDigest: &adopted.ProfileDigest,
		}
		if mutate != nil {
			mutate(&c)
		}
		return c
	}

	cases := map[string]struct {
		candidate publish.Candidate
		adoption  func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error)
		wantErr   error
	}{
		"no transition":         {candidate(nil), adoptionOf(nil), publish.ErrTrustProfileDrift},
		"mismatched transition": {candidate(nil), adoptionOf(&mismatched), publish.ErrTrustProfileDrift},
		"no adoption capability": {
			candidate(nil), nil, publish.ErrTrustProfileDrift,
		},
		"no run binding": {
			candidate(func(c *publish.Candidate) { c.RunID = "" }),
			adoptionOf(&matching), publish.ErrTrustProfileDrift,
		},
		"matching transition": {candidate(nil), adoptionOf(&matching), nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := publish.ValidateTrustCandidateForTest(tc.candidate, adopted, audit, lookup, tc.adoption)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("matching adoption = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("adoption claim = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestNewStoreTrustSourceRefusesANilStore(t *testing.T) {
	t.Parallel()
	if src, err := publish.NewStoreTrustSource(nil); err == nil || src != nil {
		t.Fatalf("NewStoreTrustSource(nil) = %v, %v; want a construction error", src, err)
	}
}

func TestStoreTrustSourceReturnsTheLaterOfTwoRecordedRevisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	src, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatal(err)
	}
	seedTrust(t, s, testTrustRepo)
	later := trustProfileWithStance(t, testTrustRepo, fixtureRepositoryID, domain.AutomationChangesAdvisory)
	laterAudit := workflowAuditForRepo(t, testTrustRepo)
	laterAudit.AuditedCommitSHA = testOtherSHA
	laterAudit.AuditedAt = laterAudit.AuditedAt.Add(time.Hour)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, later, laterAudit.AuditedAt); err != nil {
			return err
		}
		_, err := tx.RecordWorkflowAudit(ctx, laterAudit)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ct, err := src.CurrentTrust(ctx, testTrustRepo)
	if err != nil {
		t.Fatal(err)
	}
	if ct.Profile == nil || ct.Profile.ProfileDigest != later.ProfileDigest {
		t.Fatalf("current profile = %v, want the later revision %s", ct.Profile, later.ProfileDigest)
	}
	if ct.Audit == nil || ct.Audit.AuditedCommitSHA != testOtherSHA {
		t.Fatalf("current audit = %v, want the later audit", ct.Audit)
	}
}

func TestStoreTrustProfileReportsAnAbsentOrForeignRevisionAsNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	src, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatal(err)
	}
	own := seedTrust(t, s, testTrustRepo)
	foreign := seedTrust(t, s, "freeside-ai/other-repo")
	for name, tc := range map[string]struct {
		digest domain.Digest
		found  bool
	}{
		"recorded": {own, true},
		"absent":   {domain.Digest("sha256:" + strings.Repeat("e", 64)), false},
		"foreign":  {foreign, false},
	} {
		profile, found, err := src.TrustProfile(ctx, testTrustRepo, tc.digest)
		if err != nil || found != tc.found {
			t.Fatalf("%s: TrustProfile = found %t, %v; want found %t, nil", name, found, err, tc.found)
		}
		if found && profile.ProfileDigest != own {
			t.Fatalf("%s: TrustProfile returned %s, want %s", name, profile.ProfileDigest, own)
		}
	}
}

func TestTrustCandidateAdoptionNeedsTheSupersededProfile(t *testing.T) {
	t.Parallel()
	authorized := testTrustProfile(t)
	adopted := reviewOnlySupersession(t, authorized, "1")
	adoption := func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
		return domain.ReviewConfigurationRecoveryTransition{
			RunID: "run-adopted", Repo: testTrustRepo,
			SupersededProfileDigest:  authorized.ProfileDigest,
			SupersedingProfileDigest: adopted.ProfileDigest,
		}, true, nil
	}
	candidate := publish.Candidate{
		Repo: testTrustRepo, RunID: "run-adopted",
		TrustProfileDigest:        &authorized.ProfileDigest,
		AdoptedTrustProfileDigest: &adopted.ProfileDigest,
	}
	notRecorded := func(domain.Digest) (domain.AutomationTrustProfile, bool, error) {
		return domain.AutomationTrustProfile{}, false, nil
	}
	for name, lookup := range map[string]func(domain.Digest) (domain.AutomationTrustProfile, bool, error){
		"no profile capability":     nil,
		"superseded profile absent": notRecorded,
	} {
		err := publish.ValidateTrustCandidateForTest(candidate, adopted, testWorkflowAudit(t), lookup, adoption)
		if !errors.Is(err, publish.ErrTrustProfileDrift) {
			t.Fatalf("%s: adoption = %v, want trust profile drift", name, err)
		}
	}
}

func TestStoreTrustSourceReportsAnIneffectiveAdoptionAsAbsent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	src, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 8, 8, 1, 2, 3, 0, time.UTC)
	superseded := testTrustProfile(t)
	superseding := reviewOnlySupersession(t, superseded, "1")
	run := domain.Run{ID: "run-adopted", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	failure := domain.ReviewFailure{
		RunID: run.ID, InvocationID: "review-config-recovery", Round: 1,
		BaseSHA: "base", HeadSHA: "head", Class: domain.ReviewFailureConfiguration,
		Reason: "trust profile no longer approves the reviewer configuration", ObservedAt: at,
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, superseded, at)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutReviewFailure(ctx, failure)
	}); err != nil {
		t.Fatal(err)
	}
	var failureDigest domain.Digest
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		failureDigest, err = tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	binding := domain.ReviewConfigurationRecoveryBinding{
		RunID: run.ID, InvocationID: failure.InvocationID, Round: failure.Round,
		BaseSHA: failure.BaseSHA, HeadSHA: failure.HeadSHA, FailureDigest: failureDigest,
		Repo: superseded.Repo, RepositoryID: superseded.RepositoryID,
		SupersededProfileDigest: superseded.ProfileDigest,
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "review-config-recovery-item", ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID},
		Type:    domain.AttentionReviewConfiguration, Priority: domain.PriorityHigh,
		Reason:            "review parked on an unapproved configuration",
		RequestedDecision: []domain.Action{domain.ActionAdoptReviewConfiguration},
		PRHeadSHA:         failure.HeadSHA, ReviewConfigurationRecovery: &binding,
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	commandID := "command-adopt-review-configuration"
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: commandID, DeviceID: "device-1", ItemID: item.ID,
		ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		ArtifactDigests: item.ArtifactDigests, Action: domain.ActionAdoptReviewConfiguration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		return tx.PutCommand(ctx, command)
	}); err != nil {
		t.Fatal(err)
	}
	transition := domain.ReviewConfigurationRecoveryTransition{
		RunID: run.ID, InvocationID: binding.InvocationID, Round: binding.Round,
		BaseSHA: binding.BaseSHA, HeadSHA: binding.HeadSHA, FailureDigest: binding.FailureDigest,
		Repo: binding.Repo, RepositoryID: binding.RepositoryID,
		SupersededProfileDigest: superseded.ProfileDigest, SupersedingProfileDigest: superseding.ProfileDigest,
		CommandID: &commandID, Reason: "operator adopted the superseding review configuration",
		OccurredAt: at.Add(time.Hour),
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, superseding, at.Add(time.Minute)); err != nil {
			return err
		}
		return tx.RecordReviewConfigurationRecoveryTransition(ctx, transition)
	}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := src.ReviewConfigurationAdoption(ctx, run.ID); err != nil || !found {
		t.Fatalf("accepted adoption = found %t, %v; want found", found, err)
	}
	newer := reviewOnlySupersession(t, superseded, "2")
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, newer, at.Add(2*time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := src.ReviewConfigurationAdoption(ctx, run.ID); err != nil || found {
		t.Fatalf("adoption after the profile moved on = found %t, %v; want absent without error", found, err)
	}
}

func reviewOnlySupersession(t *testing.T, base domain.AutomationTrustProfile, configDigit string) domain.AutomationTrustProfile {
	t.Helper()
	p, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       base.Repo,
		RepositoryID:               base.RepositoryID,
		PRExecution:                base.PRExecution,
		CandidateAutomationChanges: base.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   base.PRGitHubTokenPermissions,
		CommitPlan:                 base.CommitPlan,
		MessageRuleset:             base.MessageRuleset,
		WorkflowAuditDigest:        base.WorkflowAuditDigest,
		Review: domain.ReviewSettings{
			Mode:         domain.ReviewFreesideInvoked,
			ConfigDigest: domain.Digest("sha256:" + strings.Repeat(configDigit, 64)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
