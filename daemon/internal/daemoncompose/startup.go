package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	DefaultGitHubAPIBase       = "https://api.github.com"
	DefaultGitHubRemoteBase    = "https://github.com"
	defaultJanitorInterval     = 30 * time.Second
	DefaultJanitorRemovalBound = 10
)

var ReviewAuthModes = []runnerio.CodexAuthMode{
	runnerio.CodexAuthSubscription, runnerio.CodexAuthAPIKey, runnerio.CodexAuthSetupToken, runnerio.CodexAuthCLIHeld,
}

func LogEffectiveReviewConfiguration(logger *slog.Logger, digest domain.Digest) {
	if logger == nil || digest == "" {
		return
	}
	logger.Info("effective reviewer configuration", "digest", digest)
}

func enabledShadowReviewRate(source exec.ReviewSource, configured float64) float64 {
	if source == nil {
		return 0
	}
	return configured
}

func runScheduledDoctorPass(
	ctx context.Context,
	runConformance, runDoctor func(context.Context) error,
) error {
	conformanceErr := runConformance(ctx)
	doctorErr := runDoctor(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return errors.Join(conformanceErr, doctorErr)
}

type SessionCloser interface {
	Close(context.Context) error
}

const TaskRuntimeCoverageFile = "task-runtime-coverage.json"

func OpenTaskRuntimeCoverage(ctx context.Context, st *store.Store, stateDir string) (ward.CancellationCoverage, error) {
	var existingTasks []domain.TaskID
	var epoch string
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		epoch = state.SyncEpoch
		tasks, err := tx.ListTasks(ctx)
		for _, task := range tasks {
			existingTasks = append(existingTasks, task.Value.ID)
		}
		return err
	}); err != nil {
		return ward.CancellationCoverage{}, err
	}
	return ward.OpenCancellationCoverage(filepath.Join(stateDir, TaskRuntimeCoverageFile), epoch, existingTasks)
}

func UnprovableTaskStop(ctx context.Context, st *store.Store, coverage ward.CancellationCoverage, task domain.TaskID) (string, error) {
	state, err := st.ServerState(ctx)
	if err != nil {
		return "", fmt.Errorf("server state: %w", err)
	}
	if err := coverage.Covers(task, state.SyncEpoch); err != nil {
		return "runtime coverage: " + err.Error(), nil
	}
	return "", nil
}

type StartupBindings struct {
	checks        startChecks
	taskStops     sync.RWMutex
	workflow      atomic.Pointer[engine.Engine]
	claude        atomic.Pointer[ClaudeComposition]
	agentCatalog  atomic.Pointer[signet.AgentCatalog]
	upkeepTrigger atomic.Pointer[imageUpkeepTrigger]
	scenario      atomic.Pointer[ScenarioComposition]
}

func (b *StartupBindings) bindWorkflow(workflow *engine.Engine) {
	b.taskStops.Lock()
	defer b.taskStops.Unlock()
	b.workflow.Store(workflow)
}

func (b *StartupBindings) CommitTaskStop(ctx context.Context, task domain.TaskID, commit func() error) error {
	if workflow := b.workflow.Load(); workflow != nil {
		return workflow.CommitTaskStop(ctx, task, commit)
	}
	unbound, err := b.commitBeforeWorkflowBinds(commit)
	if unbound {
		return err
	}
	return b.workflow.Load().CommitTaskStop(ctx, task, commit)
}

func (b *StartupBindings) commitBeforeWorkflowBinds(commit func() error) (unbound bool, _ error) {
	b.taskStops.RLock()
	defer b.taskStops.RUnlock()
	if b.workflow.Load() != nil {
		return false, nil
	}
	return true, commit()
}

func (b *StartupBindings) ProjectReadinessGate(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) error {
	if err := b.checks.refuseWhileRunning(); err != nil {
		return &domain.ProjectNotReadyError{ProjectID: project, Reason: err.Error()}
	}
	claude := b.claude.Load()
	if claude == nil {
		return nil
	}
	gate := claude.ReadinessGate()
	if gate == nil {
		return nil
	}
	return gate(ctx, tx, project)
}

