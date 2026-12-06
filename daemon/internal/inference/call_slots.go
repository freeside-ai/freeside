package inference

import (
	"context"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type callSlotKey struct {
	pool domain.UsagePoolID
	site string
}

type callSlots struct {
	mu    sync.Mutex
	state map[callSlotKey]*callSlotState
}

type callSlotState struct {
	running int
	limit   int
	waiters []chan struct{}
}

func newCallSlots() *callSlots {
	return &callSlots{state: map[callSlotKey]*callSlotState{}}
}

func (s *callSlots) acquire(ctx context.Context, key callSlotKey, limit int) (waited bool, err error) {
	s.mu.Lock()
	state := s.state[key]
	if state == nil {
		state = &callSlotState{}
		s.state[key] = state
	}
	state.limit = limit
	s.promoteLocked(state)
	if len(state.waiters) == 0 && state.running < state.limit {
		state.running++
		s.mu.Unlock()
		return false, nil
	}
	granted := make(chan struct{})
	state.waiters = append(state.waiters, granted)
	s.mu.Unlock()

	select {
	case <-granted:
		return true, nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	for index, waiter := range state.waiters {
		if waiter == granted {
			state.waiters = append(state.waiters[:index], state.waiters[index+1:]...)
			s.forgetLocked(key, state)
			s.mu.Unlock()
			return true, ctx.Err()
		}
	}
	s.mu.Unlock()
	s.release(key)
	return true, ctx.Err()
}

func (s *callSlots) release(key callSlotKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state[key]
	state.running--
	s.promoteLocked(state)
	s.forgetLocked(key, state)
}

func (s *callSlots) promoteLocked(state *callSlotState) {
	for len(state.waiters) > 0 && state.running < state.limit {
		close(state.waiters[0])
		state.waiters = state.waiters[1:]
		state.running++
	}
}

func (s *callSlots) forgetLocked(key callSlotKey, state *callSlotState) {
	if state.running == 0 && len(state.waiters) == 0 {
		delete(s.state, key)
	}
}
