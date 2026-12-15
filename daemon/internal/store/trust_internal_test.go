package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTrustRowsTamperedBodyFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/candidate-repo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	auth, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: profile.Repo, BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: "sha256:recipe-approved",
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationFailed,
		TrustProfileDigest:       profile.ProfileDigest,
		InvocationID:             "inv-1",
		CreatedAt:                time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("authorization: %v", err)
	}

	profileBody, err := encode(profile)
	if err != nil {
		t.Fatalf("encode profile: %v", err)
	}
	authBody, err := encode(auth)
	if err != nil {
		t.Fatalf("encode authorization: %v", err)
	}

	tamperedProfile := strings.Replace(profileBody, `"allow_self_hosted_ci":false`, `"allow_self_hosted_ci":true`, 1)
	if tamperedProfile == profileBody {
		t.Fatal("profile tamper did not apply")
	}
	tamperedAuth := strings.Replace(authBody, `"authorizes_publication":false`, `"authorizes_publication":true`, 1)
	if tamperedAuth == authBody {
		t.Fatal("authorization tamper did not apply")
	}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		profile.ProfileDigest, profile.Repo, formatTime(auth.CreatedAt), tamperedProfile); err != nil {
		t.Fatalf("insert tampered profile: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO candidate_authorizations
		    (id, repo, base_sha, head_sha, trust_profile_digest, invocation_id, authorizes_publication, created_at, body)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		auth.ID, auth.Repo, auth.BaseSHA, auth.HeadSHA, auth.TrustProfileDigest, auth.InvocationID, true,
		formatTime(auth.CreatedAt), tamperedAuth); err != nil {
		t.Fatalf("insert tampered authorization: %v", err)
	}

	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetTrustProfile(ctx, profile.ProfileDigest)
		return err
	})
	if !errors.Is(err, domain.ErrProfileDigestMismatch) || !errors.Is(err, ErrTrustProfileUnreadable) {
		t.Fatalf("tampered profile read error = %v, want ErrProfileDigestMismatch and ErrTrustProfileUnreadable", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListTrustProfiles(ctx, profile.Repo)
		return err
	})
	if !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("tampered profile list error = %v, want ErrProfileDigestMismatch", err)
	}

	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetCandidateAuthorization(ctx, auth.ID)
		return err
	})
	if !errors.Is(err, domain.ErrAuthorizationInconsistent) {
		t.Fatalf("tampered authorization read error = %v, want ErrAuthorizationInconsistent", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListCandidateAuthorizations(ctx, auth.Repo, auth.HeadSHA)
		return err
	})
	if !errors.Is(err, domain.ErrAuthorizationInconsistent) {
		t.Fatalf("tampered authorization list error = %v, want ErrAuthorizationInconsistent", err)
	}
}

func TestTrustProfileStanceFlipFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/candidate-repo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	body, err := encode(profile)
	if err != nil {
		t.Fatalf("encode profile: %v", err)
	}
	flipped := strings.Replace(body,
		`"candidate_automation_changes":"block"`, `"candidate_automation_changes":"advisory"`, 1)
	if flipped == body {
		t.Fatal("stance tamper did not apply")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		profile.ProfileDigest, profile.Repo, formatTime(time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)), flipped); err != nil {
		t.Fatalf("insert flipped profile: %v", err)
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetTrustProfile(ctx, profile.ProfileDigest)
		return err
	}); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("flipped profile read error = %v, want ErrProfileDigestMismatch", err)
	}
}

const (
	staleV4ProfileDigest = "sha256:7b0fccb74a2bd610c66339968470160a2e7f6fb17cb087ab73ce7c61916c393f"
	staleV4ProfileBody   = `{"repo":"freeside-ai/demo","pr_execution":"audited_same_repo","candidate_automation_changes":"block","pr_github_token_permissions":"read_only","allow_oidc":false,"allow_environment_secrets":false,"allow_secret_bearing_pr_jobs":false,"allow_self_hosted_ci":false,"allow_pull_request_target":false,"allow_reusable_workflows":false,"allow_package_publishing":false,"allow_artifact_consumers":false,"commit_plan":"single_commit","message_ruleset":"github/1","workflow_audit_digest":"sha256:workflow-audit","review":{"mode":"auto","config_digest":"sha256:review-config"},"protected_paths":{"extra_automation_control_patterns":["ci/*.sh","deploy/**"],"extra_reviewer_instruction_patterns":null,"extra_git_metadata_patterns":null,"extra_verification_control_patterns":["Makefile"],"extra_prompts_and_policy_patterns":["policy/**","prompts/**"],"extra_egress_and_trust_patterns":null,"extra_materiality_rules_patterns":["docs/plan.md"]},"profile_digest":"sha256:7b0fccb74a2bd610c66339968470160a2e7f6fb17cb087ab73ce7c61916c393f"}`
)

func TestTrustProfilePreRepositoryIDRowFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		staleV4ProfileDigest, "freeside-ai/demo",
		formatTime(time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)), staleV4ProfileBody); err != nil {
		t.Fatalf("insert v4 row: %v", err)
	}

	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetTrustProfile(ctx, domain.Digest(staleV4ProfileDigest))
		return err
	})
	if !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("pre-repository-ID profile read error = %v, want ErrNonPositive", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("stale profile surfaced as ErrNotFound; it must be a hard error: %v", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListTrustProfiles(ctx, "freeside-ai/demo")
		return err
	})
	if !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("pre-repository-ID profile list error = %v, want ErrNonPositive", err)
	}
}

const (
	staleV2ProfileDigest = "sha256:2a6ed3b4091ca53f6b23a0af9153d3710a91611ee19d6ea2c21d3fe4c0a9b032"
	staleV2ProfileBody   = `{"repo":"freeside-ai/candidate-repo","pr_execution":"audited_same_repo","candidate_automation_changes":"block","pr_github_token_permissions":"read_only","allow_oidc":false,"allow_environment_secrets":false,"allow_secret_bearing_pr_jobs":false,"allow_self_hosted_ci":false,"allow_pull_request_target":false,"workflow_audit_digest":"sha256:workflow-audit","review":{"mode":"auto","config_digest":"sha256:review-config"},"protected_paths":{"extra_automation_control_patterns":null,"extra_reviewer_instruction_patterns":null,"extra_git_metadata_patterns":null,"extra_verification_control_patterns":null,"extra_prompts_and_policy_patterns":null,"extra_egress_and_trust_patterns":null,"extra_materiality_rules_patterns":null},"profile_digest":"sha256:2a6ed3b4091ca53f6b23a0af9153d3710a91611ee19d6ea2c21d3fe4c0a9b032"}`
)

func TestTrustProfileStaleEncodingRowFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	const v2Digest = staleV2ProfileDigest
	const v2Body = staleV2ProfileBody

	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		v2Digest, "freeside-ai/candidate-repo",
		formatTime(time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)), v2Body); err != nil {
		t.Fatalf("insert v2 row: %v", err)
	}

	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetTrustProfile(ctx, domain.Digest(v2Digest))
		return err
	})
	if !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("stale v2 row read error = %v, want ErrNonPositive", err)
	}
	if !errors.Is(err, ErrTrustProfileUnreadable) {
		t.Fatalf("stale v2 row read error = %v, want ErrTrustProfileUnreadable", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("stale v2 row surfaced as ErrNotFound; a stale profile must be a hard error, not a miss: %v", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetTrustProfile(ctx, domain.Digest("sha256:"+strings.Repeat("0", 64)))
		return err
	})
	if !errors.Is(err, ErrNotFound) || errors.Is(err, ErrTrustProfileUnreadable) {
		t.Fatalf("missing profile read error = %v, want ErrNotFound only", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListTrustProfiles(ctx, "freeside-ai/candidate-repo")
		return err
	})
	if !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("stale v2 row list error = %v, want ErrNonPositive", err)
	}
}

