package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
)

var ErrProjectImageBuilderBusy = errors.New("the project-image builder is busy with other builds")

type projectImageBuildGate struct {
	mu      sync.Mutex
	held    int
	waiters []chan struct{}
}

func (g *projectImageBuildGate) free(limit int) bool {
	return g.held < max(limit, 1) && len(g.waiters) == 0
}

func (g *projectImageBuildGate) tryAcquire(limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.free(limit) {
		return false
	}
	g.held++
	return true
}

func (g *projectImageBuildGate) tryAcquireAll(limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held != 0 || len(g.waiters) != 0 {
		return false
	}
	g.held = max(limit, 1)
	return true
}

func (g *projectImageBuildGate) acquire(ctx context.Context, limit int) error {
	g.mu.Lock()
	if g.free(limit) {
		g.held++
		g.mu.Unlock()
		return nil
	}
	turn := make(chan struct{})
	g.waiters = append(g.waiters, turn)
	g.mu.Unlock()
	select {
	case <-turn:
		return nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	if index := slices.Index(g.waiters, turn); index >= 0 {
		g.waiters = slices.Delete(g.waiters, index, index+1)
		g.mu.Unlock()
		return context.Cause(ctx)
	}
	g.mu.Unlock()
	g.release()
	return context.Cause(ctx)
}

func (g *projectImageBuildGate) release() {
	g.releaseAll(1)
}

func (g *projectImageBuildGate) releaseAll(limit int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for range max(limit, 1) {
		if len(g.waiters) == 0 {
			g.held--
			continue
		}
		next := g.waiters[0]
		g.waiters = g.waiters[1:]
		close(next)
	}
}
