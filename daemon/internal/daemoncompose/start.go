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
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const defaultFollowUpFilingInterval = time.Minute

type StartSeams struct {
	BeforeCompose         func(context.Context, *Daemon) error
	AfterBackgroundStart  func() error
	BeforeStoreClose      func()
	UsageCollectors       map[domain.HarnessClientKind]ward.UsageCollector
	ClaudeModelDiscoverer ClaudeModelDiscoverer
	CodexModelDiscoverer  CodexModelDiscoverer
	Now                   func() time.Time
	Build                 domain.Digest
}

type StartOptions struct {
	DBPath                    string
	StateDir                  string
	ListenAddr                string
	FakeDriverEnabled         bool
	FakeDriverDir             string
	NtfyURL                   string
	ReconcileInterval         time.Duration
	ReconcileIdleInterval     time.Duration
	DoctorInterval            time.Duration
	SchedulerInterval         time.Duration
	AttentionDeliveryInterval time.Duration
	ApprovedRecipes           map[domain.Digest]bool
	SeedWalkingSkeleton       bool
	SeedFixture               seedfixture.Name
	IntakeInitiators          []IntakeInitiator
	MemoryBudgetMiB           int
	Logger                    *slog.Logger
	Claude                    *ClaudeDriverConfig
	pausedCodexUsage          runnerio.UsageCollector
	AppAuthority              AppAuthority
	StoredExecution           *StoredExecution
	ListenWait                *ListenWait
	Scenario                  *Scenario
	ManualProjects            map[domain.ProjectID]engine.ManualInitiator
	ManualInitiator           func(domain.ProjectID) (engine.ManualInitiator, bool)
	StoreOptions              store.Options
	ReadinessEnvironment      string
	Version                   string
	StartedAt                 time.Time
	IdentityLabel             func(domain.AuthIdentity) string
	WrapFakeDriver            func(*fake.StageDriver) exec.StageDriver
	OpenControl               func(dbPath, stateDir string) (ControlSocket, error)
	StartSeams
}

type ControlSocket interface {
	daemonshell.PairingControl
	Configure(apiURL string, mint func(context.Context, domain.DeviceScope) (string, domain.PairingCode, error))
	RegisterStartRoutes(StartRouteInputs)
	RegisterRoutes(ControlRouteInputs)
	Publish() error
}

type StartRouteInputs struct {
	Attention      *signet.Service
	ExecutionPause *ExecutionPauseControl
}

type ControlRouteInputs struct {
	Store                     *store.Store
	Blobs                     *signet.BlobStore
	LocalBackupFiles          *store.LocalBackupFiles
	ApprovedRecipes           map[domain.Digest]bool
	IntegrityProbe            CredentialIntegrityProbe
	Usage                     *usagecollect.Coordinator
	Attention                 *signet.Service
	CommitWorkflowClosure     func(context.Context, domain.TaskID, func() error) error
	CommitTaskStop            func(context.Context, domain.TaskID, func() error) error
	ReleaseVerificationMemory func(context.Context, domain.TaskID, bool) (engine.VerificationMemoryRelease, error)
	ReleaseDaemonMemory       func(context.Context, domain.InvocationID) (DaemonMemoryRelease, error)
	UpdateDrain               engine.UpdateDrain
	CancelRootImplementations func(context.Context) error
	Running                   *engine.RunningWork
	Execution                 ExecutionState
	ExecutionPause            *ExecutionPauseControl
	RepositoryIDs             []int64
	ProjectReadinessGate      engine.ProjectReadinessGate
	Onboard                   *OnboardHost
	HostChecks                *HostChecks
	Shutdown                  <-chan struct{}
}

type Daemon struct {
	*daemonshell.Shell
	Store                *store.Store
	Attention            *signet.Service
	Workflow             *engine.Engine
	Driver               *fake.StageDriver
	Usage                *usagecollect.Coordinator
	ProjectReadinessGate engine.ProjectReadinessGate
	ContainerCLIRecheck  *ContainerCLIRecheck
	CrashLoopResume      <-chan struct{}
}

