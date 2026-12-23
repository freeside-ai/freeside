package operations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const noImageProject = domain.ProjectID("project-no-image")

const pinnedImageApproval = domain.Digest("sha256:8c6441b412b14bfcd830bcf096d74c30f82f13bbded0ff4227f057c4a5e26898")

var noImageSetAt = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

func newNoImageFixture(t *testing.T) *carryFixture {
	t.Helper()
	dbPath := t.TempDir() + "/freeside.db"
	st := storetest.Open(t, dbPath, store.Options{})
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/v2","repo":"example/repo","workflows":[]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	f := &carryFixture{
		st: st, dbPath: dbPath, writes: &bindingWrites{},
		gate: &mutableInstallationGate{allowed: true}, authority: &authorityStub{},
		audit: domain.WorkflowAudit{
			Repo: "example/repo", AuditedCommitSHA: carryCommitA,
			AuditedAt:           noImageSetAt,
			WorkflowAuditDigest: evidence.Digest(), Evidence: &evidence,
			EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		},
	}
	f.trustInstallation("example")
	f.onboard = operations.Onboard{
		Store: st, Bindings: f.writes.append, Auditor: workflowAuditorStub{audit: f.audit},
		Authority: f.authority, Gate: f.gate, Recipe: recipeAtAnyCommit,
		Now: func() time.Time { return noImageSetAt },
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
		NoImage: &operations.NoImageRequest{
			ProjectID: noImageProject, AllowedPaths: []string{"src/**"},
		},
	}
	return f
}

func newApprovedFixture(t *testing.T) *carryFixture {
	t.Helper()
	f := newNoImageFixture(t)
	f.approveNoImage(t)
	f.moveTip(carryCommitB)
	return f
}

func (f *carryFixture) trustInstallation(account string) {
	f.authority.authority = publish.InstallationAuthority{
		TrustedInstallations: []publish.TrustedInstallation{{
			RegistrationID: 11, InstallationID: 22,
			Account: account, AccountID: 33, RepositoryIDs: []int64{44},
		}},
	}
}

func (f *carryFixture) moveTip(commit string) {
	f.audit.AuditedCommitSHA = commit
	f.onboard.Auditor = workflowAuditorStub{audit: f.audit}
}

func appendProjectSetting(
	ctx context.Context, tx *store.WriteTx, project domain.ProjectID,
	section domain.ProjectSettingsSection, value json.RawMessage,
) error {
	_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
		ProjectID: project, Section: section, Value: value, SetBy: "cli:test",
	}, noImageSetAt)
	return err
}

