package ward

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

func ReleaseAbsentRuntimeResources(
	ctx context.Context, rt Runtime, release RuntimeResourceReleaser, resources RuntimeResourceNames,
) error {
	if release == nil {
		return nil
	}
	absent, err := absentRuntimeResources(ctx, rt, resources)
	if err != nil {
		return err
	}
	if len(absent.Containers)+len(absent.Volumes)+len(absent.Networks) == 0 {
		return nil
	}
	return release(ctx, absent)
}

func absentRuntimeResources(
	ctx context.Context, rt Runtime, resources RuntimeResourceNames,
) (RuntimeResourceNames, error) {
	var absent RuntimeResourceNames
	if len(resources.Containers) > 0 {
		containers, err := rt.ListContainers(ctx)
		if err != nil {
			return RuntimeResourceNames{}, fmt.Errorf("list containers before release: %w", err)
		}
		absent.Containers = namesWithout(resources.Containers, func(name string) bool {
			return slices.ContainsFunc(containers, func(c ContainerSummary) bool { return c.ID == name })
		})
	}
	if len(resources.Volumes) > 0 {
		volumes, err := rt.ListVolumes(ctx)
		if err != nil {
			return RuntimeResourceNames{}, fmt.Errorf("list volumes before release: %w", err)
		}
		absent.Volumes = namesWithout(resources.Volumes, func(name string) bool {
			return slices.ContainsFunc(volumes, func(v VolumeSummary) bool { return v.Name == name })
		})
	}
	if len(resources.Networks) > 0 {
		networks, err := rt.ListNetworks(ctx)
		if err != nil {
			return RuntimeResourceNames{}, fmt.Errorf("list networks before release: %w", err)
		}
		absent.Networks = namesWithout(resources.Networks, func(name string) bool {
			return slices.ContainsFunc(networks, func(n NetworkSummary) bool { return n.Name == name })
		})
	}
	return absent, nil
}

func concatRuntimeResourceNames(sets ...RuntimeResourceNames) RuntimeResourceNames {
	var joined RuntimeResourceNames
	for _, set := range sets {
		joined.Containers = append(joined.Containers, set.Containers...)
		joined.Volumes = append(joined.Volumes, set.Volumes...)
		joined.Networks = append(joined.Networks, set.Networks...)
	}
	return joined
}

func namesWithout(names []string, present func(string) bool) []string {
	var absent []string
	for _, name := range names {
		if !present(name) {
			absent = append(absent, name)
		}
	}
	return absent
}

func (b *Backend) releaseHandoffNamespace(ctx context.Context, runID string) {
	releaseAfterClose(ctx, b.rt, b.cfg.ReleaseRuntimeResources, b.cfg.TeardownTimeout,
		b.cfg.Logger, runID, RuntimeResourceNamesFor(runID))
}

func releaseAfterClose(
	ctx context.Context, rt Runtime, release RuntimeResourceReleaser, timeout time.Duration,
	logger *slog.Logger, runID string, resources RuntimeResourceNames,
) {
	if release == nil {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := ReleaseAbsentRuntimeResources(releaseCtx, rt, release, resources); err != nil && logger != nil {
		logger.Warn("rig runtime names stay bound after a failed release", "run", runID, "error", err)
	}
}

func (b *Backend) ReleaseFinishedHandoffs(ctx context.Context, runIDs []string) {
	if b == nil || !b.initialized || b.cfg.ReleaseRuntimeResources == nil || b.cfg.Journal == nil ||
		len(runIDs) == 0 {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
	defer cancel()
	var finished []RuntimeResourceNames
	for _, runID := range runIDs {
		closed, err := b.handoffRecordFinished(releaseCtx, runID)
		if err != nil {
			b.warnNamesStayBound(runID, err)
			continue
		}
		if closed {
			finished = append(finished, RuntimeResourceNamesFor(runID))
		}
	}
	if len(finished) == 0 {
		return
	}
	if err := ReleaseAbsentRuntimeResources(releaseCtx, b.rt, b.cfg.ReleaseRuntimeResources,
		concatRuntimeResourceNames(finished...)); err != nil {
		b.warnNamesStayBound(strings.Join(runIDs, ","), err)
	}
}

func (b *Backend) handoffRecordFinished(ctx context.Context, runID string) (bool, error) {
	rec, err := b.cfg.Journal.Get(ctx, runID)
	switch {
	case errors.Is(err, ErrJournalRecordNotFound):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read handoff journal: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return false, err
	}
	if rec.RunID != runID {
		return false, fmt.Errorf("%w: journal returned record for run %q", ErrInvalidJournalRecord, rec.RunID)
	}
	return rec.Outcome != nil, nil
}

func (b *Backend) warnNamesStayBound(runID string, err error) {
	if b.cfg.Logger != nil {
		b.cfg.Logger.Warn("rig runtime names stay bound after a failed release", "run", runID, "error", err)
	}
}
