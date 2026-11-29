package signet

import (
	"context"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// ConfiguredProject is one project the daemon accepts client task
// submissions for, matching api/openapi.yaml. DisplayName is the bound
// repository's owner/repo with source name, or the project id with source
// identifier until the project is bound.
type ConfiguredProject struct {
	ProjectID   domain.ProjectID   `json:"project_id"`
	DisplayName domain.DisplayName `json:"display_name"`
}

// WithServedProjects names the projects the daemon accepts client task
// submissions for: bootstrap and heartbeat list them, workflow_policy
// projects one section for each, and a project-scope set_workflow_policy
// must name one of them. None leaves only the general workflow policy layer
// settable and lists no projects.
func WithServedProjects(projects []domain.ProjectID) Option {
	sorted := slices.Clone(projects)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	return func(s *Service) { s.servedProjects = sorted }
}

// configuredProjects resolves each served project's display name in tx,
// preserving the served set's project id order. It always returns a non-nil
// slice so JSON renders [] rather than null when no project is configured.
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
