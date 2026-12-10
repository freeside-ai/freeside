package ward

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const runtimeReadRetries = 10

type retryingReadRuntime struct {
	Runtime
	pollInterval time.Duration
	sleep        func(context.Context, time.Duration) error
	logger       *slog.Logger
}

func withReadRetry(rt Runtime, cfg Config) Runtime {
	return retryingReadRuntime{Runtime: rt, pollInterval: cfg.PollInterval, sleep: cfg.Sleep, logger: cfg.Logger}
}

func (r retryingReadRuntime) Inspect(ctx context.Context, id string) (InspectReport, error) {
	return retryRead(ctx, r, "inspect", id, func() (InspectReport, error) { return r.Runtime.Inspect(ctx, id) })
}

func (r retryingReadRuntime) Stats(ctx context.Context, id string) (ContainerStats, error) {
	return retryRead(ctx, r, "stats", id, func() (ContainerStats, error) { return r.Runtime.Stats(ctx, id) })
}

func (r retryingReadRuntime) ListContainers(ctx context.Context) ([]ContainerSummary, error) {
	return retryRead(ctx, r, "list", "", func() ([]ContainerSummary, error) { return r.Runtime.ListContainers(ctx) })
}

func (r retryingReadRuntime) ListVolumes(ctx context.Context) ([]VolumeSummary, error) {
	return retryRead(ctx, r, "volume list", "", func() ([]VolumeSummary, error) { return r.Runtime.ListVolumes(ctx) })
}

func (r retryingReadRuntime) ListNetworks(ctx context.Context) ([]NetworkSummary, error) {
	return retryRead(ctx, r, "network list", "", func() ([]NetworkSummary, error) { return r.Runtime.ListNetworks(ctx) })
}

func (r retryingReadRuntime) InspectVolume(ctx context.Context, name string) (VolumeSummary, error) {
	return retryRead(ctx, r, "volume inspect", name, func() (VolumeSummary, error) {
		return r.Runtime.InspectVolume(ctx, name)
	})
}

func (r retryingReadRuntime) InspectNetwork(ctx context.Context, name string) (NetworkReport, error) {
	return retryRead(ctx, r, "network inspect", name, func() (NetworkReport, error) {
		return r.Runtime.InspectNetwork(ctx, name)
	})
}

func retryRead[T any](
	ctx context.Context, r retryingReadRuntime, call, target string, read func() (T, error),
) (T, error) {
	for attempt := 1; ; attempt++ {
		got, err := read()
		if err == nil || !errors.Is(err, errRuntimeReadExited) {
			return got, err
		}
		r.logFailedRead(call, target, attempt, err)
		if attempt > runtimeReadRetries {
			return got, err
		}
		if r.sleep(ctx, r.pollInterval) != nil {
			return got, err
		}
	}
}

func (r retryingReadRuntime) logFailedRead(call, target string, attempt int, err error) {
	if r.logger == nil {
		return
	}
	stderr := ""
	if tail := runtimeReadStderr(err); len(tail) > 0 {
		stderr = domain.ScreenFailureEvidence(string(tail))
	}
	r.logger.Warn("container runtime read failed",
		"call", call, "target", target, "attempt", attempt, "error", err, "stderr", stderr)
}
