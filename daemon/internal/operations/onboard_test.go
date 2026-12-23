package operations_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func recipeAtAnyCommit(context.Context, string) ([]byte, error) {
	return []byte(`{"commands":[["npm","test"]],"capture":"none"}`), nil
}

type bindingWrites struct {
	calls  int
	before func() error
}

func (w *bindingWrites) append(
	ctx context.Context, tx *store.WriteTx, project domain.ProjectID,
	section domain.ProjectSettingsSection, value json.RawMessage,
) error {
	if section == domain.ProjectSectionRecipeBinding {
		w.calls++
		if w.before != nil {
			if err := w.before(); err != nil {
				return err
			}
		}
	}
	return appendProjectSetting(ctx, tx, project, section, value)
}

type authorityStub struct{ authority publish.InstallationAuthority }

func (a authorityStub) InstallationAuthority(
	context.Context, int64,
) (publish.InstallationAuthority, error) {
	return a.authority, nil
}

type workflowAuditorStub struct {
	audit domain.WorkflowAudit
}

func (a workflowAuditorStub) Audit(
	context.Context,
	string,
	string,
) (domain.WorkflowAudit, error) {
	return a.audit, nil
}

type pendingGateStub bool

func (g pendingGateStub) AllowsRepository(int64, int64, int64) bool {
	return bool(g)
}

func (g pendingGateStub) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	if envelope.InstallationID == 0 {
		return 22, bool(g)
	}
	return envelope.InstallationID, bool(g)
}

type pendingGateSequence struct {
	results []bool
}

func (*pendingGateSequence) AllowsRepository(int64, int64, int64) bool {
	return true
}

func (g *pendingGateSequence) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	result := g.results[0]
	g.results = g.results[1:]
	installationID := envelope.InstallationID
	if installationID == 0 {
		installationID = 22
	}
	return installationID, result
}

type mutableInstallationGate struct {
	allowed bool
}

func (g *mutableInstallationGate) AllowsRepository(int64, int64, int64) bool {
	return g.allowed
}

func (g *mutableInstallationGate) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	return envelope.InstallationID, g.allowed
}

func TestOnboardRoundTripsPlanPreferredIntoActivatedProfile(t *testing.T) {
	ctx := t.Context()
	f := newNoImageFixture(t)
	st, onboard, req := f.st, f.onboard, f.req
	singleCommitReview, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("single-commit review pass: %v", err)
	}
	req.Policy.CommitPlan = domain.CommitPlanPlanPreferred
	preferredReview, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("plan-preferred review pass: %v", err)
	}
	if preferredReview.Status != "review_required" ||
		preferredReview.Profile.CommitPlan != domain.CommitPlanPlanPreferred {
		t.Fatalf("plan-preferred review = %+v", preferredReview)
	}
	if preferredReview.ApprovalDigest == singleCommitReview.ApprovalDigest {
		t.Fatal("plan-preferred review reused the single-commit approval digest")
	}
	req.Policy.CandidateAutomationChanges = domain.AutomationChangesAdvisory
	advisoryReview, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("advisory review pass: %v", err)
	}
	if advisoryReview.Profile.CandidateAutomationChanges != domain.AutomationChangesAdvisory ||
		advisoryReview.ApprovalDigest == preferredReview.ApprovalDigest {
		t.Fatalf("advisory review = %+v, want its own approval digest", advisoryReview)
	}
	req.Policy.CandidateAutomationChanges = domain.AutomationChangesBlocked
	req.ApprovalDigest = preferredReview.ApprovalDigest
	complete, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("plan-preferred approval pass: %v", err)
	}
	if complete.Status != "complete" || complete.Profile.CommitPlan != domain.CommitPlanPlanPreferred {
		t.Fatalf("plan-preferred completion = %+v", complete)
	}
	var active domain.AutomationTrustProfile
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		active, readErr = tx.LatestTrustProfile(ctx, req.Repository)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	if active.CommitPlan != domain.CommitPlanPlanPreferred ||
		active.ProfileDigest != preferredReview.Profile.ProfileDigest {
		t.Fatalf("active profile = %+v, want plan-preferred review profile", active)
	}
}

