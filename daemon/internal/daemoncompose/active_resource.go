package daemoncompose

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	DefaultActiveResourceInterval  = 15 * time.Minute
	OperatorActiveResourceInterval = time.Minute
)

const activeResourceObservationFailureThreshold = 4

type ActiveResourceReconciler struct {
	Store                    *store.Store
	commitTaskStop           func(context.Context, domain.TaskID, func() error) error
	Pull                     pullObserver
	issue                    issueObserver
	Review                   NativeReviewObserver
	Reviewers                map[string]bool
	appBotIdentity           appBotIdentitySource
	handBackLabels           publish.HandBackLabelLookup
	handBackEvent            func(context.Context, domain.PullMergeFact, string) (string, error)
	mergeBase                func(ctx context.Context, repo, baseRef, head string) (string, error)
	readinessGate            engine.ProjectReadinessGate
	reviewInvalidate         func(repo string, number int)
	observeCheck             requiredCheckObserver
	readJobLog               jobLogReader
	excerpts                 engine.ArtifactStore
	evictConcluded           func(domain.ReadyItemPRBinding, *int)
	evictedConcluded         map[domain.ItemID]bool
	observationFailures      map[domain.ItemID]int
	handBackGapSeen          map[domain.ItemID]string
	reactionsRefusalReported map[domain.ItemID]bool
	projects                 *activeResourceProjects
	tipWatches               func() []repositoryTipWatch
	automationProjects       func() []ServedProject
	automation               *AutomationController
	landingReader            func(domain.AutomationHolder) landingReader
	landing                  *landingRuntime
	judgeCleanup             cleanupJudge
	guidanceFetch            store.GuidanceFetch
	discoverAutomation       func(context.Context, publish.AutomationWatch) ([]publish.AutomationPull, error)
	observeTip               func(ctx context.Context, repo, branch string) (string, error)
	prerequisiteWatches      prerequisiteWatchSource
	observeRepositoryID      repositoryIDObserver
	Now                      func() time.Time
}

type repositoryTipWatch struct {
	Repo         string
	RepositoryID int64
	Branch       string
}

type activeResourceProjects struct {
	mu            sync.Mutex
	state         map[domain.ProjectID]*activeResourceProjectState
	runs          keyedrun.Group[domain.ProjectID]
	tips          keyedrun.Group[int64]
	automations   keyedrun.Group[domain.AutomationScope]
	prerequisites keyedrun.Group[prerequisiteRepository]
}

type activeResourceProjectState struct {
	evictedConcluded         map[domain.ItemID]bool
	observationFailures      map[domain.ItemID]int
	handBackGapSeen          map[domain.ItemID]string
	reactionsRefusalReported map[domain.ItemID]bool
}

func (p *activeResourceProjects) stateFor(project domain.ProjectID) *activeResourceProjectState {
	p.mu.Lock()
	defer p.mu.Unlock()
	if state, ok := p.state[project]; ok {
		return state
	}
	if p.state == nil {
		p.state = map[domain.ProjectID]*activeResourceProjectState{}
	}
	state := &activeResourceProjectState{
		evictedConcluded:         map[domain.ItemID]bool{},
		observationFailures:      map[domain.ItemID]int{},
		handBackGapSeen:          map[domain.ItemID]string{},
		reactionsRefusalReported: map[domain.ItemID]bool{},
	}
	p.state[project] = state
	return state
}

func (r *ActiveResourceReconciler) forProject(project domain.ProjectID) *ActiveResourceReconciler {
	state := r.projects.stateFor(project)
	scoped := *r
	scoped.evictedConcluded = state.evictedConcluded
	scoped.observationFailures = state.observationFailures
	scoped.handBackGapSeen = state.handBackGapSeen
	scoped.reactionsRefusalReported = state.reactionsRefusalReported
	return &scoped
}

type activeResourceObservation struct {
	taskID                domain.TaskID
	unitBinding           *domain.WorkUnitPRBinding
	itemID                domain.ItemID
	binding               domain.ReadyItemPRBinding
	completionOnly        bool
	pull                  *domain.PullMergeFact
	issue                 *domain.IssueStateFact
	issueErr              error
	completion            *domain.WorkUnitCompletion
	completed             bool
	exactClosed           bool
	conclude              bool
	material              bool
	invalidation          *domain.ReadinessInvalidation
	nativeObservations    []domain.NativeReviewObservation
	nativeErr             error
	reviewRead            bool
	reactionsUnavailable  bool
	externalFindings      []domain.Finding
	externalSkipped       []error
	check                 *publish.RequiredCheckObservation
	checkErr              error
	boundOpen             bool
	handBack              bool
	observedHandBackLabel string
	foreclosure           *completionForeclosure
	held                  bool
	bindingAbsent         bool
	taskDeleted           bool
}

type completionForeclosure struct {
	unitID  domain.WorkUnitID
	binding domain.WorkUnitPRBinding
	pull    domain.PullMergeFact
}

type completionRecoveryState struct {
	declaration *domain.WorkUnitDeclaration
	binding     *domain.WorkUnitPRBinding
	completed   bool
	pending     bool
	foreclosure *completionForeclosure
}

type activeResourceReconcileResult struct {
	candidates       []automationCandidate
	operatorActive   bool
	Failures         []error
	Skipped          []error
	reactionsRefused []error
}

func validateObservedPullIdentityCoordinates(repositoryID int64, prNumber int) error {
	if repositoryID <= 0 {
		return fmt.Errorf("returned repository_id %d: %w", repositoryID, domain.ErrNonPositive)
	}
	if prNumber <= 0 {
		return fmt.Errorf("returned pr_number %d: %w", prNumber, domain.ErrNonPositive)
	}
	return nil
}

func loadCompletionRecoveryState(
	ctx context.Context, tx *store.ReadTx, readyBinding domain.ReadyItemPRBinding,
) (completionRecoveryState, error) {
	state := completionRecoveryState{}
	successor, err := tx.CurrentPublicationSuccessor(ctx, readyBinding.RunID)
	if err != nil {
		return state, err
	}
	if successor != nil && successor.ReadyItemID() != readyBinding.ItemID {
		published, err := tx.PublishedProductionReadyItemID(ctx, readyBinding.RunID)
		if err != nil {
			return state, err
		}
		if published != readyBinding.ItemID {
			return state, nil
		}
	}
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, readyBinding.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	state.declaration = &declaration

	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, declaration.ID)
	if errors.Is(err, store.ErrNotFound) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	covers, err := tx.WorkUnitBindingCovers(ctx, binding, readyBinding.HeadSHA)
	if err != nil {
		return state, err
	}
	if binding.Repo != readyBinding.Repo ||
		binding.RepositoryID != readyBinding.RepositoryID ||
		binding.PRNumber != readyBinding.PRNumber ||
		binding.BaseRef != readyBinding.BaseRef || !covers {
		return state, fmt.Errorf("work-unit binding %s disagrees with ready resource %s",
			binding.UnitID, readyBinding.ItemID)
	}
	state.binding = &binding

	if _, err := tx.GetWorkUnitCompletion(ctx, declaration.ID); err == nil {
		state.completed = true
		return state, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return state, err
	}

	pulls, err := tx.ListPullMergeFacts(ctx, binding.RepositoryID, binding.PRNumber)
	if err != nil {
		return state, err
	}
	for i := len(pulls) - 1; i >= 0; i-- {
		pull := pulls[i]
		if pull.Merged && (pull.HeadSHA != binding.HeadSHA || pull.BaseRef != binding.BaseRef) {
			effective, waiting, err := tx.WorkUnitBindingForPull(ctx, declaration.ID, pull)
			if err != nil {
				return state, err
			}
			if waiting || (effective.HeadSHA == pull.HeadSHA && effective.BaseRef == pull.BaseRef) {
				state.pending = waiting
				state.binding = &effective
				break
			}
			pending, err := rebaseProofPending(ctx, tx, successor, declaration.ID, pull)
			if err != nil {
				return state, err
			}
			if pending {
				state.pending = true
				break
			}
			state.foreclosure = &completionForeclosure{
				unitID: declaration.ID, binding: binding, pull: pull,
			}
			break
		}
	}
	return state, nil
}

