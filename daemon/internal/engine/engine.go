package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

var ErrInvocationLost = errors.New("invocation ended without an accepted result")

var (
	ErrInvocationUnsuccessful   = errors.New("invocation did not complete successfully")
	ErrDispatchRecoveryUnlocked = errors.New("dispatch recovery requires the daemon database lock")
)

var errForeignWorkflow = errors.New("invocation belongs to another workflow")

var errReplay = errors.New("engine transition already committed")

type Engine struct {
	databaseLock                *daemonlock.Lock
	reconcileMu                 sync.Mutex
	store                       *store.Store
	signet                      *signet.Service
	driver                      exec.StageDriver
	productionPublication       *productionPublicationWorkflow
	productionDeliveryValidator func(context.Context, exec.StartSpec) error
	specification               *specificationWorkflow
	inference                   *inference.Client
	taskNames                   chan domain.Run
	cancellation                taskCancellationCoordinator
	taskExecutionMu             sync.Mutex
	taskExecutions              map[domain.TaskID]*taskExecution

	taskNamesMu          sync.Mutex
	taskNamesActive      map[domain.TaskID]struct{}
	taskNamesOutstanding map[domain.ProjectID]int
	taskNamesFullWarned  map[domain.ProjectID]struct{}

	triages            keyedrun.Group[domain.TaskID]
	triageOutcomes     offPassOutcomes
	discussions        keyedrun.Group[string]
	discussionOutcomes offPassOutcomes
	research           researchFetches
	diagnoses          keyedrun.Group[domain.RunID]
	startChecks        startChecks
	startAuthority     func(context.Context, domain.InvocationID, exec.StartSpec) error

	startedRoots            sync.Map
	artifacts               ArtifactStore
	admission               *admitter
	hostVerification        exec.ConfigurationBoundBackend
	newHostVerificationRoom func() (verify.Room, error)
	cordonedChecks          CordonedCheckPorts
	derive                  AdmissionDerivation
	projectAuthoritySource  ProjectAuthoritySource
	selectImage             ImageSelection
	refreshUnattendedHealth func(context.Context) error
	readinessGate           ProjectReadinessGate
	launchBound             runnerio.LaunchBound
	simulatesWard           bool
	pace                    observationPace
	claudeUsage             ClaudeUsageSink
	logger                  *slog.Logger
	running                 *RunningWork
	dispatchHold            <-chan struct{}
	dispatchHoldLogged      sync.Once
	wake                    wakeSignal
	offPassWakes            sync.WaitGroup
	attemptsInFlight        atomic.Bool
}

func WithDaemonLock(lock *daemonlock.Lock) Option {
	return func(e *Engine) error {
		if lock == nil || !lock.Held() {
			return ErrDispatchRecoveryUnlocked
		}
		e.databaseLock = lock
		return nil
	}
}

type Option func(*Engine) error

func WithProductionDeliveryValidation(
	validate func(context.Context, exec.StartSpec) error,
) Option {
	return func(e *Engine) error {
		if validate == nil {
			return errors.New("production delivery validation: nil validator")
		}
		e.productionDeliveryValidator = validate
		return nil
	}
}