func TestOnboardProposesAuditedIssueCommentWorkflows(t *testing.T) {
	for name, listed := range map[string][]domain.IssueCommentWorkflow{
		"one workflow": {{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"}},
		"none":         nil,
	} {
		t.Run(name, func(t *testing.T) { onboardProposesIssueCommentWorkflows(t, listed) })
	}
}

func onboardProposesIssueCommentWorkflows(t *testing.T, listed []domain.IssueCommentWorkflow) {
	t.Helper()
	ctx := t.Context()
	f := newNoImageFixture(t)
	f.audit.IssueCommentWorkflows = listed
	f.onboard.Auditor = workflowAuditorStub{audit: f.audit}
	st, onboard, req := f.st, f.onboard, f.req
	review, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("review pass: %v", err)
	}
	if !review.Profile.AllowIssueCommentWorkflows || !reflect.DeepEqual(review.Profile.IssueCommentWorkflows, listed) {
		t.Fatalf("proposed profile issue_comment = %t %+v, want true %+v",
			review.Profile.AllowIssueCommentWorkflows, review.Profile.IssueCommentWorkflows, listed)
	}
	body, err := json.Marshal(review)
	if err != nil {
		t.Fatal(err)
	}
	if listed != nil && !strings.Contains(string(body), `"issue_comment_workflows":[{"path":".github/workflows/triage.yml"`) {
		t.Fatalf("review JSON does not show the audited set under profile.issue_comment_workflows: %s", body)
	}

	req.ApprovalDigest = review.ApprovalDigest
	complete, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("approval pass: %v", err)
	}
	if complete.Status != "complete" {
		t.Fatalf("approval pass status = %q", complete.Status)
	}
	var active domain.AutomationTrustProfile
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		active, readErr = tx.LatestTrustProfile(ctx, req.Repository)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	if active.ProfileDigest != review.Profile.ProfileDigest ||
		domain.EvaluateIssueCommentWorkflowDrift(active, listed) != nil {
		t.Fatalf("active profile = %+v, want the reviewed profile accepting %+v", active, listed)
	}
}

func TestOnboardProposesAuditedIssueWorkflows(t *testing.T) {
	for name, listed := range map[string][]domain.IssueCommentWorkflow{
		"one workflow": {{Path: ".github/workflows/label.yml", Digest: "sha256:label-closure"}},
		"none":         nil,
	} {
		t.Run(name, func(t *testing.T) { onboardProposesIssueWorkflows(t, listed) })
	}
}

func onboardProposesIssueWorkflows(t *testing.T, listed []domain.IssueCommentWorkflow) {
	t.Helper()
	ctx := t.Context()
	f := newNoImageFixture(t)
	f.audit.IssueWorkflows = listed
	f.onboard.Auditor = workflowAuditorStub{audit: f.audit}
	st, onboard, req := f.st, f.onboard, f.req
	review, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("review pass: %v", err)
	}
	if !review.Profile.AllowIssueWorkflows || !reflect.DeepEqual(review.Profile.IssueWorkflows, listed) {
		t.Fatalf("proposed profile issues = %t %+v, want true %+v",
			review.Profile.AllowIssueWorkflows, review.Profile.IssueWorkflows, listed)
	}
	body, err := json.Marshal(review)
	if err != nil {
		t.Fatal(err)
	}
	if listed != nil && !strings.Contains(string(body), `"issue_workflows":[{"path":".github/workflows/label.yml"`) {
		t.Fatalf("review JSON does not show the audited set under profile.issue_workflows: %s", body)
	}

	req.ApprovalDigest = review.ApprovalDigest
	complete, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatalf("approval pass: %v", err)
	}
	if complete.Status != "complete" {
		t.Fatalf("approval pass status = %q", complete.Status)
	}
	var active domain.AutomationTrustProfile
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		active, readErr = tx.LatestTrustProfile(ctx, req.Repository)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	if active.ProfileDigest != review.Profile.ProfileDigest ||
		domain.EvaluateIssueWorkflowDrift(active, listed) != nil {
		t.Fatalf("active profile = %+v, want the reviewed profile accepting %+v", active, listed)
	}
}