func rebaseProofPending(
	ctx context.Context, tx *store.ReadTx, successor *domain.PublicationSuccessor,
	unitID domain.WorkUnitID, pull domain.PullMergeFact,
) (bool, error) {
	if successor == nil || successor.Reentry == nil ||
		successor.Reentry.Reason != domain.ReadinessInvalidationHeadChanged ||
		successor.Reentry.HeadSHA != pull.HeadSHA {
		return false, nil
	}
	if _, err := tx.GetWorkUnitRebaseProof(ctx, unitID, pull.HeadSHA); err == nil {
		return false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	task, err := tx.GetOutbox(ctx, successor.TaskKey())
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !task.Dispatched(), nil
}

func (r ActiveResourceReconciler) Run(
	ctx context.Context, defaultInterval, operatorActiveInterval time.Duration,
	logger *slog.Logger,
) error {
	if defaultInterval <= 0 {
		return fmt.Errorf("default active resource interval %s must be positive", defaultInterval)
	}
	if operatorActiveInterval <= 0 {
		return fmt.Errorf("operator-active resource interval %s must be positive", operatorActiveInterval)
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	logger = logger.With("subsystem", "active-resource")
	logger.Info("active resource reconciler started",
		"default_interval", defaultInterval,
		"operator_active_interval", operatorActiveInterval,
	)
	if r.projects == nil {
		r.projects = &activeResourceProjects{}
	}
	ctx, cancel := context.WithCancel(ctx)
	var passes sync.WaitGroup
	var maintenanceReady <-chan struct{}
	if r.automation != nil && r.automation.maintenance != nil {
		m := r.automation.maintenance
		if m.named != nil {
			maintenanceReady = m.named.maintenanceReady
		}
		defer m.tasks.Wait()
		defer m.scans.Wait()
	}
	defer passes.Wait()
	defer cancel()
	type passOutcome struct {
		seq    int
		result activeResourceReconcileResult
		err    error
	}
	outcomes := make(chan passOutcome)
	started, wokeAt := 0, 0
	start := func() {
		if r.automation != nil {
			r.automation.wakeMaintenance(ctx, logger)
		}
		started++
		seq := started
		passes.Go(func() {
			result, err := r.Reconcile(ctx)
			select {
			case outcomes <- passOutcome{seq: seq, result: result, err: err}:
			case <-ctx.Done():
			}
		})
	}
	operatorActive := false
	report := func(result activeResourceReconcileResult, err error) error {
		for _, refused := range result.reactionsRefused {
			logger.Warn("native review reactions unavailable", "error", refused)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.Error("active resource pass failed", "error", err)
			return err
		}
		for _, failure := range result.Failures {
			logger.Error("active resource observation failed", "error", failure)
		}
		for _, candidate := range result.candidates {
			if candidate.NeedsAdoption {
				logger.Info("outstanding approval needs explicit adoption", "project", candidate.Grant.Scope.Project,
					"pr", candidate.Grant.PR, "grant", candidate.Grant.ID)
			}
		}
		for _, skip := range result.Skipped {
			logger.Warn("external review activity skipped", "error", skip)
		}
		if result.operatorActive != operatorActive {
			operatorActive = result.operatorActive
			if operatorActive {
				logger.Info("operator-active cadence engaged", "interval", operatorActiveInterval)
			} else {
				logger.Info("operator-active cadence released", "interval", defaultInterval)
			}
		}
		logger.Debug("active resource pass complete",
			"failures", len(result.Failures), "operator_active", result.operatorActive)
		return nil
	}
	interval := func() time.Duration {
		return activeResourceInterval(operatorActive, defaultInterval, operatorActiveInterval)
	}
	var wakes <-chan struct{}
	if r.Store != nil {
		wakes = r.Store.ReadyItemCreated()
	}
	start()
	timer := time.NewTimer(interval())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("active resource reconciler stopped")
			return nil
		case <-maintenanceReady:
			r.automation.wakeMaintenance(ctx, logger)
			continue
		case outcome := <-outcomes:
			wasActive := operatorActive
			if err := report(outcome.result, outcome.err); err != nil {
				return err
			}
			if operatorActive != wasActive {
				resetActiveResourceTimer(timer, interval())
			}
			if outcome.seq <= wokeAt {
				start()
			}
			continue
		case <-wakes:
			wokeAt = started
		case <-timer.C:
		}
		start()
		resetActiveResourceTimer(timer, interval())
	}
}

func resetActiveResourceTimer(timer *time.Timer, interval time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(interval)
}

func activeResourceInterval(
	operatorActive bool, defaultInterval, operatorActiveInterval time.Duration,
) time.Duration {
	if operatorActive {
		return operatorActiveInterval
	}
	return defaultInterval
}

func (r *ActiveResourceReconciler) noteReactionsRefusal(
	itemID domain.ItemID, observation activeResourceObservation, result *activeResourceReconcileResult,
) {
	if !observation.reviewRead {
		return
	}
	if !observation.reactionsUnavailable {
		delete(r.reactionsRefusalReported, itemID)
		return
	}
	if r.reactionsRefusalReported[itemID] {
		return
	}
	if r.reactionsRefusalReported == nil {
		r.reactionsRefusalReported = make(map[domain.ItemID]bool)
	}
	r.reactionsRefusalReported[itemID] = true
	binding := observation.binding
	result.reactionsRefused = append(result.reactionsRefused, fmt.Errorf(
		"ready resource %s: github refused the reactions read on %s#%d (status 403); "+
			"reviews and review comments are still observed, the clean-pass reaction is unknown",
		itemID, binding.Repo, binding.PRNumber))
}

func (r *ActiveResourceReconciler) listAttentionItems(
	ctx context.Context,
) (snapshots []store.Snapshotted[domain.AttentionItem], observed []domain.AttentionItem, err error) {
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		if snapshots, err = tx.ListAttentionItems(ctx); err != nil {
			return err
		}
		historicalHolds, err := historicalTaskHolds(ctx, tx, snapshots)
		if err != nil {
			return err
		}
		observed = activeResourceItems(snapshots, historicalHolds)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("list active ready resources: %w", err)
	}
	return snapshots, observed, nil
}

func heldPullRequestItem(item domain.AttentionItem) bool {
	return item.Type == domain.AttentionPublishBlocked && item.PRReference != nil && item.Subject.RunID != nil
}

func historicalTaskHolds(
	ctx context.Context, tx *store.ReadTx, snapshots []store.Snapshotted[domain.AttentionItem],
) (map[domain.ItemID]bool, error) {
	deleted, err := tx.DeletedTaskIDs(ctx)
	if err != nil {
		return nil, err
	}
	latest := make(map[domain.RunID]domain.HeldItemPRBinding)
	for _, snapshot := range snapshots {
		item := snapshot.Value
		if item.Status == domain.StatusOpen || !heldPullRequestItem(item) {
			continue
		}
		taskID, err := tx.AttentionItemTask(ctx, item)
		if err != nil {
			return nil, err
		}
		if !deleted[taskID] {
			if item.Status != domain.StatusExpired && item.Status != domain.StatusSuperseded {
				continue
			}
			task, err := tx.GetTask(ctx, taskID)
			if err != nil {
				return nil, err
			}
			c := task.Cancellation
			if c == nil || c.ClosedPRMerged == nil || c.State != domain.TaskCancellationConfirmed ||
				len(c.Target.Runs) == 0 || c.Target.Runs[len(c.Target.Runs)-1].RunID != *item.Subject.RunID {
				continue
			}
		}
		binding, err := tx.GetHeldItemPRBinding(ctx, item.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("historical held item %s: %w", item.ID, err)
		}
		if current, found := latest[binding.RunID]; !found || binding.RecordedAt.After(current.RecordedAt) {
			latest[binding.RunID] = binding
		}
	}
	holds := make(map[domain.ItemID]bool, len(latest))
	for _, binding := range latest {
		holds[binding.ItemID] = true
	}
	return holds, nil
}

func activeResourceItems(
	snapshots []store.Snapshotted[domain.AttentionItem], historicalHolds map[domain.ItemID]bool,
) []domain.AttentionItem {
	readyRuns := make(map[domain.RunID]bool)
	for _, snapshot := range snapshots {
		if item := snapshot.Value; item.Type == domain.AttentionReadyForFinalReview && item.Subject.RunID != nil {
			readyRuns[*item.Subject.RunID] = true
		}
	}
	var observed []domain.AttentionItem
	for _, snapshot := range snapshots {
		item := snapshot.Value
		switch {
		case item.Type == domain.AttentionReadyForFinalReview:
		case heldPullRequestItem(item) && !readyRuns[*item.Subject.RunID] &&
			(item.Status == domain.StatusOpen || historicalHolds[item.ID]):
		default:
			continue
		}
		observed = append(observed, item)
	}
	return observed
}

