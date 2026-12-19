package admissionauth_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func authorityImportProfileRepositoryActivate(t *testing.T, st *store.Store, repositoryID int64, at time.Time) {
	t.Helper()
	ctx := t.Context()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "example/repo", RepositoryID: repositoryID,
		PRExecution: domain.PRExecutionAuditedSameRepo, CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions: domain.TokenPermissionsReadOnly, CommitPlan: domain.CommitPlanSingleCommit,
		MessageRuleset: domain.MessageRulesetGitHub1, WorkflowAuditDigest: "sha256:workflow-audit",
		Review: domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, at); err != nil {
			return err
		}
		return tx.ActivateTrustProfile(ctx, profile.Repo, profile.ProfileDigest, at)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttendedImportRefusesAProfileForAnotherRepositoryID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fixture := admissionauth.NewSubmissionFixture(t, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	st := fixture.Store
	production := fixture.SubmitProduction(t, "attended-production", engine.ProductionPublication{
		Title: "Import the run", Body: "## Why\n\nImport completed work.\n",
		CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
	})
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	authorityImportProfileRepositoryActivate(t, st, 44, now)
	capabilities, ok := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if !ok {
		t.Fatal("missing backend capabilities")
	}
	identity := domain.AuthIdentity{
		ID: "attended-auth", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "test-volume", RefreshStrategy: domain.RefreshOnDemand},
	}
	run := production.Run
	var inputDigest domain.Digest
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		invocation, err := tx.GetAgentInvocation(ctx, production.InvocationID)
		if err != nil {
			return err
		}
		inputDigest, err = invocation.ComputeInputDigest()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	attempt := domain.Attempt{ID: "attended-attempt", StageID: production.StageID, Number: 1, InvocationID: production.InvocationID}
	run.Stages[0].Attempts = []domain.Attempt{attempt}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: production.InvocationID, RunID: run.ID, StageID: production.StageID, AttemptID: attempt.ID,
		Backend:      string(domain.BackendFreshVMReadOnlyVolumeHandoff),
		Capabilities: capabilities, OperatingMode: domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained, EgressProfile: domain.EgressProviderOnly,
		ImageRef:   new(domain.ImageRef("example/agent@sha256:" + strings.Repeat("a", 64))),
		SpecDigest: run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: inputDigest,
		Base:      domain.BaseRevision{Repo: "example/repo", RepositoryID: 44, BaseRef: "main", BaseSHA: strings.Repeat("b", 40)},
		Workspace: "test-workspace", AuthIdentityID: &identity.ID, AdmittedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, identity, now); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatal(err)
	}
	authority := admissionauth.Authority{
		Store: st, Blobs: fixture.Blobs, Projects: projectPaths(admission.Base, "daemon/**"),
		CommitAuthors: &admissionauth.CountingCommitAuthorResolver{
			Identity: publish.AppBotIdentity{AppSlug: "freeside-test", BotUserID: 12345},
		},
	}
	spec := exec.StartSpecFromAdmission(admission)
	imports := map[string]func() (importer.Options, error){
		"import": func() (importer.Options, error) {
			return authority.ImportOptions(ctx, production.InvocationID, spec, importer.Options{})
		},
		"replay": func() (importer.Options, error) {
			return authority.ImportOptionsRecord(ctx, production.InvocationID, spec, importer.Options{})
		},
	}
	for name, read := range imports {
		if _, err := read(); err != nil {
			t.Fatalf("%s under the admitted repository's profile: %v", name, err)
		}
	}
	authorityImportProfileRepositoryActivate(t, st, 45, now.Add(time.Minute))
	for name, read := range imports {
		if _, err := read(); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("%s under a profile for repository 45 = %v, want ErrParentKeyMismatch", name, err)
		}
	}
}