var errCrashLoopRecovery = errors.New("cannot restore the driver for crash-loop recovery")

func Start(parent context.Context, stop func(), cfg StartOptions) (*Daemon, error) {
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now()
	}
	d, err := startDaemon(parent, stop, cfg, false)
	if !errors.Is(err, errCrashLoopRecovery) || parent.Err() != nil {
		return d, err
	}
	if cfg.Logger != nil {
		cfg.Logger.Error("serving the crash-loop hold without a driver", "error", err)
	}
	return startDaemon(parent, stop, cfg, true)
}

func startDaemon(parent context.Context, stop func(), cfg StartOptions, driverless bool) (_ *Daemon, err error) {
	startedAt := cfg.StartedAt
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if cfg.AppAuthority.Prod != nil && cfg.AppAuthority.Lock != nil {
		return nil, errors.New("app authority: a held lock and prod's gated order are exclusive")
	}
	if cfg.StoredExecution != nil && (cfg.Claude != nil ||
		(cfg.AppAuthority.Prod == nil && cfg.AppAuthority.Lock == nil) || len(cfg.ManualProjects) > 0) {
		return nil, errors.New("stored execution: needs prod's gated order or a held App authority lock " +
			"and excludes a configured driver and a manual-submission file, which it reads from the settings")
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
	var switches storedSwitches
	if cfg.StoredExecution != nil {
		switches, err = readStoredSwitches(parent, cfg.DBPath, storeOptions, logger)
		if err != nil {
			return nil, fmt.Errorf("read the execution settings: %w", err)
		}
		storeOptions = storedStoreOptions(storeOptions, switches.recipes)
	}
	backupHealth, err := localBackupFiles.NewCheckpointHealthSource(
		blobs, storeOptions.ApprovedRecipes,
		engine.BackupPayloadExtractors())
	if err != nil {
		return nil, err
	}
	storeOptions.BackupHealthSource = backupHealth
	build := cfg.Build
	if build == "" {
		build, err = ExecutableBuild()
		if err != nil {
			return nil, err
		}
	}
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
	start := engine.DaemonStart{Store: st, Build: build, StartedAt: startedAt, Now: nowOrWallClock(cfg.Now)}
	if err := start.Record(parent); err != nil {
		return nil, err
	}
	authorityLock := cfg.AppAuthority.Lock
	var acquiredAuthorityLock *publish.AuthorityWriterLock
	defer func() {
		if !success {
			_ = acquiredAuthorityLock.Close()
		}
	}()
	var (
		gated         ExecutionState
		retryStateDir string
		stored        storedDecision
	)
	if cfg.StoredExecution != nil {
		stored, err = decideStoredExecution(parent, st, switches, *cfg.StoredExecution)
		if err != nil {
			return nil, err
		}
		gated = stored.state
	}
	storedProceeds := cfg.StoredExecution != nil && gated == ""
	pausable := cfg.AppAuthority.Prod != nil && (cfg.Claude != nil || cfg.StoredExecution != nil)
	var authorityStateDir string
	if pausable {
		authorityStateDir = appStateRoot(cfg)
	}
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
			acquiredAuthorityLock = authorityLock
			if gated == ExecutionAuthorityInUse {
				retryStateDir = stateDir
			}
		}
		if !gated.Runs() {
			if cfg.Claude != nil && cfg.UsageCollectors == nil {
				cfg.pausedCodexUsage = codexUsageCollector(st, cfg.Claude)
			}
			cfg.Claude = nil
		}
	} else if storedProceeds && authorityLock != nil {
		gated = ExecutionConfigured
	}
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
		cfg.Claude = &claude
	}
	crashLoop, err := st.CrashLoopHoldInForce(parent)
	if err != nil {
		return nil, err
	}
	retryOnResume := crashLoop && (cfg.Claude != nil || cfg.StoredExecution != nil || cfg.pausedCodexUsage != nil)
	if driverless && crashLoop {
		cfg.Claude = nil
		gated = ""
	}
	if retryOnResume {
		cfg.UsageCollectors = map[domain.HarnessClientKind]ward.UsageCollector{}
	}
	if cfg.Claude != nil {
		claude := *cfg.Claude
		if crashLoop {
			stop = cancel
			claude.RunConformance = false
			composeErr = func(err error) error {
				return fmt.Errorf("%w: %w", errCrashLoopRecovery, err)
			}
		}
		claude.AuthorityLock = authorityLock
		claude.Cordon.Database = cfg.DBPath
		cfg.Claude = &claude
	}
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
	updateDrain := engine.UpdateDrain{Store: st, Build: build, Now: cfg.Now}
	claudeStartup.recoveryOnly = crashLoop
	claudeStartup.LiftUpdateDrain = func(ctx context.Context) error {
		return liftUpdateDrainAtStart(ctx, updateDrain, logger)
	}
	running := engine.NewRunningWork()
	verificationProgress := engine.NewVerificationProgress()
	usageRefreshAge, usage, claudeUsageCaptures := newUsageCollection(st, cfg, late)
	attention := newAttentionService(st, blobs, cfg, pairingKey, hostName, connectionMode, topicKey,
		cfg.ManualInitiator, usage, usageRefreshAge, &doctorAvailable, late, running, verificationProgress)
	defer func() {
		if err != nil && scenarioWiring != nil {
			_ = scenarioWiring.Listener.Close()
			_ = scenarioWiring.Close(context.Background())
		}
	}()
	if loopbackTwin != nil {
		logger.Info("serving same-host loopback twin listener",
			"primary", listener.Addr().String(), "loopback", loopbackTwin.Addr().String())
	}
	server := &http.Server{
		Handler: signet.NewHTTPHandler(attention, signet.NewRequestAuthorizer(st), signet.HealthResponse{
			Status: "ok", Version: cfg.Version, StartedAt: startedAt.UTC(),
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	server.RegisterOnShutdown(attention.Shutdown)
	sessionCloser := &lateSessionCloser{}
	d := &Daemon{
		Shell: daemonshell.New(daemonshell.Parts{
			Lock: lock, Store: st, Listener: listener, LoopbackTwin: loopbackTwin, Server: server,
			Pairing: pairing, SessionCloser: sessionCloser, AppAuthority: authorityLock,
			ProcessLock: cfg.AppAuthority.Lock != nil,
			Cancel:      cancel, Logger: logger, Now: start.Now, StartedAt: startedAt,
		}),
		Store: st, Attention: attention, Driver: driver, Usage: usage,
		ProjectReadinessGate: late.ProjectReadinessGate,
	}
	if gated == ExecutionContainerCLIMissing {
		d.ContainerCLIRecheck = newContainerCLIRecheck(cfg.StoredExecution.MissingContainerCLI)
	}
	var executionPause *ExecutionPauseControl
	started := nowOrWallClock(cfg.Now)().UTC()
	if pausable {
		executionPause = &ExecutionPauseControl{
			store: st, readiness: attention.RestartReadiness, restart: d.RequestRestart,
			now: nowOrWallClock(cfg.Now), composes: gated.Runs(), checks: &late.checks,
			started: started, cordon: late.composedCordon,
			recheck: d.ContainerCLIRecheck,
		}
	}
	composesDriver := cfg.FakeDriverEnabled || cfg.Claude != nil || cfg.Scenario != nil
	if err := late.checks.begin(parent, st, composesDriver, nowOrWallClock(cfg.Now)()); err != nil {
		return nil, err
	}
	pairing.Configure(d.Readiness().APIURL, attention.MintPairingCode)
	pairing.RegisterStartRoutes(StartRouteInputs{Attention: attention, ExecutionPause: executionPause})
	if err := liftUpdateDrainAtStart(parent, updateDrain, logger); err != nil {
		return nil, err
	}
	d.StartServers(parent, ctx)
	defer func() {
		if !success {
			if stop != nil {
				stop()
			}
			d.AbortStart()
		}
	}()
	if err := pairing.Publish(); err != nil {
		return nil, err
	}
	if composesDriver && cfg.BeforeCompose != nil {
		if err := cfg.BeforeCompose(parent, d); err != nil {
			return nil, composeErr(err)
		}
	}
	if storedProceeds && cfg.Claude != nil {
		if err := SweepImageScratch(cfg.Claude.SeedRoot, logger); err != nil {
			logger.Warn("sweep leftover image scratch", "seed_root", cfg.Claude.SeedRoot, "error", err)
		}
		decideContainersOff(parent, st, cfg.Claude, nowOrWallClock(cfg.Now)(), logger)
		if err := checkHost(parent, *cfg.Claude, productionHostProbes()); err != nil {
			return nil, composeErr(err)
		}
	}
	bound, err := cfg.startupLaunchBound(parent, st, cfg.ManualProjects)
	if err != nil {
		return nil, composeErr(err)
	}
	logLaunchBound(cfg.Logger, bound)
	if cfg.FakeDriverEnabled {
		workflow, err = ComposeFakeWorkflow(
			st, attention, cfg.WrapFakeDriver(driver), lock, bound, running, cfg.Logger)
		if err != nil {
			return nil, err
		}
		late.bindWorkflow(workflow)
		if cfg.SeedWalkingSkeleton {
			if err := SeedWalkingSkeleton(parent, workflow); err != nil {
				return nil, err
			}
		}
	} else if cfg.Claude != nil {
		var claude *ClaudeWorkflow
		claude, err = ComposeClaudeWorkflow(ctx, st, attention, blobs, lock, bound, claudeStartup, cfg.ManualProjects,
			claudeUsageCaptures, &doctorConvergenceLock, &startupSessionCloser, late, running, verificationProgress)
		if err != nil {
			return nil, composeErr(err)
		}
		claudeWiring, workflow, upkeeps = claude.ClaudeWiring, claude.Workflow, claude.ImageUpkeeps
		claudeRebuild, claudeMemory = claude.Rebuild, claude.Memory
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
		late.scenario.Store(scenarioWiring)
		late.agentCatalog.Store(&scenarioWiring.Catalog)
		workflow = scenarioWiring.Workflow
		late.bindWorkflow(workflow)
	}
	var integrityProbe CredentialIntegrityProbe
	if cfg.Claude != nil {
		integrityProbe = NewCredentialIntegrityProbe(st,
			productionCredentialIntegrityObservers(
				*cfg.Claude, ward.NewCLIRuntime(claudeWiring.ContainerBin), claudeWiring.wardScratch, claudeWiring.hostTokens),
			cfg.Now, cfg.Logger)
	}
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
	if !driverless || !crashLoop {
		if err := ConvergeStoredState(parent, st, execution, executionDetail, leftOut, cfg.Now, logger); err != nil {
			return nil, err
		}
	}
	if cfg.ListenWait != nil {
		if err := convergeListenerFallback(parent, st, cfg.ListenAddr, listener.Addr(), listenAbsent, cfg.Now); err != nil {
			return nil, fmt.Errorf("report the listener: %w", err)
		}
	}
	onboardHost, sessions := composeOnboardSessions(
		ctx, cfg.DBPath, st, execution, claudeWiring, claudeRebuild, claudeMemory, running, cfg.Now,
	)
	hostChecks := composeHostChecks(ctx, st, execution, claudeWiring, workflow)
	if hostChecks != nil {
		sessions = sessionGroup{hostChecks, sessions}
	}
	if sessions != nil {
		startupSessionCloser = sessions
	} else if scenarioWiring != nil {
		sessions = scenarioWiring
	}
	sessionCloser.closer = sessions
	d.Workflow = workflow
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
	routes := ControlRouteInputs{
		Store: st, Blobs: blobs, LocalBackupFiles: localBackupFiles, ApprovedRecipes: storeOptions.ApprovedRecipes,
		IntegrityProbe: integrityProbe, Usage: d.Usage, Attention: attention,
		UpdateDrain: updateDrain, Running: running, Execution: execution,
		ProjectReadinessGate: late.ProjectReadinessGate, RepositoryIDs: servedIDs,
		Onboard: onboardHost, HostChecks: hostChecks, Shutdown: ctx.Done(), ExecutionPause: executionPause,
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
	var fakeSched *scheduler.Scheduler
	var loops *ClaudeLoops
	if cfg.FakeDriverEnabled {
		fakeSched, err = NewFakeScheduler(st)
		if err != nil {
			return nil, err
		}
		fakeSched.SetLogger(cfg.Logger)
	} else if claudeWiring != nil && !crashLoop {
		loops, err = ComposeClaudeLoops(parent, st, attention, blobs, claudeStartup, claudeWiring, workflow, upkeeps,
			runDoctor, d.Usage.CollectAll, late, &doctorConvergenceLock)
		if err != nil {
			return nil, composeErr(err)
		}
		if onboardHost != nil {
			onboardHost.SetScheduler(loops.ClaudeSched)
			loops.ServeRepositories(onboardHost.AddServedRepository)
		}
		if hostChecks != nil {
			loops.serveHostChecks(hostChecks)
		}
	}
	if workflow != nil {
		if err := d.EnableDurableStopRecovery(parent); err != nil {
			return nil, composeErr(fmt.Errorf("enable durable-stop recovery: %w", err))
		}
	}

	if err := late.checks.finish(parent, st, nowOrWallClock(cfg.Now)()); err != nil {
		return nil, err
	}
	pairing.RegisterRoutes(routes)
	d.startBackground(parent, ctx, cfg, st, attention, workflow, claudeWiring, settleDiscovery, localBackups, running, logger, crashLoop)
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
			leaseRoot: cfg.AppAuthority.Prod.LeaseRoot, stateDir: authorityStateDir, retryStateDir: retryStateDir,
			now: nowOrWallClock(cfg.Now), logger: logger,
		}
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentExecutionPause, waiter.run(ctx))
		})
	}
	if retryOnResume {
		resumed := make(chan struct{})
		d.CrashLoopResume = resumed
		d.Go(func() {
			if err := st.WaitForCrashLoopResume(ctx); err != nil {
				d.ComponentExited(parent, ctx, daemonshell.ComponentWorkflow, err)
				return
			}
			close(resumed)
		})
	} else if pausable && cfg.StoredExecution != nil {
		adoption := newCordonAdoptionWorker(
			st, cfg.StateDir, build, started, claudeWiring, cfg.StoredExecution.CompositionFailure,
			StoredCodexPinApproval(st, switches.enabled, cfg.StoredExecution.Launch, nowOrWallClock(cfg.Now)), logger)
		adoption.readiness, adoption.restart = attention.RestartReadiness, d.RequestRestart
		adoption.work, adoption.now = running, nowOrWallClock(cfg.Now)
		d.Go(func() { adoption.run(ctx) })
	}
	if scenarioWiring != nil {
		d.startScenarioLoops(parent, ctx, cfg, scenarioWiring, workflow)
	}
	pairingCode, minted, err := attention.MintPairingCode(parent, domain.DeviceScopeOperator)
	if err != nil {
		return nil, fmt.Errorf("mint startup pairing code: %w", err)
	}
	if err := d.PublishReadiness(cfg.StateDir, pairingCode, minted.ExpiresAt, cfg.ReadinessEnvironment); err != nil {
		return nil, err
	}
	success = true
	lockTransferred = true
	return d, nil
}

