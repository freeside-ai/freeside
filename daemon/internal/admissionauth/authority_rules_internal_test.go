package admissionauth

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func authorityRulesBinding(repo string) productionCommitAuthorAuthenticationBinding {
	return productionCommitAuthorAuthenticationBinding{repo: repo, appSlug: "freeside-test", botUserID: 12345}
}

func TestCommitAuthorCacheRemembersNoFailedAuthentication(t *testing.T) {
	t.Parallel()
	cache := NewCommitAuthorCache()
	refused := errors.New("refused")
	calls := 0
	for _, result := range []error{refused, nil} {
		err := cache.authenticate("inv-1", authorityRulesBinding("owner/repo"), func() error {
			calls++
			return result
		})
		if !errors.Is(err, result) {
			t.Fatalf("authenticate = %v, want %v", err, result)
		}
	}
	if calls != 2 {
		t.Fatalf("a retry after a refusal made %d authentications, want 2", calls)
	}
}

func TestCommitAuthorCacheEmptiesWhenItReachesItsBound(t *testing.T) {
	t.Parallel()
	cache := NewCommitAuthorCache()
	accept := func() error { return nil }
	for i := range maxProductionCommitAuthorAuthentications + 1 {
		id := domain.InvocationID("inv-" + strconv.Itoa(i))
		if err := cache.authenticate(id, authorityRulesBinding("owner/repo"), accept); err != nil {
			t.Fatalf("authenticate %s: %v", id, err)
		}
	}
	if got := len(cache.entries); got != 1 {
		t.Fatalf("entries after one past the bound = %d, want 1", got)
	}
}

func TestCommitAuthorFailureTreatsARequestTimeoutAsUnavailable(t *testing.T) {
	t.Parallel()
	timeout := &publish.APIError{Status: http.StatusRequestTimeout}
	authority := Authority{CommitAuthors: fixedProductionCommitAuthorResolver{err: timeout}}
	err := authority.authenticateProductionCommitAuthorClaim(
		t.Context(), "owner/repo", engine.ProductionCommitAuthor{}, false,
	)
	if !errors.Is(err, stage.ErrAuthorityUnavailable) {
		t.Fatalf("408 = %v, want %v", err, stage.ErrAuthorityUnavailable)
	}
}

func TestProductionCommitAuthorClaimRefusedWithoutAResolver(t *testing.T) {
	t.Parallel()
	err := Authority{}.authenticateProductionCommitAuthorClaim(
		t.Context(), "owner/repo", engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345}, false,
	)
	if !errors.Is(err, publish.ErrAppBotIdentityMismatch) {
		t.Fatalf("claim with no resolver = %v, want %v", err, publish.ErrAppBotIdentityMismatch)
	}
}

func TestAttendedAdmissionBindsNoConfiguration(t *testing.T) {
	t.Parallel()
	authority := Authority{
		BackendConfigurationDigestFor: func(domain.ExecutionHostID, domain.RunnerBackendClass, string) domain.Digest {
			return domain.Digest("sha256:" + strings.Repeat("9", 64))
		},
	}
	if err := authority.requireRunnableConfiguration(domain.ExecutionAdmission{
		ID: "inv-config", OperatingMode: domain.ModeAttendedDev,
		Backend: string(domain.BackendFreshVMReadOnlyVolumeHandoff),
	}); err != nil {
		t.Fatalf("attended start under another running configuration: %v", err)
	}
}

