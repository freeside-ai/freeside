package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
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
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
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

func OpenTaskRuntimeCoverage(ctx context.Context, st *store.Store, stateDir string) (CancellationCoverage, error) {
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
		return CancellationCoverage{}, err
	}
	return OpenCancellationCoverage(filepath.Join(stateDir, TaskRuntimeCoverageFile), epoch, existingTasks)
}

func UnprovableTaskStop(ctx context.Context, st *store.Store, coverage CancellationCoverage, task domain.TaskID) (string, error) {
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
	checks       startChecks
	taskStops    sync.RWMutex
	workflow     atomic.Pointer[engine.Engine]
	claude       atomic.Pointer[ClaudeComposition]
	agentCatalog atomic.Pointer[signet.AgentCatalog]
	scenario     atomic.Pointer[ScenarioComposition]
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

func (b *StartupBindings) janitorQuiesced() bool {
	if b.checks.running.Load() {
		return false
	}
	claude := b.claude.Load()
	return claude == nil || claude.janitor == nil || claude.janitor.QuiescedOrBegun()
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
	automation       *AutomationController
	Claude           *ClaudeDriverConfig
	recoveryOnly     bool
	Logger           *slog.Logger
	StateDir         string
	DBPath           string
	ApprovedRecipes  map[domain.Digest]bool
	IntakeInitiators []IntakeInitiator
	LeftOut          []LeftOutProject
	DoctorInterval   time.Duration
	Now              func() time.Time
	LiftUpdateDrain  func(context.Context) error
	DeferReconcile   bool
	Provisional      bool
	RequireExecution bool
}

func (cfg ClaudeStartupConfig) judgmentRoles(roles JudgmentRoles) inference.RoleSource {
	if cfg.recoveryOnly {
		return nil
	}
	return roles
}

type ClaudeWorkflow struct {
	Automation      *engine.AutomationJudgments
	ClaudeWiring    *ClaudeComposition
	Workflow        *engine.Engine
	SettleDiscovery func()
	FinishReconcile func(context.Context) error
}

func ComposeClaudeWorkflow(
	ctx context.Context, st *store.Store, attention *signet.Service, blobs *signet.BlobStore,
	lock *daemonlock.Lock, bound runnerio.LaunchBound, cfg ClaudeStartupConfig,
	claudeUsageCaptures engine.ClaudeUsageSink,
	doctorConvergenceLock *sync.Mutex, startupSessionCloser *SessionCloser, late *StartupBindings,
	running *engine.RunningWork, verificationProgress *engine.VerificationProgress,
) (_ *ClaudeWorkflow, err error) {
	var (
		claudeWiring *ClaudeComposition
		workflow     *engine.Engine
	)
	claudeWiring, err = composeClaudeDriver(
		ctx, st, blobs, *cfg.Claude, claudeUsageCaptures, cfg.LiftUpdateDrain,
		claudeDriverStartMode{provisional: cfg.Provisional, requireExecution: cfg.RequireExecution},
		cfg.Logger)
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
		AdmissionFloor: AdmissionFloor(cfg.Claude.OperatingMode),
		Admission:      claudeWiring.env, AdmissionNow: func() time.Time { return time.Now().UTC() },
		Derive:            claudeWiring.derive,
		ProjectAuthority:  claudeWiring.projectAuthority,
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
		Roles: cfg.judgmentRoles(JudgmentRoles{
			Store: st, Tree: claudeWiring.env.Agents.Tree, Revision: claudeWiring.env.Agents.LineupRevision,
			Runtime:     judgmentRuntime,
			Credentials: productionJudgmentCredentials(st, claudeWiring.hostTokens, cfg.Logger),
		}),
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
					return engine.StopTaskReviews(stopCtx, st, review, claudeWiring.reviewSource, newEndedShadowReviews(st))
				})
			}
			stop("verification", func() error { return refuseStopOfContainerVerification(cfg.StateDir, run.ID) })
			stop("judgments", func() error { return ownedJudgments.ConfirmRun(stopCtx, run.TaskID, run.ID) })
			stop("publication", func() error { return claudeWiring.publisher.ReconcileCancelledRun(stopCtx, run.ID) })
			children.Wait()
			return unprovable, joined
		},
		Unprovable: func(ctx context.Context, task domain.TaskID) (string, error) {
			return UnprovableTaskStop(ctx, st, coverage, task)
		},
	}
	stateDir, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve state directory: %w", err)
	}
	verifyScratchDir := filepath.Join(stateDir, "verify-scratch")
	production.Publication = engine.ProductionPublicationConfig{
		WorkDir:              filepath.Join(cfg.Claude.SeedRoot, "production-publication"),
		VerifyScratchDir:     verifyScratchDir,
		VerificationProgress: verificationProgress,
		Transport:            claudeWiring.publicationTransport,
		Publisher:            claudeWiring.publisher, Artifacts: blobs,
		ApprovedRecipes:                cfg.ApprovedRecipes,
		RemediationPromptPackageDigest: claudeWiring.remediationPromptPackage,
		ReviewSource:                   claudeWiring.reviewSource,
		ReviewAdmission:                claudeWiring.reviewAdmission,
		ReviewConfigurationDigest:      claudeWiring.ReviewConfigurationDigest,
		ReviewHostInstructions:         claudeWiring.reviewHostInstructions,
		HoldOnly:                       cfg.Claude.OperatingMode != domain.ModeUnattended,
		OpenIssues:                     claudeWiring.openIssues,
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
	if cfg.Provisional && cfg.RequireExecution && roleFailure != nil {
		return nil, fmt.Errorf("writer role %s cannot be admitted during checkpointed update: %w", roleFailure.Role, roleFailure.Err)
	}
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
	if guarded, ok := claudeWiring.reviewSource.(interface {
		SetTaskWorkGuard(func(context.Context, domain.RunID) (context.Context, func(), error))
	}); ok {
		guarded.SetTaskWorkGuard(workflow.BeginRunWork)
	}
	automation := composeAutomationJudgments(cfg, st, claudeWiring, workflow, judgments, blobs)
	if transport, ok := claudeWiring.publicationTransport.(*engine.GitPublicationTransport); ok && automation != nil {
		claudeWiring.landing = &landingRuntime{git: transport, configuration: claudeWiring.ReviewConfigurationDigest, recipes: cfg.ApprovedRecipes, check: workflow.RunHostCheck, review: automation.Review, artifacts: blobs}
	}
	if automation != nil {
		claudeWiring.judgeCleanup = automation.Propose
	}
	finishReconcile := func(runCtx context.Context) error {
		if cfg.Claude.OperatingMode == domain.ModeUnattended {
			if err := engine.RecoverOccurrenceReview(runCtx, st, claudeWiring.occurrenceRecoverySource()); err != nil {
				return fmt.Errorf("recover automation review: %w", err)
			}
		}
		recovery, reconcileErr := claudeWiring.driver.Reconcile(runCtx, heldClaudeRecovery)
		if reconcileErr != nil {
			return fmt.Errorf("reconcile orphaned handoffs: %w", reconcileErr)
		}
		if err := convergeStageIntentItems(runCtx, st, recovery.Quarantined, startupNow(cfg.Now)); err != nil {
			return fmt.Errorf("report quarantined stage intents: %w", err)
		}
		if err := settleOperatorMessages(runCtx, st, claudeWiring.driver, cfg.Now, cfg.Logger); err != nil {
			return fmt.Errorf("settle operator messages: %w", err)
		}
		return nil
	}
	if !cfg.DeferReconcile {
		if err := finishReconcile(ctx); err != nil {
			return nil, err
		}
		finishReconcile = nil
	}
	return &ClaudeWorkflow{
		Automation:   automation,
		ClaudeWiring: claudeWiring, Workflow: workflow,
		SettleDiscovery: settleDiscovery,
		FinishReconcile: finishReconcile,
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
	claudeWiring *ClaudeComposition, workflow *engine.Engine,
	runDoctor func(context.Context) error, collectUsage func(context.Context) error, late *StartupBindings,
	doctorConvergenceLock *sync.Mutex,
) (_ *ClaudeLoops, err error) {
	var (
		claudeSched          *scheduler.Scheduler
		activeReconciler     *ActiveResourceReconciler
		intakeReconcilerLoop *intakeReconciler
	)
	claudeSched, err = newClaudeScheduler(st, cfg, claudeWiring, runDoctor, collectUsage)
	if err != nil {
		return nil, err
	}
	claudeSched.SetLogger(cfg.Logger)
	if err := armTrustedConfigJobs(parent, claudeSched, cfg); err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	moves := composeCordonedModeMoves(st, claudeWiring, workflow.CheckCordonedClass, logger)
	var live *liveServedProjects
	startWatches, err := startTipWatches(claudeWiring.served.served())
	if err != nil {
		return nil, err
	}
	tipWatches := func() []repositoryTipWatch { return startWatches }
	automationProjects := claudeWiring.served.served
	if claudeWiring.readiness != nil && claudeWiring.served.SettingsRevisions != nil {
		live = newLiveServedProjects(st, claudeWiring.served, claudeWiring.readiness, moves,
			claudeWiring.observeRepositoryTip, doctorConvergenceLock,
			func() time.Time { return time.Now().UTC() }, logger.With("subsystem", "served_projects"))
		tipWatches = live.watches
		automationProjects = live.automationProjects
	}
	landingReaderFor := func(h domain.AutomationHolder) landingReader {
		tokens := publish.NewLandingReadTokenSource(claudeWiring.automationMinter, time.Now, h)
		return publish.NewAutomationReader(tokens, &http.Client{Timeout: 30 * time.Second}, DefaultGitHubAPIBase)
	}
	activeReconciler = &ActiveResourceReconciler{
		landing:      claudeWiring.landing,
		judgeCleanup: claudeWiring.judgeCleanup,
		Store:        st, Pull: claudeWiring.observePull,
		commitTaskStop:      workflow.CommitTaskStop,
		issue:               claudeWiring.observeIssue,
		Review:              claudeWiring.observeReview,
		Reviewers:           map[string]bool{defaultNativeReviewerLogin: true},
		reviewInvalidate:    claudeWiring.reviewInvalidate,
		observeCheck:        claudeWiring.observeCheck,
		readJobLog:          claudeWiring.readJobLog,
		excerpts:            blobs,
		appBotIdentity:      claudeWiring.appBotIdentity,
		handBackLabels:      claudeWiring.handBackLabels,
		handBackEvent:       claudeWiring.automationReader.HandBackLabelEvent,
		mergeBase:           claudeWiring.mergeBase,
		evictConcluded:      claudeWiring.evictConcluded,
		tipWatches:          tipWatches,
		automationProjects:  automationProjects,
		guidanceFetch:       publish.NewGuidanceReader().Fetch,
		discoverAutomation:  claudeWiring.automationReader.Discover,
		automation:          cfg.automation,
		landingReader:       landingReaderFor,
		observeTip:          claudeWiring.observeRepositoryTip,
		prerequisiteWatches: workflow.PrerequisiteWatches,
		observeRepositoryID: claudeWiring.observeRepositoryID,
		readinessGate:       claudeWiring.ReadinessGate(),
		Now:                 func() time.Time { return time.Now().UTC() },
	}
	intakeReconcilerLoop = &intakeReconciler{
		store: st, blobs: blobs, engine: workflow, attention: attention,
		observeLabel: claudeWiring.observeLabelIssues,
		observeIssue: claudeWiring.observeIssue,
		evictLabel:   claudeWiring.evictLabelIssues,
		initiators:   cfg.IntakeInitiators,
		gate:         claudeWiring.ReadinessGate(),
		checkClaim:   claudeWiring.refuseClaimedIssue,
		now:          func() time.Time { return time.Now().UTC() },
	}
	loops := &ClaudeLoops{
		ClaudeSched: claudeSched, ActiveReconciler: activeReconciler,
		IntakeReconcilerLoop: intakeReconcilerLoop,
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
