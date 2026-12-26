package publish

import (
	"context"
	"errors"
	"time"
)

const quiescedCoverageLifetime = 60 * time.Second

var (
	ErrJanitorQuiesced = errors.New("installation janitor is quiesced for an update drain")
	errJanitorClosed   = errors.New("installation janitor: closed")
)

type passGate chan struct{}

func (g passGate) Lock()   { g <- struct{}{} }
func (g passGate) Unlock() { <-g }

func (g passGate) TryLock() bool {
	select {
	case g <- struct{}{}:
		return true
	default:
		return false
	}
}

func (j *InstallationJanitor) Quiesce(ctx context.Context) error {
	if j == nil {
		return errors.New("installation janitor: nil janitor")
	}
	j.markQuiesced()
	j.cycleMu.Lock()
	defer j.cycleMu.Unlock()
	if j.lifetime.Err() != nil || !j.isQuiesced() {
		return nil
	}
	if err := j.settleExpiredTokens(); err != nil {
		return err
	}
	return j.revokeHeldTokens(ctx, j.heldTokens()...)
}

func (j *InstallationJanitor) QuiesceSettled() bool {
	if j == nil {
		return false
	}
	j.quiesceMu.Lock()
	defer j.quiesceMu.Unlock()
	if !j.isQuiesced() || !j.cycleMu.TryLock() {
		return false
	}
	defer j.cycleMu.Unlock()
	return len(j.heldTokens()) == 0
}

func (j *InstallationJanitor) ResumeUnless(draining func() (bool, error)) error {
	if j == nil {
		return errors.New("installation janitor: nil janitor")
	}
	j.quiesceMu.Lock()
	defer j.quiesceMu.Unlock()
	if !j.isQuiesced() {
		return nil
	}
	inForce, err := draining()
	if err != nil {
		return err
	}
	if !inForce {
		j.mu.Lock()
		j.quiesced = false
		j.mu.Unlock()
	}
	return nil
}

func (j *InstallationJanitor) Close(ctx context.Context) error {
	if j == nil {
		return nil
	}
	j.endLifetime()
	j.cycleMu.Lock()
	defer j.cycleMu.Unlock()
	return j.revokeHeldTokens(ctx, j.heldTokens()...)
}

func (j *InstallationJanitor) markQuiesced() {
	j.quiesceMu.Lock()
	defer j.quiesceMu.Unlock()
	now := wallClock(j.now())
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.quiesced {
		return
	}
	j.quiesced = true
	if j.coverageEndsAt.IsZero() {
		j.coverageEndsAt = now.Add(quiescedCoverageLifetime)
	}
}

func (j *InstallationJanitor) isQuiesced() bool {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.quiesced
}

func (j *InstallationJanitor) unexpiredCoverage() map[int64]registrationCoverage {
	if !j.coverageEndsAt.IsZero() && !j.now().Before(j.coverageEndsAt) {
		return nil
	}
	return j.covered
}

func (j *InstallationJanitor) untilClosed(ctx context.Context) (context.Context, context.CancelFunc) {
	passCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(j.lifetime, cancel)
	return passCtx, func() {
		stop()
		cancel()
	}
}