const (
	preAllowlistProfileDigest = "sha256:bed60edca142c75b455ddd75668afdd452cfb5bfe6dfe5bf847815cb816ec436"
	preAllowlistProfileBody   = `{"repo":"freeside-ai/demo","repository_id":123456789,"pr_execution":"audited_same_repo","candidate_automation_changes":"block","pr_github_token_permissions":"read_only","allow_oidc":false,"allow_environment_secrets":false,"allow_secret_bearing_pr_jobs":false,"allow_self_hosted_ci":false,"allow_pull_request_target":false,"allow_reusable_workflows":false,"allow_package_publishing":false,"allow_artifact_consumers":false,"commit_plan":"single_commit","message_ruleset":"github/1","workflow_audit_digest":"sha256:workflow-audit","review":{"mode":"freeside_invoked","config_digest":"sha256:review-config"},"protected_paths":{"extra_automation_control_patterns":["ci/*.sh","deploy/**"],"extra_reviewer_instruction_patterns":null,"extra_git_metadata_patterns":null,"extra_verification_control_patterns":["Makefile"],"extra_prompts_and_policy_patterns":["policy/**","prompts/**"],"extra_egress_and_trust_patterns":null,"extra_materiality_rules_patterns":["docs/plan.md"]},"profile_digest":"sha256:bed60edca142c75b455ddd75668afdd452cfb5bfe6dfe5bf847815cb816ec436"}`
)

func TestTrustProfilePreAllowlistRowReconstructs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		preAllowlistProfileDigest, "freeside-ai/demo",
		formatTime(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)), preAllowlistProfileBody); err != nil {
		t.Fatalf("insert pre-allowlist row: %v", err)
	}

	var profile domain.AutomationTrustProfile
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		profile, err = tx.GetTrustProfile(ctx, domain.Digest(preAllowlistProfileDigest))
		return err
	}); err != nil {
		t.Fatalf("pre-allowlist profile read: %v", err)
	}
	if profile.ExternalReviewers != nil {
		t.Fatalf("pre-allowlist profile carries reviewers %#v", profile.ExternalReviewers)
	}
	if _, ok := profile.ExternalReviewAuthorityFor(domain.ExternalReviewForgeGitHub, 41, "codex[bot]"); ok {
		t.Fatal("pre-allowlist profile admitted an external reviewer")
	}
	body, err := encode(profile)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if string(body) != preAllowlistProfileBody {
		t.Fatalf("re-encoded body diverged from the stored row:\n got %s\nwant %s", body, preAllowlistProfileBody)
	}
}

func TestTrustRowsInconsistentColumnsFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/candidate-repo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	body, err := encode(profile)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		profile.ProfileDigest, "freeside-ai/other-repo",
		formatTime(time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)), body); err != nil {
		t.Fatalf("insert inconsistent profile: %v", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetTrustProfile(ctx, profile.ProfileDigest)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("inconsistent profile read error = %v, want errRowInconsistent", err)
	}

	audit := domain.WorkflowAudit{
		Repo:                "freeside-ai/candidate-repo",
		AuditedCommitSHA:    "cafebabe",
		AuditedAt:           time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC),
		WorkflowAuditDigest: "sha256:workflow-audit",
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
	auditBody, err := encode(audit)
	if err != nil {
		t.Fatalf("encode audit: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO workflow_audits (repo, audited_commit_sha, audited_at, workflow_audit_digest, body) VALUES (?, ?, ?, ?, ?)`,
		audit.Repo, audit.AuditedCommitSHA, formatTime(audit.AuditedAt),
		"sha256:other", auditBody); err != nil {
		t.Fatalf("insert inconsistent audit: %v", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListWorkflowAudits(ctx, audit.Repo)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("inconsistent audit list error = %v, want errRowInconsistent", err)
	}
}

func TestWorkflowAuditEvidenceRetentionAndTamperGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}
	const repo = "freeside-ai/evidence-repo"
	newEvidence := func(marker string) domain.WorkflowAuditEvidence {
		t.Helper()
		evidence, err := domain.NewWorkflowAuditEvidence([]byte(
			`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
				`","workflows":[{"content":"` + marker + `"}]}`,
		))
		if err != nil {
			t.Fatalf("evidence %s: %v", marker, err)
		}
		return evidence
	}
	approvedEvidence := newEvidence("approved-a")
	reapprovedEvidence := newEvidence("approved-b")
	observedEvidence := newEvidence("observed")
	t0 := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	audit := func(sha string, at time.Time, evidence *domain.WorkflowAuditEvidence) domain.WorkflowAudit {
		return domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: sha, AuditedAt: at,
			WorkflowAuditDigest: evidence.Digest(), Evidence: evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		}
	}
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
	reapprovedProfile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: 123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        reapprovedEvidence.Digest(),
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config-b",
		},
	})
	if err != nil {
		t.Fatalf("reapproved profile: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if _, err := tx.RecordWorkflowAudit(ctx, audit("approved-sha", t0, &approvedEvidence)); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		if _, err := tx.RecordWorkflowAudit(ctx, audit("reapproved-sha", t0.Add(time.Minute), &reapprovedEvidence)); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, reapprovedProfile, t0.Add(time.Minute))
	}); err != nil {
		t.Fatalf("activate retained evidence: %v", err)
	}
	var count int
	if err := db.QueryRowContext(
		ctx, `SELECT count(*) FROM workflow_audit_evidence WHERE repo = ?`, repo,
	).Scan(&count); err != nil {
		t.Fatalf("count evidence: %v", err)
	}
	if count != 1 {
		t.Fatalf("retained evidence bodies after activation = %d, want one body serving both roles", count)
	}
	var supersededCount int
	if err := db.QueryRowContext(
		ctx,
		`SELECT count(*) FROM workflow_audit_evidence WHERE repo = ? AND workflow_audit_digest = ?`,
		repo, approvedEvidence.Digest(),
	).Scan(&supersededCount); err != nil {
		t.Fatalf("count superseded evidence: %v", err)
	}
	if supersededCount != 0 {
		t.Fatalf("superseded approved evidence bodies = %d, want pruned on activation", supersededCount)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, audit("observed-sha", t0.Add(2*time.Minute), &observedEvidence))
		return err
	}); err != nil {
		t.Fatalf("record observed evidence: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.ActivateTrustProfile(ctx, repo, profile.ProfileDigest, t0.Add(3*time.Minute))
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("activate profile with pruned evidence error = %v, want ErrNotFound", err)
	}
	if err := db.QueryRowContext(
		ctx, `SELECT count(*) FROM workflow_audit_evidence WHERE repo = ?`, repo,
	).Scan(&count); err != nil {
		t.Fatalf("recount evidence: %v", err)
	}
	if count != 2 {
		t.Fatalf("retained evidence bodies = %d, want active approved plus latest observed", count)
	}

	const tamperedNeedle = "tampered-workflow-content-must-not-leak"
	tampered := []byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
			`","workflows":[{"content":"` + tamperedNeedle + `"}]}`,
	)
	if _, err := db.ExecContext(
		ctx,
		`UPDATE workflow_audit_evidence SET body = ? WHERE repo = ? AND workflow_audit_digest = ?`,
		tampered, repo, observedEvidence.Digest(),
	); err != nil {
		t.Fatalf("tamper evidence: %v", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.WorkflowAuditReview(ctx, repo)
		return err
	})
	if !errors.Is(err, domain.ErrWorkflowAuditEvidenceMismatch) {
		t.Fatalf("tampered review error = %v, want ErrWorkflowAuditEvidenceMismatch", err)
	}
	if strings.Contains(err.Error(), tamperedNeedle) {
		t.Fatalf("tampered evidence leaked through error: %v", err)
	}
}