func (r *ActiveResourceReconciler) Reconcile(
	ctx context.Context,
) (activeResourceReconcileResult, error) {
	result := activeResourceReconcileResult{}
	if r.Store == nil || r.Pull == nil || r.Now == nil {
		return result, errors.New("active resource reconciler is not fully configured")
	}
	var watches []repositoryTipWatch
	if r.tipWatches != nil {
		watches = r.tipWatches()
	}
	if len(watches) != 0 && r.observeTip == nil {
		return result, errors.New("active resource reconciler tip watch is not fully configured")
	}
	if r.projects == nil {
		r.projects = &activeResourceProjects{}
	}
	_, observed, err := r.listAttentionItems(ctx)
	if err != nil {
		return result, err
	}
	result.Failures = make([]error, 0)
	var prerequisites []engine.PrerequisiteWatch
	if r.prerequisiteWatches != nil {
		if prerequisites, err = r.prerequisiteWatches(ctx); err != nil {
			result.Failures = append(result.Failures, fmt.Errorf("list prerequisites to observe: %w", err))
		}
	}
	if len(prerequisites) != 0 && (r.issue == nil || r.observeRepositoryID == nil) {
		return result, errors.New("active resource reconciler prerequisite watch is not fully configured")
	}
	var (
		mu    sync.Mutex
		fatal []error
		done  []<-chan struct{}
	)
	if r.automationProjects != nil && r.discoverAutomation != nil {
		for _, project := range r.automationProjects() {
			if project.ProjectID == "" {
				continue
			}
			for _, role := range domain.AllAutomationRoles {
				scope := domain.AutomationScope{Project: project.ProjectID, RepositoryID: project.RepositoryID, Role: role}
				done = append(done, r.projects.automations.Go(scope, func() {
					candidates, err := r.reconcileAutomation(ctx, project, scope)
					if r.guidanceFetch != nil {
						served := func() bool {
							return slices.ContainsFunc(r.automationProjects(), func(p ServedProject) bool { return p.ProjectID == project.ProjectID && samePlace(p, project) })
						}
						err = errors.Join(err, r.Store.RefreshGuidance(ctx, scope, r.guidanceFetch, store.GuidanceUpdate{Served: served}))
					}
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						result.Failures = append(result.Failures, fmt.Errorf("observe %s for %s: %w", role, project.ProjectID, err))
					}
					result.candidates = append(result.candidates, candidates...)
				}))
			}
		}
	}
	for _, watch := range watches {
		done = append(done, r.projects.tips.Go(watch.RepositoryID, func() {
			if err := r.observeRepositoryTip(ctx, watch); err != nil {
				mu.Lock()
				defer mu.Unlock()
				result.Failures = append(result.Failures,
					fmt.Errorf("observe repository tip %s %s: %w", watch.Repo, watch.Branch, err))
			}
		}))
	}
	for _, part := range keyedrun.Partition(prerequisites, func(watch engine.PrerequisiteWatch) prerequisiteRepository {
		return prerequisiteRepository{repo: watch.Repo, id: watch.RepositoryID}
	}) {
		done = append(done, r.projects.prerequisites.Go(part.Key, func() {
			if err := r.observePrerequisites(ctx, part.Key, part.Items); err != nil {
				mu.Lock()
				defer mu.Unlock()
				result.Failures = append(result.Failures,
					fmt.Errorf("observe prerequisites in %s: %w", part.Key.repo, err))
			}
		}))
	}
	for _, part := range keyedrun.Partition(observed, func(item domain.AttentionItem) domain.ProjectID {
		return item.ProjectID
	}) {
		project := r.forProject(part.Key)
		done = append(done, r.projects.runs.Go(part.Key, func() {
			projectResult, err := project.reconcileProject(ctx, part.Key)
			mu.Lock()
			defer mu.Unlock()
			result.operatorActive = result.operatorActive || projectResult.operatorActive
			result.Failures = append(result.Failures, projectResult.Failures...)
			result.Skipped = append(result.Skipped, projectResult.Skipped...)
			result.reactionsRefused = append(result.reactionsRefused, projectResult.reactionsRefused...)
			if err != nil {
				fatal = append(fatal, fmt.Errorf("project %s: %w", part.Key, err))
			}
		}))
	}
	for _, ch := range done {
		if ch != nil {
			<-ch
		}
	}
	return result, errors.Join(fatal...)
}

func (r *ActiveResourceReconciler) reconcileProject(
	ctx context.Context, project domain.ProjectID,
) (activeResourceReconcileResult, error) {
	result := activeResourceReconcileResult{}
	snapshots, items, err := r.listAttentionItems(ctx)
	if err != nil {
		return result, err
	}
	items = slices.DeleteFunc(items, func(item domain.AttentionItem) bool {
		return item.ProjectID != project
	})
	pulls := make(observedPulls)
	for _, item := range items {
		if item.Type == domain.AttentionPublishBlocked {
			if err := r.reconcileHeldResource(ctx, item, &result); err != nil {
				return result, err
			}
			continue
		}
		if item.Status != domain.StatusOpen {
			delete(r.observationFailures, item.ID)
			delete(r.reactionsRefusalReported, item.ID)
			if err := r.convergeObservationHealth(ctx, snapshots, item, true); err != nil {
				return result, fmt.Errorf("resolve ready resource observation health %s: %w", item.ID, err)
			}
			observation, err := r.observeCompletionOnly(ctx, item, r.Now().UTC())
			if err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("recover ready resource completion %s: %w", item.ID, err))
			} else {
				pulls.note(observation.pull)
				if observation.needsCommit(&result) {
					if err := r.commit(ctx, observation); err != nil {
						return result, fmt.Errorf("commit ready resource completion %s: %w", item.ID, err)
					}
				}
				var gap *engine.HandBackWait
				known := true
				if observation.handBack {
					gap, known = r.intakeHandBack(ctx, item.ID, observation, &result)
				}
				if known {
					if err := r.convergeHandBackWait(ctx, snapshots, item, gap); err != nil {
						result.Failures = append(result.Failures,
							fmt.Errorf("converge hand-back notice %s: %w", item.ID, err))
					}
				}
				if observation.foreclosure != nil && !observation.taskDeleted {
					if err := r.convergeCompletionForeclosure(ctx, item, *observation.foreclosure); err != nil {
						return result, fmt.Errorf("surface ready resource completion foreclosure %s: %w", item.ID, err)
					}
				}
			}
			if err := r.evictConcludedResource(ctx, item.ID); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("evict concluded ready resource %s: %w", item.ID, err))
			}
			if err := r.settleSchedules(ctx, item.ID, r.Now().UTC()); err != nil {
				return result, fmt.Errorf("settle ready resource %s: %w", item.ID, err)
			}
			continue
		}
		observation, err := r.observe(ctx, item, r.Now().UTC())
		if err != nil {
			result.operatorActive = true
			result.Failures = append(result.Failures,
				fmt.Errorf("reconcile ready resource %s: %w", item.ID, err))
			if r.observationFailures == nil {
				r.observationFailures = make(map[domain.ItemID]int)
			}
			r.observationFailures[item.ID]++
			if r.observationFailures[item.ID] >= activeResourceObservationFailureThreshold {
				if healthErr := r.convergeObservationHealth(ctx, snapshots, item, false); healthErr != nil {
					return result, fmt.Errorf(
						"raise ready resource observation health %s: %w", item.ID, healthErr)
				}
			}
			continue
		}
		delete(r.observationFailures, item.ID)
		pulls.note(observation.pull)
		if err := r.convergeObservationHealth(ctx, snapshots, item, true); err != nil {
			return result, fmt.Errorf("resolve ready resource observation health %s: %w", item.ID, err)
		}
		if observation.nativeErr != nil {
			result.Failures = append(result.Failures,
				fmt.Errorf("reconcile ready resource %s: %w", item.ID, observation.nativeErr))
		}
		if observation.checkErr != nil {
			result.Failures = append(result.Failures,
				fmt.Errorf("reconcile ready resource %s: %w", item.ID, observation.checkErr))
		}
		r.noteReactionsRefusal(item.ID, observation, &result)
		if observation.needsCommit(&result) {
			if err := r.commit(ctx, observation); errors.Is(err, domain.ErrProjectNotReady) {
				result.Failures = append(result.Failures,
					fmt.Errorf("commit ready resource %s: %w", item.ID, err))
			} else if err != nil {
				return result, fmt.Errorf("commit ready resource %s: %w", item.ID, err)
			} else if err := r.evictConcludedResource(ctx, item.ID); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("evict concluded ready resource %s: %w", item.ID, err))
			}
		}
		if !observation.conclude && observation.invalidation == nil {
			result.operatorActive = true
		}
		if len(observation.nativeObservations) > 0 {
			if err := r.commitNativeReview(ctx, observation.nativeObservations); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("record native review %s: %w", item.ID, err))
				if r.reviewInvalidate != nil {
					r.reviewInvalidate(observation.binding.Repo, observation.binding.PRNumber)
				}
			}
		}
		checkRecorded := false
		if observation.check != nil && observation.invalidation == nil && !observation.conclude {
			if err := r.convergeRequiredCheck(ctx, item.ID, observation.binding, *observation.check,
				observation.handBack, observation.pull.ObservedAt); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("record required check %s: %w", item.ID, err))
			} else {
				checkRecorded = true
			}
		}
		result.Skipped = append(result.Skipped, observation.externalSkipped...)
		if len(observation.externalFindings) > 0 {
			if err := r.commitExternalFindings(ctx, observation); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("record external review %s: %w", item.ID, err))
				r.dropReviewCache(observation.binding)
			}
		}
		var gap *engine.HandBackWait
		known := true
		if observation.handBack && observation.invalidation == nil && !observation.conclude {
			var err error
			gap, known, err = r.startHandBack(ctx, observation.binding.RunID, observation.binding.Repo, *observation.pull, observation.observedHandBackLabel)
			if err != nil {
				result.Failures = append(result.Failures, fmt.Errorf("start hand-back %s: %w", item.ID, err))
			}
		} else if observation.boundOpen && observation.invalidation == nil && !observation.conclude {
			if err := r.startExternalReview(ctx, item.ID, observation.pull.ObservedAt); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("start external review %s: %w", item.ID, err))
			}
			if checkRecorded {
				if err := r.startCheckFailure(ctx, item.ID, observation.binding, *observation.check,
					observation.pull.ObservedAt); err != nil {
					result.Failures = append(result.Failures,
						fmt.Errorf("start check failure %s: %w", item.ID, err))
				}
			}
		}
		if known {
			if err := r.convergeHandBackWait(ctx, snapshots, item, gap); err != nil {
				result.Failures = append(result.Failures,
					fmt.Errorf("converge hand-back notice %s: %w", item.ID, err))
			}
		}
	}
	r.concludeEndedCycleHolds(ctx, snapshots, project, pulls, &result)
	return result, nil
}

type observedPullKey struct {
	repositoryID int64
	prNumber     int
}

type observedPulls map[observedPullKey]domain.PullMergeFact