func (b *StartupBindings) composedCordon() *ComposedCordon {
	if claude := b.claude.Load(); claude != nil {
		return claude.cordon
	}
	return nil
}

func (b *StartupBindings) cordonGates() map[domain.ExecutionHostID]*cordonGate {
	if claude := b.claude.Load(); claude != nil {
		return claude.cordonGates
	}
	return nil
}

func (b *StartupBindings) Agents() *engine.AgentSelection {
	if claude := b.claude.Load(); claude != nil {
		return claude.env.Agents
	}
	if scenario := b.scenario.Load(); scenario != nil {
		return scenario.Agents
	}
	return nil
}

func (b *StartupBindings) selectedAgents() (*engine.AgentSelection, error) {
	if agents := b.Agents(); agents != nil {
		return agents, nil
	}
	if err := b.checks.refuseWhileRunning(); err != nil {
		return nil, fmt.Errorf("%w: %w", signet.ErrOperatorSettingUnavailable, err)
	}
	return nil, signet.ErrOperatorSettingUnavailable
}

func (b *StartupBindings) invocationPrompts() signet.InvocationPromptReader {
	if claude := b.claude.Load(); claude != nil && claude.driver != nil {
		return claude.driver
	}
	return nil
}

func (b *StartupBindings) liveTranscripts() signet.LiveTranscriptReader {
	claude := b.claude.Load()
	if claude == nil {
		if scenario := b.scenario.Load(); scenario != nil {
			return scenario.LiveTranscripts
		}
		return nil
	}
	if claude.driver == nil && claude.reviewLive == nil {
		return nil
	}
	return liveTranscriptReader{driver: claude.driver, reviews: claude.reviewLive}
}

func (b *StartupBindings) writerMessages() signet.WriterMessageSender {
	if b.checks.refuseWhileRunning() != nil {
		return nil
	}
	claude := b.claude.Load()
	if claude == nil {
		if scenario := b.scenario.Load(); scenario != nil {
			return scenario.WriterMessages
		}
		return nil
	}
	if claude.driver == nil {
		return nil
	}
	return writerMessageSender{driver: claude.driver, noRun: domain.OperatorMessageRefusalRunEnded}
}

func (b *StartupBindings) wakeImageUpkeep() {
	if trigger := b.upkeepTrigger.Load(); trigger != nil {
		trigger.Wake()
	}
}

const reviewConfigurationUnknownWhileChecking domain.Digest = "unknown-while-start-checks-run"

func (b *StartupBindings) reviewConfiguration() domain.Digest {
	if b.scenario.Load() != nil {
		return fake.DefaultReviewConfigurationDigest
	}
	if claude := b.claude.Load(); claude != nil {
		return claude.ReviewConfigurationDigest
	}
	if b.checks.refuseWhileRunning() != nil {
		return reviewConfigurationUnknownWhileChecking
	}
	return ""
}

type ClaudeStartupConfig struct {
	Claude           *ClaudeDriverConfig
	Logger           *slog.Logger
	StateDir         string
	DBPath           string
	ApprovedRecipes  map[domain.Digest]bool
	IntakeInitiators []IntakeInitiator
	LeftOut          []LeftOutProject
	DoctorInterval   time.Duration
	Now              func() time.Time
	LiftUpdateDrain  func(context.Context) error
}

type ClaudeWorkflow struct {
	ClaudeWiring        *ClaudeComposition
	Workflow            *engine.Engine
	ImageUpkeeps        imageUpkeeps
	Rebuild             *engine.ProjectImageRebuild
	Memory              *engine.DaemonMemory
	SettleDiscovery     func()
	ReleaseDaemonMemory func(context.Context, domain.InvocationID) (DaemonMemoryRelease, error)
}