func appStateRoot(cfg StartOptions) string {
	if cfg.Claude != nil {
		return cfg.Claude.StateRoot
	}
	return cfg.StoredExecution.Launch.AppStateDir
}

type lateSessionCloser struct {
	closer SessionCloser
}

func (l *lateSessionCloser) Close(ctx context.Context) error {
	if l.closer == nil {
		return nil
	}
	return l.closer.Close(ctx)
}

func closeStartupSessions(success bool, closer SessionCloser, stop func()) error {
	if success || closer == nil {
		return nil
	}
	if stop != nil {
		stop()
	}
	return closer.Close(context.Background())
}

func (cfg StartOptions) claudeStartup(leftOut []LeftOutProject) ClaudeStartupConfig {
	return ClaudeStartupConfig{
		Claude: cfg.Claude, Logger: cfg.Logger, StateDir: cfg.StateDir, DBPath: cfg.DBPath,
		ApprovedRecipes: cfg.ApprovedRecipes, IntakeInitiators: cfg.IntakeInitiators,
		LeftOut: leftOut, DoctorInterval: cfg.DoctorInterval, Now: cfg.Now,
	}
}

func (cfg StartOptions) reconcileCadence() engine.LoopCadence {
	return engine.LoopCadence{Busy: cfg.ReconcileInterval, Idle: cfg.ReconcileIdleInterval}
}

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