func (o observedPulls) note(pull *domain.PullMergeFact) {
	if pull != nil {
		o[observedPullKey{repositoryID: pull.RepositoryID, prNumber: pull.PRNumber}] = *pull
	}
}

func (r *ActiveResourceReconciler) concludeEndedCycleHolds(
	ctx context.Context, snapshots []store.Snapshotted[domain.AttentionItem], project domain.ProjectID,
	pulls observedPulls, result *activeResourceReconcileResult,
) {
	for _, snapshot := range snapshots {
		item := snapshot.Value
		if item.ProjectID != project || item.Type != domain.AttentionPublishBlocked ||
			item.Status != domain.StatusOpen || item.Subject.RunID == nil || item.PRReference == nil {
			continue
		}
		if err := r.concludeEndedCycleHold(ctx, item, pulls); err != nil {
			result.Failures = append(result.Failures,
				fmt.Errorf("conclude ended publication cycle hold %s: %w", item.ID, err))
		}
	}
}

func (r *ActiveResourceReconciler) concludeEndedCycleHold(
	ctx context.Context, item domain.AttentionItem, pulls observedPulls,
) error {
	var (
		binding  domain.HeldItemPRBinding
		ended    bool
		recorded *domain.PullMergeFact
	)
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if binding, ended, err = endedCycleHoldBinding(ctx, tx, item); err != nil || !ended {
			return err
		}
		latest, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
		switch {
		case err == nil:
			recorded = &latest
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		return nil
	}); err != nil || !ended {
		return err
	}
	fresh, observed := pulls[observedPullKey{repositoryID: binding.RepositoryID, prNumber: binding.PRNumber}]
	if !observed && (recorded == nil || !recorded.Merged) {
		var err error
		if fresh, err = r.observeHeldPull(ctx, binding); err != nil {
			return err
		}
		pulls.note(&fresh)
		observed = true
	}
	if observed && !fresh.Merged {
		return nil
	}
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		current, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if current.Status != domain.StatusOpen || current.ItemVersion != item.ItemVersion {
			return nil
		}
		currentBinding, ended, err := endedCycleHoldBinding(ctx, &tx.ReadTx, current)
		if err != nil || !ended {
			return err
		}
		if currentBinding != binding {
			return fmt.Errorf("held binding changed during reconciliation: %w", store.ErrImmutableConflict)
		}
		if observed {
			if _, err := tx.AppendPullMergeFact(ctx, fresh); err != nil {
				return err
			}
		}
		latest, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
		if err != nil {
			return err
		}
		if !latest.Merged {
			return nil
		}
		current.ItemVersion++
		concluded, err := current.ConcludeByDaemon(domain.ConcludedByDaemon, r.Now().UTC(), fmt.Sprintf(
			"Resolved because pull request #%d merged as %s after this publication cycle stopped.",
			binding.PRNumber, latest.MergeCommitSHA), nil)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, concluded)
	})
}

func endedCycleHoldBinding(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem,
) (domain.HeldItemPRBinding, bool, error) {
	binding, err := tx.GetHeldItemPRBinding(ctx, item.ID)
	if errors.Is(err, store.ErrNotFound) {
		return binding, false, nil
	}
	if err != nil {
		return binding, false, err
	}
	successor, err := tx.PublicationSuccessorForBlockedItem(ctx, *item.Subject.RunID, item.ID)
	if err != nil || successor == nil {
		return binding, false, err
	}
	task, err := tx.GetOutbox(ctx, successor.TaskKey())
	if errors.Is(err, store.ErrNotFound) {
		return binding, false, nil
	}
	if err != nil || !task.Dispatched() {
		return binding, false, err
	}
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, *item.Subject.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return binding, true, nil
	}
	if err != nil {
		return binding, false, err
	}
	_, err = tx.GetWorkUnitCompletion(ctx, declaration.ID)
	if errors.Is(err, store.ErrNotFound) {
		return binding, true, nil
	}
	return binding, false, err
}

func (r *ActiveResourceReconciler) observeHeldPull(
	ctx context.Context, binding domain.HeldItemPRBinding,
) (domain.PullMergeFact, error) {
	observed, err := r.Pull(ctx, binding.Repo, binding.PRNumber)
	if err != nil {
		return domain.PullMergeFact{}, fmt.Errorf("observe pull %s#%d: %w", binding.Repo, binding.PRNumber, err)
	}
	if err := validateObservedPullIdentityCoordinates(observed.BaseRepoID, observed.Number); err != nil {
		return domain.PullMergeFact{}, fmt.Errorf("observe pull %s#%d: %w", binding.Repo, binding.PRNumber, err)
	}
	if observed.BaseRepoID != binding.RepositoryID || observed.Number != binding.PRNumber {
		return domain.PullMergeFact{}, fmt.Errorf("observe pull %s#%d returned identity %d#%d",
			binding.Repo, binding.PRNumber, observed.BaseRepoID, observed.Number)
	}
	fact := domain.PullMergeFact{
		Repo: binding.Repo, RepositoryID: observed.BaseRepoID,
		PRNumber: observed.Number, State: domain.PullRequestState(observed.State),
		Merged: observed.Merged, MergeCommitSHA: observed.MergeCommitSHA,
		BaseRef: observed.BaseRef, HeadSHA: observed.HeadSHA, ObservedAt: r.Now().UTC(),
	}
	if err := fact.Validate(); err != nil {
		return domain.PullMergeFact{}, fmt.Errorf("observe pull %s#%d: %w", binding.Repo, binding.PRNumber, err)
	}
	return fact, nil
}

func (r *ActiveResourceReconciler) observeRepositoryTip(ctx context.Context, watch repositoryTipWatch) error {
	tip, err := r.observeTip(ctx, watch.Repo, watch.Branch)
	if err != nil {
		return fmt.Errorf("read tip: %w", err)
	}
	if err := r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return recordRepositoryTip(ctx, tx, watch, tip, r.Now().UTC())
	}); err != nil {
		return fmt.Errorf("record tip: %w", err)
	}
	return nil
}

func recordRepositoryTip(
	ctx context.Context, tx *store.InternalTx, watch repositoryTipWatch, tip string, now time.Time,
) error {
	stored, found, err := tx.GetRepositoryTipObservation(ctx, watch.RepositoryID)
	if err != nil {
		return err
	}
	if found && stored.TipSHA == tip && stored.Branch == watch.Branch && stored.Repository == watch.Repo {
		return nil
	}
	return tx.RecordRepositoryTipObservation(ctx, domain.RepositoryTipObservation{
		RepositoryID: watch.RepositoryID, Repository: watch.Repo, Branch: watch.Branch,
		TipSHA: tip, ObservedAt: now, UpkeepTipSHA: stored.UpkeepTipSHA,
	})
}

func (r ActiveResourceReconciler) startExternalReview(
	ctx context.Context, itemID domain.ItemID, observedAt time.Time,
) error {
	var due bool
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		due, err = engine.ExternalReviewReentryDue(ctx, tx, itemID)
		return err
	}); err != nil || !due {
		return err
	}
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		started, err := engine.StartExternalReviewReentry(ctx, tx, itemID, r.readinessGate)
		if err != nil || !started {
			return err
		}
		return concludePublicationSchedules(ctx, tx, itemID, observedAt)
	})
}

func (r *ActiveResourceReconciler) intakeHandBack(
	ctx context.Context, itemID domain.ItemID, observation activeResourceObservation,
	result *activeResourceReconcileResult,
) (*engine.HandBackWait, bool) {
	if observation.nativeErr != nil {
		result.Failures = append(result.Failures, fmt.Errorf("hand-back %s: %w", itemID, observation.nativeErr))
	}
	result.Skipped = append(result.Skipped, observation.externalSkipped...)
	if len(observation.externalFindings) > 0 {
		if err := r.commitExternalFindings(ctx, observation); err != nil {
			result.Failures = append(result.Failures, fmt.Errorf("record hand-back review %s: %w", itemID, err))
			r.dropReviewCache(observation.binding)
			return nil, false
		}
	}
	gap, known, err := r.startHandBack(ctx, observation.binding.RunID, observation.binding.Repo, *observation.pull, observation.observedHandBackLabel)
	if err != nil {
		result.Failures = append(result.Failures, fmt.Errorf("start hand-back %s: %w", itemID, err))
	}
	return gap, known
}

