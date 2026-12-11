package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestProductionPublicationProgressEnum(t *testing.T) {
	t.Parallel()
	seen := map[productionPublicationProgress]bool{}
	for _, progress := range allProductionPublicationProgresses {
		if !progress.valid() {
			t.Errorf("progress %q is listed but not valid", progress)
		}
		if seen[progress] {
			t.Errorf("progress %q is listed twice", progress)
		}
		seen[progress] = true
	}
	if productionPublicationProgress("").valid() {
		t.Error("zero progress is valid")
	}
}

func TestProductionPublicationProgressOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                    string
		checkpointFound, readyExists, finalized bool
		want                                    productionPublicationProgress
		wantOK                                  bool
	}{
		{name: "nothing", want: productionPublicationProgressUnverified, wantOK: true},
		{
			name: "finalized intent without checkpoint", finalized: true,
			want: productionPublicationProgressUnverified, wantOK: true,
		},
		{name: "ready item without checkpoint", readyExists: true},
		{name: "ready item and finalized intent without checkpoint", readyExists: true, finalized: true},
		{
			name: "checkpoint", checkpointFound: true,
			want: productionPublicationProgressVerified, wantOK: true,
		},
		{
			name: "checkpoint and finalized intent", checkpointFound: true, finalized: true,
			want: productionPublicationProgressIntentFinalized, wantOK: true,
		},
		{
			name: "checkpoint and ready item", checkpointFound: true, readyExists: true,
			want: productionPublicationProgressReady, wantOK: true,
		},
		{
			name: "checkpoint, ready item, and finalized intent", checkpointFound: true, readyExists: true, finalized: true,
			want: productionPublicationProgressReady, wantOK: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := productionPublicationProgressOf(tc.checkpointFound, tc.readyExists, tc.finalized)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("productionPublicationProgressOf(%t, %t, %t) = %q, %t; want %q, %t",
					tc.checkpointFound, tc.readyExists, tc.finalized, got, ok, tc.want, tc.wantOK)
			}
			if ok && !slices.Contains(allProductionPublicationProgresses, got) {
				t.Errorf("progress %q is not in allProductionPublicationProgresses", got)
			}
		})
	}
}

func TestProductionPublicationProgressHasCheckpoint(t *testing.T) {
	t.Parallel()
	for _, progress := range allProductionPublicationProgresses {
		want := progress != productionPublicationProgressUnverified
		if got := progress.hasCheckpoint(); got != want {
			t.Errorf("%q.hasCheckpoint() = %t, want %t", progress, got, want)
		}
	}
	if productionPublicationProgress("").hasCheckpoint() {
		t.Error("zero progress has a checkpoint")
	}
}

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
	recipe, err := binding.boundRecipe()
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: profile.Repo, BaseSHA: binding.admission.Base.BaseSHA, HeadSHA: task.HeadSHA,
		ImportResultDigest: importDigest, VerificationRecipeDigest: recipe,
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
