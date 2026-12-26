package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type drainAwareJanitor interface {
	RunScheduledPass(context.Context) error
	ResumeUnless(draining func() (bool, error)) error
}

func runPassUnlessQuiesced(ctx context.Context, st *store.Store, janitor drainAwareJanitor) error {
	if err := janitor.ResumeUnless(func() (bool, error) {
		var drain *domain.UpdateDrainTransition
		err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			drain, err = tx.UpdateDrainInForce(ctx)
			return err
		})
		return drain != nil, err
	}); err != nil {
		return err
	}
	return janitor.RunScheduledPass(ctx)
}

type janitorSession struct {
	janitor janitorRunner
	logger  *slog.Logger

	mu        sync.Mutex
	quiescing bool
	closed    bool
	quiesces  sync.WaitGroup
	closeOnce sync.Once
}

func (s *janitorSession) RunPass(ctx context.Context, st *store.Store) error {
	if s == nil || s.janitor == nil {
		return errors.New("nil installation janitor session")
	}
	err := runPassUnlessQuiesced(ctx, st, s.janitor)
	if unrevoked := s.janitor.UnrevokedTokens(); unrevoked != nil {
		s.logger.Warn("a grant-read token could not be revoked; the next pass retries", "error", unrevoked)
	}
	return err
}

func scheduledJanitorPass(
	ctx context.Context, st *store.Store, session *janitorSession, failures *scheduledFailureTracker,
) (scheduler.Consumption, error) {
	err := session.RunPass(ctx, st)
	if errors.Is(err, publish.ErrJanitorQuiesced) {
		return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
	}
	if err == nil {
		err = janitorRegistrationFailures(session.RegistrationFaults())
	}
	if err != nil {
		err = fmt.Errorf("installation janitor: %w", err)
	}
	return failures.consumption(domain.ScheduleJanitor, err)
}

func (s *janitorSession) RegistrationFaults() []publish.JanitorRegistrationFault {
	if s == nil || s.janitor == nil {
		return nil
	}
	return s.janitor.RegistrationFaults()
}

func (s *janitorSession) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	if s == nil || s.janitor == nil {
		return 0, false
	}
	return s.janitor.PendingReady(envelope)
}

func (s *janitorSession) QuiescedOrBegun() bool {
	if s.janitor.QuiesceSettled() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.quiescing || s.closed {
		return false
	}
	s.quiescing = true
	s.quiesces.Go(func() {
		if err := s.janitor.Quiesce(context.Background()); err != nil {
			s.logger.Warn("the update drain is waiting for a grant-read token revoke; the next readiness read retries",
				"error", err)
		}
		s.mu.Lock()
		s.quiescing = false
		s.mu.Unlock()
	})
	return false
}

func (s *janitorSession) Close(ctx context.Context) error {
	if s == nil || s.janitor == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		if err := s.janitor.Close(ctx); err != nil {
			s.logger.Warn("stopping with a grant-read token whose revoke is unproven; its strike stays until its deadline",
				"error", err)
		}
		s.quiesces.Wait()
	})
	return nil
}
