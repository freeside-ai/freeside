package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// ErrProjectImageBuilderBusy reports that the project-image build gate or the
// host's image builder VM turn is held by another build. The lane and operator
// release do not wait: the lane retries on its next pass, and the operator
// release reports the row busy.
var ErrProjectImageBuilderBusy = errors.New("the project-image builder is busy with other builds")

// projectImageBuildGate lets at most a limit of project-image builds run at
// once per daemon (plan §5.7, Project-image upkeep); a limit below one means
// one. Upkeep and the publication lane share it through their one
// ProjectImageRebuild. A slot bounds a build's whole run; the host's one
// builder VM is a separate turn the builder takes (projectimage), and one
// repository's builds still take turns on its pointer. A waiter takes a
// slot in the order it asked, oldest first; a publication rebuild never
// waits, so a build in progress never holds the lane. Operator re-proofs of
// left builds and registries take every slot exclusively without waiting
// (tryAcquireAll / releaseAll) so no build runs beside them. The zero value
// is an open gate.
type projectImageBuildGate struct {
	mu   sync.Mutex
	held int
	// waiters are the turns of blocked acquirers, oldest first. Release
	// hands a slot to the head by closing its channel, so a waiter never
	// races a newcomer for it.
	waiters []chan struct{}
}

// free reports whether a slot is free for a newcomer under limit: one is
// unheld and nobody waits for one. The caller holds g.mu.
func (g *projectImageBuildGate) free(limit int) bool {
	return g.held < max(limit, 1) && len(g.waiters) == 0
}

// tryAcquire takes a slot only when one is free and nobody waits for one.
func (g *projectImageBuildGate) tryAcquire(limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.free(limit) {
		return false
	}
	g.held++
	return true
}

// tryAcquireAll takes every slot under limit (at least one) only when no slot
// is held and nobody waits for one, excluding every build until the matching
// releaseAll.
func (g *projectImageBuildGate) tryAcquireAll(limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held != 0 || len(g.waiters) != 0 {
		return false
	}
	g.held = max(limit, 1)
	return true
}

// acquire waits for a slot behind every earlier waiter, or until ctx ends.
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
	// A slot was handed over as ctx ended; pass it on.
	g.release()
	return context.Cause(ctx)
}

// release hands the caller's slot to the oldest waiter, or frees it.
func (g *projectImageBuildGate) release() {
	g.releaseAll(1)
}

// releaseAll hands each slot tryAcquireAll took (at least one) to the oldest
// waiter in order, or frees it.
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
