package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func recordedTestImage(t *testing.T, edit func(*domain.ProjectImageInput)) domain.ProjectImage {
	t.Helper()
	input := domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("2", 64), PackageLockSHA256: strings.Repeat("3", 64),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		},
	}
	if edit != nil {
		edit(&input)
	}
	image, err := domain.NewProjectImage(input)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func TestRebuiltImageKeepsAdmittedNeedsNoHead(t *testing.T) {
	t.Parallel()
	admitted := recordedTestImage(t, nil)
	rebuilt := recordedTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
	})
	if err := rebuiltImageKeepsAdmitted(rebuilt, admitted); err != nil {
		t.Fatalf("an image that keeps what the admitted one binds: %v", err)
	}
	other := recordedTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
		input.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("9", 64))
	})
	goImage := recordedTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
		input.Environment = &domain.ProjectImageEnvironment{
			Toolchain: domain.ProjectToolchainGo, GoModuleDir: "daemon",
			GoModSHA256: strings.Repeat("4", 64), GoSumSHA256: strings.Repeat("5", 64),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		}
	})
	for name, image := range map[string]domain.ProjectImage{
		"the admitted image": admitted, "another recipe": other, "another input layout": goImage,
	} {
		if err := rebuiltImageKeepsAdmitted(image, admitted); !errors.Is(err, domain.ErrProjectImageIncompatible) {
			t.Fatalf("%s: err = %v, want ErrProjectImageIncompatible", name, err)
		}
	}
}

func TestAStoredRebuildRecordResolvesOnlyAnImageThatKeepsTheAdmittedOne(t *testing.T) {
	t.Parallel()
	const runID = domain.RunID("rebuilt-run")
	verified := strings.Repeat("b", 40)
	admitted := recordedTestImage(t, nil)
	rebuilt := recordedTestImage(t, func(input *domain.ProjectImageInput) {
		input.CommitSHA = verified
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
	})
	foreign := recordedTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("9", 64))
		input.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("8", 64))
	})
	record := productionRebuildRecord{
		Version: "1", RunID: runID, VerifiedSHA: verified, AdmittedImage: admitted.ID, ProjectImage: rebuilt.ID,
	}
	for name, tc := range map[string]struct {
		edit func(*productionRebuildRecord)
		want error
	}{
		"the rebuilt image":      {func(*productionRebuildRecord) {}, nil},
		"another recipe's image": {func(r *productionRebuildRecord) { r.ProjectImage = foreign.ID }, domain.ErrParentKeyMismatch},
		"another admitted image": {func(r *productionRebuildRecord) { r.AdmittedImage = foreign.ID }, domain.ErrParentKeyMismatch},
		"another commit":         {func(r *productionRebuildRecord) { r.VerifiedSHA = strings.Repeat("c", 40) }, domain.ErrParentKeyMismatch},
		"an unrecorded image": {func(r *productionRebuildRecord) {
			r.ProjectImage = domain.Digest("sha256:" + strings.Repeat("0", 64))
		}, domain.ErrParentKeyMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			stored := record
			tc.edit(&stored)
			payload, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				for _, image := range []domain.ProjectImage{admitted, rebuilt, foreign} {
					if err := tx.RecordProjectImage(t.Context(), image); err != nil {
						return err
					}
				}
				_, _, err := tx.RecordInbox(t.Context(),
					"production-rebuild-image/"+string(runID)+"/"+verified, "production_rebuild_image", payload)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			binding := productionBinding{image: admitted, run: domain.Run{ID: runID}}
			w := &productionPublicationWorkflow{store: st}
			if err := w.resolveVerificationImage(t.Context(), &binding, verified); !errors.Is(err, tc.want) {
				t.Fatalf("resolve = %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				if got := binding.verificationImage().ID; got != rebuilt.ID {
					t.Fatalf("verification image = %s, want the recorded %s", got, rebuilt.ID)
				}
			} else if binding.rebuilt != nil {
				t.Fatalf("a disagreeing record bound %s", binding.rebuilt.ImageRef)
			}
			other := productionBinding{image: admitted, run: domain.Run{ID: runID}}
			if err := w.resolveVerificationImage(t.Context(), &other, strings.Repeat("f", 40)); err != nil ||
				other.verificationImage().ID != admitted.ID {
				t.Fatalf("a commit with no record = %s, %v; want the admitted image", other.verificationImage().ImageRef, err)
			}
		})
	}
}
