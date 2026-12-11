package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
)

type imageUpkeepTrigger struct {
	workers map[int64]*imageUpkeepWorker
}

type imageUpkeepWorker struct {
	upkeep  *engine.ImageUpkeep
	pending chan domain.RepositoryTipObservation
	rerun   chan struct{}
}

func newImageUpkeepTrigger(upkeeps ...*engine.ImageUpkeep) *imageUpkeepTrigger {
	t := &imageUpkeepTrigger{workers: make(map[int64]*imageUpkeepWorker, len(upkeeps))}
	for _, upkeep := range upkeeps {
		t.workers[upkeep.RepositoryID] = &imageUpkeepWorker{
			upkeep:  upkeep,
			pending: make(chan domain.RepositoryTipObservation, 1),
			rerun:   make(chan struct{}, 1),
		}
	}
	return t
}

func (t *imageUpkeepTrigger) Wake() {
	for _, worker := range t.workers {
		select {
		case worker.rerun <- struct{}{}:
		default:
		}
	}
}

func upkeepTipAdvance(
	cfg ClaudeDriverConfig, trigger *imageUpkeepTrigger,
) func(context.Context, domain.RepositoryTipObservation) error {
	noImage := cfg.noImageRepositoryIDs()
	return func(ctx context.Context, observation domain.RepositoryTipObservation) error {
		if noImage[observation.RepositoryID] {
			return nil
		}
		return trigger.tipAdvanced(ctx, observation)
	}
}

func (t *imageUpkeepTrigger) tipAdvanced(_ context.Context, observation domain.RepositoryTipObservation) error {
	worker, ok := t.workers[observation.RepositoryID]
	if !ok {
		return fmt.Errorf("image upkeep serves no repository %d: %w",
			observation.RepositoryID, domain.ErrRepositoryIdentityMismatch)
	}
	for {
		select {
		case worker.pending <- observation:
			return nil
		default:
		}
		select {
		case <-worker.pending:
		default:
		}
	}
}

func (t *imageUpkeepTrigger) Run(ctx context.Context, logger *slog.Logger) {
	var workers sync.WaitGroup
	for _, worker := range t.workers {
		workers.Go(func() {
			worker.run(ctx, logger.With("repository_id", worker.upkeep.RepositoryID))
		})
	}
	workers.Wait()
}

func (w *imageUpkeepWorker) run(ctx context.Context, logger *slog.Logger) {
	if err := w.upkeep.RunAll(ctx); err != nil && ctx.Err() == nil {
		logger.Warn("image upkeep start pass failed", "error", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case observation := <-w.pending:
			if err := w.upkeep.TipAdvanced(ctx, observation.RepositoryID, observation.TipSHA); err != nil &&
				ctx.Err() == nil {
				logger.Warn("image upkeep tip pass failed", "tip_sha", observation.TipSHA, "error", err)
			}
		case <-w.rerun:
			if err := w.upkeep.RunAll(ctx); err != nil && ctx.Err() == nil {
				logger.Warn("image upkeep adoption pass failed", "error", err)
			}
		}
	}
}
