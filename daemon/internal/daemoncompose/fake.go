package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	DefaultFakeRunID     domain.RunID     = "run-walking-skeleton"
	defaultFakeProjectID domain.ProjectID = "project-walking-skeleton"
)

func ComposeFakeWorkflow(
	st *store.Store, attention *signet.Service, driver exec.StageDriver,
	lock *daemonlock.Lock, bound runnerio.LaunchBound, running *engine.RunningWork, logger *slog.Logger,
) (*engine.Engine, error) {
	walkingSkeletonOptions := []engine.Option{
		engine.WithDaemonLock(lock), engine.WithMachineCapacity(bound), engine.WithRunningWork(running),
	}
	if logger != nil {
		walkingSkeletonOptions = append(walkingSkeletonOptions, engine.WithLogger(logger))
	}
	return engine.New(st, attention, driver, walkingSkeletonOptions...)
}

func SeedWalkingSkeleton(parent context.Context, workflow *engine.Engine) error {
	if _, err := workflow.StartFakeRun(parent, engine.FakeRunSpec{
		RunID: DefaultFakeRunID, ProjectID: defaultFakeProjectID,
		SpecDigest: "sha256:walking-skeleton-spec", PolicyDigest: "sha256:walking-skeleton-policy",
	}); err != nil {
		return fmt.Errorf("seed walking-skeleton run: %w", err)
	}
	return nil
}
