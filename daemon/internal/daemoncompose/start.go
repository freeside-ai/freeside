package daemoncompose

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// Approval wakes the filer and the comment dispatcher immediately; this tick
// bounds recovery delay.
const defaultFollowUpFilingInterval = time.Minute

// StartSeams are the test seams a start reads. Production leaves each one
// unset.
type StartSeams struct {
	// AfterBackgroundStart is a test seam for startup failures after the base
	// background workers have launched. Production leaves it nil.
	AfterBackgroundStart func() error
	// BeforeStoreClose is a test seam for observing failed-start cleanup at
	// the store-close boundary. Production leaves it nil.
	BeforeStoreClose func()
	// UsageCollectors are the usage collectors by harness client. Production
	// leaves it nil and gets Claude's, which answers from writer turns'
	// usage captures; tests set a fake, and then no capture is recorded.
	UsageCollectors map[domain.HarnessClientKind]ward.UsageCollector
	// ClaudeModelDiscoverer runs the startup model discovery. Production
	// leaves it nil and launches the initialize probe; tests set a fake.
	ClaudeModelDiscoverer ClaudeModelDiscoverer
	// CodexModelDiscoverer runs the startup Codex model discovery. Production
	// leaves it nil and launches the model/list probe; tests set a fake.
	CodexModelDiscoverer CodexModelDiscoverer
	// Now is the attention service clock. Production leaves it nil for the
	// wall clock (run defaults it); tests can advance startup across
	// pairing-code expiry.
	Now func() time.Time
	// Build is the build the update drain log records for this daemon.
	// Production leaves it empty for the digest of the running executable;
	// tests set one to stand for an old or a new build.
	Build domain.Digest
}

// StartOptions is what a start reads: main's configuration after run has
// validated and defaulted it, the files its flags name, and what only main
// supplies. Each field that shares a name with main's configuration means
// what that field means there.
type StartOptions struct {
	DBPath                    string
	StateDir                  string
	ListenAddr                string
	FakeDriverEnabled         bool
	FakeDriverDir             string
	NtfyURL                   string
	ReconcileInterval         time.Duration
	DoctorInterval            time.Duration
	SchedulerInterval         time.Duration
	AttentionDeliveryInterval time.Duration
	ApprovedRecipes           map[domain.Digest]bool
	SeedWalkingSkeleton       bool
	// SeedFixture is the parsed fixture to seed, or empty for none.
	SeedFixture      seedfixture.Name
	IntakeInitiators []IntakeInitiator
	MemoryBudgetMiB  int
	Logger           *slog.Logger
	Claude           *ClaudeDriverConfig
	// AppAuthority is how a Claude-mode daemon holds the App authority
	// writer lock (AppAuthority).
	AppAuthority AppAuthority
	// StoredExecution composes the driver from the stored settings: the
	// installed daemon, prod with no -driver. It excludes Claude and needs
	// AppAuthority.Prod, the gated order it runs.
	StoredExecution *StoredExecution
	// ListenWait lets the installed daemon wait out a Tailscale address that
	// is not assigned yet and then serve on loopback (ListenWait); nil fails
	// the start on any listen failure.
	ListenWait *ListenWait
	Scenario   *Scenario
	// ManualProjects are the projects the manual-submission file configures,
	// and ManualInitiator resolves a client submission's policy from them.
	ManualProjects  map[domain.ProjectID]engine.ManualInitiator
	ManualInitiator func(domain.ProjectID) (engine.ManualInitiator, bool)
	// StoreOptions are the store's options before the start adds its backup
	// health source.
	StoreOptions store.Options
	// ReadinessEnvironment is the environment tier the readiness file names.
	ReadinessEnvironment string
	// Version is the build version the health response reports.
	Version string
	// IdentityLabel is the label the doctor shows for an auth identity.
	IdentityLabel func(domain.AuthIdentity) string
	// WrapFakeDriver wraps the fake stage driver the fake lane runs.
	WrapFakeDriver func(*fake.StageDriver) exec.StageDriver
	// OpenControl opens the control socket. The start calls it after taking
	// the database lock and closes what it returns if the start fails.
	OpenControl func(dbPath, stateDir string) (ControlSocket, error)
	StartSeams
}

// ControlSocket is the daemon's local control socket. The start configures
// it once the shell knows its API address, registers its routes over the
// composed parts, and publishes its address last.
type ControlSocket interface {
	daemonshell.PairingControl
	Configure(apiURL string, mint func(context.Context) (string, domain.PairingCode, error))
	RegisterRoutes(ControlRouteInputs)
	Publish() error
}

// ControlRouteInputs are the composed parts the control routes serve over.
type ControlRouteInputs struct {
	Store            *store.Store
	Blobs            *signet.BlobStore
	LocalBackupFiles *store.LocalBackupFiles
	// ApprovedRecipes is the store's recipe set.
	ApprovedRecipes map[domain.Digest]bool
	IntegrityProbe  CredentialIntegrityProbe
	Usage           *usagecollect.Coordinator
	Attention       *signet.Service
	// CommitWorkflowClosure commits a task's workflow closure through the
	// engine, or directly when no engine runs.
	CommitWorkflowClosure func(context.Context, domain.TaskID, func() error) error
	// CommitTaskStop commits a task's Stop through the engine, ordered
	// against invocation launch as a client's Stop is, or directly when no
	// engine runs.
	CommitTaskStop func(context.Context, domain.TaskID, func() error) error
	// ReleaseVerificationMemory re-proves and releases a task's held
	// verification reservations through the engine; nil when no engine runs.
	ReleaseVerificationMemory func(context.Context, domain.TaskID, bool) (engine.VerificationMemoryRelease, error)
	// ReleaseDaemonMemory re-proves and releases held daemon reservations;
	// nil when no container driver is composed.
	ReleaseDaemonMemory func(context.Context, domain.InvocationID) (DaemonMemoryRelease, error)
	// UpdateDrain requests and cancels this build's update drain.
	UpdateDrain engine.UpdateDrain
	// CancelRootImplementations is a forced drain's cancellation of every
	// running root implementation invocation through the engine; it cancels
	// nothing when no engine runs, since then none runs.
	CancelRootImplementations func(context.Context) error
	// Running is the daemon's count of in-process work; the operator's
	// doctor counts its probe there.
	Running *engine.RunningWork
	// Execution is whether a driver runs in this process and, when none
	// does, why: GET /execution reports it, not the configured driver.
	Execution ExecutionState
	// ExecutionPause serves freesided execution in a prod started with a
	// driver or with StoredExecution, executing or not; nil in any other
	// daemon.
	ExecutionPause *ExecutionPauseControl
	// RepositoryIDs are the repositories a store-composed daemon serves;
	// empty leaves the one the control socket was opened with.
	RepositoryIDs []int64
	// ProjectReadinessGate refuses an operator submission of new work for
	// a project that is not ready (#3205). It checks nothing when the
	// daemon evaluates no project's readiness.
	ProjectReadinessGate engine.ProjectReadinessGate
	// Onboard lends an executing Claude composition's App authority, keystore,
	// janitor, scheduler, and image-build gate to the /onboard control route
	// (#3219); nil when no Claude driver executes.
	Onboard *OnboardHost
}