func newUsageCollection(
	st *store.Store, cfg StartOptions, late *StartupBindings,
) (time.Duration, *usagecollect.Coordinator, engine.ClaudeUsageSink) {
	usageRefreshAge := 2 * cfg.DoctorInterval
	usageCollectors, claudeUsage := usageCollectorsFor(st, cfg, late.cordonGates)
	usage := usagecollect.New(st, usageCollectors, usagecollect.Config{
		RefreshAge: usageRefreshAge, Periodic: true, Logger: cfg.Logger,
	})
	var claudeUsageCaptures engine.ClaudeUsageSink
	if claudeUsage != nil {
		claudeUsageCaptures = claudeUsageSink{collector: claudeUsage, usage: usage}
	}
	return usageRefreshAge, usage, claudeUsageCaptures
}

func newAttentionService(
	st *store.Store, blobs *signet.BlobStore, cfg StartOptions, pairingKey []byte, hostName string,
	connectionMode domain.ConnectionMode, topicKey []byte,
	manualInitiator func(domain.ProjectID) (engine.ManualInitiator, bool),
	usage *usagecollect.Coordinator, usageRefreshAge time.Duration, doctorAvailable *atomic.Bool,
	late *StartupBindings, running *engine.RunningWork, verificationProgress *engine.VerificationProgress,
) *signet.Service {
	attention := signet.NewService(st,
		signet.WithTaskStopGuard(late.CommitTaskStop),
		signet.WithTaskCompletionRetirement(func(ctx context.Context, tx *store.WriteTx, taskID domain.TaskID) error {
			_, err := engine.RetireCompletedTaskItems(ctx, tx, taskID)
			return err
		}),
		signet.WithFollowUpFiler(func() signet.FollowUpFiler {
			return FollowUpFilerBinding(late.claude.Load())
		}),
		signet.WithInvocationPrompts(late.invocationPrompts),
		signet.WithLiveTranscripts(late.liveTranscripts),
		signet.WithWriterMessages(late.writerMessages),
		signet.WithImageUpkeepWake(late.wakeImageUpkeep),
		signet.WithPairingKey(pairingKey),
		signet.WithHostFacts(signet.HostFacts{DisplayName: hostName, ConnectionMode: connectionMode}),
		signet.WithClock(cfg.Now),
		signet.WithRunningWork(running.Details),
		signet.WithVerificationProgress(currentVerificationStep(verificationProgress)),
		signet.WithLogger(cfg.Logger),
		signet.WithDoctorSchedule(DoctorScheduleID, doctorAvailable.Load),
		signet.WithBlobStore(blobs),
		signet.WithTaskSubmitter(engine.NewTaskSubmitter(blobs, manualInitiator, late.ProjectReadinessGate)),
		signet.WithTaskLineChanger(func(
			ctx context.Context, tx *store.WriteTx, change signet.TaskLineChange, now time.Time,
		) (signet.TaskLineChangeOutcome, error) {
			result, err := engine.ChangeTaskLineTx(ctx, tx, engine.ChangeTaskLineRequest{
				TaskID: change.TaskID, Role: change.Role, Selection: change.Selection, Clear: change.Clear,
				Source: change.Source,
			}, now)
			return signet.TaskLineChangeOutcome{Recorded: result.Recorded, Line: result.Line}, err
		}),
		signet.WithRoutingPolicySetter(func(
			ctx context.Context, tx *store.WriteTx, change signet.RoutingPolicyChange, now time.Time,
		) (signet.RoutingPolicyOutcome, error) {
			agents, err := late.selectedAgents()
			if err != nil {
				return signet.RoutingPolicyOutcome{}, err
			}
			result, err := engine.SetRoutingPolicyTx(ctx, tx, agents.Tree, agents.LineupRevision,
				engine.SetRoutingPolicyRequest{
					Roles: change.Roles, DrainFirstAccount: change.DrainFirstAccount,
					Source: change.Source, SetBy: change.SetBy,
				}, now)
			return signet.RoutingPolicyOutcome{Recorded: result.Recorded, Policy: result.Policy}, err
		}),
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
		signet.WithAlternateAgentRetrier(func(
			ctx context.Context, tx *store.WriteTx, command domain.Command, item domain.AttentionItem, now time.Time,
		) (domain.AlternateAgentRetry, error) {
			agents, err := late.selectedAgents()
			if err != nil {
				return domain.AlternateAgentRetry{}, err
			}
			return agents.AcceptAlternateAgentRetryTx(ctx, tx, command, item, now)
		}),
		signet.WithParkedTaskMover(func(
			ctx context.Context, tx *store.WriteTx, request domain.ParkedTaskMoveRequest, now time.Time,
		) (domain.ParkedTaskMoveReceipt, error) {
			agents, err := late.selectedAgents()
			if err != nil {
				return domain.ParkedTaskMoveReceipt{}, err
			}
			return agents.MoveParkedTaskTx(ctx, tx, request, now)
		}),
		signet.WithAgentCatalog(late.agentCatalog.Load),
		signet.WithUsageRefreshAge(usageRefreshAge),
		signet.WithUsageOperator(usageOperator{coordinator: usage, checks: &late.checks}),
		signet.WithNtfy(signet.NtfyConfig{
			BaseURL: cfg.NtfyURL, TopicKey: topicKey,
		}),
		signet.WithEffectiveReviewConfiguration(late.reviewConfiguration),
	)
	return attention
}