func pendingLabelRemoval(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (domain.ItemID, error) {
	ready, due, err := tx.HandBackReadyBinding(ctx, runID)
	if err != nil || !due {
		return "", err
	}
	_, err = tx.GetOutbox(ctx, publish.HandBackLabelRemovalKey(ready.ItemID))
	if errors.Is(err, store.ErrNotFound) {
		return ready.ItemID, nil
	}
	return "", err
}

func (r ActiveResourceReconciler) startHandBack(
	ctx context.Context, runID domain.RunID, repo string, pull domain.PullMergeFact, observedLabel string,
) (gap *engine.HandBackWait, known bool, err error) {
	var due bool
	var reserved store.RepairSlot
	var pending domain.ItemID
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if reserved, _, err = tx.RepairSlot(ctx, pull.RepositoryID, pull.PRNumber); err != nil {
			return err
		}
		if observedLabel == "" && reserved.Occurrence == "" {
			return nil
		}
		if due, err = engine.HandBackReentryDue(ctx, tx, runID, pull.HeadSHA); err != nil || due {
			if err == nil && reserved.Occurrence == "" {
				pending, err = pendingLabelRemoval(ctx, tx, runID)
			}
			return err
		}
		if reserved.Parked || reserved.Occurrence != "" || reserved.Removal != "" {
			return nil
		}
		gap, err = engine.HandBackCommentGap(ctx, tx, runID, pull.HeadSHA)
		return err
	}); err != nil {
		return nil, false, err
	}
	if !due {
		return gap, true, nil
	}
	if r.mergeBase == nil {
		return nil, true, errors.New("hand-back intake has no merge-base reader")
	}
	var eventID string
	if reserved.Occurrence == "" {
		if r.handBackEvent == nil {
			return nil, true, domain.ErrAutomationUnsupported
		}
		eventID, err = r.handBackEvent(ctx, pull, observedLabel)
		if err != nil || eventID == "" {
			return nil, true, err
		}
	}
	base, err := r.mergeBase(ctx, repo, pull.BaseRef, pull.HeadSHA)
	if err != nil {
		return nil, true, fmt.Errorf("read merge base: %w", err)
	}
	if eventID != "" {
		current, err := r.handBackEvent(ctx, pull, observedLabel)
		if err != nil || current != eventID {
			return nil, true, err
		}
	}
	var admission automationAdmission
	if reserved.Confirmation != "" {
		if r.automation == nil {
			return nil, true, domain.ErrAutomationDenied
		}
		admission, err = r.automation.admitRepair(ctx, reserved)
		if err != nil {
			return nil, true, err
		}
	}
	return nil, true, r.Store.Write(ctx, func(tx *store.WriteTx) error {
		current, _, err := tx.RepairSlot(ctx, pull.RepositoryID, pull.PRNumber)
		if err != nil || current != reserved {
			return errors.Join(err, store.ErrStaleWrite)
		}
		if reserved.Occurrence == "" {
			run, err := tx.GetRun(ctx, runID)
			if err != nil {
				return err
			}
			label, err := r.handBackLabels(ctx, &tx.ReadTx, run.ProjectID)
			if err != nil || label != observedLabel {
				return errors.Join(err, store.ErrStaleWrite)
			}
			stillPending, err := pendingLabelRemoval(ctx, &tx.ReadTx, runID)
			if err != nil || pending != stillPending {
				return errors.Join(err, store.ErrStaleWrite)
			}
		}
		if reserved.Confirmation != "" {
			if _, _, err = r.automation.verify(ctx, &tx.ReadTx, admission); err != nil {
				return err
			}
			c, err := tx.CurrentAutomationControl(ctx, admission.Challenge.Scope)
			if err != nil || c.Revision != admission.Challenge.Revision || c.Transfer == nil || c.Transfer.Exclusion != admission.Transfer {
				return errors.Join(err, store.ErrStaleWrite)
			}
			pin, err := tx.AutomationSnapshot(ctx, admission.Challenge.Snapshot)
			if err != nil {
				return err
			}
			if err = tx.CheckAutomationFence(ctx, admission.Challenge.Scope, admission.Epoch, admission.Fence); err != nil {
				return err
			}
			if err = r.automation.checkPin(ctx, &tx.ReadTx, admission, pin); err != nil {
				return err
			}
		}
		superseded, started, err := engine.StartHandBackReentry(ctx, tx, runID, pull.HeadSHA, base, observedLabel, eventID, r.readinessGate)
		if err != nil || !started || superseded == "" {
			return err
		}
		return concludePublicationSchedules(ctx, tx, superseded, pull.ObservedAt)
	})
}

func canWatchHandBack(ctx context.Context, tx *store.ReadTx, binding domain.ReadyItemPRBinding) (bool, error) {
	published, err := tx.PublishedProductionReadyItemID(ctx, binding.RunID)
	if err != nil || published != binding.ItemID {
		return false, err
	}
	latest, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if latest.State != domain.PullRequestOpen || latest.Merged {
		return false, nil
	}
	stop, err := tx.StopEndingRun(ctx, binding.RunID)
	return stop == nil, err
}

func (r *ActiveResourceReconciler) reconcileHeldResource(
	ctx context.Context, item domain.AttentionItem, result *activeResourceReconcileResult,
) error {
	observation, err := r.observeReadyResource(ctx, item, r.Now().UTC(), true, true)
	if err != nil {
		result.Failures = append(result.Failures,
			fmt.Errorf("reconcile held resource %s: %w", item.ID, err))
		return nil
	}
	if observation.bindingAbsent {
		return nil
	}
	if observation.needsCommit(result) {
		if err := r.commit(ctx, observation); err != nil {
			return fmt.Errorf("commit held resource %s: %w", item.ID, err)
		}
	}
	if observation.foreclosure != nil && !observation.taskDeleted {
		if err := r.convergeCompletionForeclosure(ctx, item, *observation.foreclosure); err != nil {
			return fmt.Errorf("surface held resource completion foreclosure %s: %w", item.ID, err)
		}
	}
	return nil
}

var errNoPullTeardown = errors.New("no new pull request teardown")

func (o activeResourceObservation) needsCommit(result *activeResourceReconcileResult) bool {
	if o.issueErr != nil {
		result.Failures = append(result.Failures, o.issueErr)
	}
	return o.hasChanges() || o.closedPull() != nil
}

func (o activeResourceObservation) hasChanges() bool {
	return o.material || o.completion != nil || !o.completionOnly && (o.conclude || o.invalidation != nil)
}

func (o activeResourceObservation) closedPull() *domain.PullMergeFact {
	if o.taskDeleted || o.completion != nil || o.completed {
		return nil
	}
	if o.foreclosure != nil {
		return &o.foreclosure.pull
	}
	if o.pull != nil && o.pull.State == domain.PullRequestClosed {
		return o.pull
	}
	return nil
}

func (r ActiveResourceReconciler) endClosedPull(
	ctx context.Context, tx *store.WriteTx, observation activeResourceObservation, pull domain.PullMergeFact,
) (bool, error) {
	state, err := loadCompletionRecoveryState(ctx, &tx.ReadTx, observation.binding)
	if err != nil || state.binding == nil || state.completed {
		return false, err
	}
	if pull.Merged && (state.pending || observation.unitBinding == nil || *state.binding != *observation.unitBinding) {
		return false, nil
	}
	if pull.Merged && state.foreclosure == nil && (pull.HeadSHA != state.binding.HeadSHA || pull.BaseRef != state.binding.BaseRef) {
		return false, nil
	}
	return tx.EndClosedPull(ctx, state.declaration.RunID, pull, r.Now().UTC())
}

func completionForeclosureItemID(unitID domain.WorkUnitID) domain.ItemID {
	digest := sha256.Sum256([]byte(unitID))
	return domain.ItemID(fmt.Sprintf("completion-foreclosed-%x", digest[:]))
}

func (r *ActiveResourceReconciler) convergeCompletionForeclosure(
	ctx context.Context, ready domain.AttentionItem, foreclosure completionForeclosure,
) error {
	itemID := completionForeclosureItemID(foreclosure.unitID)
	var exists bool
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, itemID)
		switch {
		case err == nil:
			exists = true
			return nil
		case errors.Is(err, store.ErrNotFound):
			return nil
		default:
			return err
		}
	}); err != nil {
		return err
	}
	if exists {
		return nil
	}

	posture := domain.HealthPostureAdvisory
	createdAt := r.Now().UTC()
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	var displayNames *domain.DisplayNames
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		displayNames, err = tx.DisplayNamesFor(ctx, ready.ProjectID, subject)
		return err
	}); err != nil {
		return err
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: itemID, ProjectID: ready.ProjectID,
		Subject: subject,
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason: fmt.Sprintf(
			"Work unit %s cannot record completion: merged %s#%d has base %s and head %s; the bound candidate has base %s and head %s",
			foreclosure.unitID,
			foreclosure.binding.Repo,
			foreclosure.binding.PRNumber,
			foreclosure.pull.BaseRef,
			foreclosure.pull.HeadSHA,
			foreclosure.binding.BaseRef,
			foreclosure.binding.HeadSHA,
		),
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "completion_foreclosed", Impairs: domain.ImpairedCapabilityNone,
		},
		DisplayNames: displayNames,
		ItemVersion:  1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Posture:   &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	if err := signet.ValidateItemIntake(item); err != nil {
		return err
	}
	err = r.Store.Write(ctx, func(tx *store.WriteTx) error {
		binding, err := tx.GetReadyItemPRBinding(ctx, ready.ID)
		if ready.Type == domain.AttentionPublishBlocked {
			held, heldErr := tx.GetHeldItemPRBinding(ctx, ready.ID)
			binding, err = domain.ReadyItemPRBinding(held), heldErr
		}
		if err != nil {
			return err
		}
		state, err := loadCompletionRecoveryState(ctx, &tx.ReadTx, binding)
		if err != nil {
			return err
		}
		if state.foreclosure == nil || *state.foreclosure != foreclosure {
			return errNoPullTeardown
		}
		return tx.PutAttentionItem(ctx, item)
	})
	if errors.Is(err, errNoPullTeardown) {
		return nil
	}
	return err
}

func activeResourceObservationHealthPrefix(itemID domain.ItemID) string {
	digest := sha256.Sum256([]byte(itemID))
	return fmt.Sprintf("active-resource-observation-%x-", digest[:])
}