func WithStartAuthorityCheck(
	check func(context.Context, domain.InvocationID, exec.StartSpec) error,
) Option {
	return func(e *Engine) error {
		if check == nil {
			return errors.New("start authority check: nil check")
		}
		e.startAuthority = check
		return nil
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(e *Engine) error {
		if logger == nil {
			return errors.New("engine logger: nil logger")
		}
		e.logger = logger.With("subsystem", "engine")
		return nil
	}
}

func WithInference(client *inference.Client) Option {
	return func(e *Engine) error {
		if client == nil {
			return errors.New("engine inference: nil client")
		}
		e.inference = client
		return nil
	}
}

func WithUnattendedHealthRefresh(refresh func(context.Context) error) Option {
	return func(e *Engine) error {
		if refresh == nil {
			return errors.New("engine unattended health refresh: nil function")
		}
		e.refreshUnattendedHealth = refresh
		return nil
	}
}

func WithDispatchHold(hold <-chan struct{}) Option {
	return func(e *Engine) error {
		if hold == nil {
			return errors.New("engine dispatch hold: nil channel")
		}
		e.dispatchHold = hold
		return nil
	}
}

func (e *Engine) dispatchHeld() bool {
	if e.dispatchHold == nil {
		return false
	}
	select {
	case <-e.dispatchHold:
		return false
	default:
		e.dispatchHoldLogged.Do(func() {
			e.logger.Info("invocation dispatch waits for startup model discovery")
		})
		return true
	}
}

func WithRunningWork(running *RunningWork) Option {
	return func(e *Engine) error {
		if running == nil {
			return errors.New("engine running work: nil counter")
		}
		e.running = running
		return nil
	}
}

func New(st *store.Store, attention *signet.Service, driver exec.StageDriver, opts ...Option) (*Engine, error) {
	if st == nil {
		return nil, errors.New("new engine: nil store")
	}
	if attention == nil {
		return nil, errors.New("new engine: nil signet service")
	}
	if driver == nil {
		return nil, errors.New("new engine: nil stage driver")
	}
	e := &Engine{
		store: st, signet: attention, driver: driver,
		taskNames:            make(chan domain.Run, taskNameQueueCapacity),
		taskNamesActive:      make(map[domain.TaskID]struct{}),
		taskNamesOutstanding: make(map[domain.ProjectID]int),
		taskNamesFullWarned:  make(map[domain.ProjectID]struct{}),
		logger:               slog.New(slog.DiscardHandler),
	}
	e.research.wake = &e.wake
	e.startChecks.wake = &e.wake
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("new engine: nil option")
		}
		if err := opt(e); err != nil {
			return nil, err
		}
	}
	if e.productionPublication != nil {
		e.productionPublication.launchBound = e.launchBound
		e.productionPublication.simulatesWard = e.simulatesWard
		e.productionPublication.logger = e.logger
		for _, err := range e.productionPublication.unremovedScratch {
			e.logger.Warn("stale verification scratch left in place", "error", err)
		}
		e.productionPublication.running = e.running
		e.productionPublication.beginTaskWork = e.BeginRunWork
		e.productionPublication.claimDispatch = e.claimRunDispatch
		if e.admission != nil && !e.productionPublication.holdOnly &&
			e.productionDeliveryValidator == nil {
			return nil, errors.New("new engine: active production admission has no delivery validator")
		}
		e.productionPublication.inference = e.inference
		e.productionPublication.signet = e.signet
		e.productionPublication.validateDelivery = e.productionDeliveryValidator
		e.productionPublication.feedbackAdmission = e.admission
		e.productionPublication.hostVerificationRoom = e.admitHostVerificationRoom
		e.productionPublication.cordonedChecks = e.cordonedChecks
		e.productionPublication.admitCordonedCheck = e.admitCordonedCheck
		e.productionPublication.proveCordonedReview = e.cordonedReviewProof
		e.productionPublication.admitUncordonedCheck = e.admitUncordonedCheck
		e.productionPublication.readinessGate = e.readinessGate
		e.productionPublication.projectAuthority = e.projectAuthoritySource
		if err := e.productionPublication.requireRecipeAuthority(); err != nil {
			return nil, fmt.Errorf("configure production publication: %w", err)
		}
		e.productionPublication.runs.wake = &e.wake
		if e.inference.SupportsSite(inference.AdjudicatorSiteID) {
			e.productionPublication.findingAdjudicator = &productionFindingAdjudicator{
				client: e.inference, store: e.store, artifacts: e.productionPublication.artifacts,
				beginTaskWork: e.BeginRunWork,
				claimDispatch: e.claimRunDispatch,
			}
		}
	}
	return e, nil
}

