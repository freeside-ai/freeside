package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func noImageBinding() productionBinding {
	var binding productionBinding
	binding.run.ID = "run-no-image"
	binding.recipeBinding = &domain.RecipeBinding{
		Repository: "acme/widgets", RepositoryID: 42,
		CommitSHA: strings.Repeat("c", 40), RecipeDigest: domain.Digest("sha256:" + strings.Repeat("b", 64)),
	}
	binding.admission.Base = domain.BaseRevision{
		Repo: "acme/widgets", RepositoryID: 42, BaseRef: "main", BaseSHA: strings.Repeat("a", 40),
	}
	return binding
}

func TestBoundRecipeUsesTheResolvedCordonedDigestForChecksOnly(t *testing.T) {
	t.Parallel()
	binding := noImageBinding()
	binding.image.RecipeDigest = "sha256:image-recipe"
	if got, err := binding.boundRecipe(); !errors.Is(err, domain.ErrParentKeyMismatch) || got != "" {
		t.Fatalf("unresolved no-image boundRecipe = (%s, %v), want ErrParentKeyMismatch", got, err)
	}
	resolved := domain.Digest("sha256:" + strings.Repeat("9", 64))
	binding.cordonedRecipe = resolved
	if got, err := binding.boundRecipe(); err != nil || got != resolved {
		t.Fatalf("resolved checks-only boundRecipe = (%s, %v), want %s", got, err, resolved)
	}
	binding.recipeBinding = nil
	binding.movedMode = domain.ExecutionModeCordoned
	binding.cordonedRecipe = ""
	if got, err := binding.boundRecipe(); !errors.Is(err, domain.ErrParentKeyMismatch) || got != "" {
		t.Fatalf("unresolved moved cordoned boundRecipe = (%s, %v), want ErrParentKeyMismatch", got, err)
	}
	binding.cordonedRecipe = resolved
	if got, err := binding.boundRecipe(); err != nil || got != resolved {
		t.Fatalf("resolved moved cordoned boundRecipe = (%s, %v), want %s", got, err, resolved)
	}
	binding.movedMode = ""
	if got, err := binding.boundRecipe(); err != nil || got != "sha256:image-recipe" {
		t.Fatalf("ward boundRecipe = (%s, %v), want the image's", got, err)
	}
}

func TestBindAdmittedRecipeLooksUpNoImageForAPinnedBinding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	pinned := noImageBinding()
	var binding productionBinding
	binding.admission.Base = pinned.admission.Base
	binding.admission.RecipeBinding = pinned.recipeBinding
	var imageAdmission productionBinding
	imageAdmission.admission.Base = pinned.admission.Base
	imageAdmission.admission.ImageRef = new(domain.ImageRef("registry.example/agent@sha256:" + strings.Repeat("d", 64)))
	var pinnedErr, imageErr error
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		pinnedErr = bindAdmittedRecipe(ctx, tx, &binding)
		imageErr = bindAdmittedRecipe(ctx, tx, &imageAdmission)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pinnedErr != nil {
		t.Fatalf("bind a pinned binding: %v", pinnedErr)
	}
	if !errors.Is(imageErr, domain.ErrParentKeyMismatch) {
		t.Fatalf("bind an image admission with no image record = %v, want ErrParentKeyMismatch", imageErr)
	}
	if binding.recipeBinding == nil || *binding.recipeBinding != *pinned.recipeBinding || binding.image.ID != "" {
		t.Fatalf("bound %+v with image %q, want the pinned binding and no image", binding.recipeBinding, binding.image.ID)
	}
	if binding.recipeBinding == binding.admission.RecipeBinding {
		t.Fatal("the bound recipe shares the admission's pointer")
	}
	if !binding.recipeSourceIn(binding.admission.Base) {
		t.Fatal("the pinned binding does not name its own base's repository")
	}
	other := binding.admission.Base
	other.RepositoryID = 43
	if binding.recipeSourceIn(other) {
		t.Fatal("the pinned binding names another repository id's base")
	}
}

