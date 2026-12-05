package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestProjectImagesGolden(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	seedProjectImages(t, st)
	images, err := readProjectImagesFrom(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(images, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "project_images", append(got, '\n'))
}

func TestInspectImagesServedEqualsDirect(t *testing.T) {
	t.Parallel()
	h, dbPath := startSeededDaemon(t)
	ctx := t.Context()
	seedProjectImages(t, h.Store)
	served := inspectRaw(t, ctx, "images", "-db", dbPath)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	direct := inspectRaw(t, ctx, "images", "-db", dbPath)
	if !bytes.Equal(direct, served) {
		t.Fatalf("direct read differs from the served one\ndirect: %s\nserved: %s", direct, served)
	}
	images := inspect[projectImages](t, ctx, "images", "-db", dbPath)
	if images.Version != projectImagesVersion || projectImagesEntry(images, "alpha") == nil {
		t.Fatalf("images = %s", direct)
	}
}

func inspectRaw(t *testing.T, ctx context.Context, args ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := runInspectCommand(ctx, args, &out, &bytes.Buffer{}); err != nil {
		t.Fatalf("inspect %v: %v", args, err)
	}
	return out.Bytes()
}

func projectImagesEntry(images projectImages, id domain.ProjectID) *projectImagesProject {
	for i := range images.Projects {
		if images.Projects[i].ProjectID == id {
			return &images.Projects[i]
		}
	}
	return nil
}

func imagesDigest(c string) domain.Digest {
	return domain.Digest("sha256:" + strings.Repeat(c, 64))
}

func seedProjectImages(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	tip, upkeepTip := strings.Repeat("e", 40), strings.Repeat("d", 40)
	alpha, err := domain.NewProject("alpha", "owner/alpha", 41)
	if err != nil {
		t.Fatal(err)
	}
	beta, err := domain.NewProject("beta", "owner/beta", 42)
	if err != nil {
		t.Fatal(err)
	}
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: alpha.Repo, RepositoryID: alpha.RepositoryID, CommitSHA: upkeepTip,
		RecipeDigest: imagesDigest("a"), PreparationCommand: []string{"/prepare"},
		BaseImageRef: domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("1", 64)),
		ImageRef:     domain.ImageRef("ghcr.io/owner/alpha@sha256:" + strings.Repeat("2", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	betaImage, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: beta.Repo, RepositoryID: beta.RepositoryID, CommitSHA: tip,
		RecipeDigest: imagesDigest("b"), PreparationCommand: []string{"/prepare"},
		BaseImageRef: domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("1", 64)),
		ImageRef:     domain.ImageRef("ghcr.io/owner/beta@sha256:" + strings.Repeat("3", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	unanswered, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: alpha.RepositoryID, Repository: alpha.Repo, Harness: domain.HarnessClientClaudeCode,
		TipSHA: tip, MeasuredFromImageID: image.ID, Class: domain.ImageUpkeepRefusalPolicy,
		Findings: []domain.ImageUpkeepClauseFinding{
			{Clause: domain.RebuildRefusalRecipeChanged, Detail: "the recipe changed"},
		},
		RecordedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	answered, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: beta.RepositoryID, Repository: beta.Repo, Harness: domain.HarnessClientClaudeCode,
		TipSHA: tip, MeasuredFromImageID: betaImage.ID, Class: domain.ImageUpkeepRefusalPolicy,
		Findings: []domain.ImageUpkeepClauseFinding{
			{Clause: domain.RebuildRefusalRecipeChanged, Detail: "the recipe changed"},
		},
		RecordedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	approve := func(tx *store.WriteTx, project domain.ProjectID, recipe domain.Digest) error {
		_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: project, Section: domain.ProjectSectionApprovedRecipe,
			Value: json.RawMessage(strconv.Quote(string(recipe))), SetBy: "cli:operator",
		}, at)
		return err
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, project := range []domain.Project{alpha, beta} {
			if err := tx.RegisterProject(ctx, project); err != nil {
				return err
			}
		}
		for _, pointed := range []domain.ProjectImage{image, betaImage} {
			if err := tx.RecordProjectImage(ctx, pointed); err != nil {
				return err
			}
			if err := tx.AdvanceAdmittedImagePointer(ctx, domain.AdmittedImagePointer{
				RepositoryID: pointed.RepositoryID, Repository: pointed.Repository, Harness: domain.HarnessClientClaudeCode,
				ImageID: pointed.ID, ImageRef: pointed.ImageRef, AdvancedAt: at,
			}); err != nil {
				return err
			}
		}
		if err := approve(tx, alpha.ID, imagesDigest("a")); err != nil {
			return err
		}
		if err := approve(tx, beta.ID, imagesDigest("b")); err != nil {
			return err
		}
		if err := approve(tx, "gamma", imagesDigest("c")); err != nil {
			return err
		}
		if _, err := tx.RecordImageUpkeepRefusal(ctx, unanswered); err != nil {
			return err
		}
		_, err := tx.RecordImageUpkeepRefusal(ctx, answered)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordRepositoryTipObservation(ctx, domain.RepositoryTipObservation{
			RepositoryID: alpha.RepositoryID, Repository: alpha.Repo, Branch: "main", TipSHA: tip,
			ObservedAt: at, UpkeepTipSHA: upkeepTip,
		})
	}); err != nil {
		t.Fatal(err)
	}
	adoptRecipe(t, st, beta.ID, answered.ID, imagesDigest("f"), at)
}

func adoptRecipe(t *testing.T, st *store.Store, project domain.ProjectID, refusal, recipe domain.Digest, at time.Time) {
	t.Helper()
	ctx := t.Context()
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := domain.NewImagePolicyAdoptionProposal(domain.ImagePolicyAdoptionParameters{
		ProjectID: project, RefusalRecordID: refusal, RecipeDigest: &recipe, RegistryAuthorities: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var card domain.AttentionItem
	device := domain.DeviceID("device-adopt")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		instance, _, err := tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: refusal},
			"batch-adopt", proposal, at)
		if err != nil {
			return err
		}
		if card, err = signet.OpenImagePolicyAdoptionItem(ctx, tx, blobs, instance.ID, at); err != nil {
			return err
		}
		return tx.PutDevice(ctx, domain.Device{ID: device, DisplayName: "Phone", Status: domain.DeviceActive, PairedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := signet.NewService(st).Submit(ctx, signet.ClientCommand{
		CommandID: "adopt", DeviceID: device, ExpectedEntityVersion: int64(card.ItemVersion),
		Payload: signet.DecisionPayload{
			ItemID: card.ID, Action: domain.ActionApprove, ItemVersion: card.ItemVersion,
			ArtifactDigests: card.ArtifactDigests,
		},
	}); err != nil {
		t.Fatal(err)
	}
}