// Daemon is what start composes: the shell that runs the process,
// and the composition results that startup and the tests reach.
type Daemon struct {
	*daemonshell.Shell
	Store     *store.Store
	Attention *signet.Service
	Workflow  *engine.Engine
	Driver    *fake.StageDriver
	Usage     *usagecollect.Coordinator
	// ProjectReadinessGate answers whether a project may take new work
	// now: the late-bound gate the control routes apply, which checks
	// nothing without a Claude composition. A caller outside the daemon
	// reads it for display only; it grants nothing.
	ProjectReadinessGate engine.ProjectReadinessGate
}

// Start acquires and composes everything a daemon runs, and starts it. A
// start that fails releases everything it acquired, in reverse order.
func Start(parent context.Context, stop func(), cfg StartOptions) (_ *Daemon, err error) {
	startedAt := time.Now().UTC()
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if cfg.StoredExecution != nil && (cfg.Claude != nil || cfg.AppAuthority.Prod == nil || len(cfg.ManualProjects) > 0) {
		return nil, errors.New("stored execution: needs prod's gated order and excludes a configured driver " +
			"and a manual-submission file, which it reads from the settings")
	}
	lock, err := daemonlock.Acquire(cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("acquire database daemon lock: %w", err)
	}
	lockTransferred := false
	defer func() {
		if !lockTransferred {
			_ = lock.Close()
		}
	}()
	pairing, err := cfg.OpenControl(cfg.DBPath, cfg.StateDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !lockTransferred {
			_ = pairing.Close()
		}
	}()
	storeOptions := cfg.StoreOptions
	listener, listenAbsent, err := listenWaiting(parent, cfg.ListenAddr, cfg.ListenWait)
	if err != nil {
		return nil, err
	}
	if listenAbsent != nil {
		logger.Warn("serving on loopback: Tailscale did not report the listen address",
			"listen", cfg.ListenAddr, "bound", listener.Addr().String(), "error", listenAbsent)
	}
	// A Tailscale-bound daemon also serves the identical API on 127.0.0.1 at the
	// same port, so a same-host client always has a path a host VPN cannot drop
	// (#1449; devlog 2026-09-20-1257-same-host-loopback-listener.md). A loopback
	// primary needs no twin. A twin bind failure is fatal: the daemon must never
	// run reachable only over the filterable Tailscale address.
	var loopbackTwin net.Listener
	success := false
	defer func() {
		if !success {
			_ = listener.Close()
			if loopbackTwin != nil {
				_ = loopbackTwin.Close()
			}
		}
	}()
	loopbackTwin, err = daemonshell.ListenLoopbackTwin(
		listener,
		func(network string, resolved *net.TCPAddr) (net.Listener, error) {
			return net.ListenTCP(network, resolved)
		},
	)
	if err != nil {
		return nil, err
	}
	// The pairing surface's process-fixed facts (plan §5.14): the connection
	// mode the bound listener implies and the host's name as a display label.
	// Both are read once here; a host that cannot name itself must not pair
	// devices under an empty name, so that failure is fatal at startup.
	connectionMode, err := daemonshell.ConnectionModeOf(listener.Addr())
	if err != nil {
		return nil, err
	}
	hostName, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("read host name for pairing facts: %w", err)
	}
	if hostName == "" {
		return nil, errors.New("read host name for pairing facts: empty host name")
	}
	ctx, cancel := context.WithCancel(parent)
	defer func() {
		if !success {
			cancel()
		}
	}()

	pairingKey := make([]byte, 32)
	if _, err := rand.Read(pairingKey); err != nil {
		return nil, fmt.Errorf("generate pairing key: %w", err)
	}

	blobs, err := signet.NewBlobStore(cfg.DBPath + ".blobs")
	if err != nil {
		return nil, fmt.Errorf("open attachment store: %w", err)
	}
	localBackupFiles, err := store.NewDefaultLocalBackupFiles(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	// The installed daemon's store policy comes from its settings, which it
	// reads under no policy first; the daemon lock keeps both opens its own.
	var switches storedSwitches
	if cfg.StoredExecution != nil {
		switches, err = readStoredSwitches(parent, cfg.DBPath, storeOptions, logger)
		if err != nil {
			return nil, fmt.Errorf("read the execution settings: %w", err)
		}
		// The store reads evidence under every stored project's recipe; the
		// publication lane keeps cfg.ApprovedRecipes, the operator's set, and
		// adds each task's own project's recipe per task (#3209).
		storeOptions = storedStoreOptions(storeOptions, switches.recipes)
	}
	backupHealth, err := localBackupFiles.NewCheckpointHealthSource(
		blobs, storeOptions.ApprovedRecipes,
		engine.BackupPayloadExtractors())
	if err != nil {
		return nil, err
	}
	storeOptions.BackupHealthSource = backupHealth
	st, topicKey, err := topicstore.Open(parent, cfg.DBPath, storeOptions)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !success {
			if cfg.BeforeStoreClose != nil {
				cfg.BeforeStoreClose()
			}
			_ = st.Close()
		}
	}()
	// Start owns the App authority writer lock from here: a failed start
	// releases it, and the shell releases it after the workers stop.
	authorityLock := cfg.AppAuthority.Lock
	defer func() {
		if !success {
			_ = authorityLock.Close()
		}
	}()
	// prod's gated order runs here, once its own database is open and before
	// anything composes the driver; a decline leaves it driverless with the
	// reason, holding no lock. A released execution pause declines before
	// the lock, which the deputy the pause was for is to take.
	var (
		gated ExecutionState
		// retryStateDir is the App authority state directory when prod started
		// app_authority_in_use, empty in every other state.
		retryStateDir string
		stored        storedDecision
	)
	if cfg.StoredExecution != nil {
		stored, err = decideStoredExecution(parent, st, switches, cfg.StoredExecution.CompositionFailure)
		if err != nil {
			return nil, err
		}
		gated = stored.state
	}
	// Every store-composed prod serves the pause, so execution resume
	// restarts one whose settings stopped it; only one whose settings chose a
	// project to serve runs the gated order.
	storedProceeds := cfg.StoredExecution != nil && gated == ""
	pausable := cfg.AppAuthority.Prod != nil && (cfg.Claude != nil || cfg.StoredExecution != nil)
	if cfg.AppAuthority.Prod != nil && (cfg.Claude != nil || storedProceeds) {
		if authorityLock != nil {
			return nil, errors.New("app authority: a held lock and prod's gated order are exclusive")
		}
		pause, err := ReadExecutionPause(parent, st)
		if err != nil {
			return nil, fmt.Errorf("read the execution pause: %w", err)
		}
		if pause != nil && pause.State == domain.ExecutionPauseReleased {
			gated = ExecutionPaused
		} else {
			stateDir := appStateRoot(cfg)
			gated, authorityLock, err = gateProdAppAuthority(stateDir, cfg.AppAuthority.Prod.LeaseRoot)
			if err != nil {
				return nil, err
			}
			if gated == ExecutionAuthorityInUse {
				retryStateDir = stateDir
			}
		}
		if !gated.Runs() {
			cfg.Claude = nil
		}
	}
	// composeErr marks a failure of composing the driver from the stored
	// settings, which the caller turns into a driverless start. A start
	// whose context ended is shutting down, so its failure stays an error:
	// serving again would outlive the signal that stopped it.
	composeErr := func(err error) error { return err }
	if storedProceeds && gated.Runs() {
		composeErr = func(err error) error {
			if parent.Err() != nil {
				return err
			}
			return &StoredCompositionError{Err: err}
		}
		var claude ClaudeDriverConfig
		if claude, err = storedDriverConfig(stored.projects, cfg.StoredExecution.Launch); err != nil {
			return nil, composeErr(err)
		}
		projects, err := storedManualProjects(stored.projects[0].Instance, cfg.StoredExecution.ReadManualSubmission)
		if err != nil {
			return nil, composeErr(err)
		}
		cfg.ManualProjects, cfg.ManualInitiator = projects, ManualInitiatorLookup(projects)
		// The seed_root host check below refuses a checkout holding a crash's
		// leftover scratch, so the sweep goes first, once the gated order holds
		// the lock.
		if err := SweepImageScratch(claude.SeedRoot, logger); err != nil {
			logger.Warn("sweep leftover image scratch", "seed_root", claude.SeedRoot, "error", err)
		}
		// The host checks run once the gated order holds the lock and
		// before anything composes, so a declined gate runs none.
		if err := checkHost(parent, claude, productionHostProbes()); err != nil {
			return nil, composeErr(err)
		}
		cfg.Claude = &claude
	}
	if cfg.Claude != nil {
		claude := *cfg.Claude
		claude.AuthorityLock = authorityLock
		claude.Cordon.Database = cfg.DBPath
		cfg.Claude = &claude
	}
	// The budget's checks wait for the store, because a budget recorded there
	// wins over the declared one.
	bound, err := cfg.startupLaunchBound(parent, st, cfg.ManualProjects)
	if err != nil {
		return nil, composeErr(err)
	}
	logLaunchBound(cfg.Logger, bound)
	var startupSessionCloser SessionCloser
	defer func() {
		err = errors.Join(err, closeStartupSessions(success, startupSessionCloser, stop))
	}()
	if cfg.SeedFixture != "" {
		if err := SeedStartupFixture(parent, st, cfg.SeedFixture, cfg.DBPath, cfg.Logger); err != nil {
			return nil, err
		}
	}
	localBackups, err := MaintainLocalBackups(parent, st, blobs, localBackupFiles, cfg.Logger)
	if err != nil {
		return nil, err
	}
	// The fake driver's state directory is only claimed in fake mode: the
	// production composition must not require walking-skeleton state on a
	// fresh operator machine.
	var driver *fake.StageDriver
	if cfg.FakeDriverEnabled {
		driver, err = fake.NewStageDriverAt(cfg.FakeDriverDir)
		if err != nil {
			return nil, fmt.Errorf("open fake stage driver: %w", err)
		}
	}
	var (
		workflow              *engine.Engine
		claudeWiring          *ClaudeComposition
		upkeeps               imageUpkeeps
		claudeRebuild         *engine.ProjectImageRebuild
		claudeMemory          *engine.DaemonMemory
		scenarioWiring        *ScenarioComposition
		settleDiscovery       func()
		releaseDaemon         func(context.Context, domain.InvocationID) (DaemonMemoryRelease, error)
		doctorConvergenceLock sync.Mutex
		doctorAvailable       atomic.Bool
		late                  = &StartupBindings{}
		claudeStartup         = cfg.claudeStartup(stored.leftOut)
	)
	build := cfg.Build
	if build == "" {
		build, err = ExecutableBuild()
		if err != nil {
			return nil, err
		}
	}
	updateDrain := engine.UpdateDrain{Store: st, Build: build, Now: cfg.Now}
	claudeStartup.LiftUpdateDrain = func(ctx context.Context) error {
		return liftUpdateDrainAtStart(ctx, updateDrain, logger)
	}
	// One count of the in-process work a restart would cut short, shared by
	// every part that starts such work and by the readiness read.
	running := engine.NewRunningWork()
	usageRefreshAge, usage, claudeUsageCaptures, err := newUsageCollection(st, cfg)
	if err != nil {
		return nil, err
	}
	attention := newAttentionService(st, blobs, cfg, pairingKey, hostName, connectionMode, topicKey,
		cfg.ManualInitiator, usage, usageRefreshAge, &doctorAvailable, late, running)
	if cfg.FakeDriverEnabled {
		workflow, err = ComposeFakeWorkflow(
			st, attention, cfg.WrapFakeDriver(driver), lock, bound, running, cfg.Logger)
		if err != nil {
			return nil, err
		}
		// Published before the seed, so an attention option the seed's
		// writes reach reads this engine, not nil.
		late.Workflow = workflow
		if cfg.SeedWalkingSkeleton {
			if err := SeedWalkingSkeleton(parent, workflow); err != nil {
				return nil, err
			}
		}
	} else if cfg.Claude != nil {
		var claude *ClaudeWorkflow
		claude, err = ComposeClaudeWorkflow(ctx, st, attention, blobs, lock, bound, claudeStartup, cfg.ManualProjects,
			claudeUsageCaptures, &doctorConvergenceLock, &startupSessionCloser, late, running)
		if err != nil {
			return nil, composeErr(err)
		}
		claudeWiring, workflow, upkeeps = claude.ClaudeWiring, claude.Workflow, claude.ImageUpkeeps
		claudeRebuild, claudeMemory = claude.Rebuild, claude.Memory
		// The composition serves what its start checks passed, and everything
		// below composes from that.
		served := claudeWiring.served
		cfg.Claude, claudeStartup.Claude = &served, &served
		settleDiscovery = claude.SettleDiscovery
		releaseDaemon = claude.ReleaseDaemonMemory
	} else if cfg.Scenario != nil {
		var parts ScenarioParts
		parts, err = newScenarioParts(st, attention, blobs, lock, bound, running, cfg)
		if err != nil {
			return nil, fmt.Errorf("compose scenario %s: %w", cfg.Scenario.Name, err)
		}
		scenarioWiring, err = ComposeScenario(ctx, parts)
		if err != nil {
			return nil, fmt.Errorf("compose scenario %s: %w", cfg.Scenario.Name, err)
		}
		late.ScenarioWiring, late.AgentCatalog = scenarioWiring, &scenarioWiring.Catalog
		// The forge serves only once its loop starts; a start that fails
		// before then still owns the listener.
		defer func() {
			if err != nil {
				_ = scenarioWiring.Listener.Close()
				_ = scenarioWiring.Close(context.Background())
			}
		}()
		workflow = scenarioWiring.Workflow
		late.Workflow = workflow
	}
	// The live credential-integrity probe exists only in Claude mode, where
	// the daemon has a runtime and a pinned exporter image to observe with.
	var integrityProbe CredentialIntegrityProbe
	if cfg.Claude != nil {
		integrityProbe = NewCredentialIntegrityProbe(st,
			ProductionCredentialIntegrityObservers(*cfg.Claude, ward.NewCLIRuntime(claudeWiring.ContainerBin)),
			cfg.Now, cfg.Logger)
	}
	// The startup pass reports recorded marks only, so starting the daemon
	// starts no observer container. Scheduled passes run the live probe.
	if err := newDoctorPass(cfg, st, attention, claudeWiring, &doctorConvergenceLock, running, nil)(parent); err != nil {
		return nil, composeErr(fmt.Errorf("initial doctor pass: %w", err))
	}
	runDoctor := newDoctorPass(cfg, st, attention, claudeWiring, &doctorConvergenceLock, running, integrityProbe)
	execution, executionDetail := ExecutionNotConfigured, ""
	switch {
	case workflow != nil:
		execution = ExecutionConfigured
	case gated != "":
		execution, executionDetail = gated, stored.detail
		logger.Warn("serving without execution", "reason", string(gated), "detail", stored.detail)
	}
	leftOut := slices.Clone(stored.leftOut)
	if claudeWiring != nil {
		leftOut = append(leftOut, claudeWiring.leftOut...)
	}
	for _, project := range leftOut {
		logger.Warn("an enabled project is left out of this start", "project", project.ProjectID, "cause", project.Cause)
	}
	if err := ConvergeStoredState(parent, st, execution, executionDetail, leftOut, cfg.Now, logger); err != nil {
		return nil, err
	}
	if cfg.ListenWait != nil {
		if err := convergeListenerFallback(parent, st, cfg.ListenAddr, listener.Addr(), listenAbsent, cfg.Now); err != nil {
			return nil, fmt.Errorf("report the listener: %w", err)
		}
	}
	// The last stored step before anything that launches starts: model
	// discovery, the engine loops, publications, and image upkeep all start
	// below (issue #3104). A start that proved ward lifted the drain just
	// before that proof (#3999), so this lift then does nothing; it is the
	// lift for a start that runs no proof.
	if err := liftUpdateDrainAtStart(parent, updateDrain, logger); err != nil {
		return nil, err
	}
	if loopbackTwin != nil {
		logger.Info("serving same-host loopback twin listener",
			"primary", listener.Addr().String(), "loopback", loopbackTwin.Addr().String())
	}
	server := &http.Server{
		Handler: signet.NewHTTPHandler(attention, signet.NewRequestAuthorizer(st), signet.HealthResponse{
			Status: "ok", Version: cfg.Version, StartedAt: startedAt,
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	// Shutdown releases open revision long-polls, so draining the server
	// stays inside ServerShutdownBudget instead of waiting out their bound.
	server.RegisterOnShutdown(attention.Shutdown)
	onboardHost, sessions := composeOnboardSessions(
		ctx, cfg.DBPath, st, execution, claudeWiring, claudeRebuild, claudeMemory, running, cfg.Now,
	)
	if sessions != nil {
		startupSessionCloser = sessions
	} else if scenarioWiring != nil {
		sessions = scenarioWiring
	}
	d := &Daemon{
		Shell: daemonshell.New(daemonshell.Parts{
			Lock: lock, Store: st, Listener: listener, LoopbackTwin: loopbackTwin, Server: server,
			Pairing: pairing, SessionCloser: sessions, AppAuthority: authorityLock,
			Cancel: cancel, Logger: logger, Now: cfg.Now,
		}),
		Store: st, Attention: attention, Workflow: workflow, Driver: driver, Usage: usage,
		ProjectReadinessGate: late.ProjectReadinessGate,
	}
	// A stored configuration's commands approve the recipes adopted for the
	// repositories the composed driver serves or, driverless, for those its
	// settings chose.
	var servedIDs []int64
	switch {
	case cfg.StoredExecution == nil:
	case claudeWiring != nil:
		servedIDs = claudeWiring.served.servedRepositoryIDs()
	default:
		for _, project := range stored.projects {
			servedIDs = append(servedIDs, project.Project.Repository.RepositoryID)
		}
	}
	pairing.Configure(d.Readiness().APIURL, attention.MintPairingCode)
	routes := ControlRouteInputs{
		Store: st, Blobs: blobs, LocalBackupFiles: localBackupFiles, ApprovedRecipes: storeOptions.ApprovedRecipes,
		IntegrityProbe: integrityProbe, Usage: d.Usage, Attention: attention,
		UpdateDrain: updateDrain, Running: running, Execution: execution,
		ProjectReadinessGate: late.ProjectReadinessGate, RepositoryIDs: servedIDs,
		Onboard: onboardHost,
		CommitWorkflowClosure: func(ctx context.Context, id domain.TaskID, commit func() error) error {
			if workflow == nil {
				return commit()
			}
			return workflow.CommitTaskWorkflowClosure(ctx, id, commit)
		},
		CommitTaskStop: func(ctx context.Context, id domain.TaskID, commit func() error) error {
			if workflow == nil {
				return commit()
			}
			return workflow.CommitTaskStop(ctx, id, commit)
		},
		CancelRootImplementations: func(ctx context.Context) error {
			if workflow == nil {
				return nil
			}
			return workflow.CancelRootImplementations(ctx)
		},
	}
	if workflow != nil {
		routes.ReleaseVerificationMemory = workflow.ReleaseVerificationMemory
	}
	routes.ReleaseDaemonMemory = releaseDaemon
	if pausable {
		routes.ExecutionPause = &ExecutionPauseControl{
			store: st, readiness: attention.RestartReadiness, restart: d.RequestRestart,
			now: nowOrWallClock(cfg.Now), executes: gated.Runs(),
		}
	}
	pairing.RegisterRoutes(routes)
	var fakeSched *scheduler.Scheduler
	var loops *ClaudeLoops
	if cfg.FakeDriverEnabled {
		// Construct every loop before making restart-gated recovery available.
		// None is running yet, so no operator can resume into a partial start.
		fakeSched, err = NewFakeScheduler(st)
		if err != nil {
			return nil, err
		}
		fakeSched.SetLogger(cfg.Logger)
	} else if claudeWiring != nil {
		loops, err = ComposeClaudeLoops(parent, st, attention, blobs, claudeStartup, claudeWiring, workflow, upkeeps,
			runDoctor, d.Usage.CollectAll, late, &doctorConvergenceLock)
		if err != nil {
			return nil, composeErr(err)
		}
		if onboardHost != nil {
			onboardHost.SetScheduler(loops.ClaudeSched)
		}
	}
	if workflow != nil {
		if err := d.EnableDurableStopRecovery(parent); err != nil {
			return nil, composeErr(fmt.Errorf("enable durable-stop recovery: %w", err))
		}
	}

	d.startServing(parent, ctx, cfg, st, attention, workflow, claudeWiring, settleDiscovery, localBackups, running, logger)
	defer func() {
		if !success {
			if stop != nil {
				stop()
			}
			d.AbortStart()
		}
	}()
	if cfg.AfterBackgroundStart != nil {
		if err := cfg.AfterBackgroundStart(); err != nil {
			return nil, err
		}
	}
	if fakeSched != nil {
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentScheduler,
				fakeSched.Run(ctx, cfg.SchedulerInterval))
		})
	}
	if loops != nil {
		d.startClaudeLoops(parent, ctx, cfg, claudeWiring, workflow, loops, &doctorAvailable, logger)
	}
	if pausable {
		waiter := executionPauseWaiter{
			store: st, readiness: attention.RestartReadiness, restart: d.RequestRestart,
			leaseRoot: cfg.AppAuthority.Prod.LeaseRoot, retryStateDir: retryStateDir,
			now: nowOrWallClock(cfg.Now), logger: logger,
		}
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentExecutionPause, waiter.run(ctx))
		})
	}
	if scenarioWiring != nil {
		d.startScenarioLoops(parent, ctx, cfg, scenarioWiring, workflow)
	}
	pairingCode, minted, err := attention.MintPairingCode(parent)
	if err != nil {
		return nil, fmt.Errorf("mint startup pairing code: %w", err)
	}
	if err := d.PublishReadiness(cfg.StateDir, pairingCode, minted.ExpiresAt, cfg.ReadinessEnvironment); err != nil {
		return nil, err
	}
	if pairing != nil {
		if err := pairing.Publish(); err != nil {
			return nil, err
		}
	}
	success = true
	lockTransferred = true
	return d, nil
}

