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

// openBuildCaches opens the daemon's build cache store under its state dir,
// which the cordon denies a cordoned writer. A store that won't open is
// logged and nil, so verifications run cold: a cache only saves time.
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

// composeBuildCaches gives each upkeep's repository its build cache builds,
// for a daemon that verifies candidates. An attended one verifies none and
// builds none. The caller has set each upkeep's Running.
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

// buildCacheTrigger builds the cache of each tip image upkeep says its
// image serves, on one worker per repository. A build runs the whole
// recipe, so it never runs on an upkeep worker: the next pass would wait
// for it. A tip served while a build runs waits, and a newer one replaces
// it.
type buildCacheTrigger struct {
	workers []buildCacheWorker
}

type buildCacheWorker struct {
	caches *engine.BuildCacheUpkeep
	// pending holds at most the newest tip the worker has not taken yet.
	pending chan string
}

// newBuildCacheTrigger has a worker for each repository composeBuildCaches
// gave one, and points that repository's upkeep at it. It runs before any
// upkeep pass.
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

// tipServed hands the worker a tip and never blocks. Two passes served at
// once may leave the older tip pending; the next pass offers the newer one
// again.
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

// Run runs every worker until ctx ends, and returns once all have stopped.
// A failed build is logged; verifications run cold or from an older cache.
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