func activeResourceObservationHealthItems(
	snapshots []store.Snapshotted[domain.AttentionItem], itemID domain.ItemID,
) []domain.AttentionItem {
	prefix := activeResourceObservationHealthPrefix(itemID)
	items := make([]domain.AttentionItem, 0, 1)
	for _, snapshot := range snapshots {
		item := snapshot.Value
		if item.Type == domain.AttentionSystemHealth &&
			item.Status == domain.StatusOpen &&
			strings.HasPrefix(string(item.ID), prefix) {
			items = append(items, item)
		}
	}
	return items
}

func (r *ActiveResourceReconciler) convergeObservationHealth(
	ctx context.Context,
	snapshots []store.Snapshotted[domain.AttentionItem],
	ready domain.AttentionItem,
	healthy bool,
) error {
	existing := activeResourceObservationHealthItems(snapshots, ready.ID)
	if (healthy && len(existing) == 0) || (!healthy && len(existing) == 1) {
		return nil
	}
	attention := signet.NewService(r.Store)
	if healthy {
		for _, item := range existing {
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, r.Now().UTC(),
				"Resolved when the pull request could be observed again or its watch ended.", nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := attention.PutItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	}
	if len(existing) > 0 {
		for _, duplicate := range existing[1:] {
			duplicate, err := duplicate.ConcludeByDaemon(domain.ConcludedByDaemon, r.Now().UTC(),
				fmt.Sprintf("Resolved as a duplicate of the open observation item %s.", existing[0].ID), nil)
			if err != nil {
				return err
			}
			duplicate.ItemVersion++
			if err := attention.PutItem(ctx, duplicate); err != nil {
				return err
			}
		}
		return nil
	}
	var (
		state        store.ServerState
		displayNames *domain.DisplayNames
	)
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		state, err = tx.ServerState(ctx)
		if err != nil {
			return err
		}
		displayNames, err = tx.DisplayNamesFor(ctx, ready.ProjectID, subject)
		return err
	}); err != nil {
		return err
	}
	posture := domain.HealthPostureAdvisory
	createdAt := r.Now().UTC()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ItemID(fmt.Sprintf(
			"%s%d", activeResourceObservationHealthPrefix(ready.ID), state.Revision+1,
		)),
		ProjectID: ready.ProjectID,
		Subject:   subject,
		Type:      domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason: fmt.Sprintf(
			"Active-resource observation for %s failed for %d consecutive passes",
			ready.ID,
			activeResourceObservationFailureThreshold,
		),
		RequestedDecision: []domain.Action{
			domain.ActionRunDoctor,
			domain.ActionAcknowledge,
			domain.ActionStopUnattended,
		},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "active_resource_observation_failed", Impairs: domain.ImpairedCapabilityRunVisibility,
		},
		DisplayNames: displayNames,
		ItemVersion:  1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Posture:   &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return attention.PutItem(ctx, item)
}

func (r *ActiveResourceReconciler) evictConcludedResource(
	ctx context.Context, itemID domain.ItemID,
) error {
	if r.evictConcluded == nil {
		return nil
	}
	if final, ok := r.evictedConcluded[itemID]; ok && final {
		return nil
	}
	var (
		binding          domain.ReadyItemPRBinding
		boundIssue       *int
		concluded        bool
		found            bool
		recoveryComplete = true
	)
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return err
		}
		if item.Status == domain.StatusOpen {
			return nil
		}
		concluded = true
		binding, err = tx.GetReadyItemPRBinding(ctx, itemID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		state, err := loadCompletionRecoveryState(ctx, tx, binding)
		if err != nil {
			return err
		}
		if state.declaration == nil {
			return nil
		}
		if state.pending {
			found = false
			return nil
		}
		boundIssue = state.declaration.BoundIssue
		if state.binding == nil {
			recoveryComplete = false
			return nil
		}
		if !state.completed && state.foreclosure == nil {
			recoveryComplete = false
		}
		return nil
	}); err != nil {
		return err
	}
	if !concluded || !found {
		return nil
	}
	if _, alreadyEvicted := r.evictedConcluded[itemID]; alreadyEvicted && !recoveryComplete {
		return nil
	}
	r.evictConcluded(binding, boundIssue)
	if r.evictedConcluded == nil {
		r.evictedConcluded = make(map[domain.ItemID]bool)
	}
	r.evictedConcluded[itemID] = recoveryComplete
	return nil
}

func (r ActiveResourceReconciler) commitNativeReview(
	ctx context.Context, observations []domain.NativeReviewObservation,
) error {
	return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, observation := range observations {
			if _, err := tx.AppendNativeReviewObservation(ctx, observation); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r ActiveResourceReconciler) settleSchedules(
	ctx context.Context, itemID domain.ItemID, settledAt time.Time,
) error {
	ids := publicationScheduleIDs(itemID)
	hasArmed := false
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		for _, id := range ids {
			schedule, err := tx.GetSchedule(ctx, id)
			switch {
			case errors.Is(err, store.ErrNotFound):
				continue
			case err != nil:
				return err
			case !schedule.Status.Terminal():
				hasArmed = true
			}
		}
		return nil
	}); err != nil || !hasArmed {
		return err
	}
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return err
		}
		if item.Status == domain.StatusOpen {
			return nil
		}
		return concludePublicationSchedules(ctx, tx, itemID, settledAt)
	})
}

func (r ActiveResourceReconciler) observe(
	ctx context.Context, item domain.AttentionItem, observedAt time.Time,
) (activeResourceObservation, error) {
	return r.observeReadyResource(ctx, item, observedAt, false, false)
}

func (r ActiveResourceReconciler) observeCompletionOnly(
	ctx context.Context, item domain.AttentionItem, observedAt time.Time,
) (activeResourceObservation, error) {
	return r.observeReadyResource(ctx, item, observedAt, true, false)
}

