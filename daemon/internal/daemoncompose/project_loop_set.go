package daemoncompose

import (
	"context"
	"slices"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type projectLoopSet[T any] struct {
	mu      sync.Mutex
	order   []domain.ProjectID
	items   map[domain.ProjectID]T
	running map[domain.ProjectID]projectLoopRun
	ctx     context.Context
	loop    func(context.Context, T)
	runs    sync.WaitGroup
}

type projectLoopRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *projectLoopSet[T]) get(project domain.ProjectID) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[project]
	return item, ok
}

func (s *projectLoopSet[T]) list() []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]T, 0, len(s.order))
	for _, project := range s.order {
		items = append(items, s.items[project])
	}
	return items
}

func (s *projectLoopSet[T]) projects() []domain.ProjectID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.order)
}

func (s *projectLoopSet[T]) add(project domain.ProjectID, item T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[project]; ok {
		return
	}
	if s.items == nil {
		s.items = map[domain.ProjectID]T{}
	}
	s.order = append(s.order, project)
	s.items[project] = item
	if s.ctx != nil {
		s.start(project, item)
	}
}

func (s *projectLoopSet[T]) remove(project domain.ProjectID) {
	s.mu.Lock()
	run, running := s.running[project]
	delete(s.running, project)
	delete(s.items, project)
	s.order = slices.DeleteFunc(s.order, func(p domain.ProjectID) bool { return p == project })
	s.mu.Unlock()
	if running {
		run.cancel()
		<-run.done
	}
}

func (s *projectLoopSet[T]) run(ctx context.Context, loop func(context.Context, T)) {
	s.mu.Lock()
	s.ctx, s.loop = ctx, loop
	for _, project := range s.order {
		s.start(project, s.items[project])
	}
	s.mu.Unlock()
	<-ctx.Done()
	s.mu.Lock()
	s.ctx = nil
	for _, run := range s.running {
		run.cancel()
	}
	s.running = nil
	s.mu.Unlock()
	s.runs.Wait()
}

func (s *projectLoopSet[T]) start(project domain.ProjectID, item T) {
	ctx, cancel := context.WithCancel(s.ctx)
	run := projectLoopRun{cancel: cancel, done: make(chan struct{})}
	if s.running == nil {
		s.running = map[domain.ProjectID]projectLoopRun{}
	}
	s.running[project] = run
	loop := s.loop
	s.runs.Go(func() {
		defer close(run.done)
		defer cancel()
		loop(ctx, item)
	})
}
