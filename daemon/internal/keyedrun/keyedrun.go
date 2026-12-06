package keyedrun

import (
	"errors"
	"sync"
)

type Group[K comparable] struct {
	mu      sync.Mutex
	running map[K]bool
	runs    sync.WaitGroup
}

func (g *Group[K]) Go(key K, fn func()) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running[key] {
		return nil
	}
	if g.running == nil {
		g.running = map[K]bool{}
	}
	g.running[key] = true
	done := make(chan struct{})
	g.runs.Go(func() {
		defer func() {
			g.mu.Lock()
			delete(g.running, key)
			g.mu.Unlock()
			close(done)
		}()
		fn()
	})
	return done
}

func (g *Group[K]) Running(key K) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running[key]
}

func (g *Group[K]) Wait() { g.runs.Wait() }

func waitAll(done []<-chan struct{}) {
	for _, ch := range done {
		if ch != nil {
			<-ch
		}
	}
}

type Part[K comparable, V any] struct {
	Key   K
	Items []V
}

func Partition[K comparable, V any](items []V, key func(V) K) []Part[K, V] {
	var parts []Part[K, V]
	index := map[K]int{}
	for _, item := range items {
		k := key(item)
		i, seen := index[k]
		if !seen {
			i = len(parts)
			index[k] = i
			parts = append(parts, Part[K, V]{Key: k})
		}
		parts[i].Items = append(parts[i].Items, item)
	}
	return parts
}

func Run[K comparable, V any](g *Group[K], parts []Part[K, V], fn func([]V) error) error {
	var (
		mu   sync.Mutex
		errs []error
		done = make([]<-chan struct{}, 0, len(parts))
	)
	for _, part := range parts {
		done = append(done, g.Go(part.Key, func() {
			if err := fn(part.Items); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}))
	}
	waitAll(done)
	return errors.Join(errs...)
}