func TestWorkflowAuditEvidencePruningRejectsUnauthenticatedBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}
	const repo = "freeside-ai/evidence-repo"
	newEvidence := func(marker string) domain.WorkflowAuditEvidence {
		t.Helper()
		evidence, err := domain.NewWorkflowAuditEvidence([]byte(
			`{"version":"freeside-workflow-audit/v2","repo":"` + repo +
				`","workflows":[{"content":"` + marker + `"}]}`,
		))
		if err != nil {
			t.Fatalf("evidence %s: %v", marker, err)
		}
		return evidence
	}
	approved := newEvidence("approved")
	intermediate := newEvidence("intermediate")
	latest := newEvidence("latest")
	t0 := time.Date(2026, 7, 31, 13, 0, 0, 0, time.UTC)
	audit := func(sha string, at time.Time, evidence *domain.WorkflowAuditEvidence) domain.WorkflowAudit {
		return domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: sha, AuditedAt: at,
			WorkflowAuditDigest: evidence.Digest(), Evidence: evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		}
	}
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: 123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        approved.Digest(),
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if _, err := tx.RecordWorkflowAudit(ctx, audit("approved", t0, &approved)); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		_, err := tx.RecordWorkflowAudit(ctx, audit("intermediate", t0.Add(time.Minute), &intermediate))
		return err
	}); err != nil {
		t.Fatalf("seed evidence: %v", err)
	}

	var profileBody string
	if err := db.QueryRowContext(
		ctx, `SELECT body FROM trust_profiles WHERE profile_digest = ?`, profile.ProfileDigest,
	).Scan(&profileBody); err != nil {
		t.Fatalf("read active profile body: %v", err)
	}
	tamperedProfileBody := strings.Replace(
		profileBody, string(approved.Digest()), string(intermediate.Digest()), 1,
	)
	if tamperedProfileBody == profileBody {
		t.Fatal("profile tamper fixture did not change the body")
	}
	if _, err := db.ExecContext(
		ctx, `UPDATE trust_profiles SET body = ? WHERE profile_digest = ?`,
		tamperedProfileBody, profile.ProfileDigest,
	); err != nil {
		t.Fatalf("tamper active profile body: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, audit("latest", t0.Add(2*time.Minute), &latest))
		return err
	}); err != nil {
		t.Fatalf("record audit over tampered active profile: %v", err)
	}
	activationTampered := newEvidence("activation-tampered-latest")
	if _, err := db.ExecContext(
		ctx, `UPDATE trust_profiles SET body = ? WHERE profile_digest = ?`,
		profileBody, profile.ProfileDigest,
	); err != nil {
		t.Fatalf("restore active profile body: %v", err)
	}
	if _, err := db.ExecContext(
		ctx,
		`UPDATE trust_profile_activations SET workflow_audit_digest = ?
		 WHERE id = (SELECT max(id) FROM trust_profile_activations WHERE repo = ?)`,
		intermediate.Digest(), repo,
	); err != nil {
		t.Fatalf("tamper activation binding: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordWorkflowAudit(
			ctx, audit("activation-tampered-latest", t0.Add(3*time.Minute), &activationTampered),
		)
		return err
	}); err != nil {
		t.Fatalf("record audit over tampered activation: %v", err)
	}
	for _, tt := range []struct {
		name   string
		digest domain.Digest
		want   int
	}{
		{"approved", approved.Digest(), 1},
		{"intermediate", intermediate.Digest(), 1},
		{"latest", latest.Digest(), 1},
		{"activation-tampered latest", activationTampered.Digest(), 1},
	} {
		var count int
		if err := db.QueryRowContext(
			ctx,
			`SELECT count(*) FROM workflow_audit_evidence
			 WHERE repo = ? AND workflow_audit_digest = ?`,
			repo, tt.digest,
		).Scan(&count); err != nil {
			t.Fatalf("count %s evidence: %v", tt.name, err)
		}
		if count != tt.want {
			t.Fatalf("%s evidence count = %d, want %d", tt.name, count, tt.want)
		}
	}

	if _, err := db.ExecContext(
		ctx,
		`UPDATE workflow_audits SET workflow_audit_digest = ?
		 WHERE repo = ? AND audited_commit_sha = ?`,
		intermediate.Digest(), repo, "activation-tampered-latest",
	); err != nil {
		t.Fatalf("tamper latest audit binding: %v", err)
	}
	err = s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.pruneWorkflowAuditEvidence(ctx, repo, approved.Digest())
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("prune over tampered latest audit error = %v, want errRowInconsistent", err)
	}
	var retained int
	if err := db.QueryRowContext(
		ctx, `SELECT count(*) FROM workflow_audit_evidence WHERE repo = ?`, repo,
	).Scan(&retained); err != nil {
		t.Fatalf("count evidence after rejected prune: %v", err)
	}
	if retained != 4 {
		t.Fatalf("evidence after rejected prune = %d, want all 4 bodies retained", retained)
	}
	if _, err := db.ExecContext(
		ctx,
		`UPDATE workflow_audits SET workflow_audit_digest = ?
		 WHERE repo = ? AND audited_commit_sha = ?`,
		activationTampered.Digest(), repo, "activation-tampered-latest",
	); err != nil {
		t.Fatalf("restore latest audit binding: %v", err)
	}
	if _, err := db.ExecContext(
		ctx,
		`UPDATE workflow_audits SET workflow_audit_digest = ?
		 WHERE repo = ? AND audited_commit_sha = ?`,
		intermediate.Digest(), repo, "approved",
	); err != nil {
		t.Fatalf("tamper approved audit binding: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.DeleteWorkflowAuditEvidence(ctx, repo)
	}); err != nil {
		t.Fatalf("delete evidence before reactivation: %v", err)
	}
	err = s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.ActivateTrustProfile(ctx, repo, profile.ProfileDigest, t0.Add(4*time.Minute))
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("activate over tampered audit error = %v, want errRowInconsistent", err)
	}
}

func TestLatestTrustProfileSurvivesStaleHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		staleV2ProfileDigest, "freeside-ai/candidate-repo",
		formatTime(time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)), staleV2ProfileBody); err != nil {
		t.Fatalf("insert v2 row: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profile_activations
		 (repo, profile_digest, workflow_audit_digest, activated_at)
		 VALUES (?, ?, ?, ?)`,
		"freeside-ai/candidate-repo", staleV2ProfileDigest, "sha256:workflow-audit",
		formatTime(time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC))); err != nil {
		t.Fatalf("activate v2 row: %v", err)
	}
	freshEvidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"freeside-ai/candidate-repo","workflows":[]}`,
	))
	if err != nil {
		t.Fatalf("fresh evidence: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, domain.WorkflowAudit{
			Repo: "freeside-ai/candidate-repo", AuditedCommitSHA: "fresh-sha",
			AuditedAt:           time.Date(2026, 7, 21, 12, 30, 0, 0, time.UTC),
			WorkflowAuditDigest: freshEvidence.Digest(),
			Evidence:            &freshEvidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		})
		return err
	}); err != nil {
		t.Fatalf("record fresh audit over stale active profile: %v", err)
	}

	var inspections []CurrentTrustProfileInspection
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		inspections, err = tx.InspectLatestTrustProfiles(ctx)
		return err
	}); err != nil {
		t.Fatalf("inspect stale current profile: %v", err)
	}
	if len(inspections) != 1 || inspections[0].Repo != "freeside-ai/candidate-repo" ||
		!errors.Is(inspections[0].ReconstructionError, domain.ErrNonPositive) {
		t.Fatalf("stale current profile inspection = %#v", inspections)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.LatestTrustProfile(ctx, "freeside-ai/candidate-repo")
		return err
	})
	if !errors.Is(err, domain.ErrNonPositive) || !errors.Is(err, ErrTrustProfileUnreadable) {
		t.Fatalf("latest over only a stale row error = %v, want ErrNonPositive and ErrTrustProfileUnreadable", err)
	}

	reapproved, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/candidate-repo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatalf("re-approved profile: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordTrustProfile(ctx, reapproved, time.Date(2026, 7, 21, 13, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("record re-approved profile: %v", err)
	}

	var current domain.AutomationTrustProfile
	if err := s.Read(ctx, func(tx *ReadTx) error {
		p, err := tx.LatestTrustProfile(ctx, "freeside-ai/candidate-repo")
		current = p
		return err
	}); err != nil {
		t.Fatalf("latest after re-approval: %v", err)
	}
	if current.ProfileDigest != reapproved.ProfileDigest {
		t.Fatalf("latest profile digest = %q, want re-approved %q", current.ProfileDigest, reapproved.ProfileDigest)
	}
	inspections = nil
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		inspections, err = tx.InspectLatestTrustProfiles(ctx)
		return err
	}); err != nil {
		t.Fatalf("inspect current profiles after re-approval: %v", err)
	}
	if len(inspections) != 1 || inspections[0].ReconstructionError != nil ||
		inspections[0].Profile.ProfileDigest != reapproved.ProfileDigest {
		t.Fatalf("current profile inspection after re-approval = %#v", inspections)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable foreign keys for orphan simulation: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`DELETE FROM trust_profiles WHERE profile_digest = ?`, reapproved.ProfileDigest,
	); err != nil {
		t.Fatalf("orphan current activation: %v", err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatalf("restore foreign keys after orphan simulation: %v", err)
	}
	inspections = nil
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		inspections, err = tx.InspectLatestTrustProfiles(ctx)
		return err
	}); err != nil {
		t.Fatalf("inspect orphaned current activation: %v", err)
	}
	if len(inspections) != 1 || inspections[0].Repo != reapproved.Repo ||
		!errors.Is(inspections[0].ReconstructionError, errRowInconsistent) {
		t.Fatalf("orphaned current activation inspection = %#v", inspections)
	}

	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListTrustProfiles(ctx, "freeside-ai/candidate-repo")
		return err
	})
	if !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("history list after re-approval error = %v, want ErrNonPositive", err)
	}
}

