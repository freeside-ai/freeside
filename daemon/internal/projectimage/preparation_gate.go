package projectimage

import (
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrComposition = errors.New("configured agent image has no matching project-image record")

func ResolvePreparation(
	image domain.ProjectImage, found bool, agentImage domain.ImageRef, repo string, repositoryID int64,
) ([]string, error) {
	switch {
	case !found:
		return nil, fmt.Errorf("agent image %q: %w", agentImage, ErrComposition)
	case image.Repository != repo:
		return nil, fmt.Errorf(
			"project-image repository %q disagrees with configured %q: %w",
			image.Repository, repo, ErrComposition)
	case image.RepositoryID != repositoryID:
		return nil, fmt.Errorf(
			"project-image repository id %d disagrees with configured %d: %w",
			image.RepositoryID, repositoryID, ErrComposition)
	case !slices.Equal(image.PreparationCommand, []string{PreparationPath}):
		return nil, fmt.Errorf(
			"project-image preparation command %q is not the approved %q: %w",
			image.PreparationCommand, PreparationPath, ErrComposition)
	}
	return slices.Clone(image.PreparationCommand), nil
}
