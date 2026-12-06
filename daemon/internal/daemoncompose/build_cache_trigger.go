package daemoncompose

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
)

func openBuildCaches(stateDir string, logger *slog.Logger) *buildcache.Store {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	caches, err := buildcache.Open(filepath.Join(stateDir, "build-caches"), logger)
	if err != nil {
		logger.Error("build caches are unavailable; verifications run cold", "error", err)
		return nil
	}
	return caches
}

func composeBuildCaches(
	upkeeps imageUpkeeps, caches *buildcache.Store, cfg ClaudeStartupConfig, wiring *ClaudeComposition,
	memory *engine.DaemonMemory, scratchDir string,
) {
	if caches == nil || cfg.Claude.OperatingMode != domain.ModeUnattended {
		return
	}
	for at := range upkeeps {
		projects := slices.Clone(upkeeps[at].loop.Projects)
		if served := upkeeps[at].loop.Project; served != "" && !slices.Contains(projects, served) {
			projects = append(projects, served)
		}
		upkeeps[at].caches = &engine.BuildCacheUpkeep{
			Image: upkeeps[at].upkeep, Caches: caches, ScratchDir: scratchDir,
			ApprovedRecipes: cfg.ApprovedRecipes, Projects: projects,
			ProjectAuthority: wiring.projectAuthority, Memory: memory,
		}
	}
}

type buildCacheTrigger struct {
	workers []buildCacheWorker
}

type buildCacheWorker struct {
	caches  *engine.BuildCacheUpkeep
	pending chan string
}

func newBuildCacheTrigger(upkeeps imageUpkeeps) *buildCacheTrigger {
	t := &buildCacheTrigger{}
	for _, served := range upkeeps {
		if served.caches == nil {
			continue
		}
		worker := buildCacheWorker{caches: served.caches, pending: make(chan string, 1)}
		served.upkeep.TipServed = worker.tipServed
		t.workers = append(t.workers, worker)
	}
	return t
}

func (w buildCacheWorker) tipServed(tipSHA string) {
	for {
		select {
		case w.pending <- tipSHA:
			return
		default:
		}
		select {
		case <-w.pending:
		default:
		}
	}
}

func (t *buildCacheTrigger) Run(ctx context.Context, logger *slog.Logger) {
	var workers sync.WaitGroup
	for _, worker := range t.workers {
		workers.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case tipSHA := <-worker.pending:
					if err := worker.caches.Build(ctx, tipSHA); err != nil && ctx.Err() == nil {
						logger.Warn("build cache build failed",
							"repository_id", worker.caches.Image.RepositoryID, "tip_sha", tipSHA, "error", err)
					}
				}
			}
		})
	}
	workers.Wait()
}