// appStateRoot is the App authority's state directory prod's gated order
// locks: the configured driver's, or the stored launch's.
func appStateRoot(cfg StartOptions) string {
	if cfg.Claude != nil {
		return cfg.Claude.StateRoot
	}
	return cfg.StoredExecution.Launch.AppStateDir
}

func closeStartupSessions(success bool, closer SessionCloser, stop func()) error {
	if success || closer == nil {
		return nil
	}
	// Restore signal disposition before this teardown, for the reason serve
	// documents: startupSessionCloser can block on credential-bearing lease
	// cleanup, and until stop runs signal.NotifyContext keeps absorbing the
	// operator's SIGTERM, leaving SIGKILL as the only way out. stop is nil
	// only in tests that never register signal handling.
	if stop != nil {
		stop()
	}
	return closer.Close(context.Background())
}

// claudeStartup is the configuration the Claude composition reads. leftOut
// are the enabled projects the settings left out.
func (cfg StartOptions) claudeStartup(leftOut []LeftOutProject) ClaudeStartupConfig {
	return ClaudeStartupConfig{
		Claude: cfg.Claude, Logger: cfg.Logger, StateDir: cfg.StateDir, DBPath: cfg.DBPath,
		ApprovedRecipes: cfg.ApprovedRecipes, IntakeInitiators: cfg.IntakeInitiators,
		LeftOut: leftOut, DoctorInterval: cfg.DoctorInterval, Now: cfg.Now,
	}
}

