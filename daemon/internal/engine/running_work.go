package engine

import (
	"context"
	"errors"
	"strconv"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrWorkInterrupted = errors.New("interrupted by update drain")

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

type runningWorkEntry struct {
	detail store.RestartBlockerDetail
	cancel context.CancelCauseFunc
}

type RunningWork struct {
	drainMu        sync.Mutex
	mu             sync.Mutex
	next           uint64
	inFlight       map[uint64]runningWorkEntry
	interrupted    bool
	interruptEpoch uint64
	interruptCh    chan struct{}
	keepReviews    bool
}

func (r *RunningWork) WithDrainLock(fn func() error) error {
	if r == nil {
		return fn()
	}
	r.drainMu.Lock()
	defer r.drainMu.Unlock()
	return fn()
}

func NewRunningWork() *RunningWork {
	return &RunningWork{
		inFlight:    make(map[uint64]runningWorkEntry),
		interruptCh: make(chan struct{}),
	}
}

func (r *RunningWork) Begin(kind domain.RestartBlockerKind, work RunningWorkID) (end func()) {
	if r == nil {
		return func() {}
	}
	return r.register(kind, work, nil)
}

func (r *RunningWork) BeginInterruptible(
	ctx context.Context, kind domain.RestartBlockerKind, work RunningWorkID,
) (workCtx context.Context, end func()) {
	if r == nil {
		return ctx, func() {}
	}
	workCtx, cancel := context.WithCancelCause(ctx)
	unregister := r.register(kind, work, cancel)
	var once sync.Once
	return workCtx, func() {
		once.Do(func() {
			unregister()
			cancel(nil)
		})
	}
}

func (r *RunningWork) register(
	kind domain.RestartBlockerKind, work RunningWorkID, cancel context.CancelCauseFunc,
) func() {
	r.mu.Lock()
	r.next++
	registration := r.next
	id := work.subject + ":" + work.id
	if work.id == "" {
		id = r.lowestFreeInstance(kind, work.subject)
	}
	r.inFlight[registration] = runningWorkEntry{
		detail: store.RestartBlockerDetail{Kind: kind, ID: id},
		cancel: cancel,
	}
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
		for _, entry := range r.inFlight {
			if entry.detail.Kind == kind && entry.detail.ID == id {
				taken = true
				break
			}
		}
		if !taken {
			return id
		}
	}
}

func (r *RunningWork) Interrupt() {
	if r == nil {
		return
	}
	r.mu.Lock()
	var cancels []context.CancelCauseFunc
	for key, entry := range r.inFlight {
		if entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
			delete(r.inFlight, key)
		}
	}
	r.interruptEpoch++
	if !r.interrupted {
		r.interrupted = true
		if r.interruptCh != nil {
			close(r.interruptCh)
		}
	}
	r.keepReviews = false
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel(ErrWorkInterrupted)
	}
}

func (r *RunningWork) ClearInterrupt() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.interrupted {
		r.interrupted = false
		r.interruptCh = make(chan struct{})
	}
	r.keepReviews = false
	r.mu.Unlock()
}

func (r *RunningWork) Interrupted() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.interrupted
}

func (r *RunningWork) InterruptEpoch() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.interruptEpoch
}

func (r *RunningWork) InterruptSignal() <-chan struct{} {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.interruptCh == nil {
		r.interruptCh = make(chan struct{})
		if r.interrupted {
			close(r.interruptCh)
		}
	}
	return r.interruptCh
}

func (r *RunningWork) SetKeepReviews(keep bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.keepReviews = keep
	r.mu.Unlock()
}

func (r *RunningWork) KeepReviews() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keepReviews
}

func (r *RunningWork) Details() []store.RestartBlockerDetail {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	details := make([]store.RestartBlockerDetail, 0, len(r.inFlight))
	for _, entry := range r.inFlight {
		details = append(details, entry.detail)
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

func (r *RunningWork) BeginInterruptibleUnlessDraining(
	ctx context.Context, st *store.Store, kind domain.RestartBlockerKind, work RunningWorkID,
) (workCtx context.Context, end func(), err error) {
	workCtx, end = r.BeginInterruptible(ctx, kind, work)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireNewWorkOpen(ctx)
	}); err != nil {
		end()
		return nil, nil, err
	}
	if workCtx.Err() != nil {
		cause := context.Cause(workCtx)
		end()
		return nil, nil, cause
	}
	return workCtx, end, nil
}
