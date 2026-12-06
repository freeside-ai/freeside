package signet

import (
	"context"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ConfiguredProject struct {
	ProjectID   domain.ProjectID   `json:"project_id"`
	DisplayName domain.DisplayName `json:"display_name"`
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
		out = append(out, ConfiguredProject{
			ProjectID:   projectID,
			DisplayName: name,
		})
	}
	return out, nil
}
