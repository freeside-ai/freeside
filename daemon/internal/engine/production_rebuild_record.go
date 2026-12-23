package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	productionRebuildImageKind = "production_rebuild_image"
	productionRebuildVersion   = "1"
	projectPreparationPath     = "/usr/local/bin/freeside-project-prepare"
)

type productionRebuildRecord struct {
	Version       string        `json:"version"`
	RunID         domain.RunID  `json:"run_id"`
	VerifiedSHA   string        `json:"verified_sha"`
	AdmittedImage domain.Digest `json:"admitted_image"`
	ProjectImage  domain.Digest `json:"project_image"`
}

func productionRebuildKey(kind string, runID domain.RunID, verifiedSHA string) string {
	return strings.ReplaceAll(kind, "_", "-") + "/" + string(runID) + "/" + verifiedSHA
}

func rebuiltImageKeepsAdmitted(image, admitted domain.ProjectImage) error {
	if err := image.Validate(); err != nil {
		return err
	}
	if image.ID == admitted.ID || image.Repository != admitted.Repository ||
		image.RepositoryID != admitted.RepositoryID ||
		image.RecipeDigest != admitted.RecipeDigest ||
		image.BaseImageRef != admitted.BaseImageRef ||
		image.InputLayout() != admitted.InputLayout() ||
		!slices.Equal(image.PreparationCommand, []string{projectPreparationPath}) {
		return fmt.Errorf("%w: image %s does not keep what admitted image %s binds",
			domain.ErrProjectImageIncompatible, image.ImageRef, admitted.ImageRef)
	}
	return nil
}

func (b productionBinding) verificationImage() domain.ProjectImage {
	if b.rebuilt != nil {
		return *b.rebuilt
	}
	return b.image
}

func (w *productionPublicationWorkflow) resolveVerificationImage(
	ctx context.Context, binding *productionBinding, verifiedSHA string,
) error {
	binding.rebuilt = nil
	if binding.recipeBinding != nil {
		return nil
	}
	key := productionRebuildKey(productionRebuildImageKind, binding.run.ID, verifiedSHA)
	var rebuilt domain.ProjectImage
	found := false
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var record productionRebuildRecord
		if entry.Kind != productionRebuildImageKind {
			return domain.ErrParentKeyMismatch
		}
		if err := strictjson.Decode(
			entry.Payload, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		if record != (productionRebuildRecord{
			Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: verifiedSHA,
			AdmittedImage: binding.image.ID, ProjectImage: record.ProjectImage,
		}) {
			return domain.ErrParentKeyMismatch
		}
		rebuilt, err = tx.GetProjectImage(ctx, record.ProjectImage)
		if errors.Is(err, store.ErrNotFound) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		found = err == nil
		return err
	})
	if err != nil {
		return fmt.Errorf("load rebuilt project-image binding for %s: %w", verifiedSHA, err)
	}
	if !found {
		return nil
	}
	if err := rebuiltImageKeepsAdmitted(rebuilt, binding.image); err != nil {
		return fmt.Errorf("rebuilt project-image binding for %s names %s, which does not keep what the admitted image binds: %w",
			verifiedSHA, rebuilt.ImageRef, domain.ErrParentKeyMismatch)
	}
	binding.rebuilt = &rebuilt
	return nil
}
