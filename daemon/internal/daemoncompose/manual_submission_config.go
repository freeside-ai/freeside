package daemoncompose

import (
	"fmt"
	"maps"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func RequireManualProjectsFit(projects map[domain.ProjectID]engine.ManualInitiator, bound runnerio.LaunchBound) error {
	for _, id := range slices.Sorted(maps.Keys(projects)) {
		if _, err := runnerio.ResolveLaunchSizes(projects[id].PolicyKeys, policySizeBound(bound)); err != nil {
			return fmt.Errorf("manual submission config project %q: %w", id, err)
		}
	}
	return nil
}