type ReconcileResult struct {
	RunTransitions            int
	InvocationsStarted        int
	ResultsAccepted           int
	PublicationTasksCompleted int
	ReadyCleanItemsCreated    int
	ReadyDegradedItemsCreated int
	ReadyItemsCreated         int
	BlockedItemsCreated       int
	LastPRNumber              int
}

func (r ReconcileResult) progressed() bool {
	return r.RunTransitions != 0 ||
		r.InvocationsStarted != 0 ||
		r.ResultsAccepted != 0 ||
		r.PublicationTasksCompleted != 0 ||
		r.ReadyCleanItemsCreated != 0 ||
		r.ReadyDegradedItemsCreated != 0 ||
		r.ReadyItemsCreated != 0 ||
		r.BlockedItemsCreated != 0
}

func (e *Engine) loopSignals() (<-chan struct{}, <-chan struct{}) {
	return e.store.RevisionChanged(), e.wake.changed()
}

func (e *Engine) Reconcile(ctx context.Context) (ReconcileResult, error) {
	e.reconcileMu.Lock()
	defer e.reconcileMu.Unlock()
	if _, err := e.triageOutcomes.collect(); err != nil {
		return ReconcileResult{}, err
	}
	if e.inference != nil {
		_ = e.inference.Maintain(ctx)
	}
	if err := e.reconcileWorkflowClosures(ctx, true); err != nil {
		return ReconcileResult{}, err
	}
	if err := e.retireStoppedInvocations(ctx); err != nil {
		return ReconcileResult{}, err
	}
	if err := e.reconcileCompletedTaskItems(ctx); err != nil {
		return ReconcileResult{}, err
	}
	if err := e.reconcileSettledClosureProposals(ctx); err != nil {
		return ReconcileResult{}, err
	}
	runTransitions, err := e.reconcileRuns(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile runs: %w", err)
	}
	feedbackTransitions, err := e.reconcileOperatorFeedback(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile operator feedback: %w", err)
	}
	runTransitions += feedbackTransitions
	continuations, err := e.reconcilePublicationContinuations(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile publication continuations: %w", err)
	}
	runTransitions += continuations
	capabilityRetries, err := e.reconcileCapabilityRetries(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile capability retries: %w", err)
	}
	runTransitions += capabilityRetries
	alternateRetries, err := e.reconcileAlternateAgentRetries(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile alternate agent retries: %w", err)
	}
	runTransitions += alternateRetries
	failureRetries, err := e.reconcileFailureRetries(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile failure retries: %w", err)
	}
	runTransitions += failureRetries
	started, accepted, err := e.reconcileInvocations(ctx)
	if err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile invocations: %w", err)
	}
	if err := e.reconcileHeldWorkNotices(ctx); err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile held-work notices: %w", err)
	}
	if err := e.reconcileStoppedTaskItems(ctx); err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile stopped task items: %w", err)
	}
	result := ReconcileResult{
		RunTransitions:     runTransitions,
		InvocationsStarted: started,
		ResultsAccepted:    accepted,
	}
	discussionsAccepted, err := e.reconcileAttentionDiscussions(ctx)
	result.ResultsAccepted += discussionsAccepted
	if err != nil {
		return result, fmt.Errorf("reconcile attention discussions: %w", err)
	}
	if e.specification != nil {
		startedRuns, gateErr := e.reconcileSpecificationGates(ctx)
		result.RunTransitions += startedRuns
		if gateErr != nil {
			return result, fmt.Errorf("reconcile specification gates: %w", gateErr)
		}
	}
	return result, nil
}

func (e *Engine) ReconcileProductionPublications(ctx context.Context) (ReconcileResult, error) {
	return e.reconcileProductionPublications(ctx, true)
}

