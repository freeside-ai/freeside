package ward

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (b *Backend) NeverLaunched(ctx context.Context, runID string, id domain.InvocationID) error {
	if b == nil || !b.initialized {
		return fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if b.cfg.Journal == nil {
		return fmt.Errorf("%w: handoff journal is required", ErrInvalidConfig)
	}
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("run id %q does not match %s", runID, runIDPattern)
	}
	if id == "" {
		return errors.New("invocation id is required")
	}
	if err := b.requireNoHandoffRecord(ctx, runID); err != nil {
		return err
	}
	names := RuntimeResourceNamesFor(runID)
	names.Containers = append(slices.Clone(names.Containers), PreJobContainerNameForInvocation(id))

	containers, err := b.rt.ListContainers(ctx)
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, c := range containers {
		if slices.Contains(names.Containers, c.ID) {
			return fmt.Errorf("container %q is present", c.ID)
		}
	}
	volumes, err := b.rt.ListVolumes(ctx)
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	for _, v := range volumes {
		if slices.Contains(names.Volumes, v.Name) {
			return fmt.Errorf("volume %q is present", v.Name)
		}
	}
	networks, err := b.rt.ListNetworks(ctx)
	if err != nil {
		return fmt.Errorf("list networks: %w", err)
	}
	for _, n := range networks {
		if slices.Contains(names.Networks, n.Name) {
			return fmt.Errorf("network %q is present", n.Name)
		}
	}

	for _, name := range names.Containers {
		if _, err := b.rt.Inspect(ctx, name); err == nil {
			return fmt.Errorf("container %q is present, though the list omits it", name)
		}
	}
	for _, name := range names.Volumes {
		if _, err := b.rt.InspectVolume(ctx, name); err == nil {
			return fmt.Errorf("volume %q is present, though the list omits it", name)
		}
	}
	if err := b.requireNoHandoffRecord(ctx, runID); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("runtime reads did not finish: %w", err)
	}
	return nil
}

func (b *Backend) requireNoHandoffRecord(ctx context.Context, runID string) error {
	_, err := b.cfg.Journal.Get(ctx, runID)
	switch {
	case errors.Is(err, ErrJournalRecordNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("inspect handoff journal for %q: %w", runID, err)
	}
	return fmt.Errorf("handoff journal holds a record for %q", runID)
}
