package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// ErrInvocationLost means a recorded attempt survived but its driver session
// ended before a result was committed. Reconciliation preserves the attempt
// and fails loudly; retry policy and the execution-failure item belong to the
// later real-work workflow, not the 1A.0 walking skeleton.
var ErrInvocationLost = errors.New("invocation ended without an accepted result")

// ErrInvocationUnsuccessful means the driver committed a failed or canceled
// terminal result. The 1A.0 skeleton has no retry/failure-item policy, so it
// preserves the attempt and fails instead of laundering failure into an agent
// reply and advancing the workflow.
var (
	ErrInvocationUnsuccessful   = errors.New("invocation did not complete successfully")
	ErrDispatchRecoveryUnlocked = errors.New("dispatch recovery requires the daemon database lock")
)

// errForeignWorkflow marks durable invocation state owned by another workflow
// in the shared store. Selection skips it without consuming its outbox row;
// malformed state for an owned fake run remains a loud error.
var errForeignWorkflow = errors.New("invocation belongs to another workflow")

// errReplay rolls back a Write whose durable transition already exists. A
// successful no-op callback would still increment the server revision, so an
// idempotent engine pass must leave through an error and translate it here.
var errReplay = errors.New("engine transition already committed")

// Engine is the durable outer loop over the store, attention service, and one
// execution driver. It is safe to call Reconcile repeatedly; the store ledger
// and deterministic workflow identities collapse retries onto prior work.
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

	// taskNamesMu guards the dedupe state of the taskNames queue.
	// taskNamesActive holds each task queued or in the worker, so repeated
	// dispatch passes queue a task once; taskNamesFullWarned limits the
	// full-queue warning to once per full spell.
	taskNamesMu         sync.Mutex
	taskNamesActive     map[domain.TaskID]struct{}
	taskNamesFullWarned bool

	// The network calls a pass starts outside itself (#3215): a task's
	// specifier triage, a discussion's reply by its intent's idempotency
	// key, each with what it reports to the next pass, a specification
	// attempt's research fetches by its invocation, a failed run's advisory
	// diagnosis, and an invocation's first start-authority check (#3224).
	// Run joins them before it returns.
	triages            keyedrun.Group[domain.TaskID]
	triageOutcomes     offPassOutcomes
	discussions        keyedrun.Group[string]
	discussionOutcomes offPassOutcomes
	research           researchFetches
	diagnoses          keyedrun.Group[domain.RunID]
	startChecks        startChecks
	// startAuthority is the driver's own first start-authority check, which
	// the pass runs outside itself before Start (WithStartAuthorityCheck).
	// Nil starts an invocation in the pass that reaches it.
	startAuthority func(context.Context, domain.InvocationID, exec.StartSpec) error

	// startedRoots holds the root implementation invocations this process
	// started (domain.InvocationID keys). Their loss is a live failure, not
	// one a restart caused, so it keeps its card (daemon_rerun.go).
	startedRoots sync.Map
	// artifacts reads persisted agent evidence by digest (a blocked
	// implementer's decisions). It is the blob store the configured
	// workflows already share; the first workflow option that carries one
	// sets it, so no separate composition step is needed.
	artifacts ArtifactStore
	// admission is the configured capability gate and durable-record writer
	// (see WithAdmission); nil leaves dispatch exactly as it was before a
	// runner backend existed to admit against.
	admission *admitter
	// hostVerification is the credential-free macOS verification executor
	// (see WithHostVerificationAdmission); nil means no verification job can
	// be admitted on the host.
	hostVerification exec.ConfigurationBoundBackend
	// newHostVerificationRoom builds the room an admitted host verification
	// job runs in; it is set with hostVerification.
	newHostVerificationRoom func() (verify.Room, error)
	// cordonedChecks runs a verification's check launches on each host (see
	// WithCordonedChecks); empty means no verification can self-check.
	cordonedChecks CordonedCheckPorts
	// derive supplies the per-attempt workspace and base when configured
	// (see WithAdmissionDerivation); nil keeps the static environment.
	derive AdmissionDerivation
	// projectAuthoritySource reads a task's project authority for the
	// admission and publication gates (WithProjectAuthority); nil admits
	// through the static environment alone.
	projectAuthoritySource ProjectAuthoritySource
	// selectImage supplies the per-attempt writer image when configured (see
	// WithAdmissionImageSelection); nil keeps the environment's ImageRef.
	selectImage ImageSelection
	// refreshUnattendedHealth re-evaluates activation-dependent health before
	// the per-pass operating-state gate. The admitting transaction remains the
	// race-free authority; this refresh keeps a repaired blocker from waiting
	// for the scheduled doctor cadence.
	refreshUnattendedHealth func(context.Context) error
	// readinessGate refuses new work for a project that is not ready
	// (WithProjectReadinessGate); nil checks nothing.
	readinessGate ProjectReadinessGate
	// launchBound is the instance's startup memory budget and runtime (see
	// WithMachineCapacity); each launch reads the budget in force through
	// launchBoundAt.
	launchBound ward.LaunchBound
	// pace bounds the per-pass observation writes (issue #394); process
	// state only, never authority.
	pace observationPace
	// claudeUsage receives a writer turn's usage capture (see
	// WithClaudeUsageSink); nil drops it.
	claudeUsage ClaudeUsageSink
	// logger reports what the reconcile loops do. Never nil after New, so
	// the loops log without checking.
	logger *slog.Logger
	// running counts the in-process work a restart would cut short (see
	// WithRunningWork); nil counts nothing.
	running *RunningWork
	// dispatchHold, while open, keeps invocation dispatch from starting
	// anything (WithDispatchHold); nil holds nothing. dispatchHoldLogged
	// reports the wait once.
	dispatchHold       <-chan struct{}
	dispatchHoldLogged sync.Once
}

