package engine

import (
	"context"
	"strconv"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type RunningWorkID struct {
	subject string
	id      string
}

func InvocationWork(id domain.InvocationID) RunningWorkID {
	return RunningWorkID{subject: "invocation", id: string(id)}
}

func RunWork(id domain.RunID) RunningWorkID {
	return RunningWorkID{subject: "run", id: string(id)}
}

func ReservationWork(id domain.InvocationID) RunningWorkID {
	return RunningWorkID{subject: "reservation", id: string(id)}
}

func OperationWork(name string) RunningWorkID {
	return RunningWorkID{subject: name}
}

type RunningWork struct {
	mu       sync.Mutex
	next     uint64
	inFlight map[uint64]store.RestartBlockerDetail
}

func NewRunningWork() *RunningWork {
	return &RunningWork{inFlight: make(map[uint64]store.RestartBlockerDetail)}
}

func (r *RunningWork) Begin(kind domain.RestartBlockerKind, work RunningWorkID) (end func()) {
	if r == nil {
		return func() {}
	}
	r.mu.Lock()
	r.next++
	registration := r.next
	id := work.subject + ":" + work.id
	if work.id == "" {
		id = r.lowestFreeInstance(kind, work.subject)
	}
	r.inFlight[registration] = store.RestartBlockerDetail{Kind: kind, ID: id}
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.inFlight, registration)
			r.mu.Unlock()
		})
	}
}

func (r *RunningWork) lowestFreeInstance(kind domain.RestartBlockerKind, operation string) string {
	for instance := 1; ; instance++ {
		id := operation + ":" + strconv.Itoa(instance)
		taken := false
		for _, detail := range r.inFlight {
			if detail.Kind == kind && detail.ID == id {
				taken = true
				break
			}
		}
		if !taken {
			return id
		}
	}
}

func (r *RunningWork) Details() []store.RestartBlockerDetail {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	details := make([]store.RestartBlockerDetail, 0, len(r.inFlight))
	for _, detail := range r.inFlight {
		details = append(details, detail)
	}
	return details
}

func (r *RunningWork) Counts() map[domain.RestartBlockerKind]int {
	if r == nil {
		return nil
	}
	counts := make(map[domain.RestartBlockerKind]int)
	for _, detail := range r.Details() {
		counts[detail.Kind]++
	}
	return counts
}

func (r *RunningWork) BeginUnlessDraining(
	ctx context.Context, st *store.Store, kind domain.RestartBlockerKind, work RunningWorkID,
) (end func(), err error) {
	end = r.Begin(kind, work)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireNewWorkOpen(ctx)
	}); err != nil {
		end()
		return nil, err
	}
	return end, nil
}
