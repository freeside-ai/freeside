package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestReadPublicationProgressRefusesACheckpointWhoseImportDisagreesWithTheReconstruction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	task := validPublicationTask(t, "run-progress", "project-progress")
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "owner/repo", RepositoryID: 1,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanPlanPreferred,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: adjudicationDigest("9"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var binding productionBinding
	binding.profile = profile
	binding.image = domain.ProjectImage{ID: "sha256:image", RecipeDigest: adjudicationDigest("7")}
	binding.admission.Base.Repo = profile.Repo
	binding.admission.Base.BaseSHA = strings.Repeat("b", 40)
	imported := importer.Result{CommitSHA: task.HeadSHA}
	importDigest, err := digestJSON(imported)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := domain.ComputeEvidenceSnapshotDigest(nil)
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: profile.Repo, BaseSHA: binding.admission.Base.BaseSHA, HeadSHA: task.HeadSHA,
		ImportResultDigest: importDigest, VerificationRecipeDigest: binding.boundRecipe(),
		EvidenceSnapshotDigest: evidence, VerificationOutcome: domain.VerificationPassed,
		TrustProfileDigest: profile.ProfileDigest, InvocationID: task.verificationInvocationID(),
		CreatedAt: time.Date(2026, 8, 24, 4, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(productionVerificationCheckpoint{
		Version: productionVerificationVersion, TaskKey: task.intentKey(), HeadSHA: task.HeadSHA,
		ProjectImage: binding.image.ID, Imported: imported, Authorization: authorization,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, authorization.CreatedAt); err != nil {
			return err
		}
		if err := tx.RecordCandidateAuthorization(ctx, authorization); err != nil {
			return err
		}
		_, _, err := tx.RecordInbox(ctx, task.verificationCheckpointKey(), productionVerificationCheckpointKind, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st}

	progress, _, err := w.readPublicationProgress(ctx, task, binding, imported)
	if err != nil || progress != productionPublicationProgressVerified {
		t.Fatalf("progress over the checkpoint's own import = %q, %v; want verified", progress, err)
	}
	reconstructed := imported
	reconstructed.CommitSHA = strings.Repeat("e", 40)
	if _, _, err := w.readPublicationProgress(ctx, task, binding, reconstructed); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("progress over a disagreeing reconstruction = %v, want a parent-key mismatch", err)
	}
}
