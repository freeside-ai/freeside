package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const projectImagesVersion = "freeside-project-images-v1"

type projectImages struct {
	Version      string                 `json:"version"`
	AsOfRevision int64                  `json:"as_of_revision"`
	Projects     []projectImagesProject `json:"projects"`
}

type projectImagesProject struct {
	ProjectID       domain.ProjectID      `json:"project_id"`
	Repository      *string               `json:"repository"`
	RepositoryID    *int64                `json:"repository_id"`
	ApprovedRecipe  *domain.Digest        `json:"approved_recipe"`
	ApprovedRecipes []domain.Digest       `json:"approved_recipes"`
	AdmittedImage   *projectImagesImage   `json:"admitted_image"`
	Tip             *projectImagesTip     `json:"tip"`
	LatestRefusal   *projectImagesRefusal `json:"latest_refusal"`
}

type projectImagesImage struct {
	ID           domain.Digest   `json:"id"`
	ImageRef     domain.ImageRef `json:"image_ref"`
	CommitSHA    string          `json:"commit_sha"`
	RecipeDigest domain.Digest   `json:"recipe_digest"`
	AdvancedAt   time.Time       `json:"advanced_at"`
}

type projectImagesTip struct {
	Branch       string    `json:"branch"`
	TipSHA       string    `json:"tip_sha"`
	ObservedAt   time.Time `json:"observed_at"`
	UpkeepTipSHA *string   `json:"upkeep_tip_sha"`
}

type projectImagesRefusal struct {
	ID                  domain.Digest                     `json:"id"`
	TipSHA              string                            `json:"tip_sha"`
	Class               domain.ImageUpkeepRefusalClass    `json:"class"`
	Findings            []domain.ImageUpkeepClauseFinding `json:"findings"`
	MeasuredFromImageID domain.Digest                     `json:"measured_from_image_id"`
	RecordedAt          time.Time                         `json:"recorded_at"`
	Answered            bool                              `json:"answered"`
}

func readProjectImagesFrom(ctx context.Context, st *store.Store) (projectImages, error) {
	var images projectImages
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		images, err = readProjectImages(ctx, tx)
		return err
	})
	return images, err
}

func readProjectImages(ctx context.Context, tx *store.ReadTx) (projectImages, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return projectImages{}, err
	}
	ids, err := tx.SettingsProjects(ctx)
	if err != nil {
		return projectImages{}, err
	}
	images := projectImages{
		Version: projectImagesVersion, AsOfRevision: state.Revision,
		Projects: make([]projectImagesProject, 0, len(ids)),
	}
	for _, id := range ids {
		project, err := readProjectImagesProject(ctx, tx, id)
		if err != nil {
			return projectImages{}, fmt.Errorf("project %q: %w", id, err)
		}
		images.Projects = append(images.Projects, project)
	}
	return images, nil
}

func readProjectImagesProject(ctx context.Context, tx *store.ReadTx, id domain.ProjectID) (projectImagesProject, error) {
	out := projectImagesProject{ProjectID: id, ApprovedRecipes: []domain.Digest{}}
	record, err := tx.ProjectSettingsRecord(ctx, id)
	if err != nil {
		return projectImagesProject{}, err
	}
	recipe, set, err := record.ApprovedRecipe()
	if err != nil {
		return projectImagesProject{}, err
	}
	if set {
		out.ApprovedRecipe = &recipe
	}
	project, err := tx.GetProject(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return projectImagesProject{}, err
	}
	out.Repository, out.RepositoryID = &project.Repo, &project.RepositoryID
	approved, err := tx.EffectiveApprovedRecipes(ctx, project.RepositoryID)
	if err != nil {
		return projectImagesProject{}, err
	}
	for digest := range approved {
		out.ApprovedRecipes = append(out.ApprovedRecipes, digest)
	}
	slices.Sort(out.ApprovedRecipes)
	pointer, image, found, err := tx.GetAdmittedImagePointer(ctx, project.RepositoryID, domain.HarnessClientClaudeCode)
	if err != nil {
		return projectImagesProject{}, err
	}
	if found {
		out.AdmittedImage = &projectImagesImage{
			ID: image.ID, ImageRef: image.ImageRef, CommitSHA: image.CommitSHA,
			RecipeDigest: image.RecipeDigest, AdvancedAt: pointer.AdvancedAt,
		}
	}
	observation, found, err := tx.GetRepositoryTipObservation(ctx, project.RepositoryID)
	if err != nil {
		return projectImagesProject{}, err
	}
	if found {
		out.Tip = &projectImagesTip{
			Branch: observation.Branch, TipSHA: observation.TipSHA, ObservedAt: observation.ObservedAt,
		}
		if observation.UpkeepTipSHA != "" {
			out.Tip.UpkeepTipSHA = &observation.UpkeepTipSHA
		}
	}
	out.LatestRefusal, err = latestClaudeCodeRefusal(ctx, tx, project.RepositoryID)
	return out, err
}

func latestClaudeCodeRefusal(ctx context.Context, tx *store.ReadTx, repositoryID int64) (*projectImagesRefusal, error) {
	refusals, err := tx.ListImageUpkeepRefusals(ctx, repositoryID)
	if err != nil {
		return nil, err
	}
	for _, refusal := range slices.Backward(refusals) {
		if refusal.Harness != domain.HarnessClientClaudeCode {
			continue
		}
		adoptions, err := tx.ListImagePolicyAdoptions(ctx, repositoryID)
		if err != nil {
			return nil, err
		}
		return &projectImagesRefusal{
			ID: refusal.ID, TipSHA: refusal.TipSHA, Class: refusal.Class,
			Findings:            append([]domain.ImageUpkeepClauseFinding{}, refusal.Findings...),
			MeasuredFromImageID: refusal.MeasuredFromImageID, RecordedAt: refusal.RecordedAt,
			Answered: slices.ContainsFunc(adoptions, func(adoption domain.ImagePolicyAdoption) bool {
				return adoption.RefusalRecordID == refusal.ID
			}),
		}, nil
	}
	return nil, nil
}