// WithDaemonLock authorizes recovery of a pre-start reservation.
func WithDaemonLock(lock *daemonlock.Lock) Option {
	return func(e *Engine) error {
		if lock == nil || !lock.Held() {
			return ErrDispatchRecoveryUnlocked
		}
		e.databaseLock = lock
		return nil
	}
}

// Option configures an optional engine workflow without changing the shared
// store, signet, or driver contracts.
type Option func(*Engine) error

// WithProductionDeliveryValidation installs the real stage driver's
// deterministic materialization and start-time input checks at the admission
// boundary. The same function is rerun for durable attempt recovery.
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

// WithStartAuthorityCheck installs the stage driver's own first
// start-authority check, which can call GitHub. The engine runs it outside
// the reconcile pass before it calls Start, holds the invocation until a
// later pass finds the answer, and refuses the start as a failed Start when
// the check refuses (#3224). It is not the gate: Start runs the same check
// again, answered from the authority's cache. Without the option a start
// takes one pass, and Start makes the check inside it.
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

// WithLogger installs the reconcile loops' logger. Without it the engine
// discards its records, which is what every test wants and no unattended
// daemon does.
func WithLogger(logger *slog.Logger) Option {
	return func(e *Engine) error {
		if logger == nil {
			return errors.New("engine logger: nil logger")
		}
		e.logger = logger.With("subsystem", "engine")
		return nil
	}
}

// WithInference installs the daemon-side judgment-call boundary. It is
// optional so a daemon with inference unavailable remains fully operable.
func WithInference(client *inference.Client) Option {
	return func(e *Engine) error {
		if client == nil {
			return errors.New("engine inference: nil client")
		}
		e.inference = client
		return nil
	}
}

// WithUnattendedHealthRefresh installs the daemon-composed health refresh that
// runs before invocation dispatch. It is configured only for unattended
// operation, with the daemon's effective runtime authority.
func WithUnattendedHealthRefresh(refresh func(context.Context) error) Option {
	return func(e *Engine) error {
		if refresh == nil {
			return errors.New("engine unattended health refresh: nil function")
		}
		e.refreshUnattendedHealth = refresh
		return nil
	}
}

// WithDispatchHold makes invocation dispatch wait for hold to close. A pass
// while it is open starts nothing and leaves every intent pending; the first
// pass after it closes dispatches as before. The rest of each pass runs
// either way. The daemon closes it once its startup model discovery settles,
// so a discovery probe never runs beside a task's first launch (#3447).
func WithDispatchHold(hold <-chan struct{}) Option {
	return func(e *Engine) error {
		if hold == nil {
			return errors.New("engine dispatch hold: nil channel")
		}
		e.dispatchHold = hold
		return nil
	}
}

// dispatchHeld reports whether the dispatch hold is still open.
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