func TestOnboardReRunAdmitsExternalReviewers(t *testing.T) {
	ctx := t.Context()
	f := newNoImageFixture(t)
	st, onboard, req := f.st, f.onboard, f.req
	approve := func(t *testing.T) operations.OnboardResult {
		t.Helper()
		req.ApprovalDigest = ""
		review, err := onboard.Run(ctx, req)
		if err != nil {
			t.Fatalf("review pass: %v", err)
		}
		req.ApprovalDigest = review.ApprovalDigest
		complete, err := onboard.Run(ctx, req)
		if err != nil {
			t.Fatalf("approval pass: %v", err)
		}
		if complete.Status != "complete" {
			t.Fatalf("completion = %+v", complete)
		}
		return complete
	}
	first := approve(t)
	if first.Profile.ExternalReviewers != nil {
		t.Fatalf("profile without the choice carries reviewers %v", first.Profile.ExternalReviewers)
	}

	reviewer := domain.ExternalReviewer{
		Forge: domain.ExternalReviewForgeGitHub, AccountID: 41, Login: "codex[bot]",
		Authority: domain.ExternalReviewDriveRound,
	}
	req.Policy.ExternalReviewers = []domain.ExternalReviewer{reviewer}
	if _, err := onboard.Run(ctx, req); err == nil {
		t.Fatal("the earlier approval digest admitted a new external reviewer")
	}
	second := approve(t)
	if second.ApprovalDigest == first.ApprovalDigest {
		t.Fatal("adding an external reviewer reused the earlier approval digest")
	}
	if !slices.Equal(second.Profile.ExternalReviewers, []domain.ExternalReviewer{reviewer}) {
		t.Fatalf("reviewed profile reviewers = %v, want %v", second.Profile.ExternalReviewers, reviewer)
	}
	body, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"external_reviewers":[{"forge":"github","account_id":41,"login":"codex[bot]","authority":"drive_round"}]`) {
		t.Fatalf("review output omits the allowlist: %s", body)
	}
	var active domain.AutomationTrustProfile
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		active, readErr = tx.LatestTrustProfile(ctx, req.Repository)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	if active.ProfileDigest != second.Profile.ProfileDigest {
		t.Fatalf("active profile = %s, want the re-approved %s", active.ProfileDigest, second.Profile.ProfileDigest)
	}
	if _, ok := active.ExternalReviewAuthorityFor(reviewer.Forge, reviewer.AccountID, reviewer.Login); !ok {
		t.Fatal("active profile does not admit the approved reviewer")
	}
}

func TestOnboardReRunBindsProtectedPaths(t *testing.T) {
	ctx := t.Context()
	f := newNoImageFixture(t)
	st, onboard, req := f.st, f.onboard, f.req
	review := func(t *testing.T) operations.OnboardResult {
		t.Helper()
		req.ApprovalDigest = ""
		result, err := onboard.Run(ctx, req)
		if err != nil {
			t.Fatalf("review pass: %v", err)
		}
		return result
	}
	approve := func(t *testing.T, reviewed operations.OnboardResult) operations.OnboardResult {
		t.Helper()
		req.ApprovalDigest = reviewed.ApprovalDigest
		complete, err := onboard.Run(ctx, req)
		if err != nil {
			t.Fatalf("approval pass: %v", err)
		}
		if complete.Status != "complete" {
			t.Fatalf("completion = %+v", complete)
		}
		return complete
	}
	first := approve(t, review(t))
	if !reflect.DeepEqual(first.Profile.ProtectedPaths, domain.ProtectedPathConfig{}) {
		t.Fatalf("profile without the choice widens protected paths: %+v", first.Profile.ProtectedPaths)
	}

	protected := domain.ProtectedPathConfig{
		ExtraVerificationControlPatterns: []string{".freeside/**", "scripts/check.sh"},
		ExtraMaterialityRulesPatterns:    []string{"docs/plan.md"},
	}
	req.Policy.ProtectedPaths = protected
	req.ApprovalDigest = first.ApprovalDigest
	if _, err := onboard.Run(ctx, req); err == nil ||
		!strings.Contains(err.Error(), "does not match proposed review") {
		t.Fatalf("earlier approval digest with a protected-path widening: err = %v, want a digest mismatch", err)
	}
	reviewed := review(t)
	if reviewed.ApprovalDigest == first.ApprovalDigest {
		t.Fatal("adding protected paths reused the earlier approval digest")
	}
	body, err := json.Marshal(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	var shown struct {
		Profile struct {
			ProtectedPaths domain.ProtectedPathConfig `json:"protected_paths"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(body, &shown); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shown.Profile.ProtectedPaths, protected) {
		t.Fatalf("review output profile.protected_paths = %+v, want %+v", shown.Profile.ProtectedPaths, protected)
	}
	second := approve(t, reviewed)
	if second.ApprovalDigest != reviewed.ApprovalDigest {
		t.Fatalf("approval digest = %s, want the reviewed %s", second.ApprovalDigest, reviewed.ApprovalDigest)
	}
	var active domain.AutomationTrustProfile
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		active, readErr = tx.LatestTrustProfile(ctx, req.Repository)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(active.ProtectedPaths, protected) {
		t.Fatalf("active profile protected paths = %+v, want %+v", active.ProtectedPaths, protected)
	}
}