// reportAttentionDelivery logs one thing the notification sender could not
// do. A send that failed is a warning with its item, device, and attempt; the
// provider being down is ordinary, and the sender retries on its own
// schedule. The error names a status code or a failure class and never the
// device's topic (signet.ChannelTransportError).
func reportAttentionDelivery(logger *slog.Logger, err error) {
	if logger == nil {
		return
	}
	var failure *signet.DeliveryFailure
	if errors.As(err, &failure) {
		logger.Warn("phone notification not sent",
			"item_id", failure.ItemID, "device_id", failure.DeviceID,
			"attempt", failure.Attempt, "last_attempt", failure.Final, "error", failure.Err)
		return
	}
	logger.Warn("phone notification pass failed", "error", err)
}

// newUsageCollection builds the usage coordinator, the age at which a
// reading goes stale, and the Claude capture sink, which stays a nil
// interface without the Claude collector. Collection starts in
// startServing.
func newUsageCollection(
	st *store.Store, cfg StartOptions,
) (time.Duration, *usagecollect.Coordinator, engine.ClaudeUsageSink, error) {
	// A reading is stale once one scheduled doctor pass, the collection's
	// cadence, has been missed. Collection and the bootstrap's stale_at share
	// the age, so a client sees a reading stale exactly when collection does.
	usageRefreshAge := 2 * cfg.DoctorInterval
	usageCollectors, claudeUsage, err := usageCollectorsFor(st, cfg)
	if err != nil {
		return 0, nil, nil, err
	}
	usage := usagecollect.New(st, usageCollectors, usagecollect.Config{
		RefreshAge: usageRefreshAge, Logger: cfg.Logger,
	})
	// One sink serves both capture paths: a collected terminal (the engine)
	// and an unattended export (the driver's export recorder). It stays a nil
	// interface without the Claude collector, never a typed nil.
	var claudeUsageCaptures engine.ClaudeUsageSink
	if claudeUsage != nil {
		claudeUsageCaptures = claudeUsageSink{collector: claudeUsage, usage: usage}
	}
	return usageRefreshAge, usage, claudeUsageCaptures, nil
}

