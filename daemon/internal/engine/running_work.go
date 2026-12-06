package engine

import (
	"context"
	"maps"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type RunningWork struct {
	mu     sync.Mutex
	counts map[domain.RestartBlockerKind]int
}

func NewRunningWork() *RunningWork {
	return &RunningWork{counts: make(map[domain.RestartBlockerKind]int)}
}

func (r *RunningWork) Begin(kind domain.RestartBlockerKind) (end func()) {
	if r == nil {
		return func() {}
	}
	r.mu.Lock()
	r.counts[kind]++
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.counts[kind]--
			if r.counts[kind] == 0 {
				delete(r.counts, kind)
			}
			r.mu.Unlock()
		})
	}
}

func (r *RunningWork) Counts() map[domain.RestartBlockerKind]int {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.counts)
}

func (r *RunningWork) BeginUnlessDraining(
	ctx context.Context, st *store.Store, kind domain.RestartBlockerKind,
) (end func(), err error) {
	end = r.Begin(kind)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireNewWorkOpen(ctx)
	}); err != nil {
		end()
		return nil, err
	}
	return end, nil
}