func TestOnboardPromotesPendingInstallationOnlyAfterApproval(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t, t.TempDir()+"/freeside.db", store.Options{})
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"example/repo","workflows":[]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	auditedAt := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	audit := domain.WorkflowAudit{
		Repo: "example/repo", AuditedCommitSHA: "0123456789012345678901234567890123456789",
		AuditedAt: auditedAt, WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, audit)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	installationID := int64(22)
	unassignedInstallationID := int64(0)
	documents := &documentStoreStub{document: publish.InstallationAuthorityDocument{
		Version: 1,
		Registrations: []publish.InstallationAuthorityEntry{{
			RegistrationID: 11, ActiveEpoch: 3, DurableIntentRevision: 7,
			TrustedOwners:        []publish.TrustedOwnerRecord{},
			TrustedInstallations: []publish.TrustedInstallationRecord{},
			Pending: &publish.PendingEnvelopeRecord{
				ActiveEpoch: 3, DurableIntentRevision: 7,
				ExpectedAccount: "example", ExpectedAccountID: 33,
				InstallationID:       &unassignedInstallationID,
				CurrentRepositoryIDs: []int64{}, ExpectedRepositoryIDs: []int64{44},
				RequiredRepositoryMode: "selected", ExpiresAt: auditedAt.Add(time.Hour),
			},
		}},
	}}
	onboard := operations.Onboard{
		Store: st, Bindings: appendProjectSetting, Documents: documents,
		Auditor: workflowAuditorStub{audit: audit},
		Now:     func() time.Time { return auditedAt }, Gate: pendingGateStub(true),
		Recipe: recipeAtAnyCommit,
		Authority: authorityStub{publish.InstallationAuthority{
			ActiveEpoch: 3, DurableIntentRevision: 7,
			Pending: &publish.PendingInstallationEnvelope{
				ActiveEpoch: 3, DurableIntentRevision: 7, RegistrationID: 11,
				ExpectedAccount: "example", ExpectedAccountID: 33,
				InstallationID: 0, CurrentRepositoryIDs: []int64{},
				ExpectedRepositoryIDs:  []int64{44},
				RequiredRepositoryMode: "selected", ExpiresAt: auditedAt.Add(time.Hour),
			},
		}},
	}
	req := operations.OnboardRequest{
		Repository: "example/repo", RepositoryID: 44, RegistrationID: 11,
		BaseRef: "main",
		Policy: operations.OnboardPolicy{
			PRExecution: domain.PRExecutionAuditedSameRepo,
			CommitPlan:  domain.CommitPlanSingleCommit, MessageRuleset: domain.MessageRulesetGitHub1,
			ReviewMode: domain.ReviewFreesideInvoked, ReviewConfig: "sha256:review",
			CandidateAutomationChanges: domain.AutomationChangesBlocked,
		},
		NoImage: &operations.NoImageRequest{ProjectID: noImageProject, AllowedPaths: []string{"src/**"}},
	}
	review, err := onboard.Run(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if documents.document.Registrations[0].Pending == nil ||
		len(documents.document.Registrations[0].TrustedInstallations) != 0 {
		t.Fatal("review pass promoted the non-authorizing pending installation")
	}
	req.ApprovalDigest = review.ApprovalDigest
	onboard.Authority = authorityStub{publish.InstallationAuthority{
		ActiveEpoch: 3, DurableIntentRevision: 8,
		Pending: &publish.PendingInstallationEnvelope{
			ActiveEpoch: 3, DurableIntentRevision: 8, RegistrationID: 11,
			ExpectedAccount: "example", ExpectedAccountID: 33,
			InstallationID: 0, CurrentRepositoryIDs: []int64{},
			ExpectedRepositoryIDs:  []int64{44},
			RequiredRepositoryMode: "selected", ExpiresAt: auditedAt.Add(time.Hour),
		},
	}}
	if _, err := onboard.Run(ctx, req); err == nil {
		t.Fatal("onboard accepted approval for a replacement pending revision")
	}
	onboard.Gate = &pendingGateSequence{results: []bool{true, false}}
	onboard.Authority = documents
	if _, err := onboard.Run(ctx, req); err == nil {
		t.Fatal("onboard accepted readiness that changed before promotion")
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.LatestTrustProfile(ctx, req.Repository)
		return err
	}); err == nil {
		t.Fatal("failed pending promotion left an active trust profile")
	}
	onboard.Gate = pendingGateStub(true)
	if _, err := onboard.Run(ctx, req); err != nil {
		t.Fatal(err)
	}
	entry := documents.document.Registrations[0]
	if entry.Pending != nil || len(entry.TrustedInstallations) != 1 ||
		entry.TrustedInstallations[0].InstallationID != installationID {
		t.Fatalf("approved authority = %+v", entry)
	}
}

type carryFixture struct {
	st        *store.Store
	dbPath    string
	writes    *bindingWrites
	gate      *mutableInstallationGate
	authority *authorityStub
	onboard   operations.Onboard
	req       operations.OnboardRequest
	audit     domain.WorkflowAudit
}

const (
	carryCommitA = "0123456789012345678901234567890123456789"
	carryCommitB = "2223456789012345678901234567890123456789"
)

