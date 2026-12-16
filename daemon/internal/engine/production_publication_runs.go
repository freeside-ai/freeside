package engine

import (
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
)

type laneRuns struct {
	group  keyedrun.Group[domain.RunID]
	wake   *wakeSignal
	wakes  sync.WaitGroup
	mu     sync.Mutex
	busy   map[domain.RunID]bool
	closed bool
}

func (l *laneRuns) Go(runID domain.RunID, fn func()) <-chan struct{} {
	return l.start(runID, fn, l.wake)
}

func (l *laneRuns) start(runID domain.RunID, fn func(), wake *wakeSignal) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	if l.busy == nil {
		l.busy = map[domain.RunID]bool{}
	}
	done := l.group.Go(runID, func() {
		defer func() {
			l.mu.Lock()
			delete(l.busy, runID)
			l.mu.Unlock()
		}()
		fn()
	})
	if done != nil {
		l.busy[runID] = true
		wake.afterDone(&l.wakes, done)
	}
	return done
}

func (l *laneRuns) Busy() map[domain.RunID]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	busy := make(map[domain.RunID]bool, len(l.busy))
	for runID := range l.busy {
		busy[runID] = true
	}
	return busy
}

func (l *laneRuns) Wait() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.group.Wait()
	l.wakes.Wait()
}
