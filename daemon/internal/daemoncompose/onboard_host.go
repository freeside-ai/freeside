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

// ErrOnboardHostClosing is returned when a new in-daemon onboarding command
// arrives after shutdown has begun.
var ErrOnboardHostClosing = errors.New("daemon is shutting down")

// ErrOnboardBusy is returned when a second in-daemon onboarding command arrives
// while another onboarding command is still running or unwinding.
var ErrOnboardBusy = errors.New("another onboarding command is running in this daemon; wait for it to finish or interrupt it")

// ErrOnboardBuildNotConfigured is returned when an in-daemon onboarding
// approval needs a project-image build on a daemon composed with no
// image-build wiring (no BaseBuildRef).
var ErrOnboardBuildNotConfigured = errors.New("this daemon has no image-build wiring configured")

// OnboardHostConfig carries the live daemon resources an OnboardHost exposes
// to the /onboard control route.
type OnboardHostConfig struct {
	// DBPath is the SQLite database file the running daemon opened, passed to
	// projectimage.New so loopback registry builds record the daemon's database
	// path rather than any client argument.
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
	// NewBuilder is an optional test seam replacing projectimage.New while
	// keeping Rebuild.RunBuild gating in place. Production leaves it nil.
	NewBuilder func(tokens publish.TokenSource, stderr io.Writer) (operations.ProjectImageBuilder, error)
}

// OnboardHost lends an executing daemon's App authority, keystore, janitor,
// scheduler, and image-build gate to the /onboard control route so onboarding
// runs under the writer lock the daemon already holds (issue #3219).
//
// Tier A gate: Begin allows at most one command at a time and refuses new
// commands once Close starts, and Close cancels every running command and
// on-demand janitor pass and waits for all of them to return before the daemon
// releases its App authority writer lock. NewImageBuilder gates every build
// through Rebuild.RunBuild (build slot, memory reservation, image_build
// running-work count, and build time bound), failing closed when Rebuild is
// nil.
type OnboardHost struct {
	OnboardHostConfig

	schedMu sync.RWMutex
	sched   *scheduler.Scheduler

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

// composeOnboardSessions builds the executing daemon's OnboardHost when
// execution is configured and orders it before claudeWiring.Closer so both
// normal shutdown (Shell.Close) and failed startup (closeStartupSessions)
// cancel and join running onboarding commands before closing the driver or
// releasing the App authority writer lock.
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

// newOnboardHost constructs the OnboardHost for an executing Claude
// composition.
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

// NewOnboardHost builds an OnboardHost whose in-flight commands cancel when
// parent ends or Close is called.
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

// SetScheduler binds the daemon's running scheduler before the control socket
// publishes so onboarding arms installation-poll schedules on it instead of
// starting a second scheduler.
func (h *OnboardHost) SetScheduler(sched *scheduler.Scheduler) {
	h.schedMu.Lock()
	h.sched = sched
	h.schedMu.Unlock()
}

// ServesRepository reports whether the running daemon currently serves
// repositoryID.
func (h *OnboardHost) ServesRepository(repositoryID int64) bool {
	return slices.Contains(h.ServedRepos, repositoryID)
}

// Begin registers one in-daemon onboarding command and returns a context
// canceled when either reqCtx ends or Close runs. At most one onboarding
// command runs at a time; a second caller receives ErrOnboardBusy until the
// first unwinds and invokes done.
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

// Close refuses new onboarding commands, cancels every running command and
// on-demand janitor pass, and waits for all of them to return. The shell calls
// Close before releasing the App authority writer lock and closing the store.
func (h *OnboardHost) Close(context.Context) error {
	h.mu.Lock()
	h.closed = true
	cancel := h.cancel
	h.mu.Unlock()
	cancel()
	h.wg.Wait()
	return nil
}

// ArmInstallationPoll arms an installation-poll schedule on the daemon's
// running scheduler.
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

// RequestJanitorPass runs one serialized pass on the daemon's janitor no more
// often than minInterval. The pass runs on the daemon's shutdown context rather
// than ctx so canceling one onboarding request cannot cancel the pass and
// withdraw coverage from served projects; ctx still bounds how long the caller
// waits for the pass to finish.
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

// NewImageBuilder constructs an onboarding project-image builder wired to the
// daemon's registry memory, builder VM management, and Rebuild.RunBuild gate.
// When Rebuild is nil it returns a builder that fails closed on Build so
// review passes that never build still run.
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