func (f *carryFixture) activations(t *testing.T) int {
	t.Helper()
	raw, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var count int
	if err := raw.QueryRowContext(t.Context(),
		`SELECT count(*) FROM trust_profile_activations WHERE repo = ?`, f.req.Repository,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *carryFixture) activeDigest(t *testing.T) domain.Digest {
	t.Helper()
	var active domain.AutomationTrustProfile
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		active, err = tx.LatestTrustProfile(t.Context(), f.req.Repository)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return active.ProfileDigest
}

func TestOnboardCarryRechecksTheTrustedInstallation(t *testing.T) {
	f := newApprovedFixture(t)
	f.gate.allowed = false
	before := f.activations(t)
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil ||
		!strings.Contains(err.Error(), "trusted installation changed before profile activation") {
		t.Fatalf("carry with a revoked grant: err = %v", err)
	}
	if got := f.activations(t); got != before {
		t.Fatalf("activation rows = %d, want %d", got, before)
	}
}

func TestOnboardRefusedApprovalLeavesTheIntentPending(t *testing.T) {
	f := newPendingFixture(t)
	audit := f.onboard.Auditor.(workflowAuditorStub).audit
	audit.AuditedCommitSHA, audit.OIDCAvailable = carryCommitB, true
	f.onboard.Auditor = workflowAuditorStub{audit: audit}
	_, err := f.onboard.Run(t.Context(), f.req)
	var changed *operations.AuthorityChangedError
	if !errors.As(err, &changed) || len(changed.Changes) == 0 {
		t.Fatalf("approval at a tip with a changed audit: err = %v", err)
	}
	if f.trusted() || f.writes.calls != 0 || f.activeProfile(t) {
		t.Fatalf("refused approval: trusted %t, settings writes %d, active profile %t",
			f.trusted(), f.writes.calls, f.activeProfile(t))
	}
}

func (s *documentStoreStub) InstallationAuthority(
	_ context.Context, registrationID int64,
) (publish.InstallationAuthority, error) {
	for _, entry := range s.document.Registrations {
		if entry.RegistrationID != registrationID {
			continue
		}
		authority := publish.InstallationAuthority{
			ActiveEpoch: entry.ActiveEpoch, DurableIntentRevision: entry.DurableIntentRevision,
		}
		for _, binding := range entry.TrustedInstallations {
			authority.TrustedInstallations = append(authority.TrustedInstallations,
				publish.TrustedInstallation{
					RegistrationID: registrationID, InstallationID: binding.InstallationID,
					Account: binding.Account, AccountID: binding.AccountID,
					RepositoryIDs: slices.Clone(binding.RepositoryIDs),
				})
		}
		if pending := entry.Pending; pending != nil {
			authority.Pending = &publish.PendingInstallationEnvelope{
				ActiveEpoch: pending.ActiveEpoch, DurableIntentRevision: pending.DurableIntentRevision,
				RegistrationID: registrationID, ExpectedAccount: pending.ExpectedAccount,
				ExpectedAccountID: pending.ExpectedAccountID, InstallationID: *pending.InstallationID,
				CurrentRepositoryIDs:   slices.Clone(pending.CurrentRepositoryIDs),
				ExpectedRepositoryIDs:  slices.Clone(pending.ExpectedRepositoryIDs),
				RequiredRepositoryMode: pending.RequiredRepositoryMode, ExpiresAt: pending.ExpiresAt,
			}
		}
		return authority, nil
	}
	return publish.InstallationAuthority{}, fmt.Errorf("registration %d is not in the document", registrationID)
}

type coverageGate struct {
	covered func() bool
	reads   int
}

func (g *coverageGate) AllowsRepository(int64, int64, int64) bool {
	g.reads++
	return g.covered()
}

func (*coverageGate) PendingReady(envelope publish.PendingInstallationEnvelope) (int64, bool) {
	if envelope.InstallationID == 0 {
		return 22, true
	}
	return envelope.InstallationID, true
}

type hookedAuditor struct {
	audit  domain.WorkflowAudit
	during func()
}

func (a hookedAuditor) Audit(context.Context, string, string) (domain.WorkflowAudit, error) {
	if a.during != nil {
		a.during()
	}
	return a.audit, nil
}

type pendingFixture struct {
	st        *store.Store
	documents *documentStoreStub
	writes    *bindingWrites
	now       time.Time
	expiresAt time.Time
	onboard   operations.Onboard
	req       operations.OnboardRequest
}

func newPendingFixture(t *testing.T) *pendingFixture {
	t.Helper()
	ctx := t.Context()
	st := storetest.Open(t, t.TempDir()+"/freeside.db", store.Options{})
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"example/repo","workflows":[]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	auditedAt := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	audit := domain.WorkflowAudit{
		Repo: "example/repo", AuditedCommitSHA: "0123456789012345678901234567890123456789",
		AuditedAt: auditedAt, WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, audit)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	unassigned := int64(0)
	f := &pendingFixture{
		st: st, now: auditedAt, expiresAt: auditedAt.Add(time.Hour),
		writes: &bindingWrites{},
	}
	f.documents = &documentStoreStub{document: publish.InstallationAuthorityDocument{
		Version: 1,
		Registrations: []publish.InstallationAuthorityEntry{{
			RegistrationID: 11, ActiveEpoch: 3, DurableIntentRevision: 7,
			TrustedOwners:        []publish.TrustedOwnerRecord{},
			TrustedInstallations: []publish.TrustedInstallationRecord{},
			Pending: &publish.PendingEnvelopeRecord{
				ActiveEpoch: 3, DurableIntentRevision: 7,
				ExpectedAccount: "example", ExpectedAccountID: 33,
				InstallationID:       &unassigned,
				CurrentRepositoryIDs: []int64{}, ExpectedRepositoryIDs: []int64{44},
				RequiredRepositoryMode: "selected", ExpiresAt: f.expiresAt,
			},
		}},
	}}
	f.onboard = operations.Onboard{
		Store: st, Bindings: f.writes.append, Documents: f.documents, Authority: f.documents,
		Auditor: workflowAuditorStub{audit: audit},
		Now:     func() time.Time { return f.now }, Gate: pendingGateStub(true),
		Recipe: recipeAtAnyCommit,
	}
	f.req = operations.OnboardRequest{
		Repository: "example/repo", RepositoryID: 44, RegistrationID: 11,
		BaseRef: "main",
		Policy: operations.OnboardPolicy{
			PRExecution: domain.PRExecutionAuditedSameRepo,
			CommitPlan:  domain.CommitPlanSingleCommit, MessageRuleset: domain.MessageRulesetGitHub1,
			ReviewMode: domain.ReviewFreesideInvoked, ReviewConfig: "sha256:review",
			CandidateAutomationChanges: domain.AutomationChangesBlocked,
		},
		NoImage: &operations.NoImageRequest{ProjectID: noImageProject, AllowedPaths: []string{"src/**"}},
	}
	review, err := f.onboard.Run(ctx, f.req)
	if err != nil {
		t.Fatalf("review pass: %v", err)
	}
	if review.Installation.Pending == nil {
		t.Fatalf("review installation = %+v, want a pending intent", review.Installation)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	return f
}

func (f *pendingFixture) trusted() bool {
	entry := f.documents.document.Registrations[0]
	return entry.Pending == nil && len(entry.TrustedInstallations) == 1 &&
		entry.TrustedInstallations[0].InstallationID == 22 &&
		slices.Equal(entry.TrustedInstallations[0].RepositoryIDs, []int64{44})
}

func (f *pendingFixture) activeProfile(t *testing.T) bool {
	t.Helper()
	err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.LatestTrustProfile(t.Context(), f.req.Repository)
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func TestOnboardPromotesBeforeTheSettingsWriteSoItCanOutlastTheIntent(t *testing.T) {
	f := newPendingFixture(t)
	f.writes.before = func() error {
		if !f.trusted() {
			t.Error("the settings were written before the installation was promoted")
		}
		f.now = f.expiresAt.Add(13 * time.Minute)
		return nil
	}
	result, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatalf("approval whose settings write outlasted the intent: %v", err)
	}
	if result.Status != "complete" || f.writes.calls != 1 || !f.trusted() || !f.activeProfile(t) {
		t.Fatalf("status %q, settings writes %d, trusted %t, active %t",
			result.Status, f.writes.calls, f.trusted(), f.activeProfile(t))
	}
}

func TestOnboardWithAProfilePromotesAfterTheSettingsWrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		seedRepo  string
		writeErr  error
		wantTrust bool
	}{
		{name: "write succeeds", wantTrust: true},
		{name: "write fails", writeErr: errors.New("write failed")},
		{name: "profile under another spelling", seedRepo: "Example/Repo", writeErr: errors.New("write failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPendingFixture(t)
			ctx := t.Context()
			older := f.req
			older.ApprovalDigest = ""
			older.Policy.CommitPlan = domain.CommitPlanPlanPreferred
			previous, err := f.onboard.Run(ctx, older)
			if err != nil {
				t.Fatal(err)
			}
			if tc.seedRepo != "" {
				previous.Profile.Repo = tc.seedRepo
				if previous.Profile.ProfileDigest, err = previous.Profile.ComputeDigest(); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if err := tx.RecordInactiveTrustProfile(ctx, previous.Profile, f.now); err != nil {
					return err
				}
				return tx.ActivateTrustProfile(ctx, previous.Profile.Repo, previous.Profile.ProfileDigest, f.now)
			}); err != nil {
				t.Fatal(err)
			}
			current := f.req
			current.ApprovalDigest = ""
			review, err := f.onboard.Run(ctx, current)
			if err != nil {
				t.Fatal(err)
			}
			f.req.ApprovalDigest = review.ApprovalDigest
			f.writes.before = func() error {
				if f.trusted() {
					t.Error("a repository with a profile promoted before its settings write")
				}
				return tc.writeErr
			}
			_, err = f.onboard.Run(ctx, f.req)
			if (err == nil) != (tc.writeErr == nil) {
				t.Fatalf("approval error = %v, want write error %v", err, tc.writeErr)
			}
			if f.trusted() != tc.wantTrust {
				t.Fatalf("trusted = %t, want %t", f.trusted(), tc.wantTrust)
			}
			var active domain.AutomationTrustProfile
			if err := f.st.Read(ctx, func(tx *store.ReadTx) error {
				active, err = tx.LatestTrustProfile(ctx, previous.Profile.Repo)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want := previous.Profile.ProfileDigest
			if tc.writeErr == nil {
				want = review.Profile.ProfileDigest
			}
			if active.ProfileDigest != want {
				t.Fatalf("active profile = %s, want %s", active.ProfileDigest, want)
			}
		})
	}
}

func TestOnboardFailedSettingsWriteAfterPromotionLeavesNoActiveProfile(t *testing.T) {
	f := newPendingFixture(t)
	f.writes.before = func() error { return errors.New("write failed") }
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("approval succeeded with a failed settings write")
	}
	if !f.trusted() {
		t.Fatalf("promotion did not survive the failed settings write: %+v", f.documents.document.Registrations[0])
	}
	if f.activeProfile(t) {
		t.Fatal("a failed settings write left an active trust profile")
	}
}

