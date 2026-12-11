package daemoncompose

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrOnboardHostClosing = errors.New("daemon is shutting down")

var ErrOnboardBusy = errors.New("another onboarding command is running in this daemon; wait for it to finish or interrupt it")

var ErrOnboardBuildNotConfigured = errors.New("this daemon has no image-build wiring configured")

type OnboardHostConfig struct {
	DBPath         string
	Store          *store.Store
	Authority      *publish.InstallationAuthorityStore
	Keystore       *publish.Keystore
	Janitor        *publish.InstallationJanitor
	Rebuild        *engine.ProjectImageRebuild
	Running        *engine.RunningWork
	Memory         *engine.DaemonMemory
	StateDir       string
	CredentialsDir string
	GitPath        string
	ContainerPath  string
	TempDir        string
	ServedRepos    []int64
	Client         *http.Client
	APIBase        string
	RemoteBase     string
	Now            func() time.Time
	NewBuilder     func(tokens publish.TokenSource, stderr io.Writer) (operations.ProjectImageBuilder, error)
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
	dbPath string,
	st *store.Store,
	execution ExecutionState,
	wiring *ClaudeComposition,
	rebuild *engine.ProjectImageRebuild,
	memory *engine.DaemonMemory,
	running *engine.RunningWork,
	now func() time.Time,
) (*OnboardHost, SessionCloser) {
	if wiring == nil {
		return nil, nil
	}
	if execution != ExecutionConfigured {
		return nil, wiring.Closer
	}
	host := newOnboardHost(parent, dbPath, st, wiring, rebuild, memory, running, now)
	return host, sessionGroup{host, wiring.Closer}
}

func newOnboardHost(
	parent context.Context,
	dbPath string,
	st *store.Store,
	wiring *ClaudeComposition,
	rebuild *engine.ProjectImageRebuild,
	memory *engine.DaemonMemory,
	running *engine.RunningWork,
	now func() time.Time,
) *OnboardHost {
	tempDir := ""
	if rebuild != nil {
		tempDir = filepath.Join(wiring.served.SeedRoot, projectImageRebuildScratchDir)
	}
	return NewOnboardHost(parent, OnboardHostConfig{
		DBPath:         dbPath,
		Store:          st,
		Authority:      wiring.authority,
		Keystore:       wiring.keystore,
		Janitor:        wiring.rawJanitor,
		Rebuild:        rebuild,
		Running:        running,
		Memory:         memory,
		StateDir:       wiring.served.StateRoot,
		CredentialsDir: wiring.served.CredentialsDir,
		ContainerPath:  wiring.ContainerBin,
		TempDir:        tempDir,
		ServedRepos:    wiring.served.servedRepositoryIDs(),
		Now:            now,
	})
}

func NewOnboardHost(parent context.Context, cfg OnboardHostConfig) *OnboardHost {
	daemonCtx, cancel := context.WithCancel(parent)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.GitPath == "" {
		cfg.GitPath = "git"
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
		flight.err = h.Janitor.RunScheduledPass(daemonCtx)
		h.passMu.Lock()
		h.lastPassAt = h.Now()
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

func (h *OnboardHost) NewImageBuilder(
	tokens publish.TokenSource, stderr io.Writer,
) (operations.ProjectImageBuilder, error) {
	if h.Rebuild == nil {
		return gatedOnboardBuilder{}, nil
	}
	var (
		builder operations.ProjectImageBuilder
		err     error
	)
	if h.NewBuilder != nil {
		builder, err = h.NewBuilder(tokens, stderr)
	} else {
		builder, err = projectimage.New(projectimage.Options{
			GitPath:       h.GitPath,
			ContainerPath: h.ContainerPath,
			TempDir:       h.TempDir,
			Log:           stderr,
			Tokens:        tokens,
			DatabasePath:  h.DBPath,
			CredentialDir: GitCredentialDir(h.CredentialsDir),
			LogDir:        filepath.Join(h.StateDir, "project-image-logs"),
			Heartbeat:     time.Minute,
			Record: func(recordCtx context.Context, image domain.ProjectImage) error {
				return h.Store.WriteInternal(recordCtx, func(tx *store.InternalTx) error {
					return tx.RecordProjectImage(recordCtx, image)
				})
			},
			LookupRecordedRef: func(lookupCtx context.Context, ref string) (bool, error) {
				recorded := false
				err := h.Store.Read(lookupCtx, func(tx *store.ReadTx) error {
					var lookupErr error
					recorded, lookupErr = tx.ProjectImageRefRecorded(lookupCtx, domain.ImageRef(ref))
					return lookupErr
				})
				return recorded, err
			},
			LookupRecordedBase: func(lookupCtx context.Context, ref string) (bool, error) {
				found := false
				err := h.Store.Read(lookupCtx, func(tx *store.ReadTx) error {
					var lookupErr error
					_, found, lookupErr = tx.FindAdmittedAgentBaseByImage(lookupCtx, domain.ImageRef(ref))
					return lookupErr
				})
				return found, err
			},
			Registry:      registryMemory{memory: h.Memory},
			ManageBuilder: true,
		})
	}
	if err != nil {
		return nil, err
	}
	return gatedOnboardBuilder{
		rebuild: h.Rebuild,
		store:   h.Store,
		running: h.Running,
		builder: builder,
	}, nil
}

type gatedOnboardBuilder struct {
	rebuild *engine.ProjectImageRebuild
	store   *store.Store
	running *engine.RunningWork
	builder operations.ProjectImageBuilder
}

func (b gatedOnboardBuilder) Build(
	ctx context.Context, req projectimage.Request,
) (domain.ProjectImage, error) {
	if b.rebuild == nil || b.builder == nil {
		return domain.ProjectImage{}, ErrOnboardBuildNotConfigured
	}
	return b.rebuild.RunBuild(ctx, b.store, b.running, func(buildCtx context.Context) (domain.ProjectImage, error) {
		return b.builder.Build(buildCtx, req)
	})
}