func TestUnattendedInvocationWithoutAProductionMarkerIsRefused(t *testing.T) {
	t.Parallel()
	fixture := newSubmissionFixture(t, store.Options{})
	authority := Authority{Store: fixture.Store}
	specification := fixture.Specification.SpecificationInvocationID
	if _, production, err := authority.productionCommitAuthor(
		t.Context(), specification, domain.ModeAttendedDev,
	); err != nil || production {
		t.Fatalf("attended non-production marker = production %t, %v; want none and no error", production, err)
	}
	if _, _, err := authority.productionCommitAuthor(
		t.Context(), specification, domain.ModeUnattended,
	); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("unattended non-production marker = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestFallbackCommitMessageRefusesWithoutTheApprovedSpecification(t *testing.T) {
	t.Parallel()
	fixture := newSubmissionFixture(t, store.Options{})
	production := fixture.SubmitProduction(t, "fallback-rules", engine.ProductionPublication{
		Title: "Test the task", Body: "## Why\n\nCloses #123.\n",
		CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
	})
	admission := domain.ExecutionAdmission{RunID: production.Run.ID, SpecDigest: fixture.SpecArtifact.Digest}
	if _, err := (Authority{Store: fixture.Store}).fallbackCommitMessage(
		t.Context(), admission, importer.Policy{},
	); err == nil {
		t.Fatal("fallback commit message with no blob store succeeded, want a refusal")
	}
	admission.SpecDigest = domain.Digest("sha256:" + strings.Repeat("7", 64))
	if _, err := (Authority{Store: fixture.Store, Blobs: fixture.Blobs}).fallbackCommitMessage(
		t.Context(), admission, importer.Policy{},
	); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("admission naming another specification = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestCurrentProjectMustNameTheAdmittedRepositoryAndBaseRef(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fixture := newSubmissionFixture(t, store.Options{})
	production := fixture.SubmitProduction(t, "project-rules", engine.ProductionPublication{
		Title: "Test the task", Body: "## Why\n\nCloses #123.\n",
		CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
	})
	admission := domain.ExecutionAdmission{
		ID: "sha256:project-rules", RunID: production.Run.ID,
		Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 44, BaseRef: "main"},
	}
	current := func(authority Authority) error {
		return fixture.Store.Read(ctx, func(tx *store.ReadTx) error {
			_, err := authority.currentProject(ctx, tx, admission)
			return err
		})
	}
	if err := current(Authority{}); !errors.Is(err, engine.ErrProjectSettingsRefused) {
		t.Fatalf("no project source = %v, want %v", err, engine.ErrProjectSettingsRefused)
	}
	for name, edit := range map[string]func(*engine.ProjectAuthority){
		"repository": func(p *engine.ProjectAuthority) { p.Repo = "example/other" },
		"base ref":   func(p *engine.ProjectAuthority) { p.BaseRef = "release" },
	} {
		project := engine.ProjectAuthority{
			ProjectID: fixture.ProjectID, Repo: admission.Base.Repo,
			RepositoryID: admission.Base.RepositoryID, BaseRef: admission.Base.BaseRef,
		}
		edit(&project)
		authority := Authority{Projects: func(context.Context, *store.ReadTx, domain.ProjectID) (engine.ProjectAuthority, error) {
			return project, nil
		}}
		if err := current(authority); !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
			t.Fatalf("project naming another %s = %v, want %v", name, err, domain.ErrRepositoryIdentityMismatch)
		}
	}
}

func TestProtectedPatternsRefuseAProfileOfAnotherRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "example/repo", RepositoryID: 44,
		PRExecution: domain.PRExecutionAuditedSameRepo, CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions: domain.TokenPermissionsReadOnly, CommitPlan: domain.CommitPlanSingleCommit,
		MessageRuleset: domain.MessageRulesetGitHub1, WorkflowAuditDigest: "sha256:workflow-audit",
		Review: domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordInactiveTrustProfile(ctx, profile, time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatal(err)
	}
	admission := domain.ExecutionAdmission{
		ID: "sha256:protected-rules", OperatingMode: domain.ModeUnattended, TrustProfileDigest: &profile.ProfileDigest,
		Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 45},
	}
	_, err = Authority{Store: st}.protectedPatterns(ctx, admission, exec.StartSpec{Base: admission.Base})
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("profile of another repository id = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}