func TestOnboardWaitsBoundedForThePromotedBindingsCoverage(t *testing.T) {
	t.Run("covered after a few passes", func(t *testing.T) {
		f := newPendingFixture(t)
		gate := &coverageGate{}
		gate.covered = func() bool { return gate.reads > 3 }
		f.onboard.Gate = gate
		f.writes.before = func() error {
			if gate.reads <= 3 {
				t.Error("the settings were written before the janitor covered the promoted binding")
			}
			return nil
		}
		synctest.Test(t, func(t *testing.T) {
			if _, err := f.onboard.Run(t.Context(), f.req); err != nil {
				t.Fatal(err)
			}
		})
		if f.writes.calls != 1 || !f.activeProfile(t) {
			t.Fatalf("settings writes %d, active %t", f.writes.calls, f.activeProfile(t))
		}
	})
	t.Run("never covered", func(t *testing.T) {
		f := newPendingFixture(t)
		f.onboard.Gate = &coverageGate{covered: func() bool { return false }}
		var err error
		synctest.Test(t, func(t *testing.T) {
			started := time.Now()
			_, err = f.onboard.Run(t.Context(), f.req)
			if waited := time.Since(started); waited < time.Minute {
				t.Errorf("gave up after %s, want the one-minute bound", waited)
			}
		})
		if err == nil || !strings.Contains(err.Error(), "did not cover repository 44") {
			t.Fatalf("error = %v, want the coverage bound", err)
		}
		if f.writes.calls != 0 || !f.trusted() || f.activeProfile(t) {
			t.Fatalf("settings writes %d, trusted %t, active %t", f.writes.calls, f.trusted(), f.activeProfile(t))
		}
	})
}