func TestActivateTrustProfileRefusesAStaleRowOrAnotherRepositorysDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}
	const repo = "freeside-ai/candidate-repo"
	const otherRepo = "freeside-ai/other-repo"
	recordedAt := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		staleV2ProfileDigest, repo, formatTime(recordedAt), staleV2ProfileBody); err != nil {
		t.Fatalf("insert v2 row: %v", err)
	}
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       repo,
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordInactiveTrustProfile(ctx, profile, recordedAt)
	}); err != nil {
		t.Fatalf("record inactive profile: %v", err)
	}

	err = s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.ActivateTrustProfile(ctx, repo, domain.Digest(staleV2ProfileDigest), recordedAt.Add(time.Minute))
	})
	if !errors.Is(err, ErrTrustProfileUnreadable) {
		t.Fatalf("activate stale row error = %v, want ErrTrustProfileUnreadable", err)
	}
	err = s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.ActivateTrustProfile(ctx, otherRepo, profile.ProfileDigest, recordedAt.Add(time.Minute))
	})
	if err == nil {
		t.Fatal("activating one repository's digest for another repository succeeded")
	}
	var activations int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM trust_profile_activations`).Scan(&activations); err != nil {
		t.Fatalf("count activations: %v", err)
	}
	if activations != 0 {
		t.Fatalf("activations = %d, want none from a refused activation", activations)
	}
}

func TestPullRequestChecksAnswersWithoutReadingTheProfileBody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	const repo = "freeside-ai/checks-repo"
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"` + repo + `","workflows":[]}`,
	))
	if err != nil {
		t.Fatalf("evidence: %v", err)
	}
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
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
	})
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	t0 := time.Date(2026, 7, 31, 13, 0, 0, 0, time.UTC)
	checks := true
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if _, err := tx.RecordWorkflowAudit(ctx, domain.WorkflowAudit{
			Repo: repo, AuditedCommitSHA: "cafebabe", AuditedAt: t0,
			WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly, PullRequestChecks: &checks,
		}); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profile, t0)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE trust_profiles SET body = ? WHERE profile_digest = ?`, `{}`, profile.ProfileDigest,
	); err != nil {
		t.Fatalf("make the profile body unreadable: %v", err)
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		if _, err := tx.GetTrustProfile(ctx, profile.ProfileDigest); !errors.Is(err, ErrTrustProfileUnreadable) {
			t.Fatalf("GetTrustProfile = %v, want ErrTrustProfileUnreadable", err)
		}
		got, err := tx.PullRequestChecks(ctx, repo, profile.ProfileDigest)
		if err != nil || got == nil || !*got {
			t.Fatalf("PullRequestChecks over an unreadable profile body = %v, %v; want true", got, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestRequireReviewConfigurationApprovedRefusesAnUnreadableCurrentProfileAndPassesQueryFaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}
	at := formatTime(time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC))
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		staleV2ProfileDigest, "freeside-ai/candidate-repo", at, staleV2ProfileBody); err != nil {
		t.Fatalf("insert v2 row: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profile_activations
		 (repo, profile_digest, workflow_audit_digest, activated_at)
		 VALUES (?, ?, ?, ?)`,
		"freeside-ai/candidate-repo", staleV2ProfileDigest, "sha256:workflow-audit", at); err != nil {
		t.Fatalf("activate v2 row: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		return tx.RequireReviewConfigurationApproved(ctx, "sha256:review-config")
	})
	if !errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("unreadable current profile error = %v, want ErrReviewConfigurationUnapproved", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return tx.RequireReviewConfigurationApproved(canceled, "sha256:review-config")
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("query fault error = %v, want context.Canceled and not a configuration refusal", err)
	}
}
