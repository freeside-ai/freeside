package ward

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// NeverLaunched proves the ward holds nothing of a warded invocation that was
// recorded but never launched: no handoff journal record, and no runtime
// object under any name the handoff or the pre-job probe could have used. It
// is evidence that confirms a task Stop, so it is a Tier A gate, and every
// unclear answer is a refusal that names its cause. A nil return is the only
// pass. It deletes, stops, and reaps nothing.
//
// It checks, in order:
//
//   - The journal answers ErrJournalRecordNotFound for runID. Any record, open
//     or closed, means a handoff began and only its own teardown proof applies.
//   - The container, volume, and network lists each succeed and name none of
//     RuntimeResourceNamesFor(runID), nor the pre-job container of id.
//   - A direct inspect returns none of those containers or volumes, because a
//     list can omit a surviving object. An inspect error alone can't fail the
//     proof: the runtime reports absence and other inspect failures alike, so
//     the list that succeeded without the name is the absence evidence.
//   - The journal still answers ErrJournalRecordNotFound, so no handoff began
//     during the reads.
//   - ctx is still live. An expired context fails every inspect, and a failed
//     inspect otherwise counts as absence.
//
// The caller owns what makes the answer final: no Start of the invocation is
// in progress or can begin (the Stop's fence), and no stage intent exists for
// it. runID must be the run ID a handoff of id would use. The ownership label
// isn't compared, because without a journal record there is no token to
// compare: any object under one of these daemon-owned names refuses the proof.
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

// requireNoHandoffRecord passes only on the journal's own not-found answer.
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