func TestOnboardNamesTheExpiredIntent(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(*pendingFixture)
	}{
		{"before the start check", func(f *pendingFixture) { f.now = f.expiresAt }},
		{"during the workflow audit", func(f *pendingFixture) {
			auditor, ok := f.onboard.Auditor.(workflowAuditorStub)
			if !ok {
				t.Fatalf("auditor = %T", f.onboard.Auditor)
			}
			f.onboard.Auditor = hookedAuditor{
				audit: auditor.audit, during: func() { f.now = f.expiresAt.Add(time.Second) },
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPendingFixture(t)
			test.setup(f)
			_, err := f.onboard.Run(t.Context(), f.req)
			var expired *operations.ExpiredIntentError
			if !errors.As(err, &expired) {
				t.Fatalf("error = %v, want ExpiredIntentError", err)
			}
			want := operations.ExpiredIntentError{
				RegistrationID: 11, DurableIntentRevision: 7, ExpectedAccount: "example",
				ExpectedRepositoryIDs: []int64{44}, ExpiresAt: f.expiresAt,
			}
			if !reflect.DeepEqual(*expired, want) {
				t.Fatalf("expired = %+v, want %+v", *expired, want)
			}
			if f.trusted() || f.writes.calls != 0 || f.activeProfile(t) {
				t.Fatalf("expired intent: trusted %t, settings writes %d, active %t",
					f.trusted(), f.writes.calls, f.activeProfile(t))
			}
		})
	}
}