func TestReentryCheckpointLoaderBindsTheNoImageRecipe(t *testing.T) {
	t.Parallel()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	binding := noImageBinding()
	binding.admission.Base.BaseSHA = successor.Reentry.BaseSHA
	binding.cordonedRecipe = domain.Digest("sha256:" + strings.Repeat("8", 64))
	for name, tc := range map[string]struct {
		recipe domain.Digest
		want   error
	}{
		"the cycle base's digest": {binding.cordonedRecipe, nil},
		"another digest":          {domain.Digest("sha256:" + strings.Repeat("e", 64)), domain.ErrParentKeyMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			raw, err := json.MarshalIndent(verify.Report{
				HeadSHA: task.HeadSHA, BaseSHA: successor.Reentry.BaseSHA,
				RecipeDigest: tc.recipe, Outcome: verify.OutcomePassed,
			}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw, '\n')
			artifacts := []domain.Artifact{{
				Type: domain.ArtifactKindVerificationReport, Digest: domain.Digest(contentaddr.Sum(raw)),
				Provenance: domain.Provenance{ProducerInvocationID: task.verificationInvocationID()},
			}}
			evidence, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
			if err != nil {
				t.Fatal(err)
			}
			checkpoint := productionReentryCheckpoint{
				Version: productionReentryCheckpointVersion, TaskKey: task.intentKey(),
				BaseSHA: successor.Reentry.BaseSHA, HeadSHA: task.HeadSHA, TreeSHA: strings.Repeat("7", 40),
				Outcome: domain.VerificationPassed, RecipeDigest: tc.recipe,
				EvidenceSnapshotDigest: evidence, Artifacts: artifacts,
			}
			st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
			payload, err := json.Marshal(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, _, err := tx.RecordInbox(ctx, task.verificationCheckpointKey(), productionReentryCheckpointKind, payload)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			w := &productionPublicationWorkflow{store: st, artifacts: &findingAdjudicationArtifactStore{
				bodies: map[domain.Digest][]byte{artifacts[0].Digest: raw},
			}}
			_, found, err := w.loadReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, binding)
			if !errors.Is(err, tc.want) {
				t.Fatalf("loadReentryCheckpoint = %v, want %v", err, tc.want)
			}
			if tc.want == nil && !found {
				t.Fatal("loadReentryCheckpoint did not find the stored checkpoint")
			}
		})
	}
}

func TestReadDefaultBranchRecipeReadsAndRecordsTheCycleBase(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}` + "\n")
	changedRecipe := []byte(`{"commands":[["/usr/bin/echo","updated"]],"capture":"none"}` + "\n")
	repo := newUpkeepRepo(t)
	reviewed := repo.commit(map[string]string{verify.DefaultRecipePath: string(recipe)})
	updated := repo.commit(map[string]string{verify.DefaultRecipePath: string(changedRecipe)})
	repo.git("rm", "-q", verify.DefaultRecipePath)
	repo.git("commit", "-q", "-m", "drop the recipe")
	dropped := repo.git("rev-parse", "HEAD")
	for name, tc := range map[string]struct {
		commit         string
		wantBody       []byte
		fails, retried bool
		want           error
	}{
		"the cycle base":              {commit: reviewed, wantBody: recipe},
		"a newer cycle base recipe":   {commit: updated, wantBody: changedRecipe},
		"a commit without the recipe": {commit: dropped, fails: true, want: verify.ErrRecipeUnreadable},
		"a commit the checkout lacks": {commit: strings.Repeat("d", 40), fails: true, retried: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
			w := &productionPublicationWorkflow{
				store:             st,
				recipeReadTimeout: time.Minute,
				now:               func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
			}
			binding := noImageBinding()
			binding.admission.Base.BaseSHA = tc.commit
			got, err := w.readDefaultBranchRecipe(t.Context(), binding, repo.dir)
			if !tc.fails {
				if err != nil || string(got) != string(tc.wantBody) {
					t.Fatalf("readDefaultBranchRecipe = %q, %v; want %q", got, err, tc.wantBody)
				}
				var recorded []domain.DefaultBranchRecipe
				if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
					var err error
					recorded, err = tx.ListDefaultBranchRecipes(t.Context(), binding.admission.Base.RepositoryID, binding.admission.Base.BaseRef)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if len(recorded) != 1 || recorded[0].RecipeDigest != verify.RecipeDigest(tc.wantBody) || recorded[0].CommitSHA != tc.commit {
					t.Fatalf("recorded default-branch recipes = %+v, want digest %s at %s",
						recorded, verify.RecipeDigest(tc.wantBody), tc.commit)
				}
				return
			}
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) ||
				productionPublicationRetryableFailure(err) != tc.retried {
				t.Fatalf("readDefaultBranchRecipe = %v, want %v (retried %t)", err, tc.want, tc.retried)
			}
		})
	}
}

func TestNoImageHoldComesBeforeTheHistoryRefusal(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.composeCordon()
	f.setProjectExecutionMode(new(domain.ExecutionModeWard))
	admission := f.wardedBeforeRetirement(t, domain.RoleImplementer, domain.ExecutionModeWard)
	var err error
	admission.Backend = string(domain.BackendCredentialFreeHostVerification)
	if admission.ID, err = admission.ComputeID(); err != nil {
		t.Fatal(err)
	}
	f.recordFirstWriter(t, admission)
	w := &productionPublicationWorkflow{store: f.store}
	binding := productionBinding{recipeBinding: &domain.RecipeBinding{CommitSHA: "binding-sha"}}
	recipe := []byte(`{"commands":[{"argv":["/usr/bin/git","log"],"room":"project_image","history":true}],"capture":"none"}`)
	_, err = w.verificationRooms(t.Context(), verificationTask(f.run.ID, admission.InvocationID), binding,
		nil, recipe, nil, "candidate-sha")
	var history *selfCheckHistoryRefused
	if !errors.Is(err, errCordonedCheckUnavailable) || !productionPublicationRetryableFailure(err) || errors.As(err, &history) {
		t.Fatalf("verificationRooms = %v, want the retryable hold, not the history refusal", err)
	}
}
