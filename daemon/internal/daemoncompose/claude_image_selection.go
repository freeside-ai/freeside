package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const (
	followerRetryBackoff    = 5 * time.Minute
	followerRetryBackoffCap = time.Hour
)

const adapterProofRetries = 3

type followerConfig struct {
	ProveHeld  func(context.Context) (ran bool, err error)
	AfterProof func(context.Context)
	Logger     *slog.Logger
}

type conformanceFollower struct {
	cfg followerConfig

	passMu sync.Mutex

	mu         sync.Mutex
	retries    int
	retryEpoch int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newConformanceFollower(cfg followerConfig) *conformanceFollower {
	ctx, cancel := context.WithCancel(context.Background())
	return &conformanceFollower{cfg: cfg, ctx: ctx, cancel: cancel}
}

func (f *conformanceFollower) retryAdapterProof() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() != nil || f.cfg.ProveHeld == nil {
		return
	}
	f.retryEpoch++
	f.retries++
	if f.retries > adapterProofRetries {
		f.cfg.Logger.Warn("an adapter proof didn't finish on any retry; the launches it covers stay held "+
			"until the next scheduled conformance pass or a restart", "retries", adapterProofRetries)
		return
	}
	wait := followerBackoff(f.retries)
	f.cfg.Logger.Warn("an adapter proof didn't finish; the daemon retries it after a backoff",
		"retry", f.retries, "max_retries", adapterProofRetries, "wait", wait)
	f.wg.Add(1)
	go f.adapterRetry(f.retryEpoch, wait)
}

func (f *conformanceFollower) adapterRetry(epoch int, wait time.Duration) {
	defer f.wg.Done()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-f.ctx.Done():
		return
	}
	f.passMu.Lock()
	defer f.passMu.Unlock()
	f.mu.Lock()
	overtaken := epoch != f.retryEpoch
	f.mu.Unlock()
	if overtaken {
		return
	}
	if f.settleAdapterProofs(f.ctx) {
		f.afterProof(f.ctx)
	}
}

func (f *conformanceFollower) settleAdapterProofs(ctx context.Context) (settled bool) {
	pending, settled := f.proveHeld(ctx)
	if pending {
		f.retryAdapterProof()
	} else {
		f.endAdapterRetries()
	}
	return settled
}

func (f *conformanceFollower) afterProof(ctx context.Context) {
	if f.cfg.AfterProof != nil {
		f.cfg.AfterProof(ctx)
	}
}

func (f *conformanceFollower) proveHeld(ctx context.Context) (pending, settled bool) {
	if f.cfg.ProveHeld == nil || ctx.Err() != nil {
		return false, false
	}
	ran, err := f.cfg.ProveHeld(ctx)
	switch {
	case adapterProofRetryable(err):
		return true, false
	case err != nil:
		f.cfg.Logger.Warn("the cordoned adapter proof failed; the cordoned launches it covers stay held until the next scheduled "+
			"conformance pass or a restart", "error", err)
	}
	return false, ran
}

func (f *conformanceFollower) endAdapterRetries() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retries = 0
	f.retryEpoch++
}

func followerBackoff(failures int) time.Duration {
	backoff := followerRetryBackoff
	for i := 1; i < failures && backoff < followerRetryBackoffCap; i++ {
		backoff *= 2
	}
	return min(backoff, followerRetryBackoffCap)
}

func (f *conformanceFollower) runScheduled(ctx context.Context) error {
	f.passMu.Lock()
	defer f.passMu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	f.endAdapterRetries()
	f.settleAdapterProofs(ctx)
	f.afterProof(ctx)
	return nil
}

func (f *conformanceFollower) Close(ctx context.Context) error {
	f.mu.Lock()
	f.cancel()
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		f.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the conformance follower: %w", ctx.Err())
	}
}