// WithRunningWork shares the daemon's count of in-process work, which the
// restart readiness read reports (issue #3104).
func WithRunningWork(running *RunningWork) Option {
	return func(e *Engine) error {
		if running == nil {
			return errors.New("engine running work: nil counter")
		}
		e.running = running
		return nil
	}
}

// New constructs an Engine from already-open boundaries. Their lifetimes stay
// with the daemon composition that supplied them.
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
		taskNames:       make(chan domain.Run, taskNameQueueCapacity),
		taskNamesActive: make(map[domain.TaskID]struct{}),
		logger:          slog.New(slog.DiscardHandler),
	}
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
		e.productionPublication.admitUncordonedCheck = e.admitUncordonedCheck
		e.productionPublication.readinessGate = e.readinessGate
		e.productionPublication.projectAuthority = e.projectAuthoritySource
		if err := e.productionPublication.requireRecipeAuthority(); err != nil {
			return nil, fmt.Errorf("configure production publication: %w", err)
		}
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

// ReconcileResult reports the work one pass committed. It is operational
// evidence for tests and the daemon loop, not workflow authority.
type ReconcileResult struct {
	RunTransitions            int
	InvocationsStarted        int
	ResultsAccepted           int
	PublicationTasksCompleted int
	ReadyCleanItemsCreated    int
	ReadyDegradedItemsCreated int
	// ReadyItemsCreated is the operational event count retained for existing
	// callers. Readiness authority is carried only by the two verdict-class
	// fields above and the persisted ReadinessVerdict.
	ReadyItemsCreated   int
	BlockedItemsCreated int
	LastPRNumber        int
}