// newAttentionService builds the attention service before any workflow
// exists. Options that answer from a later composition read it through
// late at call time.
func newAttentionService(
	st *store.Store, blobs *signet.BlobStore, cfg StartOptions, pairingKey []byte, hostName string,
	connectionMode domain.ConnectionMode, topicKey []byte,
	manualInitiator func(domain.ProjectID) (engine.ManualInitiator, bool),
	usage *usagecollect.Coordinator, usageRefreshAge time.Duration, doctorAvailable *atomic.Bool,
	late *StartupBindings, running *engine.RunningWork,
) *signet.Service {
	attention := signet.NewService(st,
		signet.WithTaskStopGuard(func(stopCtx context.Context, taskID domain.TaskID, commit func() error) error {
			if late.Workflow == nil {
				return commit()
			}
			return late.Workflow.CommitTaskStop(stopCtx, taskID, commit)
		}),
		signet.WithFollowUpFiler(func() signet.FollowUpFiler {
			return FollowUpFilerBinding(late.ClaudeWiring)
		}),
		// The transcript read asks the stage driver for a writer's prompt. A
		// daemon without a Claude driver serves every prompt as null. The
		// nil checks return an untyped nil, never a nil *Driver in the
		// interface.
		signet.WithInvocationPrompts(func() signet.InvocationPromptReader {
			if late.ClaudeWiring == nil || late.ClaudeWiring.driver == nil {
				return nil
			}
			return late.ClaudeWiring.driver
		}),
		// The transcript read asks the stage driver for a running writer's
		// scanned records. A daemon without a Claude driver serves a running
		// writer as unavailable.
		signet.WithLiveTranscripts(func() signet.LiveTranscriptReader {
			if late.ClaudeWiring == nil || late.ClaudeWiring.driver == nil {
				return nil
			}
			return liveTranscriptReader{driver: late.ClaudeWiring.driver}
		}),
		// A send_writer_message offers its message through the stage driver.
		// A daemon without a Claude driver refuses the command before
		// recording anything.
		signet.WithWriterMessages(func() signet.WriterMessageSender {
			if late.ClaudeWiring == nil || late.ClaudeWiring.driver == nil {
				return nil
			}
			return writerMessageSender{driver: late.ClaudeWiring.driver, noRun: domain.OperatorMessageRefusalRunEnded}
		}),
		// An approved image-policy adoption wakes upkeep to build under it.
		signet.WithImageUpkeepWake(func() {
			if late.UpkeepTrigger != nil {
				late.UpkeepTrigger.Wake()
			}
		}),
		signet.WithPairingKey(pairingKey),
		signet.WithHostFacts(signet.HostFacts{DisplayName: hostName, ConnectionMode: connectionMode}),
		signet.WithClock(cfg.Now),
		signet.WithRunningWork(running.Counts),
		signet.WithLogger(cfg.Logger),
		signet.WithDoctorSchedule(DoctorScheduleID, doctorAvailable.Load),
		signet.WithBlobStore(blobs),
		// Client task submission (plan §5.11) resolves each project's policy from
		// its operator-configured startup snapshot, independently of label intake.
		// An omitted manual-submission file disables new client tasks. The
		// readiness gate is read through late, since the composition that
		// evaluates readiness is built after this service.
		signet.WithTaskSubmitter(engine.NewTaskSubmitter(blobs, manualInitiator, late.ProjectReadinessGate)),
		// A client line change runs the engine's rule inside the command's
		// transaction, so the receipt commits with the line.
		signet.WithTaskLineChanger(func(
			ctx context.Context, tx *store.WriteTx, change signet.TaskLineChange, now time.Time,
		) (signet.TaskLineChangeOutcome, error) {
			result, err := engine.ChangeTaskLineTx(ctx, tx, engine.ChangeTaskLineRequest{
				TaskID: change.TaskID, Role: change.Role, Selection: change.Selection, Clear: change.Clear,
				Source: change.Source,
			}, now)
			return signet.TaskLineChangeOutcome{Recorded: result.Recorded, Line: result.Line}, err
		}),
		// A policy orders enrollments on the admitted lineup, which exists
		// only after the Claude or scenario composition; without one the
		// command answers 400 and records nothing. Signet has already put
		// the request's enrollment orders in canonical form.
		signet.WithRoutingPolicySetter(func(
			ctx context.Context, tx *store.WriteTx, change signet.RoutingPolicyChange, now time.Time,
		) (signet.RoutingPolicyOutcome, error) {
			agents := late.Agents()
			if agents == nil {
				return signet.RoutingPolicyOutcome{}, signet.ErrOperatorSettingUnavailable
			}
			result, err := engine.SetRoutingPolicyTx(ctx, tx, agents.Tree, agents.LineupRevision,
				engine.SetRoutingPolicyRequest{
					Roles: change.Roles, DrainFirstAccount: change.DrainFirstAccount,
					Source: change.Source, SetBy: change.SetBy,
				}, now)
			return signet.RoutingPolicyOutcome{Recorded: result.Recorded, Policy: result.Policy}, err
		}),
		// A workflow policy change records one layer in the command's
		// transaction; the projects it may name, and the bootstrap lists, are
		// the ones the manual submission file configures.
		signet.WithWorkflowPolicySetter(func(
			ctx context.Context, tx *store.WriteTx, change signet.WorkflowPolicyChange, now time.Time,
		) (signet.WorkflowPolicyOutcome, error) {
			result, err := engine.SetWorkflowPolicyTx(ctx, tx, engine.SetWorkflowPolicyRequest{
				Scope: change.Scope, ProjectID: change.ProjectID, Key: change.Key, Value: change.Value,
				SetBy: change.SetBy,
			}, now)
			return signet.WorkflowPolicyOutcome{Recorded: result.Recorded, Revision: result.Revision}, err
		}),
		signet.WithServedProjects(slices.Sorted(maps.Keys(cfg.ManualProjects))),
		// An alternate-agent choice re-derives its rule against the admitted
		// lineup and the daemon's admission settings, which exist only after
		// the Claude or scenario composition; without one both commands
		// answer 400 and record nothing.
		signet.WithAlternateAgentRetrier(func(
			ctx context.Context, tx *store.WriteTx, command domain.Command, item domain.AttentionItem, now time.Time,
		) (domain.AlternateAgentRetry, error) {
			agents := late.Agents()
			if agents == nil {
				return domain.AlternateAgentRetry{}, signet.ErrOperatorSettingUnavailable
			}
			return agents.AcceptAlternateAgentRetryTx(ctx, tx, command, item, now)
		}),
		signet.WithParkedTaskMover(func(
			ctx context.Context, tx *store.WriteTx, request domain.ParkedTaskMoveRequest, now time.Time,
		) (domain.ParkedTaskMoveReceipt, error) {
			agents := late.Agents()
			if agents == nil {
				return domain.ParkedTaskMoveReceipt{}, signet.ErrOperatorSettingUnavailable
			}
			return agents.MoveParkedTaskTx(ctx, tx, request, now)
		}),
		// The catalog, like the tree it projects, exists only after the
		// Claude or scenario composition; until then, and in the fake-driver
		// composition that loads no tree, the bootstrap's catalog carries an
		// empty lineup and a null lineup_revision beside the enrollments the
		// store holds, and the heartbeat's lineup_revision is null.
		signet.WithAgentCatalog(func() *signet.AgentCatalog { return late.AgentCatalog }),
		signet.WithUsageRefreshAge(usageRefreshAge),
		// A client's refresh or reassignment starts its collection only after
		// the command commits.
		signet.WithUsageOperator(usageOperator{coordinator: usage}),
		signet.WithNtfy(signet.NtfyConfig{
			BaseURL: cfg.NtfyURL, TopicKey: topicKey,
		}),
		// The effective digest exists only after the Claude composition
		// (ComposeClaudeWorkflow); the func indirection lets the
		// decision-time adoption gate read it then. The fake-driver
		// composition leaves it empty (gate absent); the scenario's review
		// source is the fake's default configuration.
		signet.WithEffectiveReviewConfiguration(func() domain.Digest {
			if late.ScenarioWiring != nil {
				return fake.DefaultReviewConfigurationDigest
			}
			if late.ClaudeWiring == nil {
				return ""
			}
			return late.ClaudeWiring.ReviewConfigurationDigest
		}),
	)
	return attention
}

