package admissionauth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestImportReplayReadsNoCurrentPolicy(t *testing.T) {
	t.Parallel()
	f := newCollectFixture(t, domain.BackendCordonedHostProcess)
	spec := exec.StartSpecFromAdmission(f.admission)
	revised, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: f.admission.Base.Repo, RepositoryID: f.admission.Base.RepositoryID,
		PRExecution: domain.PRExecutionAuditedSameRepo, CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions: domain.TokenPermissionsReadOnly, CommitPlan: domain.CommitPlanSingleCommit,
		MessageRuleset: domain.MessageRulesetGitHub1, WorkflowAuditDigest: "sha256:revised-workflow-audit",
		Review: domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 9, 13, 0, 0, 0, time.UTC)
	if err := f.authority.Store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(t.Context(), revised, at); err != nil {
			return err
		}
		return tx.ActivateTrustProfile(t.Context(), revised.Repo, revised.ProfileDigest, at)
	}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	f.authority.Projects = func(context.Context, *store.ReadTx, domain.ProjectID) (engine.ProjectAuthority, error) {
		reads++
		return engine.ProjectAuthority{}, errors.Join(engine.ErrProjectSettingsRefused, errors.New("no settings record"))
	}
	if _, err := f.authority.ImportOptionsRecord(t.Context(), f.admission.InvocationID, spec, importer.Options{}); err != nil {
		t.Fatalf("replay under a superseded profile and refused project policy: %v", err)
	}
	if reads != 0 {
		t.Fatalf("replay read current project policy %d times, want none", reads)
	}
	if _, err := f.authority.ImportOptions(t.Context(), f.admission.InvocationID, spec, importer.Options{}); !errors.Is(err, domain.ErrTrustProfileSuperseded) {
		t.Fatalf("live import under a superseded profile = %v, want ErrTrustProfileSuperseded", err)
	}
}