// Reconcile advances every durable run and invocation as far as the currently
// observed state permits. It never waits for a driver: unstarted work remains
// in the outbox, while started work remains in the Run attempt history for a
// later pass.
//
// The production publication lane is deliberately absent: its external
// workflow blocks for minutes, so it advances on its own loop (see
// ReconcileProductionPublications) instead of stalling every run, invocation,
// and attention item behind one verification.
func (e *Engine) Reconcile(ctx context.Context) (ReconcileResult, error) {
	e.reconcileMu.Lock()
	defer e.reconcileMu.Unlock()
	// A triage call that failed outside the last pass stops this one, as it
	// stopped the pass that made the call before the call moved out (#3215).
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
	// After reconcileInvocations, which runs dispatch and every collector, so
	// the sweep sees this pass's hold writes and clears.
	if err := e.reconcileHeldWorkNotices(ctx); err != nil {
		return ReconcileResult{}, fmt.Errorf("reconcile held-work notices: %w", err)
	}
	// Also after the collectors, so a canceled result collected after its
	// Stop was confirmed is expired in the pass that raised its card.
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

// ReconcileProductionPublications runs one pass of the production publication
// lane and waits for the task work it started: the lane clones the exact
// base, replays the export, verifies in a container, and calls GitHub, so
// one pass can block for minutes at an external boundary. Keeping it off
// Reconcile is what lets the rest of the engine keep its cadence while a
// publication is stuck (issue #425). The pass starts each run's tasks in
// that run's own goroutine, so independent runs advance at once (#3214),
// and it returns once they have finished, with their counts and errors, as
// a test or a one-shot caller expects. Each task still takes its on-disk
// lock.
func (e *Engine) ReconcileProductionPublications(ctx context.Context) (ReconcileResult, error) {
	return e.reconcileProductionPublications(ctx, true)
}

// reconcileProductionPublications runs one lane pass. With wait false the
// pass returns once it has started its tasks, and reports what tasks
// finished since the previous pass instead of what it started.
func (e *Engine) reconcileProductionPublications(ctx context.Context, wait bool) (ReconcileResult, error) {
	if e.productionPublication == nil {
		return ReconcileResult{}, errors.New("production publication workflow is not configured")
	}
	end, run, err := e.beginPublicationPass(ctx)
	if err != nil {
		return ReconcileResult{}, err
	}
	if !run {
		// A drain refuses the pass, but task goroutines started before it
		// still finish, and an error one finished with stops the lane as it
		// would after any pass. A refused pass reports no counts.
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

// beginPublicationPass counts one publication pass as running and reports
// whether it may start. While an update drain or an execution pause is in
// force a pass starts only
// while a launched review still holds its slot: the pass's cleanup is what
// marks that review's outcome ready and frees the slot, so pausing every pass
// would hold readiness at not-ready for good. Such a pass launches nothing
// new, since every launch inside it checks for both itself (issue #3104).
// The count covers the pass alone: each task goroutine it starts counts as
// running publication work on its own until it returns (startRuns).
func (e *Engine) beginPublicationPass(ctx context.Context) (end func(), run bool, err error) {
	end = e.running.Begin(domain.RestartBlockerPublication)
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireNewWorkOpen(ctx); !store.NewWorkClosed(err) {
			run = err == nil
			return err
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

// Run reconciles immediately and then on interval until ctx is canceled. A
// correctness error stops the loop instead of being hidden by retries; a
// caller may restart after repairing the durable state or driver boundary.
// Run also owns the advisory task-name worker and joins it before returning;
// direct Reconcile calls only queue names and do not advance that worker. It
// also joins the network calls passes started outside themselves.
//
// It does not advance the production publication lane; a composition that
// configured one runs RunProductionPublications beside this loop.
func (e *Engine) Run(ctx context.Context, interval time.Duration) error {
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
	return runReconcileLoop(ctx, e.logger, "run engine", interval, func(ctx context.Context) error {
		_, err := e.Reconcile(ctx)
		return err
	})
}

// waitOffPass blocks until every network call a pass started outside itself
// has returned, so none outlives the store.
func (e *Engine) waitOffPass() {
	e.triages.Wait()
	e.discussions.Wait()
	e.research.runs.Wait()
	e.diagnoses.Wait()
	e.startChecks.runs.Wait()
}

// RunProductionPublications advances the production publication lane on its
// own cadence until ctx is canceled. It is a separate loop from Run because a
// single task holds an external boundary (clone, containerized verification,
// GitHub) for minutes, and inside Run that would stall every unrelated run,
// invocation, and attention item for the same span (issue #425).
//
// Its passes do not wait for the tasks they start, so a task queued while
// another runs starts on the next pass (#3214). A task error that would have
// stopped a pass stops the next one instead, and so the loop. On return,
// whether by cancellation or by that error, it cancels every task goroutine
// and waits for each: a canceled task's boundary returns and its durable task
// stays pending for the next process.
func (e *Engine) RunProductionPublications(ctx context.Context, interval time.Duration) error {
	if e.productionPublication == nil {
		return errors.New("production publication workflow is not configured")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		e.productionPublication.runs.Wait()
	}()
	return runReconcileLoop(ctx, e.logger, "run production publications", interval,
		func(ctx context.Context) error {
			_, err := e.reconcileProductionPublications(ctx, false)
			return err
		})
}

// RunTaskCancellations has an independent cadence: a provider call or slow
// publication cannot delay discovery of a committed task fence.
func (e *Engine) RunTaskCancellations(ctx context.Context, interval time.Duration) error {
	return runReconcileLoop(ctx, e.logger, "run task cancellations", interval, e.ReconcileTaskCancellations)
}

// runReconcileLoop runs pass immediately and then on interval until ctx is
// canceled. A correctness error stops the loop instead of being hidden by
// retries; cancellation during a pass is shutdown, not a failure.
//
// It is the single logging seam for both engine loops. A stopping error is
// recorded here, before it propagates to a caller that may only hand it to
// a channel, so the reason the loop died is legible without the daemon
// having to survive to report it. Completed passes are debug: this runs on
// a fixed cadence forever, and an info record per pass is a log the
// operator stops reading.
func runReconcileLoop(
	ctx context.Context,
	logger *slog.Logger,
	name string,
	interval time.Duration,
	pass func(context.Context) error,
) error {
	if interval <= 0 {
		return fmt.Errorf("%s: interval %s must be positive", name, interval)
	}
	logger = logger.With("loop", name)
	logger.Info("reconcile loop started", "interval", interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := pass(ctx); err != nil {
			if ctx.Err() != nil {
				logger.Info("reconcile loop stopped during shutdown")
				return nil
			}
			logger.Error("reconcile pass failed", "error", err)
			return err
		}
		logger.Debug("reconcile pass complete")
		select {
		case <-ctx.Done():
			logger.Info("reconcile loop stopped")
			return nil
		case <-ticker.C:
		}
	}
}