func (f *carryFixture) settings(t *testing.T) []domain.ProjectSettingsRevision {
	t.Helper()
	var revisions []domain.ProjectSettingsRevision
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		revisions, err = tx.ProjectSettingsRevisions(t.Context(), noImageProject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return revisions
}

func (f *carryFixture) settingsRecord(t *testing.T) domain.ProjectSettingsRecord {
	t.Helper()
	var record domain.ProjectSettingsRecord
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, err = tx.ProjectSettingsRecord(t.Context(), noImageProject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func (f *carryFixture) setSection(t *testing.T, section domain.ProjectSettingsSection, value string) {
	t.Helper()
	if err := f.st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
			ProjectID: noImageProject, Section: section, Value: json.RawMessage(value), SetBy: "cli:test",
		}, noImageSetAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *carryFixture) requireNothingWritten(t *testing.T, after string) {
	t.Helper()
	if got := f.settings(t); len(got) != 0 {
		t.Fatalf("%s wrote settings %+v", after, got)
	}
	if got := f.activations(t); got != 0 {
		t.Fatalf("%s left %d activation(s)", after, got)
	}
}

func (f *carryFixture) approveNoImage(t *testing.T) (operations.OnboardResult, operations.OnboardResult) {
	t.Helper()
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
	return review, complete
}

func TestOnboardNoImageCarriesAcrossRecipeChange(t *testing.T) {
	f := newNoImageFixture(t)
	review, _ := f.approveNoImage(t)
	beforeRevs := len(f.settings(t))
	beforeActs := f.activations(t)

	f.moveTip(carryCommitB)
	f.onboard.Recipe = func(context.Context, string) ([]byte, error) {
		return []byte(`{"commands":[["npm","run","changed"]],"capture":"none"}`), nil
	}
	carried, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || carried.Status != "complete" || !carried.Carried || carried.Changes != nil {
		t.Fatalf("carried review = %+v, %v; want complete carried with no changes", carried, err)
	}
	if carried.Project == nil || carried.Project.ProjectID != noImageProject || carried.RecipeBinding != nil {
		t.Fatalf("carried project/binding = (%+v, %+v)", carried.Project, carried.RecipeBinding)
	}
	if carried.Profile.ProfileDigest != review.Profile.ProfileDigest {
		t.Fatalf("carried profile = %s, want %s", carried.Profile.ProfileDigest, review.Profile.ProfileDigest)
	}
	if got := len(f.settings(t)); got != beforeRevs {
		t.Fatalf("carried review added settings revisions: %d -> %d", beforeRevs, got)
	}
	if got := f.activations(t); got != beforeActs+1 {
		t.Fatalf("activations = %d, want %d", got, beforeActs+1)
	}

	otherDigest := domain.Digest("sha256:" + strings.Repeat("e", 64))
	f.setSection(t, domain.ProjectSectionApprovedRecipe, fmt.Sprintf("%q", otherDigest))
	revsWithMismatch := len(f.settings(t))
	actsBeforeMismatch := f.activations(t)
	if _, err := f.onboard.Run(t.Context(), f.req); !errors.Is(err, domain.ErrRecipeBindingInvalid) {
		t.Fatalf("carry with disagreeing approved_recipe = %v, want %v", err, domain.ErrRecipeBindingInvalid)
	}
	if got := len(f.settings(t)); got != revsWithMismatch {
		t.Fatalf("refused carry wrote settings: %d -> %d", revsWithMismatch, got)
	}
	if got := f.activations(t); got != actsBeforeMismatch {
		t.Fatalf("refused carry added activation: %d -> %d", actsBeforeMismatch, got)
	}
}

func TestOnboardNoImageApprovesAtMovedTipWithDifferentRecipe(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || review.Status != "review_required" {
		t.Fatalf("review = %+v, %v", review, err)
	}
	if review.Project == nil || review.RecipeBinding != nil {
		t.Fatalf("review project/binding = (%+v, %+v)", review.Project, review.RecipeBinding)
	}
	f.requireNothingWritten(t, "the review")

	f.moveTip(carryCommitB)
	f.req.ApprovalDigest = review.ApprovalDigest
	f.onboard.Recipe = func(context.Context, string) ([]byte, error) {
		return nil, errors.New("404 not found")
	}
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil || !strings.Contains(err.Error(), carryCommitB) {
		t.Fatalf("missing recipe err = %v, want error naming commit %s", err, carryCommitB)
	}
	f.requireNothingWritten(t, "a missing recipe approval")

	recipeB := []byte(`{"commands":[["npm","run","check"]],"capture":"none"}`)
	f.onboard.Recipe = func(context.Context, string) ([]byte, error) { return recipeB, nil }
	complete, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || complete.Status != "complete" {
		t.Fatalf("moved-tip approval = %+v, %v", complete, err)
	}
	wantDigest := verify.RecipeDigest(recipeB)
	if complete.RecipeBinding == nil || complete.RecipeBinding.CommitSHA != carryCommitB ||
		complete.RecipeBinding.RecipeDigest != wantDigest {
		t.Fatalf("recipe_binding = %+v, want commit %s digest %s", complete.RecipeBinding, carryCommitB, wantDigest)
	}
	record := f.settingsRecord(t)
	approved, ok, err := record.ApprovedRecipe()
	if err != nil || !ok || approved != wantDigest {
		t.Fatalf("approved_recipe = (%s, %t, %v), want %s", approved, ok, err, wantDigest)
	}
	binding, err := record.RecipeBinding()
	if err != nil || binding == nil || binding.CommitSHA != carryCommitB || binding.RecipeDigest != wantDigest {
		t.Fatalf("stored recipe_binding = (%+v, %v), want commit %s digest %s", binding, err, carryCommitB, wantDigest)
	}

	for name, reader := range map[string]operations.RecipeReader{
		"failing recipe reader": func(context.Context, string) ([]byte, error) {
			return nil, errors.New("404 not found")
		},
		"changed tip recipe": func(context.Context, string) ([]byte, error) {
			return []byte(`{"commands":[["npm","run","different"]],"capture":"none"}`), nil
		},
	} {
		t.Run("stored binding seeds unset approved_recipe with "+name, func(t *testing.T) {
			f2 := newNoImageFixture(t)
			storedDigest := verify.RecipeDigest([]byte(`{"commands":[["go","test","./..."]],"capture":"none"}`))
			f2.setSection(t, domain.ProjectSectionRecipeBinding, fmt.Sprintf(
				`{"repository":%q,"repository_id":%d,"commit_sha":%q,"recipe_digest":%q}`,
				f2.req.Repository, f2.req.RepositoryID, carryCommitA, storedDigest))
			review2, err := f2.onboard.Run(t.Context(), f2.req)
			if err != nil || review2.Status != "review_required" {
				t.Fatalf("review = %+v, %v", review2, err)
			}
			f2.moveTip(carryCommitB)
			recipeReads := 0
			f2.onboard.Recipe = func(ctx context.Context, commitSHA string) ([]byte, error) {
				recipeReads++
				return reader(ctx, commitSHA)
			}
			f2.req.ApprovalDigest = review2.ApprovalDigest
			complete2, err := f2.onboard.Run(t.Context(), f2.req)
			if err != nil || complete2.Status != "complete" || complete2.RecipeBinding != nil {
				t.Fatalf("approval = %+v, %v", complete2, err)
			}
			if recipeReads != 0 {
				t.Fatalf("recipe reader called %d time(s), want 0 when recipe_binding is already stored", recipeReads)
			}
			rec2 := f2.settingsRecord(t)
			gotApproved, ok, err := rec2.ApprovedRecipe()
			if err != nil || !ok || gotApproved != storedDigest {
				t.Fatalf("approved_recipe = (%s, %t, %v), want %s", gotApproved, ok, err, storedDigest)
			}
			settings2, err := rec2.Settings()
			if err != nil {
				t.Fatalf("Settings() = %v", err)
			}
			if err := daemoncompose.CheckProjectSettings(settings2); err != nil {
				t.Fatalf("CheckProjectSettings() = %v", err)
			}
		})
	}
}

func TestOnboardNoImageAuthorityChangesRequireApproval(t *testing.T) {
	t.Run("digest kinds remain distinct", func(t *testing.T) {
		f := newNoImageFixture(t)
		review, err := f.onboard.Run(t.Context(), f.req)
		if err != nil {
			t.Fatal(err)
		}
		if review.ApprovalDigest == pinnedImageApproval {
			t.Fatal("a no-image review has the image review's digest")
		}
		f.req.ApprovalDigest = pinnedImageApproval
		if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
			t.Fatal("an image approval applied to a no-image request")
		}
		f.requireNothingWritten(t, "an image approval")
		f.req.ApprovalDigest = review.ApprovalDigest
		f.req.NoImage.ProjectID = "project-another"
		if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
			t.Fatal("an approval applied to another project")
		}
	})

	t.Run("changed workflow file", func(t *testing.T) {
		f := newNoImageFixture(t)
		review, _ := f.approveNoImage(t)
		beforeRevs := len(f.settings(t))
		beforeActs := f.activations(t)

		changedEvidence, err := domain.NewWorkflowAuditEvidence([]byte(
			`{"version":"freeside-workflow-audit/v2","repo":"example/repo","workflows":[{"path":".github/workflows/ci.yml"}]}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		f.audit.AuditedCommitSHA = carryCommitB
		f.audit.WorkflowAuditDigest = changedEvidence.Digest()
		f.audit.Evidence = &changedEvidence
		f.onboard.Auditor = workflowAuditorStub{audit: f.audit}

		f.req.ApprovalDigest = review.ApprovalDigest
		_, err = f.onboard.Run(t.Context(), f.req)
		var authErr *operations.AuthorityChangedError
		if !errors.As(err, &authErr) || !slices.ContainsFunc(authErr.Changes, func(c operations.OnboardChange) bool {
			return c.Field == "workflow_audit_digest"
		}) {
			t.Fatalf("old digest err = %v (changes %+v), want AuthorityChangedError naming workflow_audit_digest", err, authErr)
		}
		if got := f.activations(t); got != beforeActs {
			t.Fatalf("refused approval added activation: %d -> %d", beforeActs, got)
		}

		f.req.ApprovalDigest = ""
		rereview, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || rereview.Status != "review_required" || rereview.Carried ||
			!slices.ContainsFunc(rereview.Changes, func(c operations.OnboardChange) bool {
				return c.Field == "workflow_audit_digest"
			}) {
			t.Fatalf("rereview = %+v, %v; want review_required naming workflow_audit_digest", rereview, err)
		}
		if got := len(f.settings(t)); got != beforeRevs {
			t.Fatalf("rereview wrote settings: %d -> %d", beforeRevs, got)
		}
	})

	t.Run("changed protected path", func(t *testing.T) {
		f := newNoImageFixture(t)
		review, _ := f.approveNoImage(t)
		f.req.Policy.ProtectedPaths.ExtraAutomationControlPatterns = []string{"scripts/deploy.sh"}

		rereview, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || rereview.Status != "review_required" || rereview.Carried ||
			!slices.ContainsFunc(rereview.Changes, func(c operations.OnboardChange) bool {
				return c.Field == "protected_paths"
			}) {
			t.Fatalf("rereview = %+v, %v; want review_required naming protected_paths", rereview, err)
		}

		f.req.ApprovalDigest = review.ApprovalDigest
		_, err = f.onboard.Run(t.Context(), f.req)
		var authErr *operations.AuthorityChangedError
		if !errors.As(err, &authErr) || !slices.ContainsFunc(authErr.Changes, func(c operations.OnboardChange) bool {
			return strings.Contains(c.Reason, "a flag, an allowed path, or the installation differs from the review")
		}) {
			t.Fatalf("old digest err = %v (changes %+v), want fallback reason", err, authErr)
		}
	})

	t.Run("pending installation intent", func(t *testing.T) {
		f := newNoImageFixture(t)
		review, _ := f.approveNoImage(t)
		f.onboard.Authority = authorityStub{publish.InstallationAuthority{
			ActiveEpoch:           1,
			DurableIntentRevision: 2,
			Pending: &publish.PendingInstallationEnvelope{
				RegistrationID:         11,
				ActiveEpoch:            1,
				DurableIntentRevision:  2,
				InstallationID:         22,
				ExpectedAccount:        "example",
				ExpectedAccountID:      33,
				CurrentRepositoryIDs:   []int64{},
				ExpectedRepositoryIDs:  []int64{44},
				RequiredRepositoryMode: "selected",
				ExpiresAt:              f.audit.AuditedAt.Add(time.Hour),
			},
		}}

		rereview, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || rereview.Status != "review_required" || rereview.Carried ||
			!slices.ContainsFunc(rereview.Changes, func(c operations.OnboardChange) bool {
				return strings.Contains(c.Reason, "pending intent")
			}) {
			t.Fatalf("rereview = %+v, %v; want review_required with pending-intent reason", rereview, err)
		}

		f.req.ApprovalDigest = review.ApprovalDigest
		_, err = f.onboard.Run(t.Context(), f.req)
		var authErr *operations.AuthorityChangedError
		if !errors.As(err, &authErr) || !slices.ContainsFunc(authErr.Changes, func(c operations.OnboardChange) bool {
			return strings.Contains(c.Reason, "a flag, an allowed path, or the installation differs from the review")
		}) {
			t.Fatalf("old digest err = %v (changes %+v), want fallback reason", err, authErr)
		}
	})

	t.Run("changed allowed path before and after first approval", func(t *testing.T) {
		f := newNoImageFixture(t)
		review, err := f.onboard.Run(t.Context(), f.req)
		if err != nil {
			t.Fatal(err)
		}
		f.req.NoImage.AllowedPaths = []string{"docs/**"}
		f.req.ApprovalDigest = review.ApprovalDigest
		_, err = f.onboard.Run(t.Context(), f.req)
		var authErr *operations.AuthorityChangedError
		if !errors.As(err, &authErr) || !slices.ContainsFunc(authErr.Changes, func(c operations.OnboardChange) bool {
			return strings.Contains(c.Reason, "a flag, an allowed path, or the installation differs from the review")
		}) {
			t.Fatalf("changed allowed_paths before first approval: err = %v (changes %+v)", err, authErr)
		}
		f.requireNothingWritten(t, "changed allowed_paths before first approval")

		f.req.NoImage.AllowedPaths = []string{"src/**"}
		f.req.ApprovalDigest = ""
		f.approveNoImage(t)

		f.req.NoImage.AllowedPaths = []string{"docs/**"}
		f.onboard.Auditor = hookedAuditor{audit: f.audit, during: func() { t.Error("refused allowed_paths audited") }}
		for _, digest := range []domain.Digest{"", review.ApprovalDigest} {
			f.req.ApprovalDigest = digest
			if _, err := f.onboard.Run(t.Context(), f.req); !errors.Is(err, domain.ErrPathBoundaryMismatch) {
				t.Fatalf("changed stored allowed_paths (digest %q) = %v, want %v", digest, err, domain.ErrPathBoundaryMismatch)
			}
		}
	})

	t.Run("names changes against reviewed audit when newer audits exist", func(t *testing.T) {
		f := newNoImageFixture(t)
		reviewA, err := f.onboard.Run(t.Context(), f.req)
		if err != nil || reviewA.Status != "review_required" {
			t.Fatalf("review A = %+v, %v", reviewA, err)
		}
		digestA := f.audit.WorkflowAuditDigest

		evidenceB, err := domain.NewWorkflowAuditEvidence([]byte(
			`{"version":"freeside-workflow-audit/v2","repo":"example/repo","workflows":[{"path":".github/workflows/b.yml"}]}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		f.audit.AuditedCommitSHA = carryCommitB
		f.audit.OIDCAvailable = true
		f.audit.WorkflowAuditDigest = evidenceB.Digest()
		f.audit.Evidence = &evidenceB
		f.onboard.Auditor = workflowAuditorStub{audit: f.audit}
		if _, err := f.onboard.Run(t.Context(), f.req); err != nil {
			t.Fatalf("review B = %v", err)
		}

		evidenceC, err := domain.NewWorkflowAuditEvidence([]byte(
			`{"version":"freeside-workflow-audit/v2","repo":"example/repo","workflows":[{"path":".github/workflows/c.yml"}]}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		f.audit.AuditedCommitSHA = strings.Repeat("c", 40)
		f.audit.SelfHostedRunners = true
		f.audit.WorkflowAuditDigest = evidenceC.Digest()
		f.audit.Evidence = &evidenceC
		f.onboard.Auditor = workflowAuditorStub{audit: f.audit}

		f.req.ApprovalDigest = reviewA.ApprovalDigest
		_, err = f.onboard.Run(t.Context(), f.req)
		var authErr *operations.AuthorityChangedError
		if !errors.As(err, &authErr) {
			t.Fatalf("approval of A at C = %v, want AuthorityChangedError", err)
		}
		byField := map[string]operations.OnboardChange{}
		for _, change := range authErr.Changes {
			byField[change.Field] = change
		}
		if len(authErr.Changes) != 3 {
			t.Fatalf("changes = %+v, want 3 A-to-C changes", authErr.Changes)
		}
		if got := byField["allow_oidc"]; string(got.Approved) != "false" || string(got.Proposed) != "true" {
			t.Fatalf("allow_oidc change = %+v, want false -> true (A to C, not B to C)", got)
		}
		if got := byField["allow_self_hosted_ci"]; string(got.Approved) != "false" || string(got.Proposed) != "true" {
			t.Fatalf("allow_self_hosted_ci change = %+v, want false -> true", got)
		}
		if got := byField["workflow_audit_digest"]; string(got.Approved) != fmt.Sprintf("%q", digestA) ||
			string(got.Proposed) != fmt.Sprintf("%q", evidenceC.Digest()) {
			t.Fatalf("workflow_audit_digest change = %+v, want %q -> %q", got, digestA, evidenceC.Digest())
		}

		f.req.ApprovalDigest = domain.Digest("sha256:" + strings.Repeat("f", 64))
		_, err = f.onboard.Run(t.Context(), f.req)
		var unmatchedErr *operations.AuthorityChangedError
		if !errors.As(err, &unmatchedErr) || len(unmatchedErr.Changes) != 1 ||
			unmatchedErr.Changes[0].Field != "" ||
			!strings.Contains(unmatchedErr.Changes[0].Reason, "a flag, an allowed path, or the installation differs from the review") {
			t.Fatalf("unmatched digest = %v (changes %+v), want only fallback reason", err, unmatchedErr)
		}
		f.requireNothingWritten(t, "refused authority-changed approvals")
	})
}

func TestOnboardNoImageFirstApprovalWritesProjectSettings(t *testing.T) {
	f := newNoImageFixture(t)
	f.req.NoImage.AllowedPaths = []string{"docs/**", "src/**"}

	beforeApprove, err := f.st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	review, complete := f.approveNoImage(t)
	afterApprove, err := f.st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if afterApprove.Revision <= beforeApprove.Revision {
		t.Fatalf("server revision = %d, want > %d", afterApprove.Revision, beforeApprove.Revision)
	}
	if complete.Project == nil || complete.RecipeBinding == nil {
		t.Fatalf("complete = %+v", complete)
	}
	body, err := json.Marshal(complete)
	if err != nil || strings.Contains(string(body), `"image_request"`) {
		t.Fatalf("result %s (%v) names an image request", body, err)
	}
	revisions := f.settings(t)
	wantOrder := []domain.ProjectSettingsSection{
		domain.ProjectSectionRepository,
		domain.ProjectSectionAllowedPaths,
		domain.ProjectSectionApprovedRecipe,
		domain.ProjectSectionRecipeBinding,
		domain.ProjectSectionEnabled,
	}
	if len(revisions) != len(wantOrder) {
		t.Fatalf("settings revisions = %+v, want %d sections", revisions, len(wantOrder))
	}
	for i, want := range wantOrder {
		if revisions[i].Section != want {
			t.Fatalf("revision %d section = %s, want %s", i+1, revisions[i].Section, want)
		}
	}
	record := f.settingsRecord(t)
	settings, err := record.Settings()
	if err != nil {
		t.Fatalf("Settings() = %v", err)
	}
	if err := daemoncompose.CheckProjectSettings(settings); err != nil {
		t.Fatalf("CheckProjectSettings() = %v", err)
	}
	if !settings.Enabled.Enabled || !slices.Equal(settings.AllowedPaths, []string{"docs/**", "src/**"}) {
		t.Fatalf("settings = %+v", settings)
	}

	f.req.ApprovalDigest = review.ApprovalDigest
	second, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || second.Status != "complete" || second.RecipeBinding != nil {
		t.Fatalf("second approval = %+v, %v", second, err)
	}
	if got := f.settings(t); len(got) != len(wantOrder) {
		t.Fatalf("second approval added settings revisions: %d -> %d", len(wantOrder), len(got))
	}
}

func TestOnboardNoImageWritesEnabledOnlyAfterActivation(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.onboard.Bindings = func(
		ctx context.Context, tx *store.WriteTx, project domain.ProjectID,
		section domain.ProjectSettingsSection, value json.RawMessage,
	) error {
		if section == domain.ProjectSectionRecipeBinding {
			f.gate.allowed = false
		}
		return appendProjectSetting(ctx, tx, project, section, value)
	}
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("an approval whose authority was revoked before activation completed")
	}
	if got := f.activations(t); got != 0 {
		t.Fatalf("failed activation left %d activation(s)", got)
	}
	enabled, err := f.settingsRecord(t).Enabled()
	if err != nil || enabled {
		t.Fatalf("enabled after failed activation = (%t, %v), want (false, nil)", enabled, err)
	}
	if got := len(f.settings(t)); got != 4 {
		t.Fatalf("revisions after failed activation = %d, want 4 (without enabled)", got)
	}

	f.gate.allowed = true
	var sawActiveWhenEnabling bool
	f.onboard.Bindings = func(
		ctx context.Context, tx *store.WriteTx, project domain.ProjectID,
		section domain.ProjectSettingsSection, value json.RawMessage,
	) error {
		if section == domain.ProjectSectionEnabled {
			sawActiveWhenEnabling = f.activations(t) == 1
		}
		return appendProjectSetting(ctx, tx, project, section, value)
	}
	complete, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || complete.Status != "complete" || complete.RecipeBinding != nil {
		t.Fatalf("rerun = %+v, %v", complete, err)
	}
	if !sawActiveWhenEnabling {
		t.Fatal("enabled was not written after trust profile activation")
	}
	if got := len(f.settings(t)); got != 5 {
		t.Fatalf("revisions after rerun = %d, want 5", got)
	}
	enabled, err = f.settingsRecord(t).Enabled()
	if err != nil || !enabled {
		t.Fatalf("enabled after rerun = (%t, %v), want (true, nil)", enabled, err)
	}

	f2 := newNoImageFixture(t)
	review2, err := f2.onboard.Run(t.Context(), f2.req)
	if err != nil {
		t.Fatal(err)
	}
	f2.req.ApprovalDigest = review2.ApprovalDigest
	f2.onboard.Bindings = func(
		ctx context.Context, tx *store.WriteTx, project domain.ProjectID,
		section domain.ProjectSettingsSection, value json.RawMessage,
	) error {
		if section == domain.ProjectSectionEnabled {
			return errors.New("disk full")
		}
		return appendProjectSetting(ctx, tx, project, section, value)
	}
	err = func() error {
		_, runErr := f2.onboard.Run(t.Context(), f2.req)
		return runErr
	}()
	if err == nil || !strings.Contains(err.Error(), "is active") || !strings.Contains(err.Error(), "enabled is still unset") {
		t.Fatalf("failed enabled write err = %v, want active profile and enabled unset message", err)
	}
	if got := f2.activeDigest(t); got != review2.Profile.ProfileDigest {
		t.Fatalf("active profile = %s, want %s", got, review2.Profile.ProfileDigest)
	}
}

func TestOnboardNoImageRefusesBeforeReviewAndPreservesUncordoned(t *testing.T) {
	digestA := domain.Digest("sha256:" + strings.Repeat("a", 64))
	digestB := domain.Digest("sha256:" + strings.Repeat("b", 64))
	for name, tc := range map[string]struct {
		arrange  func(*testing.T, *carryFixture)
		want     error
		wantText []string
	}{
		"agent image": {arrange: func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionAgentImage, `"ghcr.io/example/project@sha256:`+strings.Repeat("a", 64)+`"`)
		}, want: domain.ErrProjectRecipeSourceAmbiguous},
		"repository section of another repository": {arrange: func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionRepository, `{"repo":"example/other","repository_id":45,"base_ref":"main"}`)
		}, want: store.ErrProjectRepositoryMismatch},
		"repository section of another base ref": {arrange: func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionRepository,
				fmt.Sprintf(`{"repo":%q,"repository_id":%d,"base_ref":"dev"}`, f.req.Repository, f.req.RepositoryID))
		}, want: store.ErrProjectRepositoryMismatch},
		"projects row of another repository": {arrange: func(t *testing.T, f *carryFixture) {
			bound, err := domain.NewProject(noImageProject, "example/other", 45)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				return tx.RegisterProject(t.Context(), bound)
			}); err != nil {
				t.Fatal(err)
			}
		}, want: store.ErrProjectRepositoryMismatch},
		"allowed_paths section differs": {arrange: func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionAllowedPaths, `["lib/**"]`)
		}, want: domain.ErrPathBoundaryMismatch},
		"warded writers": {arrange: func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionExecutionMode, `"`+string(domain.ExecutionModeWard)+`"`)
		}, want: domain.ErrWardModeWithoutProjectImage},
		"slot verification": {arrange: func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionSlotVerification, `{"enabled":true}`)
		}, want: domain.ErrSlotVerificationWithoutProjectImage},
		"recipe_binding of another repository": {
			arrange: func(t *testing.T, f *carryFixture) {
				f.setSection(t, domain.ProjectSectionRecipeBinding, fmt.Sprintf(
					`{"repository":"example/other","repository_id":%d,"commit_sha":%q,"recipe_digest":%q}`,
					f.req.RepositoryID, carryCommitA, digestA))
			},
			want:     store.ErrProjectRepositoryMismatch,
			wantText: []string{string(noImageProject), "example/other", "example/repo"},
		},
		"recipe_binding of another repository ID": {
			arrange: func(t *testing.T, f *carryFixture) {
				f.setSection(t, domain.ProjectSectionRecipeBinding, fmt.Sprintf(
					`{"repository":%q,"repository_id":45,"commit_sha":%q,"recipe_digest":%q}`,
					f.req.Repository, carryCommitA, digestA))
			},
			want:     store.ErrProjectRepositoryMismatch,
			wantText: []string{string(noImageProject), "45", "44"},
		},
		"recipe_binding and approved_recipe disagree": {
			arrange: func(t *testing.T, f *carryFixture) {
				f.setSection(t, domain.ProjectSectionApprovedRecipe, fmt.Sprintf("%q", digestA))
				f.setSection(t, domain.ProjectSectionRecipeBinding, fmt.Sprintf(
					`{"repository":%q,"repository_id":%d,"commit_sha":%q,"recipe_digest":%q}`,
					f.req.Repository, f.req.RepositoryID, carryCommitA, digestB))
			},
			want:     domain.ErrRecipeBindingInvalid,
			wantText: []string{string(noImageProject), string(digestA), string(digestB)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNoImageFixture(t)
			review, err := f.onboard.Run(t.Context(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			tc.arrange(t, f)
			beforeRevs := len(f.settings(t))
			f.onboard.Auditor = hookedAuditor{audit: f.audit, during: func() { t.Error("a refused request audited the repository") }}
			f.onboard.Authority = failingAuthority{t: t}
			for _, digest := range []domain.Digest{"", review.ApprovalDigest} {
				f.req.ApprovalDigest = digest
				_, err := f.onboard.Run(t.Context(), f.req)
				if !errors.Is(err, tc.want) {
					t.Fatalf("Run with digest %q = %v, want %v", digest, err, tc.want)
				}
				for _, want := range tc.wantText {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("Run with digest %q error %q does not name %q", digest, err, want)
					}
				}
			}
			if got := len(f.settings(t)); got != beforeRevs {
				t.Fatalf("a refused request wrote settings revisions: %d -> %d", beforeRevs, got)
			}
			if got := f.activations(t); got != 0 {
				t.Fatalf("a refused request left %d activation(s)", got)
			}
		})
	}

	t.Run("preserves simulator and desktop_control", func(t *testing.T) {
		f := newNoImageFixture(t)
		f.setSection(t, domain.ProjectSectionSimulator, `{"enabled":true}`)
		f.setSection(t, domain.ProjectSectionDesktopControl, `{"enabled":true}`)
		f.approveNoImage(t)
		settings, err := f.settingsRecord(t).Settings()
		if err != nil {
			t.Fatal(err)
		}
		if err := daemoncompose.CheckProjectSettings(settings); err != nil {
			t.Fatalf("CheckProjectSettings() = %v", err)
		}
		sim, desktop := settings.Uncordoned()
		if !sim || !desktop {
			t.Fatalf("uncordoned = (simulator:%t, desktop_control:%t), want both preserved", sim, desktop)
		}
		if got := len(f.settings(t)); got != 7 {
			t.Fatalf("revisions = %d, want 7 (2 pre-existing + 5 written)", got)
		}
	})
}

type failingAuthority struct{ t *testing.T }

func (a failingAuthority) InstallationAuthority(context.Context, int64) (publish.InstallationAuthority, error) {
	a.t.Error("a refused request read installation authority")
	return publish.InstallationAuthority{}, errors.New("unexpected installation authority request")
}