func (r ActiveResourceReconciler) observeReadyResource(
	ctx context.Context, item domain.AttentionItem, observedAt time.Time, completionOnly, held bool,
) (activeResourceObservation, error) {
	var (
		taskID        domain.TaskID
		binding       domain.ReadyItemPRBinding
		declaration   *domain.WorkUnitDeclaration
		unitBinding   *domain.WorkUnitPRBinding
		completed     bool
		foreclosure   *completionForeclosure
		bindingAbsent bool
		mergeRecorded bool
		taskDeleted   bool
		reviewFetched bool
		handBackWatch bool
		handBackLabel string
	)
	if held && !completionOnly {
		return activeResourceObservation{}, errors.New("a held resource is observed for completion only")
	}
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if held {
			var heldBinding domain.HeldItemPRBinding
			heldBinding, err = tx.GetHeldItemPRBinding(ctx, item.ID)
			if errors.Is(err, store.ErrNotFound) {
				bindingAbsent = true
				return nil
			}
			binding = domain.ReadyItemPRBinding(heldBinding)
		} else {
			binding, err = tx.GetReadyItemPRBinding(ctx, item.ID)
		}
		if err != nil {
			return err
		}
		run, err := tx.GetRun(ctx, binding.RunID)
		if err != nil {
			return err
		}
		taskID = run.TaskID
		if taskDeleted, err = tx.TaskDeleted(ctx, taskID); err != nil {
			return err
		}
		if !taskDeleted {
			if err := tx.RequireRunWorkflowOpen(ctx, binding.RunID); errors.Is(err, store.ErrTaskWorkflowClosed) {
				bindingAbsent = true
				return nil
			} else if err != nil {
				return err
			}
		}
		if !held && !taskDeleted && r.handBackLabels != nil {
			if handBackLabel, err = r.handBackLabels(ctx, tx, run.ProjectID); err != nil {
				return err
			}
		}
		if completionOnly {
			state, err := loadCompletionRecoveryState(ctx, tx, binding)
			if err != nil {
				return err
			}
			declaration, unitBinding = state.declaration, state.binding
			completed, foreclosure = state.completed, state.foreclosure
			if handBackLabel != "" {
				if handBackWatch, err = canWatchHandBack(ctx, tx, binding); err != nil {
					return err
				}
			}
			if held {
				latest, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
				switch {
				case err == nil:
					mergeRecorded = latest.Merged
				case !errors.Is(err, store.ErrNotFound):
					return err
				}
			}
			return nil
		}
		d, err := tx.GetWorkUnitDeclarationByRun(ctx, binding.RunID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		b, err := tx.EffectiveWorkUnitPRBinding(ctx, d.ID)
		if completionOnly && errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		covers, err := tx.WorkUnitBindingCovers(ctx, b, binding.HeadSHA)
		if err != nil {
			return err
		}
		if b.Repo != binding.Repo || b.RepositoryID != binding.RepositoryID ||
			b.PRNumber != binding.PRNumber || b.BaseRef != binding.BaseRef || !covers {
			return fmt.Errorf("work-unit binding %s disagrees with ready resource %s",
				b.UnitID, binding.ItemID)
		}
		declaration, unitBinding = &d, &b
		if _, err := tx.GetWorkUnitCompletion(ctx, d.ID); err == nil {
			completed = true
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	}); err != nil {
		return activeResourceObservation{}, err
	}
	observation := activeResourceObservation{
		taskID: taskID, itemID: item.ID, binding: binding, unitBinding: unitBinding, completionOnly: completionOnly,
		completed: completed, foreclosure: foreclosure,
		held: held, bindingAbsent: bindingAbsent, taskDeleted: taskDeleted,
	}
	if bindingAbsent {
		return observation, nil
	}
	if completionOnly && (completed || foreclosure != nil) {
		return observation, nil
	}
	if completionOnly && (declaration == nil || unitBinding == nil) {
		if (!held || mergeRecorded) && !handBackWatch {
			return observation, nil
		}
	}
	observed, err := r.Pull(ctx, binding.Repo, binding.PRNumber)
	if err != nil {
		return activeResourceObservation{}, fmt.Errorf("observe pull %s#%d: %w", binding.Repo, binding.PRNumber, err)
	}
	if err := validateObservedPullIdentityCoordinates(observed.BaseRepoID, observed.Number); err != nil {
		return activeResourceObservation{}, fmt.Errorf("observe pull %s#%d: %w",
			binding.Repo, binding.PRNumber, err)
	}
	if observed.BaseRepoID != binding.RepositoryID || observed.Number != binding.PRNumber {
		if completionOnly {
			return activeResourceObservation{}, fmt.Errorf(
				"observe pull %s#%d returned identity %d#%d",
				binding.Repo, binding.PRNumber, observed.BaseRepoID, observed.Number,
			)
		}
		return activeResourceObservation{
			itemID: item.ID, binding: binding,
			invalidation: readinessIdentityInvalidationFor(
				binding, observed.BaseRepoID, observed.Number, observedAt,
			),
		}, nil
	}
	pullFact := domain.PullMergeFact{
		Repo: binding.Repo, RepositoryID: observed.BaseRepoID,
		PRNumber: observed.Number, State: domain.PullRequestState(observed.State),
		Merged: observed.Merged, MergeCommitSHA: observed.MergeCommitSHA,
		BaseRef: observed.BaseRef, HeadSHA: observed.HeadSHA, ObservedAt: observedAt,
	}
	if err := pullFact.Validate(); err != nil {
		return activeResourceObservation{}, fmt.Errorf("observe pull %s#%d: %w", binding.Repo, binding.PRNumber, err)
	}
	exact := pullFact.RepositoryID == binding.RepositoryID &&
		pullFact.PRNumber == binding.PRNumber && pullFact.BaseRef == binding.BaseRef &&
		pullFact.HeadSHA == binding.HeadSHA
	observation.pull = &pullFact
	observation.exactClosed = exact && pullFact.State == domain.PullRequestClosed
	if !completionOnly && !exact && pullFact.RepositoryID == binding.RepositoryID && pullFact.PRNumber == binding.PRNumber {
		observation.invalidation = readinessInvalidationFor(binding, pullFact)
	}
	observation.boundOpen = !completionOnly && exact && pullFact.State == domain.PullRequestOpen
	observation.handBack = handBackLabel != "" && slices.Contains(observed.Labels, handBackLabel) &&
		pullFact.State == domain.PullRequestOpen && !pullFact.Merged && pullFact.BaseRef == binding.BaseRef &&
		(handBackWatch || !completionOnly)
	if observation.handBack {
		observation.observedHandBackLabel = handBackLabel
	}
	if pullFact.State == domain.PullRequestOpen && !pullFact.Merged && pullFact.BaseRef == binding.BaseRef {
		if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
			slot, _, err := tx.RepairSlot(ctx, binding.RepositoryID, binding.PRNumber)
			observation.handBack = observation.handBack || slot.Parked || slot.Occurrence != "" || slot.Removal != ""
			return err
		}); err != nil {
			return observation, err
		}
	}
	conversationHead := binding.HeadSHA
	readReview := observation.boundOpen
	if completionOnly && observation.handBack {
		conversationHead, readReview = pullFact.HeadSHA, true
	}
	if observation.boundOpen && r.observeCheck != nil {
		check, err := r.observeCheck(ctx, binding.Repo, binding.BaseRef, binding.HeadSHA)
		switch {
		case err != nil:
			observation.checkErr = fmt.Errorf("observe required check %s#%d: %w", binding.Repo, binding.PRNumber, err)
		case !check.None:
			observation.check = &check
		}
	}
	if readReview && r.Review != nil {
		reviewObs, err := r.Review(ctx, binding.Repo, binding.PRNumber)
		if err == nil {
			observation.reviewRead = true
			observation.reactionsUnavailable = reviewObs.ReactionsUnavailable
		}
		switch {
		case err != nil:
			observation.nativeErr = fmt.Errorf("observe native review %s#%d: %w", binding.Repo, binding.PRNumber, err)
		case !reviewObs.NotModified:
			reviewFetched = true
			if observation.boundOpen {
				observation.nativeObservations = buildNativeReviewObservations(reviewObs, binding, r.Reviewers, observedAt)
			}
			botUserID, identityErr := r.conversationBotUserID(ctx, binding.Repo, reviewObs)
			if identityErr != nil {
				observation.nativeErr = fmt.Errorf("observe native review %s#%d: %w", binding.Repo, binding.PRNumber, identityErr)
				r.dropReviewCache(binding)
			}
			observation.externalFindings, observation.externalSkipped = buildExternalFindings(
				reviewObs, binding, conversationHead, botUserID)
		}
	}
	if unitBinding != nil && pullFact.Merged && !completed {
		if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
			current, pending, err := tx.WorkUnitBindingForPull(ctx, unitBinding.UnitID, pullFact)
			if err == nil {
				unitBinding, observation.unitBinding = &current, &current
				if pending || (current.HeadSHA == pullFact.HeadSHA && current.BaseRef == pullFact.BaseRef) {
					observation.invalidation = nil
					observation.exactClosed = !pending
				}
			}
			return err
		}); err != nil {
			return activeResourceObservation{}, err
		}
	}
	unitExact := unitBinding != nil && pullFact.RepositoryID == unitBinding.RepositoryID &&
		pullFact.PRNumber == unitBinding.PRNumber && pullFact.BaseRef == unitBinding.BaseRef &&
		pullFact.HeadSHA == unitBinding.HeadSHA
	if declaration != nil && unitBinding != nil && !completed && unitExact && pullFact.Merged &&
		declaration.CompletionCriterion == domain.CompletionBoundIssueClosedByMergedPR &&
		declaration.BoundIssue != nil {
		if r.issue == nil {
			return activeResourceObservation{}, errors.New("bound-issue completion has no issue observer")
		}
		issueObserved, issueErr := r.issue(ctx, binding.Repo, *declaration.BoundIssue)
		recheck, recheckErr := r.Pull(ctx, binding.Repo, binding.PRNumber)
		identityErr := validateObservedPullIdentityCoordinates(recheck.BaseRepoID, recheck.Number)
		switch {
		case recheckErr != nil:
			observation.issueErr = fmt.Errorf("re-verify repository identity %s: %w", binding.Repo, errors.Join(issueErr, recheckErr))
		case identityErr != nil:
			return activeResourceObservation{}, fmt.Errorf("re-verify repository identity %s: %w", binding.Repo, identityErr)
		case recheck.Number != binding.PRNumber || recheck.BaseRepoID != binding.RepositoryID:
			observation.invalidation = readinessIdentityInvalidationFor(
				binding, recheck.BaseRepoID, recheck.Number, observedAt,
			)
		case !exact && (!recheck.Merged || recheck.State != observed.State || recheck.MergeCommitSHA != pullFact.MergeCommitSHA ||
			recheck.BaseRef != pullFact.BaseRef || recheck.HeadSHA != pullFact.HeadSHA):
			return activeResourceObservation{}, errors.New("merge changed during bound issue observation")
		case issueErr != nil:
			observation.issueErr = fmt.Errorf("observe issue %s#%d: %w", binding.Repo, *declaration.BoundIssue, issueErr)
		case issueObserved.Number != *declaration.BoundIssue:
			observation.issueErr = fmt.Errorf("observe issue %s#%d returned number %d",
				binding.Repo, *declaration.BoundIssue, issueObserved.Number)
		default:
			issueFact := domain.IssueStateFact{
				Repo: binding.Repo, RepositoryID: pullFact.RepositoryID,
				IssueNumber: issueObserved.Number, State: domain.IssueState(issueObserved.State),
				ClosedByCommitSHA: issueObserved.ClosedByCommitSHA, ObservedAt: observedAt,
			}
			if err := issueFact.Validate(); err != nil {
				observation.issueErr = fmt.Errorf("observe issue %s#%d: %w",
					binding.Repo, *declaration.BoundIssue, err)
			} else {
				observation.issue = &issueFact
			}
		}
	}
	if declaration != nil && unitBinding != nil {
		if completion, ok := domain.EvaluateWorkUnitCompletion(
			*declaration, *unitBinding, pullFact, observation.issue,
		); ok {
			observation.completion = &completion
		}
	}
	if !completionOnly && observation.exactClosed {
		observation.conclude = !pullFact.Merged || declaration == nil ||
			observation.completed || observation.completion != nil
	}
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		latest, err := tx.LatestPullMergeFact(ctx, pullFact.RepositoryID, pullFact.PRNumber)
		switch {
		case errors.Is(err, store.ErrNotFound):
			observation.material = true
		case err != nil:
			return err
		case pullFact.MaterialChangeFrom(latest):
			observation.material = true
		}
		if observation.issue == nil {
			return nil
		}
		latestIssue, err := tx.LatestIssueStateFact(ctx, observation.issue.RepositoryID, observation.issue.IssueNumber)
		switch {
		case errors.Is(err, store.ErrNotFound):
			observation.material = true
		case err != nil:
			return err
		case observation.issue.MaterialChangeFrom(latestIssue):
			observation.material = true
		}
		return nil
	}); err != nil {
		if reviewFetched {
			r.dropReviewCache(binding)
		}
		return activeResourceObservation{}, err
	}
	return observation, nil
}

