package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
)

type recheckBackoff struct {
	next, limit time.Duration
}

var installedContainerCLIRecheck = recheckBackoff{next: 15 * time.Second, limit: 10 * time.Minute}

func containerCLIProbe(h *daemon, logger *slog.Logger) func(context.Context) bool {
	missing := h.missingContainerCLI
	if missing == nil {
		return nil
	}
	return func(ctx context.Context) bool {
		if ctx.Err() != nil {
			return false
		}
		back, err := daemoncompose.ContainerCLIWorthRetrying(ctx, h.Store, missing)
		h.ContainerCLIRecheck.Observe(time.Now())
		if err != nil {
			if logger != nil {
				logger.Warn("could not check for the missing container CLI; checking again later",
					"path", missing.Path, "error", err)
			}
			return false
		}
		return back
	}
}

func awaitContainerCLI(
	ctx context.Context, back func(context.Context) bool, backoff *recheckBackoff, served <-chan error,
) (error, bool) {
	for {
		timer := time.NewTimer(backoff.next)
		select {
		case err := <-served:
			timer.Stop()
			return err, true
		case <-timer.C:
		}
		backoff.next = min(backoff.next*2, backoff.limit)
		if back(ctx) {
			return nil, false
		}
	}
}