// newScenarioParts gathers what ComposeScenario takes, including the values
// it needs from package main's helpers: the unattended admission floor,
// both delivery validators over one production materializer, the store's
// import authority and export recorder, the publication watches, and the
// Claude composition's agent expiry margin. Each but the margin is the value
// the scenario computed for itself before it left package main; the margin
// is the Claude composition's own constant.
func newScenarioParts(
	st *store.Store, attention *signet.Service, blobs *signet.BlobStore,
	lock *daemonlock.Lock, bound ward.LaunchBound, running *engine.RunningWork, cfg StartOptions,
) (ScenarioParts, error) {
	materializer, err := ProductionMaterializer(blobs)
	if err != nil {
		return ScenarioParts{}, err
	}
	return ScenarioParts{
		Store: st, Attention: attention, Blobs: blobs, Lock: lock, Bound: bound,
		DBPath: cfg.DBPath, Logger: cfg.Logger, Scenario: cfg.Scenario, Running: running,
		AdmissionFloor:                   AdmissionFloor(domain.ModeUnattended),
		ImplementationDeliveryValidation: ProductionImplementationDeliveryValidator(materializer),
		SpecificationDeliveryValidation:  ProductionSpecificationDeliveryValidator(materializer),
		Imports:                          admissionauth.Authority{Store: st, Blobs: blobs},
		Exports:                          ExportRecorder{Store: st},
		PublicationWatches:               PublicationWatchRegistrations(st),
		AgentExpiryMargin:                AgentExpiryMargin,
	}, nil
}