func (f *carryFixture) recordedProfiles(t *testing.T) int {
	t.Helper()
	raw, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var count int
	if err := raw.QueryRowContext(t.Context(),
		`SELECT count(*) FROM trust_profiles WHERE repo = ?`, f.req.Repository,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestOnboardNoImageBindingFailureLeavesNoInactiveProfile(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.onboard.Bindings = func(
		context.Context, *store.WriteTx, domain.ProjectID, domain.ProjectSettingsSection, json.RawMessage,
	) error {
		return errors.New("binding refused")
	}
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("an approval whose recipe binding failed completed")
	}
	if got := f.recordedProfiles(t); got != 0 {
		t.Fatalf("a failed recipe binding left %d recorded profile(s)", got)
	}
	f.requireNothingWritten(t, "a failed recipe binding")
}

func TestOnboardActivationAcceptsTheSameAccountInAnotherCase(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.writes.before = func() error {
		f.trustInstallation("EXAMPLE")
		return nil
	}
	result, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || result.Status != "complete" || f.writes.calls != 1 {
		t.Fatalf("approval = %+v, %v; settings writes %d", result, err, f.writes.calls)
	}
	if got := f.activations(t); got != 1 {
		t.Fatalf("activations = %d, want 1", got)
	}
}

func TestOnboardActivationRechecksTheTrustedInstallation(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.writes.before = func() error {
		f.authority.authority.TrustedInstallations = nil
		return nil
	}
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("onboard activated trust after the installation was withdrawn during the settings write")
	}
	if got := f.activations(t); got != 0 {
		t.Fatalf("activations = %d, want 0", got)
	}
}

func TestOnboardRefusesAnImageRequestBeforeAnyWrite(t *testing.T) {
	f := newNoImageFixture(t)
	f.req.NoImage = nil
	f.onboard.Auditor = hookedAuditor{audit: f.audit, during: func() { t.Error("an image request was audited") }}
	f.onboard.Authority = failingAuthority{t: t}
	for _, digest := range []domain.Digest{"", pinnedImageApproval} {
		f.req.ApprovalDigest = digest
		if _, err := f.onboard.Run(t.Context(), f.req); !errors.Is(err, operations.ErrImageOnboardingRetired) {
			t.Fatalf("image request with digest %q = %v, want %v", digest, err, operations.ErrImageOnboardingRetired)
		}
	}
	f.requireNothingWritten(t, "an image request")
	if got := f.recordedProfiles(t); got != 0 {
		t.Fatalf("an image request recorded %d profile(s)", got)
	}
}

func TestOnboardReviewOfAnUnreadableActiveProfileShowsAChange(t *testing.T) {
	f := newApprovedFixture(t)
	raw, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	res, err := raw.ExecContext(t.Context(),
		`UPDATE trust_profiles SET body = replace(body, '"allow_oidc":false', '"allow_oidc":true') WHERE repo = ?`,
		f.req.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		t.Fatalf("tamper rows = %d, %v; want the active profile edited", n, err)
	}
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatalf("review over an unreadable active profile: %v", err)
	}
	if !slices.ContainsFunc(review.Changes, func(c operations.OnboardChange) bool {
		return strings.Contains(c.Reason, "unreadable")
	}) {
		t.Fatalf("changes = %+v, want one naming the unreadable active profile", review.Changes)
	}
}

func TestOnboardReviewChangesLeaveOutTheProfileDigest(t *testing.T) {
	f := newApprovedFixture(t)
	f.req.Policy.ReviewConfig = "sha256:review-revised"
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, change := range review.Changes {
		fields = append(fields, change.Field)
	}
	if slices.Contains(fields, "profile_digest") || !slices.Contains(fields, "review") {
		t.Fatalf("changed fields = %v, want review and no profile_digest", fields)
	}
}

func TestOnboardCountsAProfileThatNoLongerReconstructsAsProfiled(t *testing.T) {
	f := newPendingFixture(t)
	ctx := t.Context()
	older := f.req
	older.ApprovalDigest = ""
	previous, err := f.onboard.Run(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	other := previous.Profile
	other.Repo, other.RepositoryID = "other/repo", 99
	if other.ProfileDigest, err = other.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	if err := f.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, other, f.now); err != nil {
			return err
		}
		return tx.ActivateTrustProfile(ctx, other.Repo, other.ProfileDigest, f.now)
	}); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/damaged.db"
	if err := f.st.Checkpoint(ctx, path); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE trust_profiles SET body = '{}' WHERE repo = ?`, other.Repo); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	damaged := storetest.Open(t, path, store.Options{})
	f.st, f.onboard.Store = damaged, damaged
	review, err := f.onboard.Run(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.writes.before = func() error {
		if f.trusted() {
			t.Error("promoted before the settings write while a stored profile no longer reconstructs")
		}
		return nil
	}
	if _, err := f.onboard.Run(ctx, f.req); err != nil {
		t.Fatal(err)
	}
	if !f.trusted() || f.writes.calls != 1 {
		t.Fatalf("trusted %t, settings writes %d; want promoted after one settings write", f.trusted(), f.writes.calls)
	}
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
			f := newNoImageFixture(t)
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