func ComposeClaudeWorkflow(
	ctx context.Context, st *store.Store, attention *signet.Service, blobs *signet.BlobStore,
	lock *daemonlock.Lock, bound runnerio.LaunchBound, cfg ClaudeStartupConfig,
	manualProjects map[domain.ProjectID]engine.ManualInitiator, claudeUsageCaptures engine.ClaudeUsageSink,
	doctorConvergenceLock *sync.Mutex, startupSessionCloser *SessionCloser, late *StartupBindings,
	running *engine.RunningWork, verificationProgress *engine.VerificationProgress,
) (_ *ClaudeWorkflow, err error) {
	var (
		claudeWiring *ClaudeComposition
		workflow     *engine.Engine
		upkeeps      imageUpkeeps
	)
	memory := &engine.DaemonMemory{Store: st, Bound: bound, Now: cfg.Now, Logger: cfg.Logger}
	rebuild, err := newProjectImageRebuild(*cfg.Claude, cfg.DBPath, st, memory)
	if err != nil {
		return nil, err
	}
	buildRecovery, err := recoverDaemonReservations(ctx, memory, rebuild, cfg.Claude.ContainerBin)
	if err != nil {
		return nil, err
	}
	if err := SweepImageScratch(cfg.Claude.SeedRoot, cfg.Logger); err != nil && cfg.Logger != nil {
		cfg.Logger.Warn("sweep leftover image scratch", "seed_root", cfg.Claude.SeedRoot, "error", err)
	}
	wardScratch, err := prepareWardScratch(cfg.Claude.StateDir, cfg.Logger)
	if err != nil {
		return nil, err
	}
	work := daemonWorkRunner{
		store: st, running: running, memory: memory,
		containerPath: cfg.Claude.ContainerBin, containersOff: cfg.Claude.containersOff,
	}
	claudeWiring, err = composeClaudeDriver(
		ctx, st, blobs, *cfg.Claude, wardScratch, work, claudeUsageCaptures, cfg.LiftUpdateDrain, cfg.Logger)
	if err != nil {
		var roleFailure *RoleAdmissionError
		if errors.As(err, &roleFailure) {
			err = errors.Join(err, ReportRoleFailure(ctx, st, roleFailure, startupNow(cfg.Now)))
		}
		return nil, err
	}
	late.claude.Store(claudeWiring)
	served := claudeWiring.served
	cfg.Claude = &served
	LogEffectiveReviewConfiguration(cfg.Logger, claudeWiring.ReviewConfigurationDigest)
	*startupSessionCloser = claudeWiring.Closer
	catalog, err := signet.AgentCatalogOf(claudeWiring.env.Agents.Tree, claudeWiring.env.Agents.LineupRevision)
	if err != nil {
		return nil, err
	}
	late.agentCatalog.Store(&catalog)
	stageDriver, err := claudeWiring.stageDriver(blobs)
	if err != nil {
		return nil, err
	}
	production := ProductionEngine{
		Lock: lock, Bound: bound,
		Backend: claudeWiring.Backend, AdmissionFloor: AdmissionFloor(cfg.Claude.OperatingMode),
		Admission: claudeWiring.env, AdmissionNow: func() time.Time { return time.Now().UTC() },
		Derive:            claudeWiring.derive,
		ProjectAuthority:  claudeWiring.projectAuthority,
		SelectImage:       claudeWiring.selectImage,
		HostVerification:  claudeWiring.hostVerification,
		Cordon:            claudeWiring.cordonWriters(),
		HostConfiguration: claudeWiring.hostConfiguration,
		NamedHosts:        claudeWiring.namedHosts,
		CordonChecks:      claudeWiring.cordonChecks(),
		Logger:            cfg.Logger,
		UsageSink:         claudeUsageCaptures,
		Running:           running,
		StartAuthority:    claudeWiring.driver.AuthenticateStart,
	}
	judgmentBudget := inference.Budget{
		Window: 24 * time.Hour,
		Site: inference.Limits{
			Calls: 100, ComputeUnits: 1_000_000, AttentionItems: 25, Starvation: time.Hour,
		},
		Project: inference.Limits{
			Calls: 500, ComputeUnits: 5_000_000, AttentionItems: 100, Starvation: 4 * time.Hour,
		},
		Global: inference.Limits{
			Calls: 1_000, ComputeUnits: 10_000_000, AttentionItems: 200, Starvation: 8 * time.Hour,
		},
		MaxCallsPerRoot: 20, MaxStarvationPerRoot: 40 * time.Minute,
	}
	sites := JudgmentSites(judgmentBudget)
	advisoryStore, advisoryErr := openAdvisoryStore(cfg.StateDir, sites)
	var advisoryWriter inference.AdvisoryWriter = advisoryStore
	if advisoryErr != nil {
		advisoryWriter = advisory.Unavailable(advisoryErr)
		if cfg.Logger != nil {
			cfg.Logger.Warn("inference advisory store unavailable; judgment calls will fail safe", "error", advisoryErr)
		}
	}
	judgmentRuntime, ownedJudgments, err := composeProductionJudgments(cfg.StateDir, cfg.Claude.Judgments)
	if err != nil {
		return nil, err
	}
	if judgmentRuntime.Driver == nil && cfg.Logger != nil {
		cfg.Logger.Info("subscription judgments are off; every judgment site returns its fail-safe")
	}
	judgmentHealth := NewJudgmentRoleHealth(st, func() time.Time { return time.Now().UTC() }, cfg.Logger)
	judgments, err := inference.New(inference.Config{
		Logger:     cfg.Logger,
		StatePath:  filepath.Join(cfg.StateDir, "inference-budget.json"),
		AnchorPath: cfg.DBPath + ".inference-budget-anchor",
		Roles: JudgmentRoles{
			Store: st, Tree: claudeWiring.env.Agents.Tree, Revision: claudeWiring.env.Agents.LineupRevision,
			Runtime: judgmentRuntime,
			Credentials: productionJudgmentCredentials(
				st, *cfg.Claude, ward.NewCLIRuntime(claudeWiring.ContainerBin), claudeWiring.work, wardScratch, claudeWiring.hostTokens, cfg.Logger),
		},
		Health:   judgmentHealth,
		Sites:    sites,
		Advisory: advisoryWriter, Now: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, fmt.Errorf("compose inference boundary: %w", err)
	}
	production.Inference = judgments
	researchFetcher, err := specify.NewFetcherWithIssueTokens(st, blobs, nil, claudeWiring.issueReadTokens)
	if err != nil {
		return nil, fmt.Errorf("compose research fetcher: %w", err)
	}
	deliveryMaterializer, err := ProductionMaterializer(blobs)
	if err != nil {
		return nil, fmt.Errorf("compose specification delivery validator: %w", err)
	}
	production.DeliveryValidation = ProductionImplementationDeliveryValidator(deliveryMaterializer)
	production.Specification = engine.SpecificationConfig{
		Fetcher: researchFetcher, Blobs: blobs, Now: func() time.Time { return time.Now().UTC() },
		PromptPackageDigest: claudeWiring.specificationPromptPackage,
		ValidateDelivery:    ProductionSpecificationDeliveryValidator(deliveryMaterializer),
	}
	var shadowReviewFailure func(domain.RunID, int, domain.ReviewFailureClass, error)
	if claudeWiring.shadowReviewSource != nil {
		shadowReviewFailure = func(runID domain.RunID, round int, class domain.ReviewFailureClass, err error) {
			if cfg.Logger != nil {
				cfg.Logger.Warn("shadow review abandoned", "run_id", runID, "round", round,
					"failure_class", class, "error", err)
			}
		}
	}
	verificationOwnership, err := ward.NewVerificationOwnership(
		filepath.Join(cfg.StateDir, taskVerificationDir), ward.NewCLIRuntime(claudeWiring.ContainerBin))
	if err != nil {
		return nil, err
	}
	coverage, err := OpenTaskRuntimeCoverage(ctx, st, cfg.StateDir)
	if err != nil {
		return nil, err
	}
	production.Cancellation = engine.TaskCancellationRuntime{
		Timeout: 2 * time.Minute,
		StopRun: func(stopCtx context.Context, run domain.Run, reviews []domain.ReviewRequestRecord) ([]string, error) {
			var unprovable []string
			var joined error
			if reason, err := UnprovableTaskStop(stopCtx, st, coverage, run.TaskID); err != nil {
				joined = errors.Join(joined, err)
			} else if reason != "" {
				joined = errors.Join(joined, errors.New(reason))
			}
			var mu sync.Mutex
			var children sync.WaitGroup
			stop := func(owner string, call func() error) {
				children.Go(func() {
					err := call()
					mu.Lock()
					if err != nil {
						joined = errors.Join(joined, fmt.Errorf("%s: %w", owner, err))
					}
					mu.Unlock()
				})
			}
			for _, stage := range run.Stages {
				for _, attempt := range stage.Attempts {
					stop("stage "+string(attempt.InvocationID), func() error {
						reason, err := stopStageAttempt(stopCtx, st, claudeWiring.driver, attempt.InvocationID)
						if reason != "" {
							mu.Lock()
							unprovable = append(unprovable, reason)
							mu.Unlock()
						}
						return err
					})
				}
			}
			for _, review := range reviews {
				stop("review "+string(review.InvocationID), func() error {
					return engine.StopTaskReviews(stopCtx, st, review, claudeWiring.reviewSource, claudeWiring.shadowReviewSource)
				})
			}
			stop("verification", func() error { return verificationOwnership.StopRun(stopCtx, run.TaskID, run.ID) })
			stop("judgments", func() error { return ownedJudgments.ConfirmRun(stopCtx, run.TaskID, run.ID) })
			stop("publication", func() error { return claudeWiring.publisher.ReconcileCancelledRun(stopCtx, run.ID) })
			children.Wait()
			return unprovable, joined
		},
		Unprovable: func(ctx context.Context, task domain.TaskID) (string, error) {
			return UnprovableTaskStop(ctx, st, coverage, task)
		},
	}
	claudeWiring.loops, err = servedLoops(ctx, st, cfg, claudeWiring, manualProjects)
	if err != nil {
		return nil, err
	}
	upkeeps, err = composeImageUpkeeps(st, attention, blobs, cfg, claudeWiring, rebuild, claudeWiring.loops,
		doctorConvergenceLock)
	if err != nil {
		return nil, err
	}
	for _, served := range upkeeps {
		served.upkeep.Running = running
	}
	stateDir, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve state directory: %w", err)
	}
	verifyScratchDir := filepath.Join(stateDir, "verify-scratch")
	buildCaches := openBuildCaches(stateDir, cfg.Logger)
	composeBuildCaches(upkeeps, buildCaches, cfg, claudeWiring, memory, verifyScratchDir)
	claudeWiring.setWriterBuildCache(st, buildCaches, verifyScratchDir, cfg.Logger)
	if claudeWiring.bindImageUpkeep != nil {
		claudeWiring.bindImageUpkeep(upkeeps.pendingResolution)
	}
	claudeWiring.agentBaseBumps = composeAgentBaseBumps(st, attention, cfg, claudeWiring, upkeeps)
	production.Publication = engine.ProductionPublicationConfig{
		WorkDir:          filepath.Join(cfg.Claude.SeedRoot, "production-publication"),
		VerifyScratchDir: verifyScratchDir, BuildCaches: buildCaches,
		VerificationProgress: verificationProgress,
		Transport:            claudeWiring.publicationTransport,
		Publisher:            claudeWiring.publisher, Artifacts: blobs,
		ApprovedRecipes:                 cfg.ApprovedRecipes,
		RemediationPromptPackageDigest:  claudeWiring.remediationPromptPackage,
		ReviewSource:                    claudeWiring.reviewSource,
		ShadowReviewSource:              claudeWiring.shadowReviewSource,
		ReviewAdmission:                 claudeWiring.reviewAdmission,
		ReviewRecovery:                  claudeWiring.reviewRecovery,
		ReviewConfigurationDigest:       claudeWiring.ReviewConfigurationDigest,
		ShadowReviewConfigurationDigest: claudeWiring.shadowReviewConfigurationDigest,
		ShadowReviewDefaultRate: enabledShadowReviewRate(
			claudeWiring.shadowReviewSource, claudeWiring.shadowReviewRate),
		ShadowReviewFailure:    shadowReviewFailure,
		ReviewHostInstructions: claudeWiring.reviewHostInstructions,
		HoldOnly:               cfg.Claude.OperatingMode != domain.ModeUnattended,
		RebuildProjectImage:    rebuild,
		ImageUpkeepPending:     upkeeps.pendingResolution,
		OpenIssues:             claudeWiring.openIssues,
		NewRoom: func(image domain.ProjectImage, size runnerio.ContainerSize) (engine.ProductionVerificationRoom, error) {
			return ward.NewProjectImageRoom(claudeWiring.ContainerBin, image, size, wardScratch, cfg.Logger)
		},
		NewBoundRoom: func(image domain.ProjectImage, size runnerio.ContainerSize, run domain.Run, invocation domain.InvocationID) (engine.ProductionVerificationRoom, error) {
			room, err := ward.NewProjectImageRoom(claudeWiring.ContainerBin, image, size, wardScratch, cfg.Logger)
			if err != nil {
				return nil, err
			}
			if err := verificationOwnership.Bind(room, run.TaskID, run.ID, invocation); err != nil {
				return nil, err
			}
			return room, nil
		},
		ProveVerificationAbsent: func(ctx context.Context, run domain.Run, invocation domain.InvocationID) error {
			return verificationOwnership.ProveInvocationAbsent(ctx, run.TaskID, run.ID, invocation)
		},
		ProveVerificationContainersAbsent: func(ctx context.Context, run domain.Run, invocation domain.InvocationID) error {
			return verificationOwnership.ProveInvocationContainersAbsent(ctx, run.TaskID, run.ID, invocation)
		},
	}
	if claudeWiring.reviewLive != nil {
		production.Publication.ReviewLiveTranscripts = claudeWiring.reviewLive
	}
	if cfg.Claude.OperatingMode == domain.ModeUnattended {
		production.HealthRefresh = func(refreshCtx context.Context) error {
			doctorConvergenceLock.Lock()
			defer doctorConvergenceLock.Unlock()
			doctor := operations.Doctor{
				Store: st, Attention: attention,
				ProjectID:                 domain.ProjectID("project-system"),
				ReviewConfigurationDigest: claudeWiring.ReviewConfigurationDigest,
				Mode:                      domain.ModeUnattended,
				Now:                       cfg.Now,
			}
			if err := doctor.ConvergeReviewConfiguration(refreshCtx); err != nil {
				return err
			}
			if claudeWiring.readiness == nil {
				return nil
			}
			return claudeWiring.readiness.refresh(refreshCtx, doctor)
		}
	}
	discoveryHold := make(chan struct{})
	settleDiscovery := sync.OnceFunc(func() { close(discoveryHold) })
	workflow, err = newClaudeEngine(st, attention, stageDriver, claudeWiring,
		append(production.Options(), engine.WithDispatchHold(discoveryHold))...)
	if err != nil {
		return nil, err
	}
	late.bindWorkflow(workflow)
	settling, err := cordonAdoptionSettling(ctx, st)
	if err != nil {
		return nil, err
	}
	roleFailure := claudeWiring.selectionGate.current()
	if settling && roleFailure != nil && launchCoverageRefusal(roleFailure) {
		cfg.Logger.Warn("a writer role can't be admitted while an automatic CLI update settles; new work holds meanwhile",
			"error", roleFailure)
		roleFailure = nil
	}
	if err := ActivateAgentSelection(ctx, st, roleFailure, startupNow(cfg.Now)); err != nil {
		return nil, fmt.Errorf("activate agent selection: %w", err)
	}
	if err := CheckJudgmentRolesAtStartup(ctx, judgments, judgmentHealth, cfg.Logger); err != nil {
		return nil, fmt.Errorf("check judgment roles: %w", err)
	}
	claudeWiring.driver.SetRecoveryLauncher(workflow.ResumeTaskInvocation)
	claudeWiring.driver.SetRecoveryObserver(workflow.RecoverTaskInvocation)
	for _, source := range []exec.ReviewSource{claudeWiring.reviewSource, claudeWiring.shadowReviewSource} {
		if guarded, ok := source.(interface {
			SetTaskWorkGuard(func(context.Context, domain.RunID) (context.Context, func(), error))
		}); ok {
			guarded.SetTaskWorkGuard(workflow.BeginRunWork)
		}
	}
	recovery, reconcileErr := claudeWiring.driver.Reconcile(ctx, heldClaudeRecovery)
	if reconcileErr != nil {
		return nil, fmt.Errorf("reconcile orphaned handoffs: %w", reconcileErr)
	}
	if err := convergeStageIntentItems(ctx, st, recovery.Quarantined, startupNow(cfg.Now)); err != nil {
		return nil, fmt.Errorf("report quarantined stage intents: %w", err)
	}
	if _, err := claudeWiring.Backend.SweepUnnamedExports(ctx); err != nil && cfg.Logger != nil {
		cfg.Logger.Warn("sweep unnamed ward exports", "error", err)
	}
	if err := settleOperatorMessages(ctx, st, claudeWiring.driver, cfg.Now, cfg.Logger); err != nil {
		return nil, fmt.Errorf("settle operator messages: %w", err)
	}
	return &ClaudeWorkflow{
		ClaudeWiring: claudeWiring, Workflow: workflow, ImageUpkeeps: upkeeps,
		Rebuild: rebuild, Memory: memory, SettleDiscovery: settleDiscovery,
		ReleaseDaemonMemory: func(ctx context.Context, id domain.InvocationID) (DaemonMemoryRelease, error) {
			return releaseDaemonMemory(ctx, memory, buildRecovery, claudeWiring.ContainerBin, id)
		},
	}, nil
}