// trackedConfigurations is the configuration of every image ward holds
// proof state for, which the doctor judges.
func trackedConfigurations(backend *ward.Backend) []domain.Digest {
	images := backend.TrackedImages()
	digests := make([]domain.Digest, len(images))
	for i, image := range images {
		digests[i] = backend.ConfigurationDigestFor(image)
	}
	return digests
}

// newDoctorPass returns a doctor pass, which does nothing outside Claude
// mode. The startup pass takes a nil probe, so it reports recorded
// credential-integrity marks only and starting the daemon starts no
// observer container; scheduled passes take the live probe, except while an
// update drain or an execution pause is in force, when they report recorded
// marks too.
func newDoctorPass(
	cfg StartOptions, st *store.Store, attention *signet.Service, claudeWiring *ClaudeComposition,
	doctorConvergenceLock *sync.Mutex, running *engine.RunningWork, probe CredentialIntegrityProbe,
) func(context.Context) error {
	return func(runCtx context.Context) error {
		if cfg.Claude == nil {
			return nil
		}
		passProbe, endProbe, err := ProbeUnlessDraining(runCtx, st, running, probe, cfg.Logger)
		if err != nil {
			return err
		}
		// The probe runs before the lock is taken. It lasts as long as
		// its observer containers do, and the unattended engine waits on
		// this lock before every dispatch.
		replay := reserveIntegrityProbe(runCtx, claudeWiring.work, passProbe, cfg.Logger)
		endProbe()
		// Project readiness reads GitHub only in each project's own loop
		// (projectReadinessSet.run), so a pass, the startup one included,
		// reruns only its store-local checks.
		readiness := claudeWiring.readiness
		doctorConvergenceLock.Lock()
		defer doctorConvergenceLock.Unlock()
		doctor := operations.Doctor{
			Store: st, Attention: attention,
			ProjectID:                 domain.ProjectID("project-system"),
			Backend:                   domain.BackendFreshVMReadOnlyVolumeHandoff,
			ConfigurationDigests:      trackedConfigurations(claudeWiring.Backend),
			ReviewConfigurationDigest: claudeWiring.ReviewConfigurationDigest,
			Mode:                      cfg.Claude.OperatingMode,
			Now:                       cfg.Now,
			CredentialIntegrityProbe:  replay,
			IdentityLabel:             cfg.IdentityLabel,
			CordonConfigurationDigest: claudeWiring.cordon.ConfigurationDigest(),
		}
		_, err = doctor.Run(runCtx)
		// A readiness card this daemon does not evaluate was left by a
		// composition for another project, or by one that kept a record
		// when this one keeps none; nothing else would conclude it.
		var evaluated []domain.ProjectID
		if readiness != nil {
			evaluated = readiness.projects()
		}
		err = errors.Join(err, doctor.ConcludeProjectReadinessExcept(runCtx, evaluated))
		// A failed doctor check does not keep readiness from being
		// refreshed, so a trust profile changed since the last observation
		// is still caught.
		if readiness != nil {
			err = errors.Join(err, readiness.refresh(runCtx, doctor))
		}
		return err
	}
}

// reserveIntegrityProbe runs a doctor pass's credential-integrity probe once
// under one probe reservation (plan §5.4): its observer containers run one at
// a time. It waits in the memory order, because the pass takes no lock until
// the probe is done. A reservation that fails is the probe's failure, which
// the doctor reports as nothing checked.
func reserveIntegrityProbe(
	ctx context.Context, work daemonWorkRunner, probe CredentialIntegrityProbe, logger *slog.Logger,
) CredentialIntegrityProbe {
	if probe == nil {
		return nil
	}
	var replay CredentialIntegrityProbe
	err := func() error {
		id, err := engine.NewDaemonWorkID("integrity-probe")
		if err != nil {
			return err
		}
		return work.reserved(ctx, engine.DaemonWork{
			Kind: domain.ReservationProbe, ID: id, Size: probeSize, VMs: 1,
		}, true, func(ctx context.Context) error {
			replay = probe.runOnce(ctx)
			return nil
		})
	}()
	if replay == nil {
		return func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
			return nil, fmt.Errorf("reserve memory for the credential-integrity probe: %w", err)
		}
	}
	if err != nil && logger != nil {
		logger.Error("credential-integrity probe: release its memory reservation", "error", err)
	}
	return replay
}

