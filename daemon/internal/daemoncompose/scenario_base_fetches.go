package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
)

type scenarioBaseFetches struct {
	world     scenarioWorld
	transport engine.PublicationTransport
	running   keyedrun.Group[domain.BaseRevision]
	ctx       context.Context
	cancel    context.CancelFunc

	mu   sync.Mutex
	done map[domain.BaseRevision]error
}

func newScenarioBaseFetches(world scenarioWorld, transport engine.PublicationTransport) *scenarioBaseFetches {
	ctx, cancel := context.WithCancel(context.Background())
	return &scenarioBaseFetches{
		world: world, transport: transport, ctx: ctx, cancel: cancel, done: map[domain.BaseRevision]error{},
	}
}

func (f *scenarioBaseFetches) fetched(base domain.BaseRevision) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.done[base]; ok {
		if err == nil {
			return nil
		}
		delete(f.done, base)
		return errors.Join(exec.ErrInputUnavailable, err)
	}
	if f.ctx.Err() == nil {
		f.running.Go(base, func() {
			err := f.fetch(base)
			f.mu.Lock()
			defer f.mu.Unlock()
			f.done[base] = err
		})
	}
	return engine.ErrBaseInputsPending
}

func (f *scenarioBaseFetches) fetch(base domain.BaseRevision) (err error) {
	project, err := f.world.repository(base.RepositoryID)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(f.world.Dir, "base-inputs-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	_, err = f.transport.FetchBase(f.ctx, project.Repo, scenarioBaseRef, base.BaseSHA, filepath.Join(dir, "checkout"))
	return err
}

func (f *scenarioBaseFetches) Close(ctx context.Context) error {
	f.mu.Lock()
	f.cancel()
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		f.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the scenario base fetches: %w", ctx.Err())
	}
}