func newScenarioParts(
	st *store.Store, attention *signet.Service, blobs *signet.BlobStore,
	lock *daemonlock.Lock, bound runnerio.LaunchBound, running *engine.RunningWork, cfg StartOptions,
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

func trackedConfigurations(backend *ward.Backend) []domain.Digest {
	images := backend.TrackedImages()
	digests := make([]domain.Digest, len(images))
	for i, image := range images {
		digests[i] = backend.ConfigurationDigestFor(image)
	}
	return digests
}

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
		replay := reserveIntegrityProbe(runCtx, claudeWiring.work, passProbe, cfg.Logger)
		endProbe()
		readiness := claudeWiring.readiness
		doctorConvergenceLock.Lock()
		defer doctorConvergenceLock.Unlock()
		doctor := operations.Doctor{
			Store: st, Attention: attention,
			ProjectID:                 domain.ProjectID("project-system"),
			Backend:                   domain.BackendFreshVMReadOnlyVolumeHandoff,
			ConfigurationDigests:      trackedConfigurations(claudeWiring.Backend),
			BackendNotInUse:           claudeWiring.ward.isOff(),
			ReviewConfigurationDigest: claudeWiring.ReviewConfigurationDigest,
			Mode:                      cfg.Claude.OperatingMode,
			Now:                       cfg.Now,
			CredentialIntegrityProbe:  replay,
			IdentityLabel:             cfg.IdentityLabel,
			CordonConfigurationDigest: claudeWiring.cordon.ConfigurationDigest(),
		}
		_, err = doctor.Run(runCtx)
		var evaluated []domain.ProjectID
		if readiness != nil {
			evaluated = readiness.projects()
		}
		err = errors.Join(err, doctor.ConcludeProjectReadinessExcept(runCtx, evaluated))
		if readiness != nil {
			err = errors.Join(err, readiness.refresh(runCtx, doctor))
		}
		return err
	}
}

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