// startServing starts usage collection, model discovery, the API and
// control servers, the workflow loops, local backups, and attention
// deliveries. It cannot fail: start registers the cleanup that stops
// these goroutines as soon as it returns, and a component that exits
// later reports through ComponentExited.
func (d *Daemon) startServing(
	parent, ctx context.Context, cfg StartOptions, st *store.Store, attention *signet.Service,
	workflow *engine.Engine, claudeWiring *ClaudeComposition, settleDiscovery func(),
	localBackups *store.LocalBackupProducer, running *engine.RunningWork, logger *slog.Logger,
) {
	// Usage collection starts before the control socket serves and the
	// scheduler runs, either of which can trigger it. It only observes and
	// ends only at shutdown, so it is not a supervised component: nothing it
	// meets stops the daemon.
	d.Usage.Start(ctx)
	d.Go(func() {
		d.Usage.Wait()
	})
	// Model discovery observes like usage collection: it runs once in the
	// background, one container at a time, and nothing it meets stops the
	// daemon. The Claude workflow's dispatch waits until it settles.
	if claudeWiring != nil {
		refresh := newModelCatalogRefresh(st, *cfg.Claude, claudeWiring.ContainerBin,
			cfg.ClaudeModelDiscoverer, cfg.CodexModelDiscoverer, logger)
		refresh.running = running
		refresh.work = claudeWiring.work
		refresh.settled = settleDiscovery
		d.Go(func() {
			refresh.run(ctx)
		})
	}
	d.StartServers(parent, ctx)
	if workflow != nil {
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentWorkflow, workflow.RunTaskCancellations(ctx, cfg.ReconcileInterval))
		})
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentWorkflow, workflow.Run(ctx, cfg.ReconcileInterval))
		})
	}
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentLocalBackups, localBackups.Run(ctx))
	})
	if cfg.AttentionDeliveryInterval > 0 {
		d.Go(func() {
			err := attention.RunDeliveries(ctx, cfg.AttentionDeliveryInterval, func(err error) {
				reportAttentionDelivery(cfg.Logger, err)
			})
			if errors.Is(err, signet.ErrNotifierUnavailable) {
				// A channel that cannot publish is a daemon without
				// notifications, not a failed component: pairing already
				// fails closed on the same check, and the inbox still works.
				if cfg.Logger != nil {
					cfg.Logger.Warn("phone notifications are off", "error", err)
				}
				return
			}
			d.ComponentExited(parent, ctx, daemonshell.ComponentAttentionDeliveries, err)
		})
	}
}

// startClaudeLoops starts the Claude loops after start has registered the
// cleanup that stops them, and marks the doctor available before its
// scheduler starts.
func (d *Daemon) startClaudeLoops(
	parent, ctx context.Context, cfg StartOptions, claudeWiring *ClaudeComposition, workflow *engine.Engine,
	loops *ClaudeLoops, doctorAvailable *atomic.Bool, logger *slog.Logger,
) {
	claudeSched := loops.ClaudeSched
	activeReconciler := loops.ActiveReconciler
	intakeReconcilerLoop := loops.IntakeReconcilerLoop
	upkeepTrigger := loops.UpkeepTrigger
	d.Go(func() {
		err := claudeWiring.FollowUpFiler.Run(ctx, defaultFollowUpFilingInterval, func(err error) {
			if cfg.Logger != nil {
				cfg.Logger.Error("follow-up filing pass failed", "error", err)
			}
		})
		d.ComponentExited(parent, ctx, daemonshell.ComponentFollowUpFiling, err)
	})
	// The comment dispatcher posts on the duplicate branch of follow-up
	// filing, so it exits under the filing's supervision kind.
	d.Go(func() {
		err := claudeWiring.IssueCommentDispatcher.Run(ctx, defaultFollowUpFilingInterval, func(err error) {
			if cfg.Logger != nil {
				cfg.Logger.Error("issue comment pass failed", "error", err)
			}
		})
		d.ComponentExited(parent, ctx, daemonshell.ComponentFollowUpFiling, err)
	})
	doctorAvailable.Store(true)
	d.Go(func() {
		err := claudeWiring.ReviewReplier.Run(ctx, time.Minute, func(err error) {
			if cfg.Logger != nil {
				cfg.Logger.Warn("external review reply sweep", "error", err)
			}
		})
		d.ComponentExited(parent, ctx, daemonshell.ComponentReviewReplies, err)
	})
	if claudeWiring.HandBackLabels != nil {
		d.Go(func() {
			err := claudeWiring.HandBackLabels.Run(ctx, time.Minute, func(err error) {
				if cfg.Logger != nil {
					cfg.Logger.Warn("hand-back label sweep", "error", err)
				}
			})
			d.ComponentExited(parent, ctx, daemonshell.ComponentHandBackLabels, err)
		})
	}
	if claudeWiring.CheckReruns != nil {
		d.Go(func() {
			err := claudeWiring.CheckReruns.Run(ctx, time.Minute, func(err error) {
				if cfg.Logger != nil {
					cfg.Logger.Warn("check rerun sweep", "error", err)
				}
			})
			d.ComponentExited(parent, ctx, daemonshell.ComponentCheckReruns, err)
		})
	}

	// The production publication lane gets its own loop: one task holds a
	// clone, a containerized verification, and GitHub calls for minutes,
	// which inside the reconcile loop would stall every other run,
	// invocation, and attention item for that whole span (issue #425).
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentProductionPublication,
			workflow.RunProductionPublications(ctx, cfg.ReconcileInterval))
	})
	d.Go(func() {
		err := claudeSched.Run(ctx, cfg.SchedulerInterval)
		doctorAvailable.Store(false)
		d.ComponentExited(parent, ctx, daemonshell.ComponentScheduler, err)
	})
	d.Go(func() {
		err := activeReconciler.Run(ctx,
			DefaultActiveResourceInterval, OperatorActiveResourceInterval, cfg.Logger)
		d.ComponentExited(parent, ctx, daemonshell.ComponentActiveResource, err)
	})
	d.Go(func() {
		err := intakeReconcilerLoop.Run(ctx, DefaultIntakeInterval, cfg.Logger)
		d.ComponentExited(parent, ctx, daemonshell.ComponentLabelIntake, err)
	})
	// The start and tip-advance triggers, one worker per repository: an
	// upgrade's rebuild can take an hour, so start does not wait for it.
	d.Go(func() {
		upkeepTrigger.Run(ctx, logger)
	})
	// The build cache builds that follow upkeep's passes.
	d.Go(func() {
		loops.BuildCacheTrigger.Run(ctx, logger)
	})
	// Each project's readiness loop, which makes the daemon's first GitHub
	// observation of its readiness; like the trigger it logs a failed
	// observation and runs until ctx ends.
	if loops.ReadinessLoop != nil {
		d.Go(func() {
			loops.ReadinessLoop(ctx)
		})
	}
}

// startScenarioLoops starts the scenario's forge, publication lane, and
// scheduler, at the point where the Claude loops would start.
func (d *Daemon) startScenarioLoops(
	parent, ctx context.Context, cfg StartOptions, scenarioWiring *ScenarioComposition, workflow *engine.Engine,
) {
	// The scenario's own loops: the in-process forge publication talks
	// to, the publication lane, and the durable scheduler's publication
	// watches. The forge is an HTTP server like the API, so its exit is
	// the same component failure.
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentHTTP, scenarioWiring.ServeForge(ctx, cfg.Logger))
	})
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentProductionPublication,
			workflow.RunProductionPublications(ctx, cfg.ReconcileInterval))
	})
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentScheduler,
			scenarioWiring.Scheduler.Run(ctx, cfg.SchedulerInterval))
	})
}
