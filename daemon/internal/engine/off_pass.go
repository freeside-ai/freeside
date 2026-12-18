package engine

import (
	"context"
	"errors"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
)

type researchFetches struct {
	runs      keyedrun.Group[domain.InvocationID]
	wake      *wakeSignal
	wakes     sync.WaitGroup
	mu        sync.Mutex
	done      map[domain.InvocationID]fetchedResearch
	abandoned map[domain.InvocationID]struct{}
}

type fetchedResearch struct {
	ids []domain.ArtifactID
	err error
}

func (r *researchFetches) take(
	ctx context.Context, id domain.InvocationID, fetch func(context.Context) ([]domain.ArtifactID, error),
) (ids []domain.ArtifactID, ok bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, ok := r.done[id]
	delete(r.done, id)
	if ok {
		return result.ids, true, result.err
	}
	r.wake.afterDone(&r.wakes, r.runs.Go(id, func() {
		ids, err := fetch(ctx)
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.done == nil {
			r.done = map[domain.InvocationID]fetchedResearch{}
		}
		r.done[id] = fetchedResearch{ids: ids, err: err}
	}))
	return nil, false, nil
}

func (r *researchFetches) giveUp(id domain.InvocationID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.abandoned == nil {
		r.abandoned = map[domain.InvocationID]struct{}{}
	}
	r.abandoned[id] = struct{}{}
}

func (r *researchFetches) gaveUp(id domain.InvocationID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.abandoned[id]
	return ok
}

func (r *researchFetches) wait() {
	r.runs.Wait()
	r.wakes.Wait()
}

type startChecks struct {
	runs  keyedrun.Group[startCheckKey]
	wake  *wakeSignal
	wakes sync.WaitGroup
	mu    sync.Mutex
	done  map[startCheckKey]error
}

type startCheckKey struct {
	invocation domain.InvocationID
	admission  domain.Digest
}

func (c *startChecks) take(
	ctx context.Context, id startCheckKey, check func(context.Context) error,
) (done bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err, ok := c.done[id]; ok {
		delete(c.done, id)
		return true, err
	}
	c.wake.afterDone(&c.wakes, c.runs.Go(id, func() {
		err := check(ctx)
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.done == nil {
			c.done = map[startCheckKey]error{}
		}
		c.done[id] = err
	}))
	return false, nil
}

func (c *startChecks) wait() {
	c.runs.Wait()
	c.wakes.Wait()
}

var errStartAuthorityPending = errors.New("start authority check in progress")

type offPassOutcomes struct {
	mu       sync.Mutex
	accepted int
	errs     []error
}

func (o *offPassOutcomes) record(accepted bool, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if accepted {
		o.accepted++
	}
	if err != nil {
		o.errs = append(o.errs, err)
	}
}

func (o *offPassOutcomes) collect() (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	accepted, err := o.accepted, errors.Join(o.errs...)
	o.accepted, o.errs = 0, nil
	return accepted, err
}
