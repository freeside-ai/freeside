package daemoncompose

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrOnboardHostClosing = errors.New("daemon is shutting down")

var ErrOnboardBusy = errors.New("another onboarding command is running in this daemon; wait for it to finish or interrupt it")

type OnboardHostConfig struct {
	Store          *store.Store
	Authority      *publish.InstallationAuthorityStore
	Keystore       *publish.Keystore
	Janitor        *publish.InstallationJanitor
	StateDir       string
	CredentialsDir string
	ServedRepos    []int64
	Client         *http.Client
	APIBase        string
	RemoteBase     string
	Now            func() time.Time
}

type OnboardHost struct {
	OnboardHostConfig

	schedMu sync.RWMutex
	sched   *scheduler.Scheduler

	servedMu sync.Mutex

	passMu       sync.Mutex
	lastPassAt   time.Time
	passInFlight *janitorPassFlight

	mu        sync.Mutex
	closed    bool
	active    bool
	daemonCtx context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

func composeOnboardSessions(
	parent context.Context,
	st *store.Store,
	execution ExecutionState,
	wiring *ClaudeComposition,
	now func() time.Time,
) (*OnboardHost, SessionCloser) {
	if wiring == nil {
		return nil, nil
	}
	if execution != ExecutionConfigured {
		return nil, wiring.Closer
	}
	host := newOnboardHost(parent, st, wiring, now)
	return host, sessionGroup{wiring.janitor, host, wiring.Closer}
}

func newOnboardHost(
	parent context.Context,
	st *store.Store,
	wiring *ClaudeComposition,
	now func() time.Time,
) *OnboardHost {
	return NewOnboardHost(parent, OnboardHostConfig{
		Store:          st,
		Authority:      wiring.authority,
		Keystore:       wiring.keystore,
		Janitor:        wiring.rawJanitor,
		StateDir:       wiring.served.StateRoot,
		CredentialsDir: wiring.served.CredentialsDir,
		ServedRepos:    wiring.served.servedRepositoryIDs(),
		Now:            now,
	})
}

func NewOnboardHost(parent context.Context, cfg OnboardHostConfig) *OnboardHost {
	daemonCtx, cancel := context.WithCancel(parent)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultGitHubAPIBase
	}
	if cfg.RemoteBase == "" {
		cfg.RemoteBase = DefaultGitHubRemoteBase
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 30 * time.Second}
	}
	cfg.ServedRepos = slices.Clone(cfg.ServedRepos)
	return &OnboardHost{
		OnboardHostConfig: cfg,
		daemonCtx:         daemonCtx,
		cancel:            cancel,
	}
}

func (h *OnboardHost) SetScheduler(sched *scheduler.Scheduler) {
	h.schedMu.Lock()
	h.sched = sched
	h.schedMu.Unlock()
}

func (h *OnboardHost) ServesRepository(repositoryID int64) bool {
	h.servedMu.Lock()
	defer h.servedMu.Unlock()
	return slices.Contains(h.ServedRepos, repositoryID)
}

func (h *OnboardHost) AddServedRepository(repositoryID int64) {
	h.servedMu.Lock()
	defer h.servedMu.Unlock()
	if !slices.Contains(h.ServedRepos, repositoryID) {
		h.ServedRepos = append(h.ServedRepos, repositoryID)
	}
}

func (h *OnboardHost) Begin(reqCtx context.Context) (context.Context, func(), error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, nil, ErrOnboardHostClosing
	}
	if h.active {
		h.mu.Unlock()
		return nil, nil, ErrOnboardBusy
	}
	h.active = true
	h.wg.Add(1)
	daemonCtx := h.daemonCtx
	h.mu.Unlock()

	cmdCtx, cancel := context.WithCancel(reqCtx)
	stopWatch := context.AfterFunc(daemonCtx, cancel)
	var once sync.Once
	done := func() {
		once.Do(func() {
			stopWatch()
			cancel()
			h.mu.Lock()
			h.active = false
			h.mu.Unlock()
			h.wg.Done()
		})
	}
	return cmdCtx, done, nil
}

func (h *OnboardHost) Close(context.Context) error {
	h.mu.Lock()
	h.closed = true
	cancel := h.cancel
	h.mu.Unlock()
	cancel()
	h.wg.Wait()
	return nil
}

func (h *OnboardHost) ArmInstallationPoll(
	ctx context.Context, schedule domain.Schedule, fireAt time.Time,
) error {
	h.schedMu.RLock()
	sched := h.sched
	h.schedMu.RUnlock()
	if sched == nil {
		return errors.New("daemon scheduler is unavailable")
	}
	return sched.Arm(ctx, schedule, fireAt)
}

type janitorPassFlight struct {
	done chan struct{}
	err  error
}

func (h *OnboardHost) RequestJanitorPass(ctx context.Context, minInterval time.Duration) error {
	if h.Janitor == nil {
		return errors.New("installation janitor is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h.passMu.Lock()
	if flight := h.passInFlight; flight != nil {
		h.passMu.Unlock()
		select {
		case <-flight.done:
			return flight.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if minInterval > 0 && !h.lastPassAt.IsZero() && h.Now().Sub(h.lastPassAt) < minInterval {
		h.passMu.Unlock()
		return nil
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		h.passMu.Unlock()
		return ErrOnboardHostClosing
	}
	h.wg.Add(1)
	daemonCtx := h.daemonCtx
	h.mu.Unlock()

	flight := &janitorPassFlight{done: make(chan struct{})}
	h.passInFlight = flight
	h.passMu.Unlock()

	go func() {
		defer h.wg.Done()
		flight.err = runPassUnlessQuiesced(daemonCtx, h.Store, h.Janitor)
		h.passMu.Lock()
		if !errors.Is(flight.err, publish.ErrJanitorQuiesced) {
			h.lastPassAt = h.Now()
		}
		h.passInFlight = nil
		h.passMu.Unlock()
		close(flight.done)
	}()

	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