func (e *Engine) reconcileProductionPublications(ctx context.Context, wait bool) (ReconcileResult, error) {
	if e.productionPublication == nil {
		return ReconcileResult{}, errors.New("production publication workflow is not configured")
	}
	end, run, err := e.beginPublicationPass(ctx)
	if err != nil {
		return ReconcileResult{}, err
	}
	if !run {
		if _, err := e.productionPublication.outcomes.collect(); err != nil {
			return ReconcileResult{}, fmt.Errorf("reconcile production publications: %w", err)
		}
		return ReconcileResult{}, nil
	}
	defer end()
	if e.inference != nil {
		_ = e.inference.Maintain(ctx)
	}
	if err := e.reconcileWorkflowClosures(ctx, false); err != nil {
		return ReconcileResult{}, err
	}
	if err := e.productionPublication.observeClosedWorkflows(ctx); err != nil {
		return ReconcileResult{}, err
	}
	publication, err := e.productionPublication.reconcile(ctx, wait)
	result := ReconcileResult{
		RunTransitions:            publication.feedbackTransitions,
		ResultsAccepted:           publication.accepted,
		PublicationTasksCompleted: publication.completed,
		ReadyCleanItemsCreated:    publication.readyClean,
		ReadyDegradedItemsCreated: publication.readyDegraded,
		ReadyItemsCreated:         publication.readyClean + publication.readyDegraded,
		BlockedItemsCreated:       publication.blocked,
		LastPRNumber:              publication.lastPR,
	}
	if err != nil {
		return result, fmt.Errorf("reconcile production publications: %w", err)
	}
	return result, nil
}

func (e *Engine) beginPublicationPass(ctx context.Context) (end func(), run bool, err error) {
	end = e.running.Begin(domain.RestartBlockerPublication, OperationWork("publication-pass"))
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireNewWorkOpen(ctx); !store.NewWorkClosed(err) {
			run = err == nil
			return err
		} else if errors.Is(err, store.ErrCrashLoopHoldInForce) {
			return nil
		}
		held, err := tx.ReviewLaunchesHeld(ctx)
		run = err == nil && held > 0
		return err
	})
	if err != nil || !run {
		end()
		return nil, false, err
	}
	return end, true, nil
}

func (e *Engine) Run(ctx context.Context, cadence LoopCadence) error {
	if err := cadence.validate("run engine"); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	namingDone := make(chan struct{})
	go func() {
		defer close(namingDone)
		e.runTaskNames(ctx)
	}()
	defer func() {
		cancel()
		<-namingDone
		e.waitOffPass()
	}()
	return runReconcileLoop(ctx, e.logger, "run engine", cadence, e.loopSignals, func(ctx context.Context) (bool, error) {
		result, err := e.Reconcile(ctx)
		inFlight := e.attemptsInFlight.Swap(false)
		return result.progressed() || inFlight, err
	})
}

func (e *Engine) waitOffPass() {
	e.triages.Wait()
	e.discussions.Wait()
	e.research.wait()
	e.diagnoses.Wait()
	e.startChecks.wait()
	e.offPassWakes.Wait()
}

func (e *Engine) RunProductionPublications(ctx context.Context, cadence LoopCadence) error {
	if e.productionPublication == nil {
		return errors.New("production publication workflow is not configured")
	}
	if err := cadence.validate("run production publications"); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		e.productionPublication.runs.Wait()
	}()
	return runReconcileLoop(ctx, e.logger, "run production publications", cadence, e.loopSignals,
		func(ctx context.Context) (bool, error) {
			result, err := e.reconcileProductionPublications(ctx, false)
			return result.progressed(), err
		})
}

func (e *Engine) RunTaskCancellations(ctx context.Context, cadence LoopCadence) error {
	return runReconcileLoop(ctx, e.logger, "run task cancellations", cadence, e.loopSignals,
		func(ctx context.Context) (bool, error) {
			return false, e.ReconcileTaskCancellations(ctx)
		})
}