func (d *Daemon) startBackground(
	parent, ctx context.Context, cfg StartOptions, st *store.Store, attention *signet.Service,
	workflow *engine.Engine, claudeWiring *ClaudeComposition, settleDiscovery func(),
	localBackups *store.LocalBackupProducer, running *engine.RunningWork, logger *slog.Logger, crashLoop bool,
) {
	d.Usage.Start(ctx)
	d.Go(func() {
		d.Usage.Wait()
	})
	if claudeWiring != nil && !crashLoop {
		refresh := newModelCatalogRefresh(st, *cfg.Claude, claudeWiring.ContainerBin, claudeWiring.wardScratch,
			claudeWiring.hostTokens, cfg.ClaudeModelDiscoverer, cfg.CodexModelDiscoverer,
			func() map[domain.ExecutionHostID]*cordonGate { return claudeWiring.cordonGates }, logger)
		refresh.running = running
		refresh.work = claudeWiring.work
		refresh.settled = settleDiscovery
		d.Go(func() {
			refresh.run(ctx)
		})
	}
	if workflow != nil {
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentWorkflow, workflow.RunTaskCancellations(ctx, cfg.reconcileCadence()))
		})
		run := workflow.Run
		if claudeWiring != nil && crashLoop {
			run = workflow.RunCrashLoopRecovery
		}
		d.Go(func() {
			d.ComponentExited(parent, ctx, daemonshell.ComponentWorkflow, run(ctx, cfg.reconcileCadence()))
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
				if cfg.Logger != nil {
					cfg.Logger.Warn("phone notifications are off", "error", err)
				}
				return
			}
			d.ComponentExited(parent, ctx, daemonshell.ComponentAttentionDeliveries, err)
		})
	}
}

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

	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentProductionPublication,
			workflow.RunProductionPublications(ctx, cfg.reconcileCadence()))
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
	d.Go(func() {
		upkeepTrigger.Run(ctx, logger)
	})
	if loops.ReadinessLoop != nil {
		d.Go(func() {
			loops.ReadinessLoop(ctx)
		})
	}
	if loops.CordonedModeLoop != nil {
		d.Go(func() {
			loops.CordonedModeLoop(ctx)
		})
	}
	if loops.ServedProjectsLoop != nil {
		d.Go(func() {
			loops.ServedProjectsLoop(ctx)
		})
	}
}

func (d *Daemon) startScenarioLoops(
	parent, ctx context.Context, cfg StartOptions, scenarioWiring *ScenarioComposition, workflow *engine.Engine,
) {
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentHTTP, scenarioWiring.ServeForge(ctx, cfg.Logger))
	})
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentProductionPublication,
			workflow.RunProductionPublications(ctx, cfg.reconcileCadence()))
	})
	d.Go(func() {
		d.ComponentExited(parent, ctx, daemonshell.ComponentScheduler,
			scenarioWiring.Scheduler.Run(ctx, cfg.SchedulerInterval))
	})
}

func currentVerificationStep(progress *engine.VerificationProgress) func(domain.RunID) *signet.CurrentVerificationStep {
	return func(id domain.RunID) *signet.CurrentVerificationStep {
		step, ok := progress.Current(id)
		if !ok {
			return nil
		}
		return &signet.CurrentVerificationStep{
			Ordinal: step.Ordinal, StepCount: step.StepCount, Argv: step.Argv, StartedAt: step.StartedAt,
		}
	}
}
