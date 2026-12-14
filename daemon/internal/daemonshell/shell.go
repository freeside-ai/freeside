package daemonshell

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func Serve(ctx context.Context, stop func(), h *Shell) error {
	waitErr := h.Wait(ctx)
	stop()
	closeErr := h.Close()
	if errors.Is(waitErr, ErrRestartRequested) {
		if closeErr != nil {
			return closeErr
		}
		return ErrRestartRequested
	}
	return errors.Join(waitErr, closeErr)
}

var ErrRestartRequested = errors.New("restart requested")

func (s *Shell) RequestRestart() {
	select {
	case s.errs <- ErrRestartRequested:
	default:
	}
}

type Readiness struct {
	APIURL      string    `json:"api_url"`
	PairingCode string    `json:"pairing_code"`
	Environment string    `json:"environment"`
	RunID       string    `json:"run_id"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type Shell struct {
	lock          *daemonlock.Lock
	store         *store.Store
	listener      net.Listener
	loopbackTwin  net.Listener
	server        *http.Server
	pairing       PairingControl
	cancel        context.CancelFunc
	sessionCloser SessionCloser
	appAuthority  io.Closer
	errs          chan error
	wg            sync.WaitGroup
	closeOnce     sync.Once
	closeErr      error
	pairingCode   string
	codeExpiresAt time.Time
	environment   string
	runID         string
	logger        *slog.Logger
	now           func() time.Time
}

type PairingControl interface {
	Serve() error
	Close() error
}

type SessionCloser interface {
	Close(context.Context) error
}

type Parts struct {
	Lock          *daemonlock.Lock
	Store         *store.Store
	Listener      net.Listener
	LoopbackTwin  net.Listener
	Server        *http.Server
	Pairing       PairingControl
	SessionCloser SessionCloser
	AppAuthority  io.Closer
	Cancel        context.CancelFunc
	Logger        *slog.Logger
	Now           func() time.Time
}

func New(parts Parts) *Shell {
	return &Shell{
		lock:          parts.Lock,
		store:         parts.Store,
		listener:      parts.Listener,
		loopbackTwin:  parts.LoopbackTwin,
		server:        parts.Server,
		pairing:       parts.Pairing,
		sessionCloser: parts.SessionCloser,
		appAuthority:  parts.AppAuthority,
		cancel:        parts.Cancel,
		errs:          make(chan error, 1),
		logger:        parts.Logger,
		now:           parts.Now,
	}
}

func (s *Shell) Readiness() Readiness {
	return Readiness{
		APIURL:      "http://" + s.listener.Addr().String(),
		PairingCode: s.pairingCode,
		Environment: s.environment,
		RunID:       s.runID,
		ExpiresAt:   s.codeExpiresAt,
	}
}

func newDaemonRunID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("mint daemon run id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func (s *Shell) sameHostReadiness() Readiness {
	ready := s.Readiness()
	if s.loopbackTwin != nil {
		ready.APIURL = "http://" + s.loopbackTwin.Addr().String()
	}
	return ready
}

func (s *Shell) PublishReadiness(stateDir, pairingCode string, codeExpiresAt time.Time, environment string) error {
	s.pairingCode = pairingCode
	s.codeExpiresAt = codeExpiresAt.UTC().Truncate(time.Second)
	runID, err := newDaemonRunID()
	if err != nil {
		return err
	}
	s.environment = environment
	s.runID = runID
	return publishReadiness(stateDir, s.sameHostReadiness())
}

func (s *Shell) Go(fn func()) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		fn()
	}()
}

func (s *Shell) StartServers(parent, ctx context.Context) {
	s.Go(func() {
		err := s.server.Serve(s.listener)
		if errors.Is(err, http.ErrServerClosed) {
			return
		}
		s.ComponentExited(parent, ctx, ComponentHTTP, err)
	})
	if s.loopbackTwin != nil {
		s.Go(func() {
			err := s.server.Serve(s.loopbackTwin)
			if errors.Is(err, http.ErrServerClosed) {
				return
			}
			s.ComponentExited(parent, ctx, ComponentHTTP, err)
		})
	}
	if s.pairing != nil {
		s.Go(func() {
			if err := s.pairing.Serve(); !errors.Is(err, http.ErrServerClosed) {
				s.ComponentExited(parent, ctx, ComponentPairingControl, err)
			}
		})
	}
}

func (s *Shell) AbortStart() {
	s.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), ServerShutdownBudget)
	defer cancel()
	if err := s.server.Shutdown(ctx); err != nil {
		_ = s.server.Close()
	}
	_ = s.closePairing()
	s.wg.Wait()
}

func (s *Shell) Wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-s.errs:
		return err
	}
}

func (s *Shell) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		var driverErr error
		if s.sessionCloser != nil {
			driverErr = s.sessionCloser.Close(context.Background())
		}
		ctx, cancel := context.WithTimeout(context.Background(), ServerShutdownBudget)
		defer cancel()
		shutdownErr := s.server.Shutdown(ctx)
		pairingErr := s.closePairing()
		s.wg.Wait()
		var authorityErr error
		if s.appAuthority != nil {
			authorityErr = s.appAuthority.Close()
		}
		s.closeErr = errors.Join(driverErr, shutdownErr, pairingErr, authorityErr, s.store.Close(), s.lock.Close())
	})
	return s.closeErr
}

func (s *Shell) closePairing() error {
	if s.pairing == nil {
		return nil
	}
	return s.pairing.Close()
}

const ServerShutdownBudget = 5 * time.Second