func newClaudeEngine(
	st *store.Store, attention *signet.Service, driver exec.StageDriver,
	claudeWiring *ClaudeComposition, options ...engine.Option,
) (*engine.Engine, error) {
	if gate := claudeWiring.ReadinessGate(); gate != nil {
		options = append(options, engine.WithProjectReadinessGate(gate))
	}
	return engine.New(st, attention, driver, options...)
}

type ClaudeLoops struct {
	ClaudeSched          *scheduler.Scheduler
	ActiveReconciler     *ActiveResourceReconciler
	IntakeReconcilerLoop *intakeReconciler
	UpkeepTrigger        *imageUpkeepTrigger
	BuildCacheTrigger    *buildCacheTrigger
	ReadinessLoop        func(context.Context)
	CordonedModeLoop     func(context.Context)
	ServedProjectsLoop   func(context.Context)
	servedProjects       *liveServedProjects
}

func (l *ClaudeLoops) ServeRepositories(add func(int64)) {
	if l.servedProjects != nil {
		l.servedProjects.servingRepositories(add)
	}
}

func (l *ClaudeLoops) serveHostChecks(checks *HostChecks) {
	if l.servedProjects != nil {
		checks.serving(l.servedProjects.projects)
	}
}

func ComposeClaudeLoops(
	parent context.Context, st *store.Store, attention *signet.Service, blobs *signet.BlobStore, cfg ClaudeStartupConfig,
	claudeWiring *ClaudeComposition, workflow *engine.Engine, upkeeps imageUpkeeps,
	runDoctor func(context.Context) error, collectUsage func(context.Context) error, late *StartupBindings,
	doctorConvergenceLock *sync.Mutex,
) (_ *ClaudeLoops, err error) {
	var (
		claudeSched          *scheduler.Scheduler
		activeReconciler     *ActiveResourceReconciler
		intakeReconcilerLoop *intakeReconciler
		upkeepTrigger        *imageUpkeepTrigger
	)
	claudeSched, err = newClaudeScheduler(st, cfg, claudeWiring, runDoctor, collectUsage, upkeeps)
	if err != nil {
		return nil, err
	}
	claudeSched.SetLogger(cfg.Logger)
	if err := armTrustedConfigJobs(parent, claudeSched, cfg, claudeWiring); err != nil {
		return nil, err
	}
	upkeepTrigger = newImageUpkeepTrigger(upkeeps.all()...)
	late.upkeepTrigger.Store(upkeepTrigger)
	buildCaches := newBuildCacheTrigger(upkeeps)
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	moves := composeCordonedModeMoves(st, claudeWiring, workflow.CheckCordonedClass, logger)
	var live *liveServedProjects
	startWatches := tipWatches(claudeWiring.loops)
	if claudeWiring.readiness != nil && claudeWiring.served.SettingsRevisions != nil {
		startLeftOut := slices.Concat(cfg.LeftOut, claudeWiring.leftOut)
		live = newLiveServedProjects(st, claudeWiring.served, startLeftOut, claudeWiring.readiness, moves,
			claudeWiring.noImageRepos, claudeWiring.ward, claudeWiring.observeRepositoryTip, doctorConvergenceLock,
			func() time.Time { return time.Now().UTC() }, logger.With("subsystem", "served_projects"))
		noImage := claudeWiring.served.noImageRepositoryIDs()
		startWatches = slices.DeleteFunc(startWatches, func(watch repositoryTipWatch) bool {
			return noImage[watch.RepositoryID]
		})
	}
	activeReconciler = &ActiveResourceReconciler{
		Store: st, Pull: claudeWiring.observePull,
		commitTaskStop:   workflow.CommitTaskStop,
		issue:            claudeWiring.observeIssue,
		Review:           claudeWiring.observeReview,
		Reviewers:        map[string]bool{defaultNativeReviewerLogin: true},
		reviewInvalidate: claudeWiring.reviewInvalidate,
		observeCheck:     claudeWiring.observeCheck,
		readJobLog:       claudeWiring.readJobLog,
		excerpts:         blobs,
		appBotIdentity:   claudeWiring.appBotIdentity,
		handBackLabels:   claudeWiring.handBackLabels,
		mergeBase:        claudeWiring.mergeBase,
		evictConcluded:   claudeWiring.evictConcluded,
		tipWatches: func() []repositoryTipWatch {
			if live == nil {
				return startWatches
			}
			return slices.Concat(startWatches, live.watches())
		},
		observeTip:       claudeWiring.observeRepositoryTip,
		upkeepTipAdvance: upkeepTipAdvance(claudeWiring.noImageRepos, upkeepTrigger),
		readinessGate:    claudeWiring.ReadinessGate(),
		Now:              func() time.Time { return time.Now().UTC() },
	}
	intakeReconcilerLoop = &intakeReconciler{
		store: st, blobs: blobs, engine: workflow, attention: attention,
		observeLabel: claudeWiring.observeLabelIssues,
		observeIssue: claudeWiring.observeIssue,
		evictLabel:   claudeWiring.evictLabelIssues,
		initiators:   cfg.IntakeInitiators,
		gate:         claudeWiring.ReadinessGate(),
		now:          func() time.Time { return time.Now().UTC() },
	}
	loops := &ClaudeLoops{
		ClaudeSched: claudeSched, ActiveReconciler: activeReconciler,
		IntakeReconcilerLoop: intakeReconcilerLoop, UpkeepTrigger: upkeepTrigger, BuildCacheTrigger: buildCaches,
	}
	if readiness := claudeWiring.readiness; readiness != nil {
		doctor := operations.Doctor{
			Store: st, Attention: attention, ProjectID: domain.ProjectID("project-system"), Now: cfg.Now,
		}
		loops.ReadinessLoop = func(ctx context.Context) {
			readiness.run(ctx, cfg.DoctorInterval, doctorConvergenceLock, doctor, logger)
		}
	}
	if moves != nil {
		loops.CordonedModeLoop = moves.run
	}
	if live != nil {
		loops.ServedProjectsLoop, loops.servedProjects = live.run, live
	}
	return loops, nil
}
