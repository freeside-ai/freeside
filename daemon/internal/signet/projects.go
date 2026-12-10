package signet

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ConfiguredProject struct {
	ProjectID   domain.ProjectID   `json:"project_id"`
	DisplayName domain.DisplayName `json:"display_name"`
	Repo        *string            `json:"repo"`
}

func WithServedProjects(projects []domain.ProjectID) Option {
	sorted := slices.Clone(projects)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	return func(s *Service) { s.servedProjects = sorted }
}

func configuredProjects(
	ctx context.Context, tx *store.ReadTx, projects []domain.ProjectID,
) ([]ConfiguredProject, error) {
	out := make([]ConfiguredProject, 0, len(projects))
	for _, projectID := range projects {
		name, err := tx.ProjectDisplayName(ctx, projectID)
		if err != nil {
			return nil, fmt.Errorf("project %q display name: %w", projectID, err)
		}
		repo, err := boundRepository(ctx, tx, projectID)
		if err != nil {
			return nil, err
		}
		out = append(out, ConfiguredProject{
			ProjectID:   projectID,
			DisplayName: name,
			Repo:        repo,
		})
	}
	return out, nil
}

func boundRepository(ctx context.Context, tx *store.ReadTx, projectID domain.ProjectID) (*string, error) {
	project, err := tx.GetProject(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("project %q repository: %w", projectID, err)
	}
	return &project.Repo, nil
}