func (r ActiveResourceReconciler) dropReviewCache(binding domain.ReadyItemPRBinding) {
	if r.reviewInvalidate != nil {
		r.reviewInvalidate(binding.Repo, binding.PRNumber)
	}
}

func (r ActiveResourceReconciler) commit(ctx context.Context, observation activeResourceObservation) error {
	commit := func() error { return r.writeObservation(ctx, observation) }
	var err error
	if observation.closedPull() != nil && r.commitTaskStop != nil {
		err = r.commitTaskStop(ctx, observation.taskID, commit)
	} else {
		err = commit()
	}
	if errors.Is(err, errNoPullTeardown) || errors.Is(err, store.ErrTaskWorkflowClosed) {
		return nil
	}
	return err
}

func (r ActiveResourceReconciler) writeObservation(ctx context.Context, observation activeResourceObservation) error {
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		var binding domain.ReadyItemPRBinding
		var err error
		if observation.held {
			var heldBinding domain.HeldItemPRBinding
			heldBinding, err = tx.GetHeldItemPRBinding(ctx, observation.itemID)
			binding = domain.ReadyItemPRBinding(heldBinding)
		} else {
			binding, err = tx.GetReadyItemPRBinding(ctx, observation.itemID)
		}
		if err != nil {
			return err
		}
		if binding != observation.binding {
			return fmt.Errorf("ready resource binding changed during reconciliation: %w", store.ErrImmutableConflict)
		}
		if pull := observation.closedPull(); pull != nil && !observation.hasChanges() {
			requested, err := r.endClosedPull(ctx, tx, observation, *pull)
			if err == nil && !requested {
				return errNoPullTeardown
			}
			return err
		}
		if observation.pull != nil {
			if _, err := tx.AppendPullMergeFact(ctx, *observation.pull); err != nil {
				return err
			}
		}
		if observation.issue != nil {
			if _, err := tx.AppendIssueStateFact(ctx, *observation.issue); err != nil {
				return err
			}
		}
		if observation.completion != nil {
			declaration, err := tx.GetWorkUnitDeclaration(ctx, observation.completion.UnitID)
			if err != nil {
				return err
			}
			persistedPull, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
			if err != nil {
				return err
			}
			unitBinding, _, err := tx.WorkUnitBindingForPull(ctx, observation.completion.UnitID, persistedPull)
			if err != nil {
				return err
			}
			if unitBinding != *observation.unitBinding {
				return errNoPullTeardown
			}
			var persistedIssue *domain.IssueStateFact
			if declaration.CompletionCriterion == domain.CompletionBoundIssueClosedByMergedPR {
				if declaration.BoundIssue == nil {
					return errors.New("bound-issue completion criterion has no bound issue")
				}
				issue, err := tx.LatestIssueStateFact(ctx, unitBinding.RepositoryID, *declaration.BoundIssue)
				if err != nil {
					return err
				}
				persistedIssue = &issue
			}
			completion, ok := domain.EvaluateWorkUnitCompletion(
				declaration, unitBinding, persistedPull, persistedIssue,
			)
			if !ok {
				return errors.New("persisted resource facts do not support observed work-unit completion")
			}
			persisted, err := tx.GetWorkUnitCompletion(ctx, completion.UnitID)
			if errors.Is(err, store.ErrNotFound) {
				if err := tx.RecordWorkUnitCompletion(ctx, completion); err != nil {
					return err
				}
				persisted = completion
			} else if err != nil {
				return err
			}
			if err := appendWorkUnitCompletedMilestone(ctx, tx, declaration.RunID, persisted); err != nil {
				return err
			}
			if err := tx.RecordTaskCompletion(ctx, declaration.RunID, persisted.UnitID, time.Now().UTC()); err != nil {
				return err
			}
		}
		if pull := observation.closedPull(); pull != nil {
			if _, err := r.endClosedPull(ctx, tx, observation, *pull); err != nil {
				return err
			}
		}
		if observation.completionOnly {
			return nil
		}
		item, err := tx.GetAttentionItem(ctx, observation.itemID)
		if err != nil {
			return err
		}
		if item.Status == domain.StatusOpen {
			switch {
			case observation.invalidation != nil:
				item.ReadinessInvalidation = observation.invalidation
				item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
					readinessInvalidationConclusion(observation.invalidation.Reason), nil)
				if err != nil {
					return err
				}
				item.ItemVersion++
				if err := tx.PutAttentionItem(ctx, item); err != nil {
					return err
				}
				if observation.handBack || (observation.pull != nil && observation.pull.State == domain.PullRequestClosed) {
					break
				}
				slot, _, err := tx.RepairSlot(ctx, observation.binding.RepositoryID, observation.binding.PRNumber)
				if err != nil {
					return err
				}
				if slot.Occurrence != "" || slot.Parked || slot.Removal != "" {
					break
				}
				if _, err := engine.StartReadinessReentry(ctx, tx, item, r.readinessGate); err != nil {
					return err
				}
			case observation.conclude:
				item, err = item.ConcludeByDaemon(domain.ConcludedByDaemon, time.Now().UTC(),
					"Resolved when the pull request was merged or closed.", nil)
				if err != nil {
					return err
				}
				item.ItemVersion++
				if err := tx.PutAttentionItem(ctx, item); err != nil {
					return err
				}
			default:
				return nil
			}
		}
		settledAt := time.Time{}
		if observation.pull != nil {
			settledAt = observation.pull.ObservedAt
		} else if observation.invalidation != nil {
			settledAt = observation.invalidation.ObservedAt
		}
		if settledAt.IsZero() {
			return errors.New("active resource commit has no observation timestamp")
		}
		return concludePublicationSchedules(ctx, tx, item.ID, settledAt)
	})
}

func readinessIdentityInvalidationFor(
	binding domain.ReadyItemPRBinding, repositoryID int64, prNumber int,
	observedAt time.Time,
) *domain.ReadinessInvalidation {
	return &domain.ReadinessInvalidation{
		Reason:     domain.ReadinessInvalidationIdentityChanged,
		Bound:      fmt.Sprintf("%d#%d", binding.RepositoryID, binding.PRNumber),
		Observed:   fmt.Sprintf("%d#%d", repositoryID, prNumber),
		ObservedAt: observedAt,
	}
}

func readinessInvalidationFor(
	binding domain.ReadyItemPRBinding, pull domain.PullMergeFact,
) *domain.ReadinessInvalidation {
	inv := &domain.ReadinessInvalidation{ObservedAt: pull.ObservedAt}
	switch {
	case pull.BaseRef != binding.BaseRef:
		inv.Reason = domain.ReadinessInvalidationRetargeted
		inv.Bound = binding.BaseRef
		inv.Observed = pull.BaseRef
	case pull.HeadSHA != binding.HeadSHA:
		inv.Reason = domain.ReadinessInvalidationHeadChanged
		inv.Bound = binding.HeadSHA
		inv.Observed = pull.HeadSHA
	default:
		return nil
	}
	return inv
}

func publicationScheduleIDs(itemID domain.ItemID) []domain.ScheduleID {
	return []domain.ScheduleID{
		engine.PublicationWatchScheduleID(domain.SchedulePRChecksDeadline, itemID),
		engine.PublicationWatchScheduleID(domain.ScheduleReviewWaitThreshold, itemID),
	}
}

func concludePublicationSchedules(
	ctx context.Context, tx *store.WriteTx, itemID domain.ItemID, concludedAt time.Time,
) error {
	for _, id := range publicationScheduleIDs(itemID) {
		schedule, err := tx.GetSchedule(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			return err
		case schedule.Status.Terminal():
			continue
		}
		concluded, err := schedule.Concluded(
			domain.ScheduleResolved, domain.ResolutionSubjectConcluded, concludedAt,
		)
		if err != nil {
			return err
		}
		if err := tx.PutSchedule(ctx, concluded); err != nil {
			return err
		}
		if err := tx.DeleteScheduleTimer(ctx, id); err != nil {
			return err
		}
		pending, err := tx.ListPendingScheduleOccurrences(ctx)
		if err != nil {
			return err
		}
		for _, occurrence := range pending {
			if occurrence.ScheduleID != id {
				continue
			}
			if _, err := tx.ConsumeScheduleOccurrence(
				ctx, occurrence.ScheduleID, occurrence.Generation,
				occurrence.NominalFireAt, domain.OutcomeConditionNoLongerApplies,
				concludedAt.UTC(),
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func readinessInvalidationConclusion(reason domain.ReadinessInvalidationReason) string {
	switch reason {
	case domain.ReadinessInvalidationHeadChanged:
		return "Superseded because the pull request head changed after the review passed."
	case domain.ReadinessInvalidationBaseAdvanced:
		return "Superseded because the target branch advanced past the base the review ran against."
	case domain.ReadinessInvalidationRetargeted:
		return "Superseded because the pull request was retargeted at another branch."
	case domain.ReadinessInvalidationIdentityChanged:
		return "Superseded because the observed pull request no longer matches the one this item names."
	}
	return "Superseded because the review pass no longer describes the pull request."
}
