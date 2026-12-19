package engine

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	sqlite "modernc.org/sqlite"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	KindProductionPublicationRequested   = "production_publication_requested"
	productionPublicationTaskVersion     = "freeside.production-publication/v1"
	productionVerificationVersion        = "freeside.production-verification/v2"
	productionVerificationCheckpointKind = "production_verification_checkpoint"
	productionPublicationSupersedingKind = "production_publication_superseding"
	defaultProductionRecipeReadTimeout   = 2 * time.Minute
	defaultProductionHoldRetryInterval   = 30 * time.Second
	productionBlockRecipeRevoked         = domain.PublicationBlockRecipeRevoked
	productionBlockRepairRecipeRevoked   = "Publication is durably held because current trust no longer approves the verification recipe required to repair the pull request. Restore that approval before repairing external state."
	productionBlockRepairTrustRefused    = "Publication is durably held because the current trust profile or candidate authorization no longer permits repairing the pull request. Restore that authority before repairing external state."
	productionBlockVerification          = domain.PublicationBlockVerification
	productionBlockTrust                 = domain.PublicationBlockTrust
	productionBlockBaseAdvanced          = domain.PublicationBlockBaseAdvanced
	productionBlockHandoffConflict       = domain.PublicationBlockHandoffConflict
	productionBlockHandoffVerification   = domain.PublicationBlockHandoffVerification
	productionBlockReentryConflict       = domain.PublicationBlockBaseAdvancedConflict
	productionBlockReentryVerification   = domain.PublicationBlockBaseAdvancedVerification
	productionBlockReentryRoundLimit     = domain.PublicationBlockBaseAdvancedRoundLimit
	productionBlockMemoryLimit           = domain.PublicationBlockVerificationMemoryLimit
	productionBlockExternal              = "Publication is durably held because the external service permanently refused the committed operation. Repair that external state to resume recovery."
	productionBlockConflict              = "Publication is durably held because the external branch or pull request conflicts with the committed identity. Inspect and repair that external state to resume recovery."
	productionBlockSuccessorPRNotListed  = "Publication is held because GitHub still lists no pull request on the successor branch after repeated checks. Confirm the pull request exists and is open on that branch; publication resumes once GitHub shows it."
	productionBlockSuccessorHeadLagging  = "Publication is held because GitHub still shows the pull request at its previous head after repeated checks, although the branch is at the pushed head. Confirm the pull request tracks that branch; publication resumes once GitHub shows the pushed head."
	successorObservationPendingTolerance = 3
	closedPublicationUnsettledTolerance  = 3
	closedPublicationMaxBackoffShift     = 5
)

var (
	errProductionCrashSeam       = errors.New("injected production crash seam")
	errProductionRetryable       = errors.New("production publication retryable failure")
	errRemediationSourceIdentity = errors.New("remediation source tree identity is unavailable")
)

type ProductionReplay struct {
	InvocationID           domain.InvocationID      `json:"invocation_id"`
	ObservedBaseSHA        string                   `json:"observed_base_sha"`
	HeadSHA                string                   `json:"head_sha"`
	Manifest               export.Manifest          `json:"manifest"`
	ManifestDigest         domain.Digest            `json:"manifest_digest"`
	Evidence               export.EvidenceManifest  `json:"evidence"`
	EvidenceManifestDigest *domain.Digest           `json:"evidence_manifest_digest,omitempty"`
	CommitPlanDigest       *domain.Digest           `json:"commit_plan_digest,omitempty"`
	ImportOptions          importer.Options         `json:"import_options"`
	Usage                  []exec.UsageMeasurement  `json:"-"`
	ClaudeUsage            *exec.ClaudeUsageCapture `json:"-"`
}

type ProductionPublicationConfig struct {
	WorkDir                           string
	VerifyScratchDir                  string
	Transport                         PublicationTransport
	Publisher                         *publish.Publisher
	Artifacts                         ArtifactStore
	ApprovedRecipes                   map[domain.Digest]bool
	NewRoom                           func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error)
	NewBoundRoom                      func(domain.ProjectImage, runnerio.ContainerSize, domain.Run, domain.InvocationID) (ProductionVerificationRoom, error)
	ProveVerificationAbsent           func(context.Context, domain.Run, domain.InvocationID) error
	ProveVerificationContainersAbsent func(context.Context, domain.Run, domain.InvocationID) error
	RebuildProjectImage               *ProjectImageRebuild
	BuildCaches                       *buildcache.Store
	ImageUpkeepPending                func(ctx context.Context, repositoryID int64) (*domain.ImageUpkeepHold, error)
	OpenIssues                        *publish.OpenIssueLister
	ReviewSource                      exec.ReviewSource
	ReviewLiveTranscripts             ReviewLiveTranscripts
	ReviewAdmission                   ReviewAdmitter
	RemediationPromptPackageDigest    domain.Digest
	ShadowReviewSource                exec.ReviewSource
	ShadowReviewConfigurationDigest   domain.Digest
	ShadowReviewDefaultRate           float64
	ShadowReviewFailure               func(domain.RunID, int, domain.ReviewFailureClass, error)

	ReviewRecovery            func(context.Context) error
	ReviewConfigurationDigest domain.Digest
	ReviewHostInstructions    ReviewHostInstructions
	HoldOnly                  bool
	RecipeReadTimeout         time.Duration
	HoldRetryInterval         time.Duration
	Now                       func() time.Time
	PreparationDigest         domain.Digest
	AfterVerification         func() error
	AfterPublication          func() error
	AfterReady                func() error
	AfterBlocked              func() error
	AfterTerminal             func() error
	AfterTaskLockRelease      func() error
	TransitionHook            DurableTransitionHook
	VerificationProgress      *VerificationProgress
}

type ProductionVerificationRoom interface {
	verify.Room
	ReadRecipe(context.Context) ([]byte, error)
}

func WithProductionPublication(cfg ProductionPublicationConfig) Option {
	return func(e *Engine) error {
		workflow, err := newProductionPublicationWorkflow(e.store, e.signet, cfg)
		if err != nil {
			return fmt.Errorf("configure production publication: %w", err)
		}
		e.productionPublication = workflow
		if e.artifacts == nil {
			e.artifacts = cfg.Artifacts
		}
		return nil
	}
}

type productionPublicationTask struct {
	Version               string                                `json:"version"`
	RunID                 domain.RunID                          `json:"run_id"`
	ProjectID             domain.ProjectID                      `json:"project_id"`
	ProducingInvocationID domain.InvocationID                   `json:"producing_invocation_id"`
	VerificationID        domain.InvocationID                   `json:"verification_invocation_id"`
	PublicationID         domain.InvocationID                   `json:"publication_invocation_id"`
	HeadSHA               string                                `json:"head_sha"`
	Artifacts             []domain.Digest                       `json:"artifacts,omitempty"`
	Replay                ProductionReplay                      `json:"replay"`
	Publication           ProductionPublication                 `json:"publication"`
	Summary               string                                `json:"summary,omitempty"`
	Successor             *domain.PublicationSuccessor          `json:"successor,omitempty"`
	reevaluation          *productionReevaluation               `json:"-"`
	continuation          *domain.PublicationContinuationIntent `json:"-"`
	scopeDecision         *domain.ScopeDecisionFacts            `json:"-"`
}

type productionReevaluation struct {
	CommandID          string
	ItemVersion        int
	IntentKey          string
	TrustProfileDigest domain.Digest
	ReviewRound        int
}

type productionVerificationCheckpoint struct {
	Version       string                        `json:"version"`
	TaskKey       string                        `json:"task_key"`
	HeadSHA       string                        `json:"head_sha"`
	ProjectImage  domain.Digest                 `json:"project_image"`
	Imported      importer.Result               `json:"imported"`
	Authorization domain.CandidateAuthorization `json:"authorization"`
	Artifacts     []domain.Artifact             `json:"artifacts"`
	DiffStats     *domain.DiffStats             `json:"diff_stats"`
	ReviewGuide   *domain.ReviewGuide           `json:"review_guide"`
}

type productionPublicationWorkflow struct {
	launchBound                       runnerio.LaunchBound
	simulatesWard                     bool
	logger                            *slog.Logger
	store                             *store.Store
	attention                         attentionService
	workDir                           string
	verifyScratchDir                  string
	unremovedScratch                  []error
	transport                         PublicationTransport
	publisher                         *publish.Publisher
	artifacts                         ArtifactStore
	operatorRecipes                   map[domain.Digest]bool
	newRoom                           func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error)
	newBoundRoom                      func(domain.ProjectImage, runnerio.ContainerSize, domain.Run, domain.InvocationID) (ProductionVerificationRoom, error)
	proveVerificationAbsent           func(context.Context, domain.Run, domain.InvocationID) error
	proveVerificationContainersAbsent func(context.Context, domain.Run, domain.InvocationID) error
	verificationMu                    sync.Mutex
	verificationReproved              map[domain.InvocationID]bool
	verificationHeldAlerts            map[domain.InvocationID]bool
	rebuild                           *ProjectImageRebuild
	buildCaches                       *buildcache.Store
	readinessGate                     ProjectReadinessGate
	projectAuthority                  ProjectAuthoritySource
	hostVerificationRoom              func(context.Context, productionPublicationTask) (verify.Room, HostVerificationAdmission, error)
	cordonedChecks                    CordonedCheckPorts
	hostChecks                        liveHostChecks
	admitUncordonedCheck              func(context.Context, productionPublicationTask, domain.RunnerBackendClass, int) (domain.CordonedCheckAdmission, error)
	admitCordonedCheck                func(context.Context, productionPublicationTask, int, bool) (domain.CordonedCheckAdmission, error)
	proveCordonedReview               func(context.Context) (store.CordonedReviewProof, error)
	beginTaskWork                     func(context.Context, domain.RunID) (context.Context, func(), error)
	claimDispatch                     func(context.Context, domain.RunID) error
	reviewSource                      exec.ReviewSource
	reviewLive                        ReviewLiveTranscripts
	reviewAdmitter                    ReviewAdmitter
	remediationPromptPackage          domain.Digest
	validateDelivery                  func(context.Context, exec.StartSpec) error
	feedbackAdmission                 *admitter
	shadowReviewSource                exec.ReviewSource
	findingAdjudicator                findingAdjudicator
	signet                            *signet.Service
	inference                         *inference.Client
	openIssues                        *publish.OpenIssueLister
	reviewRecovery                    func(context.Context) error
	reviewRecoveryPending             bool
	reviewConfigurationDigest         domain.Digest
	shadowReviewConfigurationDigest   domain.Digest
	shadowReviewDefaultRate           float64
	shadowReviewFailure               func(domain.RunID, int, domain.ReviewFailureClass, error)
	reviewHostInstructions            ReviewHostInstructions
	holdOnly                          bool
	recipeReadTimeout                 time.Duration
	holdRetryInterval                 time.Duration
	now                               func() time.Time
	pacingMu                          sync.Mutex
	holdRetryAfter                    map[string]time.Time
	successorObservationPending       map[string]int
	reviewRetryAfter                  map[domain.RunID]time.Time
	closedObservationMu               sync.Mutex
	closedPublicationRetry            map[domain.RunID]closedPublicationPace
	reconcileClosedPublication        func(context.Context, domain.RunID) error
	holdPace                          observationPace
	preparationDigest                 domain.Digest
	imageUpkeepPending                func(context.Context, int64) (*domain.ImageUpkeepHold, error)
	afterVerification                 func() error
	afterPublication                  func() error
	afterReady                        func() error
	afterBlocked                      func() error
	afterTerminal                     func() error
	afterTaskLockRelease              func() error
	transitionHook                    DurableTransitionHook
	running                           *RunningWork
	verificationProgress              *VerificationProgress
	passMu                            sync.Mutex
	runs                              laneRuns
	outcomes                          publicationOutcomes
	launchWaits                       launchWaitKeeper
}

func (w *productionPublicationWorkflow) clock() func() time.Time {
	if w.now == nil {
		return time.Now
	}
	return w.now
}

func (w *productionPublicationWorkflow) attentionCreatedAt() time.Time {
	if w.now == nil {
		return time.Now().UTC()
	}
	return w.now().UTC()
}

type productionPublicationResult struct {
	feedbackTransitions int
	completed           int
	accepted            int
	readyClean          int
	readyDegraded       int
	blocked             int
	lastPR              int
}

func newProductionPublicationWorkflow(
	st *store.Store,
	attention attentionService,
	cfg ProductionPublicationConfig,
) (*productionPublicationWorkflow, error) {
	shadowEnabled := cfg.ShadowReviewSource != nil
	if st == nil || attention == nil || cfg.Transport == nil || cfg.Publisher == nil ||
		cfg.Artifacts == nil || cfg.NewRoom == nil ||
		cfg.ReviewRecovery == nil ||
		(!cfg.HoldOnly && (cfg.ReviewSource == nil || cfg.ReviewAdmission == nil ||
			!contentaddr.Valid(string(cfg.ReviewConfigurationDigest)) ||
			cfg.ReviewHostInstructions.validate() != nil)) {
		return nil, errors.New("nil dependency")
	}
	if shadowEnabled {
		if !contentaddr.Valid(string(cfg.ShadowReviewConfigurationDigest)) ||
			math.IsNaN(cfg.ShadowReviewDefaultRate) || math.IsInf(cfg.ShadowReviewDefaultRate, 0) ||
			cfg.ShadowReviewDefaultRate < 0 || cfg.ShadowReviewDefaultRate > 1 ||
			cfg.ShadowReviewFailure == nil {
			return nil, errors.New("invalid shadow review configuration")
		}
	} else if cfg.ShadowReviewConfigurationDigest != "" ||
		cfg.ShadowReviewDefaultRate != 0 || cfg.ShadowReviewFailure != nil {
		return nil, errors.New("partial shadow review configuration")
	}
	if cfg.NewBoundRoom != nil && (cfg.ProveVerificationAbsent == nil || cfg.ProveVerificationContainersAbsent == nil) {
		return nil, errors.New("bound verification rooms need an absence proof")
	}
	if strings.TrimSpace(cfg.WorkDir) == "" {
		return nil, errors.New("empty work directory")
	}
	workDir, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("resolve work directory: %w", err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, fmt.Errorf("create work directory: %w", err)
	}
	if strings.TrimSpace(cfg.VerifyScratchDir) == "" {
		return nil, errors.New("empty verification scratch directory")
	}
	verifyScratchDir, err := filepath.Abs(cfg.VerifyScratchDir)
	if err != nil {
		return nil, fmt.Errorf("resolve verification scratch directory: %w", err)
	}
	unremovedScratch, err := verify.PrepareScratchParent(verifyScratchDir)
	if err != nil {
		return nil, err
	}
	if cfg.RebuildProjectImage != nil {
		if cfg.RebuildProjectImage.Builder == nil {
			return nil, errors.New("project-image rebuild needs a builder")
		}
		if err := cfg.RebuildProjectImage.Inputs.Validate(); err != nil {
			return nil, fmt.Errorf("project-image rebuild inputs: %w", err)
		}
		if cfg.RebuildProjectImage.Timeout < 0 {
			return nil, errors.New("project-image rebuild timeout is negative")
		}
	}
	if cfg.RecipeReadTimeout < 0 {
		return nil, errors.New("negative recipe-read timeout")
	}
	if cfg.RecipeReadTimeout == 0 {
		cfg.RecipeReadTimeout = defaultProductionRecipeReadTimeout
	}
	if cfg.HoldRetryInterval < 0 {
		return nil, errors.New("negative hold-retry interval")
	}
	if cfg.HoldRetryInterval == 0 {
		cfg.HoldRetryInterval = defaultProductionHoldRetryInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &productionPublicationWorkflow{
		store: st, attention: attention, workDir: workDir,
		verifyScratchDir: verifyScratchDir, unremovedScratch: unremovedScratch,
		transport: cfg.Transport, publisher: cfg.Publisher, artifacts: cfg.Artifacts,
		operatorRecipes: mapsClone(cfg.ApprovedRecipes),
		newRoom:         cfg.NewRoom, reviewSource: cfg.ReviewSource, reviewLive: cfg.ReviewLiveTranscripts,
		reviewAdmitter:                    cfg.ReviewAdmission,
		newBoundRoom:                      cfg.NewBoundRoom,
		proveVerificationAbsent:           cfg.ProveVerificationAbsent,
		proveVerificationContainersAbsent: cfg.ProveVerificationContainersAbsent,
		rebuild:                           cfg.RebuildProjectImage,
		buildCaches:                       cfg.BuildCaches,
		imageUpkeepPending:                cfg.ImageUpkeepPending,
		openIssues:                        cfg.OpenIssues,
		remediationPromptPackage:          cfg.RemediationPromptPackageDigest,
		shadowReviewSource:                cfg.ShadowReviewSource,
		reviewRecovery:                    cfg.ReviewRecovery, reviewRecoveryPending: true,
		reviewConfigurationDigest:       cfg.ReviewConfigurationDigest,
		shadowReviewConfigurationDigest: cfg.ShadowReviewConfigurationDigest,
		shadowReviewDefaultRate:         cfg.ShadowReviewDefaultRate,
		shadowReviewFailure:             cfg.ShadowReviewFailure,
		reviewHostInstructions: ReviewHostInstructions{
			Present: cfg.ReviewHostInstructions.Present,
			Digest:  cfg.ReviewHostInstructions.Digest,
			Body:    bytes.Clone(cfg.ReviewHostInstructions.Body),
		},
		holdOnly:          cfg.HoldOnly,
		recipeReadTimeout: cfg.RecipeReadTimeout,
		holdRetryInterval: cfg.HoldRetryInterval, now: cfg.Now,
		verificationProgress:        cfg.VerificationProgress,
		holdRetryAfter:              make(map[string]time.Time),
		successorObservationPending: make(map[string]int),
		reviewRetryAfter:            make(map[domain.RunID]time.Time),
		closedPublicationRetry:      make(map[domain.RunID]closedPublicationPace),
		preparationDigest:           cmp.Or(cfg.PreparationDigest, projectimage.PreparationDigest()),
		afterVerification:           cfg.AfterVerification,
		afterPublication:            cfg.AfterPublication, afterReady: cfg.AfterReady,
		afterBlocked: cfg.AfterBlocked, afterTerminal: cfg.AfterTerminal,
		afterTaskLockRelease: cfg.AfterTaskLockRelease,
		transitionHook:       cfg.TransitionHook,
	}, nil
}

func (w *productionPublicationWorkflow) recipes(
	ctx context.Context, runID domain.RunID, checksOnly bool,
) (map[domain.Digest]bool, error) {
	if w.store == nil || w.projectAuthority == nil {
		return mapsClone(w.operatorRecipes), nil
	}
	var recipes map[domain.Digest]bool
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return fmt.Errorf("read run %s for its recipes: %w", runID, err)
		}
		project, err := w.projectAuthority(ctx, tx, run.ProjectID)
		if errors.Is(err, ErrProjectSettingsRefused) {
			return productionPublicationRetryableError(fmt.Errorf("project %q authority: %w", run.ProjectID, err))
		}
		if err != nil {
			return fmt.Errorf("project %q authority: %w", run.ProjectID, err)
		}
		adoptions, err := tx.ListImagePolicyAdoptions(ctx, project.RepositoryID)
		if err != nil {
			return fmt.Errorf("read the repository's adopted recipes: %w", err)
		}
		var defaultBranch []domain.DefaultBranchRecipe
		if checksOnly {
			defaultBranch, err = tx.ListDefaultBranchRecipes(ctx, project.RepositoryID, project.BaseRef)
			if err != nil {
				return fmt.Errorf("read the repository's default-branch recipes: %w", err)
			}
		}
		recipes = mapsClone(w.operatorRecipes)
		if project.ApprovedRecipe != "" {
			recipes[project.ApprovedRecipe] = true
		}
		for _, adoption := range adoptions {
			if adoption.RecipeDigest != nil {
				recipes[*adoption.RecipeDigest] = true
			}
		}
		for _, record := range defaultBranch {
			recipes[record.RecipeDigest] = true
		}
		return nil
	})
	return recipes, err
}

func (w *productionPublicationWorkflow) requireRecipeAuthority() error {
	if !w.holdOnly && len(w.operatorRecipes) == 0 && w.projectAuthority == nil {
		return errors.New("approved recipe set is empty")
	}
	return nil
}

func mapsClone[K comparable, V any](in map[K]V) map[K]V {
	out := make(map[K]V, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func (w *productionPublicationWorkflow) reconcile(ctx context.Context, wait bool) (productionPublicationResult, error) {
	earlier, err := w.outcomes.collect()
	if err != nil {
		return earlier, err
	}
	started, result, err := w.startPass(ctx)
	result.add(earlier)
	if !wait {
		return result, err
	}
	for _, done := range started {
		<-done
	}
	finished, finishedErr := w.outcomes.collect()
	result.add(finished)
	return result, errors.Join(err, finishedErr)
}

type pendingPublicationTask struct {
	entry     store.QueueEntry
	runID     domain.RunID
	task      productionPublicationTask
	decodeErr error
}

func (w *productionPublicationWorkflow) startPass(
	ctx context.Context,
) (started []<-chan struct{}, result productionPublicationResult, joined error) {
	w.passMu.Lock()
	defer w.passMu.Unlock()
	since := w.launchWaits.startPass(w.clock()())
	if w.reviewRecoveryPending {
		if err := w.reviewRecovery(ctx); err != nil {
			return nil, result, fmt.Errorf("recover reviews at startup: %w", err)
		}
		w.reviewRecoveryPending = false
	}
	if w.holdOnly {
		return nil, result, w.recordAttendedPublicationHolds(ctx)
	}
	feedbackTransitions, err := w.reconcileOperatorFeedback(ctx)
	result.feedbackTransitions = feedbackTransitions
	if err != nil {
		joined = errors.Join(joined, fmt.Errorf("reconcile returned operator feedback: %w", err))
	}
	busy := w.runs.Busy()
	pending, releasedWaits, concludedWaits, err := w.readPendingTasks(ctx)
	if err != nil {
		return nil, result, errors.Join(joined, err)
	}
	if err := w.retireClosureWaits(ctx, concludedWaits); err != nil {
		joined = errors.Join(joined, fmt.Errorf("retire concluded closure waits: %w", err))
	}
	w.pruneHeldTaskRetries(pending)
	pendingRuns := make(map[domain.RunID]bool, len(pending)+len(busy))
	for runID := range busy {
		pendingRuns[runID] = true
	}
	pendingUnread := false
	tasks := make([]pendingPublicationTask, 0, len(pending))
	for _, entry := range pending {
		task, err := w.decodePendingTask(ctx, entry)
		if runID, waiting := waitingReevaluationRun(entry, err); waiting {
			pendingRuns[runID] = true
			continue
		}
		if err != nil {
			pendingUnread = true
			if entry.Kind == signet.PublicationReevaluationRequestedKind {
				joined = errors.Join(joined, fmt.Errorf(
					"reevaluation intent %q cannot be reconstructed: %w: %w",
					entry.IdempotencyKey, err, domain.ErrParentKeyMismatch,
				))
				continue
			}
			runID, ok := productionRunIDFromPendingTaskKey(entry.IdempotencyKey)
			if !ok {
				joined = errors.Join(joined, fmt.Errorf(
					"task %q cannot be reconstructed: %w: %w",
					entry.IdempotencyKey, err, domain.ErrParentKeyMismatch,
				))
				continue
			}
			tasks = append(tasks, pendingPublicationTask{entry: entry, runID: runID, decodeErr: err})
			continue
		}
		pendingRuns[task.RunID] = true
		tasks = append(tasks, pendingPublicationTask{entry: entry, runID: task.RunID, task: task})
	}
	parts := keyedrun.Partition(tasks, func(p pendingPublicationTask) domain.RunID { return p.runID })
	started = w.startRuns(ctx, parts, busy, since,
		func(ctx context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			return w.advanceTask(ctx, p, releasedWaits)
		})
	proofs, err := w.reproveEndedVerificationReservations(ctx, pendingRuns, !pendingUnread)
	if err != nil {
		joined = errors.Join(joined, fmt.Errorf("re-prove ended verification reservations: %w", err))
	}
	checks, err := w.releaseEndedCordonedChecks(ctx, pendingRuns, !pendingUnread)
	if err != nil {
		joined = errors.Join(joined, fmt.Errorf("release ended cordoned checks: %w", err))
	}
	started = append(started, proofs...)
	return append(started, checks...), result, joined
}

func (w *productionPublicationWorkflow) startRuns(
	ctx context.Context,
	parts []keyedrun.Part[domain.RunID, pendingPublicationTask],
	skip map[domain.RunID]bool,
	since time.Time,
	advance func(context.Context, pendingPublicationTask) (productionPublicationResult, error),
) []<-chan struct{} {
	var started []<-chan struct{}
	for _, part := range parts {
		if skip[part.Key] {
			continue
		}
		endRunning := w.running.Begin(domain.RestartBlockerPublication, RunWork(part.Key))
		endKeep := w.launchWaits.keep(ctx, w.store, w.clock(), w.logger, since)
		done := w.runs.Go(part.Key, func() {
			defer endRunning()
			defer endKeep()
			for _, p := range part.Items {
				if ctx.Err() != nil {
					return
				}
				w.outcomes.record(advance(ctx, p))
			}
		})
		if done == nil {
			endKeep()
			endRunning()
			continue
		}
		started = append(started, done)
	}
	return started
}

func (w *productionPublicationWorkflow) holdRuns(runIDs []domain.RunID, fn func()) bool {
	runIDs = slices.Compact(slices.Sorted(slices.Values(runIDs)))
	var hold func([]domain.RunID) bool
	hold = func(rest []domain.RunID) bool {
		if len(rest) == 0 {
			fn()
			return true
		}
		held := false
		done := w.runs.Go(rest[0], func() { held = hold(rest[1:]) })
		if done == nil {
			return false
		}
		<-done
		return held
	}
	return hold(runIDs)
}

func (w *productionPublicationWorkflow) advanceTask(
	ctx context.Context, p pendingPublicationTask, releasedWaits []string,
) (result productionPublicationResult, joined error) {
	entry, task := p.entry, p.task
	if p.decodeErr != nil {
		quarantined, err := w.quarantineTaskRow(ctx, p.runID)
		if err != nil {
			return result, fmt.Errorf("task %q: %w", entry.IdempotencyKey, err)
		}
		if quarantined {
			return result, nil
		}
		return result, fmt.Errorf(
			"task %q cannot be reconstructed: %w: %w",
			entry.IdempotencyKey, p.decodeErr, domain.ErrParentKeyMismatch,
		)
	}
	if err := w.requireWorkflowOpen(ctx, task.RunID); err != nil {
		if workflowAdvancementFenced(err) {
			return result, nil
		}
		return result, err
	}
	if err := releaseProductionQuarantine(
		ctx, w.store, w.attention,
		productionTaskQuarantinePrefix, task.RunID,
	); err != nil {
		return result, fmt.Errorf("task %q: %w", entry.IdempotencyKey, err)
	}
	markerQuarantined, err := w.quarantineTaskMarkers(ctx, task)
	if err != nil {
		return result, fmt.Errorf("task %q: %w", entry.IdempotencyKey, err)
	}
	if markerQuarantined || !w.heldTaskDue(task) {
		return result, nil
	}
	lockDir := filepath.Join(w.workDir, "task-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		if obsErr := w.recordPublicationEnvironmentHold(ctx, task); obsErr != nil {
			joined = fmt.Errorf("task %q: %w", entry.IdempotencyKey, obsErr)
		}
		w.deferHeldTask(task)
		return result, joined
	}
	release, err := acquirePublicationLock(ctx, lockDir, entry.IdempotencyKey)
	if err != nil {
		if obsErr := w.recordPublicationEnvironmentHold(ctx, task); obsErr != nil {
			joined = fmt.Errorf("task %q: %w", entry.IdempotencyKey, obsErr)
		}
		w.deferHeldTask(task)
		return result, joined
	}
	if obsErr := w.clearAttendedPublicationHold(ctx, task); obsErr != nil {
		joined = errors.Join(joined, fmt.Errorf("task %q: %w", entry.IdempotencyKey, obsErr))
	}
	outcome, reconcileErr := w.reconcileTask(ctx, task)
	releaseErr := release()
	if w.afterTaskLockRelease != nil {
		releaseErr = errors.Join(releaseErr, w.afterTaskLockRelease())
	}
	if releaseErr != nil {
		w.deferHeldTask(task)
	}
	if !waitsOnImage(reconcileErr) {
		if obsErr := w.clearImageUpkeepHold(ctx, task); obsErr != nil {
			joined = errors.Join(joined, fmt.Errorf("task %q: %w", entry.IdempotencyKey, obsErr))
		}
	}
	if reconcileErr != nil {
		if workflowAdvancementFenced(reconcileErr) {
			return result, joined
		}
		if productionPublicationRetryableFailure(reconcileErr) {
			if obsErr := w.recordRetryableHold(ctx, task, reconcileErr); obsErr != nil {
				joined = errors.Join(joined, fmt.Errorf("task %q: %w", entry.IdempotencyKey, obsErr))
			}
			w.deferHeldTask(task)
			return result, joined
		}
		if slices.Contains(releasedWaits, entry.IdempotencyKey) {
			reconcileErr = errors.Join(reconcileErr, w.retireClosureWaits(ctx, []string{entry.IdempotencyKey}))
		}
		return result, errors.Join(joined, fmt.Errorf("task %q: %w", entry.IdempotencyKey, reconcileErr))
	}
	result.completed = boolCount(outcome.completed)
	result.accepted = boolCount(outcome.accepted)
	if outcome.readiness != nil {
		switch outcome.readiness.Class {
		case domain.ReadinessBlocked:
		case domain.ReadinessReadyClean:
			result.readyClean = 1
		case domain.ReadinessReadyDegraded:
			result.readyDegraded = 1
		}
	}
	result.blocked = boolCount(outcome.blocked)
	result.lastPR = outcome.prNumber
	return result, joined
}

func (r *productionPublicationResult) add(other productionPublicationResult) {
	r.feedbackTransitions += other.feedbackTransitions
	r.completed += other.completed
	r.accepted += other.accepted
	r.readyClean += other.readyClean
	r.readyDegraded += other.readyDegraded
	r.blocked += other.blocked
	if other.lastPR > 0 {
		r.lastPR = other.lastPR
	}
}

type publicationOutcomes struct {
	mu     sync.Mutex
	result productionPublicationResult
	errs   []error
}

func (o *publicationOutcomes) record(result productionPublicationResult, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.result.add(result)
	if err != nil {
		o.errs = append(o.errs, err)
	}
}

func (o *publicationOutcomes) collect() (productionPublicationResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	result, err := o.result, errors.Join(o.errs...)
	o.result, o.errs = productionPublicationResult{}, nil
	return result, err
}

func (w *productionPublicationWorkflow) readPendingTasks(
	ctx context.Context,
) (pending []store.QueueEntry, releasedWaits, concludedWaits []string, err error) {
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.ListPendingOutbox(ctx, KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		reevaluations, err := tx.ListPendingOutbox(ctx, signet.PublicationReevaluationRequestedKind)
		if err != nil {
			return err
		}
		pending = append(pending, reevaluations...)
		continuations, err := tx.ListPendingOutbox(ctx, domain.PublicationContinuationRequestedKind)
		if err != nil {
			return err
		}
		pending = append(pending, continuations...)
		released, concluded, err := releasedClosureWaitTasks(ctx, tx, pending)
		if err != nil {
			return err
		}
		for _, entry := range released {
			releasedWaits = append(releasedWaits, entry.IdempotencyKey)
		}
		concludedWaits = concluded
		pending = append(pending, released...)
		return nil
	})
	return pending, releasedWaits, concludedWaits, err
}

func (w *productionPublicationWorkflow) decodePendingTask(
	ctx context.Context, entry store.QueueEntry,
) (productionPublicationTask, error) {
	switch entry.Kind {
	case domain.PublicationContinuationRequestedKind:
		return w.reconstructPublicationContinuationTask(ctx, entry)
	case signet.PublicationReevaluationRequestedKind:
		return w.reconstructProductionReevaluationTask(ctx, entry)
	default:
		return decodeProductionPublicationTask(entry)
	}
}

func productionPublicationStateContradiction(err error) bool {
	return errors.Is(err, domain.ErrParentKeyMismatch) ||
		errors.Is(err, errProductionCrashSeam) ||
		errors.Is(err, domain.ErrImmutableTransition) ||
		errors.Is(err, domain.ErrInvalidOperatingMode) ||
		errors.Is(err, domain.ErrPathBoundaryMismatch) ||
		errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, store.ErrImmutableConflict) ||
		errors.Is(err, store.ErrStaleWrite) ||
		errors.Is(err, store.ErrProjectAuthorityMissing)
}

func productionPublicationRetryableError(err error) error {
	return errors.Join(err, errProductionRetryable)
}

func productionPublicationRetryableFailure(err error) bool {
	if productionPublicationStateContradiction(err) {
		return false
	}
	var networkError net.Error
	var pathError *os.PathError
	var gitError *publish.TransportGitError
	var sqliteError *sqlite.Error
	return errors.Is(err, errProductionRetryable) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, sql.ErrTxDone) ||
		errors.Is(err, publish.ErrGitHubAPI) ||
		errors.Is(err, publish.ErrSuccessorObservationPending) ||
		errors.Is(err, publish.ErrJanitorInactive) ||
		errors.Is(err, publish.ErrInstallationGrantUntrusted) ||
		errors.As(err, &gitError) ||
		errors.As(err, &networkError) ||
		errors.As(err, &pathError) ||
		errors.As(err, &sqliteError) ||
		errors.Is(err, os.ErrPermission)
}

func productionPublicationPermanentExternalFailure(err error) bool {
	if errors.Is(err, publish.ErrRemoteMissingBase) ||
		errors.Is(err, publish.ErrNoInstallation) ||
		errors.Is(err, publish.ErrNoAppCredentials) ||
		errors.Is(err, publish.ErrNoAppRegistration) ||
		errors.Is(err, publish.ErrPendingAppAuthority) ||
		errors.Is(err, publish.ErrAmbiguousInstallation) ||
		errors.Is(err, publish.ErrInstallationResolution) ||
		errors.Is(err, publish.ErrGrantMismatch) {
		return true
	}
	var apiError *publish.APIError
	if errors.As(err, &apiError) {
		return apiError.Status >= http.StatusBadRequest &&
			apiError.Status < http.StatusInternalServerError &&
			apiError.Status != http.StatusRequestTimeout &&
			apiError.Status != http.StatusTooManyRequests &&
			apiError.Status != http.StatusForbidden
	}
	var gitError *publish.TransportGitError
	return errors.As(err, &gitError) && gitError.Refusal == publish.RefusalAuth
}

type productionTaskOutcome struct {
	completed bool
	accepted  bool
	readiness *domain.ReadinessVerdict
	blocked   bool
	prNumber  int
}

type productionReadiness struct {
	verdict domain.ReadinessVerdict
	target  domain.EvaluationTarget
	states  []domain.CheckState
	detail  domain.ReadinessDetail
}

func (r productionReadiness) withHandoff(tipSHA, mergeSHA string) (productionReadiness, error) {
	detail, err := domain.NewReadinessDetail(r.target, r.verdict, r.states, tipSHA, mergeSHA)
	if err != nil {
		return productionReadiness{}, err
	}
	r.detail = detail
	return r, nil
}

type productionBinding struct {
	run            domain.Run
	declaration    *domain.WorkUnitDeclaration
	spec           []byte
	specLoaded     bool
	admission      domain.ExecutionAdmission
	export         domain.ExecutionExport
	resolvedPolicy domain.ResolvedPolicy
	replay         ProductionReplay
	profile        domain.AutomationTrustProfile
	image          domain.ProjectImage
	recipeBinding  *domain.RecipeBinding
	movedMode      domain.ExecutionMode
	cordonedRecipe domain.Digest
	rebuilt        *domain.ProjectImage
	remediation    *authenticatedRemediationTransition
	reentry        *reentryCycle
	evaluatedSHA   string
}

func (w *productionPublicationWorkflow) requireProjectRepository(
	ctx context.Context, tx *store.ReadTx, run domain.Run, base domain.BaseRevision,
) error {
	if w.projectAuthority == nil {
		return nil
	}
	project, err := w.projectAuthority(ctx, tx, run.ProjectID)
	if errors.Is(err, ErrProjectSettingsRefused) {
		return productionPublicationRetryableError(fmt.Errorf("project %q authority: %w", run.ProjectID, err))
	}
	if err != nil {
		return fmt.Errorf("project %q authority: %w", run.ProjectID, err)
	}
	if !project.sameRepository(base) {
		return productionPublicationRetryableError(fmt.Errorf(
			"run %s was admitted at %s#%d@%s, project %q names %s#%d@%s: %w",
			run.ID, base.Repo, base.RepositoryID, base.BaseRef,
			run.ProjectID, project.Repo, project.RepositoryID, project.BaseRef,
			domain.ErrRepositoryIdentityMismatch))
	}
	return nil
}

func (w *productionPublicationWorkflow) loadBinding(
	ctx context.Context, task productionPublicationTask,
) (productionBinding, error) {
	if task.reentersInPlace() {
		return w.loadReentryBinding(ctx, task)
	}
	var (
		binding    productionBinding
		profileErr error
	)
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		binding.run, err = tx.GetRun(ctx, task.RunID)
		if err != nil {
			return err
		}
		if err := authenticateTaskSuccessor(ctx, tx, task); err != nil {
			return err
		}
		binding.admission, err = tx.GetExecutionAdmissionRecord(ctx, task.ProducingInvocationID)
		if err != nil {
			return err
		}
		if err := w.requireProjectRepository(ctx, tx, binding.run, binding.admission.Base); err != nil {
			return err
		}
		binding.export, err = tx.GetExecutionExportRecord(ctx, task.ProducingInvocationID)
		if err != nil {
			return err
		}
		if _, remediated := remediationRoundForInvocation(
			task.RunID, task.ProducingInvocationID,
		); remediated {
			entry, err := tx.GetOutbox(ctx, string(task.ProducingInvocationID))
			if err != nil {
				return err
			}
			verified, err := authenticateRemediationInvocationTransition(
				ctx, tx, entry, task.RunID, binding.admission.StageID,
			)
			if err != nil || !entry.Dispatched() ||
				verified.request.BaseSHA != task.Replay.ObservedBaseSHA ||
				!reflect.DeepEqual(verified.publication, task.Publication) {
				return errors.Join(err, domain.ErrParentKeyMismatch)
			}
			binding.remediation = &verified
		}
		binding.resolvedPolicy, err = tx.GetResolvedPolicy(ctx, task.RunID)
		if err != nil {
			return err
		}
		declaration, declarationErr := tx.GetWorkUnitDeclarationByRun(ctx, task.RunID)
		switch {
		case declarationErr == nil:
			binding.declaration = &declaration
		case errors.Is(declarationErr, store.ErrNotFound):
		default:
			return declarationErr
		}
		if task.reevaluation != nil {
			binding.profile, err = tx.GetTrustProfile(ctx, task.reevaluation.TrustProfileDigest)
		} else if binding.admission.TrustProfileDigest == nil {
			binding.profile, err = tx.LatestTrustProfile(ctx, binding.admission.Base.Repo)
		} else {
			binding.profile, err = tx.GetTrustProfile(ctx, *binding.admission.TrustProfileDigest)
			profileErr, err = admittedProfileUnreadable(err)
		}
		if err != nil {
			return err
		}
		return bindAdmittedRecipe(ctx, tx, &binding)
	})
	if err != nil {
		return productionBinding{}, fmt.Errorf("load production publication authority: %w", err)
	}
	binding.spec, err = loadArtifactBlob(w.artifacts, binding.run.SpecDigest)
	if err != nil {
		return productionBinding{}, fmt.Errorf("load approved specification: %w", err)
	}
	binding.specLoaded = true
	binding.replay = task.Replay
	stage, stageFound := productionStageForInvocation(binding.run, task.ProducingInvocationID)
	if binding.run.ID != task.RunID || binding.run.ProjectID != task.ProjectID ||
		binding.run.SpecDigest != binding.admission.SpecDigest ||
		binding.admission.RunID != task.RunID ||
		!stageFound || binding.admission.StageID != stage.ID ||
		binding.export.AdmissionID != binding.admission.ID ||
		binding.export.InvocationID != task.ProducingInvocationID ||
		binding.export.HeadSHA != task.HeadSHA ||
		binding.replay.InvocationID != task.ProducingInvocationID ||
		binding.replay.HeadSHA != task.HeadSHA ||
		binding.replay.ObservedBaseSHA != binding.admission.Base.BaseSHA ||
		binding.replay.ManifestDigest != binding.export.ManifestDigest ||
		!sameOptionalDigest(binding.replay.EvidenceManifestDigest, binding.export.EvidenceManifestDigest) ||
		(binding.replay.CommitPlanDigest != nil) != binding.export.CommitPlanPresent ||
		!productionReplayPrecedesCompletion(binding.replay.ImportOptions.CommitDate, binding.export.RecordedAt) ||
		(profileErr == nil && ((task.reevaluation == nil && binding.admission.TrustProfileDigest != nil &&
			binding.profile.ProfileDigest != *binding.admission.TrustProfileDigest) ||
			binding.profile.Repo != binding.admission.Base.Repo ||
			binding.profile.RepositoryID != binding.admission.Base.RepositoryID)) ||
		!binding.recipeSourceIn(binding.admission.Base) {
		return productionBinding{}, fmt.Errorf("production publication binding disagrees with durable authority: %w",
			domain.ErrParentKeyMismatch)
	}
	if err := w.resolveVerificationImage(ctx, &binding, task.HeadSHA); err != nil {
		return productionBinding{}, err
	}
	if _, err := productionReplayAllowedPaths(binding); err != nil {
		return productionBinding{}, err
	}
	if profileErr != nil {
		return productionBinding{}, profileErr
	}
	if err := validateProductionReplayOptions(binding, task.Publication); err != nil {
		return productionBinding{}, err
	}
	return binding, nil
}

func bindAdmittedRecipe(ctx context.Context, tx *store.ReadTx, binding *productionBinding) error {
	if pinned := binding.admission.RecipeBinding; pinned != nil {
		recipe := *pinned
		binding.recipeBinding = &recipe
		return nil
	}
	images, err := tx.ListProjectImages(ctx, binding.admission.Base.RepositoryID)
	if err != nil {
		return err
	}
	for _, image := range images {
		if binding.admission.ImageRef != nil && image.ImageRef == *binding.admission.ImageRef {
			if binding.image.ID != "" {
				return fmt.Errorf("multiple project-image records name the admitted image: %w",
					domain.ErrParentKeyMismatch)
			}
			binding.image = image
		}
	}
	if binding.image.ID == "" {
		return fmt.Errorf("admitted image has no project-image record: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}

func (b productionBinding) recipeSourceIn(base domain.BaseRevision) bool {
	if b.recipeBinding != nil {
		return b.recipeBinding.Repository == base.Repo && b.recipeBinding.RepositoryID == base.RepositoryID
	}
	return b.image.Repository == base.Repo && b.image.RepositoryID == base.RepositoryID
}

func (b productionBinding) boundRecipe() (domain.Digest, error) {
	if b.checksOnly() {
		if b.cordonedRecipe == "" {
			return "", fmt.Errorf("cordoned verification recipe at %s is unresolved: %w",
				b.admission.Base.BaseSHA, domain.ErrParentKeyMismatch)
		}
		return b.cordonedRecipe, nil
	}
	return b.image.RecipeDigest, nil
}

func requireProjectImageServesBase(
	ctx context.Context, image domain.ProjectImage, checkoutDir, baseSHA string,
	preparation domain.Digest,
) error {
	if image.CommitSHA == baseSHA {
		return nil
	}
	inputs, err := projectimage.ObserveBaseInputs(ctx, "git", checkoutDir, baseSHA, image.InputLayout())
	if errors.Is(err, verify.ErrCommitFileUnreadable) {
		return fmt.Errorf("%w: %w (image %s)", domain.ErrProjectImageIncompatible, err, image.ImageRef)
	}
	if err != nil {
		return fmt.Errorf("observe project-image inputs at base %s: %w", baseSHA, err)
	}
	return image.AdmissibleAt(inputs, preparation)
}

func productionReplayPrecedesCompletion(commitDate, recordedAt time.Time) bool {
	return !commitDate.IsZero() && !recordedAt.IsZero() && !commitDate.After(recordedAt)
}

func productionReplayAllowedPaths(binding productionBinding) ([]string, error) {
	if binding.resolvedPolicy.RunID != binding.run.ID ||
		binding.resolvedPolicy.Digest != binding.admission.PolicyDigest {
		return nil, fmt.Errorf("production replay policy disagrees with admission: %w",
			domain.ErrParentKeyMismatch)
	}
	var allowedPaths []string
	for _, key := range binding.resolvedPolicy.Keys {
		if key.Key != "paths" {
			continue
		}
		for _, path := range strings.Split(key.Value, ",") {
			if trimmed := strings.TrimSpace(path); trimmed != "" {
				allowedPaths = append(allowedPaths, trimmed)
			}
		}
		break
	}
	if !explicitProductionPaths(allowedPaths) {
		return nil, fmt.Errorf("production replay policy has no explicit path boundary: %w",
			domain.ErrPathBoundaryMismatch)
	}
	return allowedPaths, nil
}

func validateProductionReplayOptions(
	binding productionBinding,
	publication ProductionPublication,
) error {
	allowedPaths, err := productionReplayAllowedPaths(binding)
	if err != nil {
		return err
	}
	policy, err := (importer.Policy{Allowlist: allowedPaths}).WithProtectedPaths(binding.profile)
	if err != nil {
		return err
	}
	want := importer.Options{
		BaseSHA:     binding.admission.Base.BaseSHA,
		CommitDate:  binding.replay.ImportOptions.CommitDate,
		AuthorName:  publication.CommitAuthor.Name(),
		AuthorEmail: publication.CommitAuthor.Email(),
		Policy:      policy,
	}
	if binding.replay.ImportOptions.CommitMessage != "" {
		if !binding.specLoaded {
			want.CommitMessage = binding.replay.ImportOptions.CommitMessage
		} else {
			var boundIssue *int
			if binding.declaration != nil {
				boundIssue = binding.declaration.BoundIssue
			}
			derivation := FallbackCommitMessageInput{
				Spec: binding.spec, BoundIssue: boundIssue, RunID: binding.run.ID,
				SpecDigest: binding.run.SpecDigest, Policy: policy,
			}
			want.CommitMessage = FallbackCommitMessage(derivation)
			recorded := binding.replay.ImportOptions.CommitMessage
			if FallbackCommitMessageMatches(derivation, recorded) {
				want.CommitMessage = recorded
			}
		}
	}
	if binding.replay.ImportOptions.CommitDate.IsZero() ||
		!reflect.DeepEqual(binding.replay.ImportOptions, want) {
		return fmt.Errorf("production replay import options disagree with durable policy: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}

func explicitProductionPaths(patterns []string) bool {
	if len(patterns) == 0 || importer.ValidatePathPatterns(patterns) != nil {
		return false
	}
	for _, pattern := range patterns {
		first, _, _ := strings.Cut(pattern, "/")
		if first == "" || first == "." || first == ".." ||
			strings.ContainsAny(first, `*?[\`) {
			return false
		}
	}
	return true
}

func ProductionPublicationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	task, err := decodeProductionPublicationTaskWithPublication(entry, ProductionPublication.validateRetained)
	if err != nil {
		return nil, err
	}
	if task.reentersInPlace() {
		return nil, nil
	}
	return append(productionReplayDigests(task.Replay), task.Artifacts...), nil
}

func sameOptionalDigest(a, b *domain.Digest) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func (w *productionPublicationWorkflow) runAfterVerification(label string) error {
	if w.afterVerification == nil {
		return nil
	}
	if err := w.afterVerification(); err != nil {
		return fmt.Errorf("after %s: %w", label, errors.Join(err, errProductionCrashSeam))
	}
	return nil
}

var errAdmittedTrustProfileUnreadable = fmt.Errorf(
	"admitted trust profile does not reconstruct under this build: %w", publish.ErrTrustProfileDrift)

func admittedProfileUnreadable(err error) (deferred, readErr error) {
	if errors.Is(err, store.ErrTrustProfileUnreadable) {
		return fmt.Errorf("load production publication authority: %w",
			errors.Join(errAdmittedTrustProfileUnreadable, err)), nil
	}
	return nil, err
}

func (w *productionPublicationWorkflow) endUnreadableAdmittedProfile(
	ctx context.Context, task productionPublicationTask, cause error,
) (productionTaskOutcome, error) {
	held := importer.Result{CommitSHA: task.HeadSHA}
	if task.reentersInPlace() {
		return w.stopReentryCycle(ctx, task, false, unreadableAdmittedProfileReentryReason, nil)
	}
	pending, err := w.hasPendingPublicationIntent(ctx, task.PublicationID)
	if err != nil {
		return productionTaskOutcome{}, errors.Join(cause, err)
	}
	finalized, err := w.hasFinalizedPublicationIntent(ctx, task.PublicationID)
	if err != nil {
		return productionTaskOutcome{}, errors.Join(cause, err)
	}
	if pending || finalized {
		return w.holdBlockedTask(ctx, task, held, unreadableAdmittedProfileHoldReason, domain.HoldTrustBlocked)
	}
	var run domain.Run
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err = tx.GetRun(ctx, task.RunID)
		return err
	}); err != nil {
		return productionTaskOutcome{}, errors.Join(cause, err)
	}
	facts := publishBlockFacts(domain.HoldTrustBlocked, cause)
	other, err := w.otherBlockStands(ctx, task, held, facts)
	if err != nil {
		return productionTaskOutcome{}, errors.Join(cause, err)
	}
	if other {
		return w.holdBlockedTask(ctx, task, held, unreadableAdmittedProfileHoldReason, domain.HoldTrustBlocked)
	}
	outcome, err := w.completeBlockedTask(
		ctx, task, run, false, held, nil, productionBlockTrust, productionRerunnableBlockActions, facts,
	)
	if err != nil {
		return productionTaskOutcome{}, errors.Join(cause, err)
	}
	return outcome, nil
}

func (w *productionPublicationWorkflow) otherBlockStands(
	ctx context.Context, task productionPublicationTask, held importer.Result, facts *domain.PublishBlockFacts,
) (bool, error) {
	recipes, err := w.recipes(ctx, task.RunID, false)
	if err != nil {
		return false, err
	}
	trustBlock, err := w.newBlockedItem(
		ctx, task, held, nil, productionBlockTrust, productionRerunnableBlockActions, recipes, facts, nil)
	if err != nil {
		return false, err
	}
	var current domain.AttentionItem
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		current, err = tx.GetAttentionItemRecord(ctx, task.blockedItemID())
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return recoverableBlock(current) && !compatibleTerminalItem(trustBlock, current), nil
}

const (
	unreadableAdmittedProfileHoldReason    = "Publication is durably held because the trust profile this run was admitted under no longer reads under this daemon build, and its publication was already committed. Re-approving the profile does not clear this hold; inspect the trust failure and the pull request."
	unreadableAdmittedProfileReentryReason = "Readiness re-entry stopped because the trust profile this run was admitted under no longer reads under this daemon build. Re-approve the repository's trust profile and rerun the work."
)

func (w *productionPublicationWorkflow) reconcileTask(
	ctx context.Context, task productionPublicationTask,
) (outcome productionTaskOutcome, resultErr error) {
	binding, err := w.loadBinding(ctx, task)
	unreadableProfile := errors.Is(err, errAdmittedTrustProfileUnreadable)
	if err != nil && !unreadableProfile {
		return productionTaskOutcome{}, err
	}
	if w.beginTaskWork != nil {
		workCtx, finish, err := w.beginTaskWork(ctx, task.RunID)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		parentCtx := ctx
		defer func() {
			finish()
			if resultErr != nil && workCtx.Err() != nil && parentCtx.Err() == nil {
				fenceErr := w.store.Read(parentCtx, func(tx *store.ReadTx) error {
					return requireTaskExecutionOpen(parentCtx, tx, task.RunID)
				})
				if errors.Is(fenceErr, store.ErrTaskCancellationFenced) {
					resultErr = fenceErr
				}
			}
		}()
		ctx = workCtx
	}
	if task.Successor != nil || task.continuation != nil {
		err := w.store.Read(ctx, func(tx *store.ReadTx) error {
			return tx.RequireIncompletePublication(ctx, task.RunID)
		})
		if errors.Is(err, store.ErrPublicationCompleted) {
			if task.continuation != nil {
				return w.refuseCompletedPublicationContinuation(ctx, task)
			}
			return productionTaskOutcome{}, nil
		}
		if err != nil {
			return productionTaskOutcome{}, err
		}
	}
	if unreadableProfile {
		return w.endUnreadableAdmittedProfile(ctx, task, err)
	}
	route := task.route()
	switch route {
	case productionPublicationRouteReentryInPlace:
		return w.reconcileReentryTask(ctx, task, binding)
	case productionPublicationRouteContinuation, productionPublicationRouteForward:
	}
	if outcome, err := w.recoverScopeConflictTask(ctx, &task, binding); err != nil {
		if errors.Is(err, domain.ErrParentKeyMismatch) || errors.Is(err, domain.ErrCardFactInconsistent) {
			w.deferHeldTask(task)
			return productionTaskOutcome{}, recordProductionQuarantine(ctx, w.store, w.attention,
				productionScopeQuarantinePrefix, task.RunID, task.ProjectID, productionQuarantineScopeConflict)
		}
		return productionTaskOutcome{}, err
	} else if outcome != nil {
		if err := releaseProductionQuarantine(ctx, w.store, w.attention, productionScopeQuarantinePrefix, task.RunID); err != nil {
			return productionTaskOutcome{}, err
		}
		return *outcome, nil
	}
	if err := releaseProductionQuarantine(ctx, w.store, w.attention, productionScopeQuarantinePrefix, task.RunID); err != nil {
		return productionTaskOutcome{}, err
	}
	scratch, err := os.MkdirTemp(w.workDir, ".production-publication-")
	if err != nil {
		return productionTaskOutcome{}, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // run-owned scratch
	checkout, checkoutDir, err := w.fetchAdmittedBase(ctx, scratch, binding.admission.Base)
	var fetchErr *publicationBaseFetchError
	if errors.As(err, &fetchErr) {
		return w.publicationTransportFailure(ctx, task, "fetch exact publication base", fetchErr.err)
	}
	if err != nil {
		return productionTaskOutcome{}, err
	}
	reviewInstructions, held, err := w.exactBaseReviewInstructions(
		ctx, task, checkout, filepath.Join(scratch, "base-instructions"),
		binding.admission.Base.BaseSHA,
	)
	if err != nil || held != nil {
		if held != nil {
			return *held, nil
		}
		return productionTaskOutcome{}, err
	}
	handoffDir := filepath.Join(scratch, "handoff")
	if err := w.materializeReplay(binding.replay, handoffDir); err != nil {
		return productionTaskOutcome{}, err
	}
	options := binding.replay.ImportOptions
	if options.BaseSHA != binding.admission.Base.BaseSHA || options.CommitDate.IsZero() {
		return productionTaskOutcome{}, fmt.Errorf("replay import options lost base or commit-date binding: %w",
			domain.ErrParentKeyMismatch)
	}
	imported, err := importer.Import(ctx, handoffDir, checkoutDir, options)
	if err != nil {
		return productionTaskOutcome{}, fmt.Errorf("reconstruct execution export: %w", err)
	}
	if imported.CommitSHA != binding.export.HeadSHA ||
		!importer.AllAdvisory(imported.Findings, binding.profile.CandidateAutomationChanges) {
		if _, remediation := remediationRoundForInvocation(
			task.RunID, task.ProducingInvocationID,
		); remediation && imported.CommitSHA == binding.export.HeadSHA {
			paths := make([]string, 0, len(imported.Findings))
			allPathRejections := len(imported.Findings) > 0
			for _, finding := range imported.Findings {
				if finding.Kind != importer.FindingAllowlistViolation || finding.Path == "" {
					allPathRejections = false
					break
				}
				paths = append(paths, finding.Path)
			}
			if allPathRejections {
				return w.completeRemediationImportDissent(ctx, task, binding, paths)
			}
		}
		return productionTaskOutcome{}, fmt.Errorf("reconstructed execution export produced head %q with %d findings, want clean %q: %w",
			imported.CommitSHA, len(imported.Findings), binding.export.HeadSHA, domain.ErrParentKeyMismatch)
	}
	switch route {
	case productionPublicationRouteReentryInPlace:
		return productionTaskOutcome{}, fmt.Errorf("publication route %q reached publication continuation", route)
	case productionPublicationRouteContinuation:
		return w.startPublicationContinuation(ctx, task, checkoutDir)
	case productionPublicationRouteForward:
	}
	resolved, err := w.resolveCordonedCycleRecipe(ctx, binding, checkoutDir)
	if err != nil {
		var unreadable *unreadableDefaultBranchRecipeError
		if errors.As(err, &unreadable) {
			return w.completeBlockedTask(
				ctx, task, binding.run, binding.checksOnly(), imported, nil,
				domain.PublicationBlockDefaultBranchRecipeUnreadable(unreadable.commit),
				productionRerunnableBlockActions,
				publishBlockTrustRule(domain.TrustRuleVerificationFailed),
			)
		}
		return productionTaskOutcome{}, err
	}
	binding = resolved
	if binding.remediation != nil {
		sourceTree, err := w.loadRemediationSourceTree(ctx, task, binding, checkoutDir)
		if err != nil {
			if errors.Is(err, errRemediationSourceIdentity) {
				return w.completeRemediationSourceIdentityDissent(ctx, task, binding, imported)
			}
			return productionTaskOutcome{}, err
		}
		if imported.TreeSHA == sourceTree {
			return w.completeRemediationNoop(ctx, task, binding, imported, sourceTree)
		}
	}

	progress, checkpoint, err := w.readPublicationProgress(ctx, task, binding, imported)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	blocked, err := w.recoverDefinitiveBlockedTask(
		ctx, task, binding, imported, checkpoint, progress,
	)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if blocked != nil {
		return *blocked, nil
	}
	adoptedProfile, err := w.adoptedReviewProfileDigest(ctx, binding)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	switch progress {
	case productionPublicationProgressUnverified, productionPublicationProgressVerified:
	case productionPublicationProgressIntentFinalized, productionPublicationProgressReady:
		readiness, _, err := w.assertReviewedCandidate(
			ctx, task, binding, checkpoint, reviewInstructions,
		)
		if err != nil {
			if errors.Is(err, errShadowReviewStopped) {
				return productionTaskOutcome{}, fmt.Errorf(
					"shadow review stopped after publication state existed: %w",
					domain.ErrParentKeyMismatch,
				)
			}
			if errors.Is(err, errShadowReviewBlocksReady) {
				return productionTaskOutcome{}, nil
			}
			if errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
				return w.holdReviewConfigurationMismatch(ctx, task, checkpoint.Imported, err)
			}
			if errors.Is(err, domain.ErrParentKeyMismatch) {
				return w.holdBlockedTask(
					ctx, task, checkpoint.Imported,
					"Publication is durably held because this published run lacks a clean, candidate-bound review record under the current trust-approved reviewer configuration. Restore the approved reviewer configuration or disposition the run manually.",
					domain.HoldTrustBlocked,
				)
			}
			return productionTaskOutcome{}, err
		}
		readiness, handoff, err := w.withPublishedHandoff(ctx, task, binding, readiness)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		report, err := loadVerificationReport(w.artifacts, checkpoint.Artifacts, task.verificationInvocationID())
		if err != nil {
			return productionTaskOutcome{}, productionPublicationRetryableError(err)
		}
		candidate, heldCandidate, err := w.composePublicationCandidate(
			ctx, task, binding, checkpoint, adoptedProfile, report, reviewInstructions, &handoff,
		)
		if err != nil || heldCandidate != nil {
			return derefOutcome(heldCandidate), err
		}
		if progress == productionPublicationProgressReady {
			published, err := w.loadReadyPublicationOutcome(
				ctx, task, binding, checkpoint, candidate, readiness,
			)
			if err != nil {
				if held, handled, holdErr := w.holdPublicationRepairRefusal(
					ctx, task, checkpoint.Imported, err,
				); handled {
					return held, holdErr
				}
				return productionTaskOutcome{}, err
			}
			return w.completePublishedTask(ctx, task, binding, checkpoint, published, reviewInstructions)
		}
		published, outcomeFound, err := w.loadPublicationOutcome(
			ctx, task, binding.checksOnly(), candidate, w.outcomeConverger(task, binding.checksOnly()),
		)
		if err != nil {
			if isDurablePublicationConflict(err) {
				return w.holdBlockedTask(
					ctx, task, imported,
					durablePublicationConflictReason(err),
					domain.HoldExternalConflict,
				)
			}
			if productionPublicationPermanentExternalFailure(err) {
				return w.holdBlockedTask(ctx, task, imported, productionBlockExternal, domain.HoldExternalConflict)
			}
			if held, handled, holdErr := w.holdPublicationRepairRefusal(
				ctx, task, checkpoint.Imported, err,
			); handled {
				return held, holdErr
			}
			return productionTaskOutcome{}, err
		}
		if outcomeFound {
			return w.completePublishedTask(ctx, task, binding, checkpoint, published, reviewInstructions)
		}
	}
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return productionTaskOutcome{}, err
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if !recipes[recipe] {
		pendingIntent, err := w.hasPendingPublicationIntent(ctx, task.PublicationID)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if progress.hasCheckpoint() || pendingIntent {
			return w.holdBlockedTask(
				ctx, task, imported,
				"Publication is durably held because current trust no longer approves the admitted project-image recipe. Restore that approval to recover the committed publication intent.",
				domain.HoldRecipeRevoked,
			)
		}
		return w.completeBlockedTask(
			ctx, task, binding.run, binding.checksOnly(), imported, nil,
			productionBlockRecipeRevoked, productionRerunnableBlockActions,
			publishBlockTrustRule(domain.TrustRuleRecipeUnapproved),
		)
	}
	switch progress {
	case productionPublicationProgressUnverified:
		checkpoint, err = w.verifyAndCheckpoint(ctx, task, binding, imported, checkoutDir)
		if verificationMemoryLimit(err) {
			if err := w.recordVerificationStopped(ctx, task); err != nil {
				return productionTaskOutcome{}, err
			}
			return w.completeBlockedTask(
				ctx, task, binding.run, binding.checksOnly(), imported, nil,
				productionBlockMemoryLimit, productionRerunnableBlockActions,
				publishBlockHoldReason(domain.HoldVerificationMemoryLimit),
			)
		}
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if err := w.runAfterVerification("production verification"); err != nil {
			return productionTaskOutcome{}, err
		}
	case productionPublicationProgressVerified, productionPublicationProgressIntentFinalized:
	case productionPublicationProgressReady:
		return productionTaskOutcome{}, fmt.Errorf("publication progress %q reached verification", progress)
	}
	if !checkpoint.Authorization.AuthorizesPublication {
		artifacts, err := w.withBaseComparison(ctx, task.verificationCheckpointKey(), task,
			checkpoint.Authorization.BaseSHA, checkpoint.Artifacts)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		return w.completeBlockedTask(
			ctx, task, binding.run, binding.checksOnly(), checkpoint.Imported, artifacts,
			productionBlockVerification, productionRerunnableBlockActions,
			publishBlockTrustRule(domain.TrustRuleVerificationFailed),
		)
	}

	reviewState, err := w.reconcileReviewGate(
		ctx, task, binding, checkpoint, checkout, reviewInstructions,
	)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	switch reviewState {
	case productionReviewPending:
		return productionTaskOutcome{}, nil
	case productionReviewEscalated:
		return w.completeReviewEscalationTask(ctx, task, binding)
	case productionReviewPassed:
	case productionReviewContinue:
		return productionTaskOutcome{}, fmt.Errorf(
			"review continuation escaped the review gate: %w", domain.ErrParentKeyMismatch)
	}
	_, persistReadiness, err := w.assertReviewedCandidate(ctx, task, binding, checkpoint, reviewInstructions)
	if err != nil {
		if errors.Is(err, errShadowReviewStopped) {
			return w.completeBlockedTask(
				ctx, task, binding.run, binding.checksOnly(), checkpoint.Imported, checkpoint.Artifacts,
				productionBlockTrust, productionShadowStopBlockActions, nil,
			)
		}
		if errors.Is(err, errShadowReviewBlocksReady) {
			return productionTaskOutcome{}, nil
		}
		if errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
			return w.holdReviewConfigurationMismatch(ctx, task, checkpoint.Imported, err)
		}
		if errors.Is(err, domain.ErrParentKeyMismatch) {
			return w.holdBlockedTask(
				ctx, task, checkpoint.Imported,
				"Publication is durably held because the complete current verification requirement set is not ready under its exact policy, base, and registry bindings.",
				domain.HoldTrustBlocked,
			)
		}
		return productionTaskOutcome{}, err
	}
	if err := persistReadiness(ctx); err != nil {
		return productionTaskOutcome{}, err
	}
	handoff, heldHandoff, err := w.reconcileHandoff(ctx, task, binding, checkout, checkoutDir, checkpoint)
	if err != nil || heldHandoff != nil {
		return derefOutcome(heldHandoff), err
	}
	adoptedProfile, adoptedErr := w.adoptedReviewProfileDigest(ctx, binding)
	if adoptedErr != nil {
		return productionTaskOutcome{}, adoptedErr
	}
	report, err := loadVerificationReport(w.artifacts, checkpoint.Artifacts, task.verificationInvocationID())
	if err != nil {
		return productionTaskOutcome{}, productionPublicationRetryableError(err)
	}
	if err := w.reconcilePublicationAuthoring(
		ctx, task, binding, checkpoint, reviewInstructions, checkoutDir, report,
	); err != nil {
		return productionTaskOutcome{}, productionPublicationRetryableError(err)
	}
	if err := w.reconcilePublicationClosure(
		ctx, task, binding, handoff.TipSHA, checkpoint, reviewInstructions, checkoutDir, report,
	); err != nil {
		return productionTaskOutcome{}, productionPublicationRetryableError(err)
	}
	candidate, heldCandidate, err := w.composePublicationCandidate(
		ctx, task, binding, checkpoint, adoptedProfile, report, reviewInstructions, &handoff,
	)
	if err != nil || heldCandidate != nil {
		return derefOutcome(heldCandidate), err
	}
	if published, found, err := w.loadPublicationOutcome(
		ctx, task, binding.checksOnly(), candidate, w.outcomeConverger(task, binding.checksOnly()),
	); err != nil {
		if isDurablePublicationConflict(err) {
			return w.holdBlockedTask(
				ctx, task, checkpoint.Imported,
				durablePublicationConflictReason(err),
				domain.HoldExternalConflict,
			)
		}
		if productionPublicationPermanentExternalFailure(err) {
			return w.holdBlockedTask(ctx, task, checkpoint.Imported, productionBlockExternal, domain.HoldExternalConflict)
		}
		if held, handled, holdErr := w.holdPublicationRepairRefusal(
			ctx, task, checkpoint.Imported, err,
		); handled {
			return held, holdErr
		}
		return productionTaskOutcome{}, err
	} else if found {
		return w.completePublishedTask(ctx, task, binding, checkpoint, published, reviewInstructions)
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionPublicationEffect, DurableTransitionBefore); err != nil {
		return productionTaskOutcome{}, err
	}
	published, err := w.publishCandidate(ctx, task, binding.checksOnly(), candidate, checkout)
	if err == nil || !productionPublicationRetryableFailure(err) {
		w.endLaggingSuccessorObservation(task)
	}
	if err != nil {
		if errors.Is(err, publish.ErrSuccessorObservationPending) {
			return w.holdLaggingSuccessorObservation(ctx, task, checkpoint.Imported, err)
		}
		if isDurablePublicationConflict(err) {
			return w.holdBlockedTask(
				ctx, task, checkpoint.Imported,
				durablePublicationConflictReason(err),
				domain.HoldExternalConflict,
			)
		}
		if productionPublicationPermanentExternalFailure(err) {
			return w.holdBlockedTask(ctx, task, checkpoint.Imported, productionBlockExternal, domain.HoldExternalConflict)
		}
		if isDefinitiveTrustRefusal(err) {
			pendingIntent, pendingErr := w.hasPendingPublicationIntent(ctx, task.PublicationID)
			if pendingErr != nil {
				return productionTaskOutcome{}, errors.Join(err, pendingErr)
			}
			if pendingIntent {
				return w.holdBlockedTask(
					ctx, task, checkpoint.Imported,
					"Publication is durably held because current trust definitively refused the committed publication intent. Repair the trust failure to resume recovery.",
					domain.HoldTrustBlocked,
				)
			}
			reason := productionBlockTrust
			if errors.Is(err, publish.ErrHandoffCheckUnsatisfied) {
				reason = productionBlockBaseAdvanced
			}
			outcome, blockErr := w.completeBlockedTask(
				ctx, task, binding.run, binding.checksOnly(), checkpoint.Imported, checkpoint.Artifacts,
				reason, productionRerunnableBlockActions,
				publishBlockFacts(domain.HoldTrustBlocked, err),
			)
			if blockErr != nil {
				return productionTaskOutcome{}, errors.Join(err, blockErr)
			}
			return outcome, nil
		}
		if productionPublicationRetryableFailure(err) {
			return productionTaskOutcome{}, err
		}
		return productionTaskOutcome{}, fmt.Errorf("publish execution candidate: %w", err)
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionPublicationEffect, DurableTransitionAfter); err != nil {
		return productionTaskOutcome{}, err
	}
	if w.afterPublication != nil {
		if err := w.afterPublication(); err != nil {
			return productionTaskOutcome{}, fmt.Errorf("after production publication: %w",
				errors.Join(err, errProductionCrashSeam))
		}
	}
	return w.completePublishedTask(ctx, task, binding, checkpoint, published, reviewInstructions)
}

func (w *productionPublicationWorkflow) exactBaseReviewInstructions(
	ctx context.Context,
	task productionPublicationTask,
	checkout PublicationCheckout,
	dir, baseSHA string,
) (exec.ReviewInstructionBinding, *productionTaskOutcome, error) {
	if w.holdOnly {
		return exec.ReviewInstructionBinding{}, nil, nil
	}
	hold := func(reason string) (exec.ReviewInstructionBinding, *productionTaskOutcome, error) {
		outcome, err := w.holdBlockedTask(
			ctx, task, importer.Result{CommitSHA: task.HeadSHA}, reason, domain.HoldTrustBlocked)
		if err != nil {
			return exec.ReviewInstructionBinding{}, nil, err
		}
		return exec.ReviewInstructionBinding{}, &outcome, nil
	}
	if err := w.transport.RetainWorktree(ctx, checkout, dir, baseSHA); err != nil {
		if errors.Is(err, publish.ErrMaterializationRefused) {
			return hold("Publication is durably held because the trusted base cannot be materialized for review instructions. Resolve the repository materialization problem before retrying.")
		}
		return exec.ReviewInstructionBinding{}, nil, fmt.Errorf(
			"materialize exact-base review instructions: %w", err)
	}
	instructions, err := w.composeReviewInstructions(dir)
	if err != nil {
		if errors.Is(err, errReviewInstructionsRefused) {
			return hold("Publication is durably held because the trusted review instructions cannot be composed within the approved delivery limits. Resolve the instruction configuration problem before retrying.")
		}
		return exec.ReviewInstructionBinding{}, nil, fmt.Errorf(
			"compose exact-base review instructions: %w", err)
	}
	return instructions, nil, nil
}

func productionReadinessResolutions(binding productionBinding, generation uint64) ([]domain.RequirementResolution, error) {
	setDigest, err := domain.ProductionRequirementSetDigest(generation)
	if err != nil {
		return nil, err
	}
	definitions := domain.ProductionRequirementDefinitions()
	resolutions := make([]domain.RequirementResolution, 0, len(definitions))
	for _, definition := range definitions {
		resolution, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{
			RequirementKey: definition.Key, CheckClass: definition.Class,
			Kind: definition.Kind, Applicable: definition.Applicable,
			BaseDependent:           definition.BaseDependent,
			RequirementSetDigest:    setDigest,
			FloorRegistryGeneration: generation,
			ResolvedPolicyDigest:    binding.resolvedPolicy.Digest,
		})
		if err != nil {
			return nil, err
		}
		resolutions = append(resolutions, resolution)
	}
	return resolutions, nil
}

func (w *productionPublicationWorkflow) currentReadinessVerdict(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	reviewRecord domain.ReviewRecord,
) (productionReadiness, func(context.Context) error, error) {
	resolutions, err := productionReadinessResolutions(
		binding, w.store.VerificationFloorRegistryGeneration(),
	)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	resolved := make(map[domain.RequirementKey]struct{}, len(resolutions))
	for _, resolution := range resolutions {
		resolved[resolution.RequirementKey] = struct{}{}
	}
	for _, definition := range domain.ProductionRequirementDefinitions() {
		if _, ok := resolved[definition.Key]; !ok {
			return productionReadiness{}, nil, fmt.Errorf(
				"production readiness resolution set omits requirement %q: %w",
				definition.Key, domain.ErrParentKeyMismatch)
		}
	}
	base := binding.admission.Base
	newProof := func(resolution domain.RequirementResolution, recipe domain.Digest) (domain.CheckProof, error) {
		if binding.evaluatedSHA == "" {
			return domain.NewCheckProof(resolution, task.HeadSHA, &base, recipe)
		}
		return domain.NewProspectiveMergeCheckProof(resolution, domain.ProspectiveMergeIdentity{
			BaseSHA: base.BaseSHA, HeadSHA: task.HeadSHA, MergeSHA: binding.evaluatedSHA,
		}, base, recipe)
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return productionReadiness{}, nil, err
	}
	verificationProof, err := newProof(resolutions[0], recipe)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	verificationState, err := domain.NewPassedCheckState(resolutions[0], verificationProof)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	reviewRecipeDigest, err := digestJSON(struct {
		Configuration domain.Digest `json:"configuration"`
		Instructions  domain.Digest `json:"instructions"`
	}{reviewRecord.ConfigurationDigest, reviewInstructions.ResultDigest})
	if err != nil {
		return productionReadiness{}, nil, err
	}
	reviewProof, err := newProof(resolutions[1], reviewRecipeDigest)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	reviewState, err := domain.NewPassedCheckState(resolutions[1], reviewProof)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	states := []domain.CheckState{verificationState, reviewState}
	target := domain.EvaluationTarget{
		CandidateHead: task.HeadSHA, Base: &base, MergeSHA: binding.evaluatedSHA,
	}
	verdict, err := domain.EvaluateReadiness(target, resolutions, states, nil)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	if checkpoint.Authorization.VerificationOutcome != domain.VerificationPassed ||
		verdict.Class == domain.ReadinessBlocked {
		return productionReadiness{}, nil, fmt.Errorf("current verification set is blocked: %w", domain.ErrParentKeyMismatch)
	}
	persist := func(ctx context.Context) error {
		return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			for _, resolution := range resolutions {
				if err := tx.RecordRequirementResolution(ctx, resolution); err != nil {
					return err
				}
			}
			if err := tx.RecordCheckProof(ctx, verificationProof); err != nil {
				return err
			}
			tx.AuthorizeIndependentReviewRecipe(reviewRecipeDigest)
			return tx.RecordCheckProof(ctx, reviewProof)
		})
	}
	return productionReadiness{verdict: verdict, target: target, states: states}, persist, nil
}

func (w *productionPublicationWorkflow) assertReviewedCandidate(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
) (productionReadiness, func(context.Context) error, error) {
	if err := w.shadowReviewBlocksReady(ctx, task, binding); err != nil {
		return productionReadiness{}, nil, err
	}
	record, failure, err := w.latestReviewState(ctx, task.RunID)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	approved, err := w.reviewConfigurationApproved(ctx, binding)
	if err != nil {
		return productionReadiness{}, nil, err
	}
	if !approved {
		return productionReadiness{}, nil, reviewConfigurationUnapprovedError(
			binding.profile.Review.ConfigDigest, w.reviewConfigurationDigest,
		)
	}
	if record != nil && record.ConfigurationDigest != w.reviewConfigurationDigest {
		return productionReadiness{}, nil, fmt.Errorf(
			"clean review record configuration is %s: %w",
			record.ConfigurationDigest,
			reviewConfigurationUnapprovedError(
				record.ConfigurationDigest, w.reviewConfigurationDigest,
			),
		)
	}
	roundComplete := false
	if record != nil {
		roundComplete, err = w.reviewRoundDispositionComplete(ctx, task, *record)
		if err != nil {
			return productionReadiness{}, nil, err
		}
	}
	if binding.profile.Review.Mode != domain.ReviewFreesideInvoked ||
		record == nil ||
		!roundComplete ||
		record.InstructionDigest != reviewInstructions.ResultDigest ||
		record.BaseSHA != binding.admission.Base.BaseSHA ||
		record.HeadSHA != task.HeadSHA ||
		(failure != nil && failure.Round >= record.Round) {
		return productionReadiness{}, nil, fmt.Errorf(
			"published candidate lacks a clean, candidate-bound review record under the current trust-approved reviewer configuration: %w",
			domain.ErrParentKeyMismatch,
		)
	}
	return w.currentReadinessVerdict(ctx, task, binding, checkpoint, reviewInstructions, *record)
}

func (w *productionPublicationWorkflow) completePublishedTask(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	published publish.Result,
	reviewInstructions exec.ReviewInstructionBinding,
) (productionTaskOutcome, error) {
	if err := w.requireWorkflowOpen(ctx, task.RunID); err != nil {
		return productionTaskOutcome{}, err
	}
	readiness, persistReadiness, err := w.assertReviewedCandidate(ctx, task, binding, checkpoint, reviewInstructions)
	if err != nil {
		if errors.Is(err, errShadowReviewStopped) {
			return productionTaskOutcome{}, fmt.Errorf(
				"shadow review stopped after publication completed: %w",
				domain.ErrParentKeyMismatch,
			)
		}
		if errors.Is(err, errShadowReviewBlocksReady) {
			return productionTaskOutcome{}, nil
		}
		if errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
			return w.holdReviewConfigurationMismatch(ctx, task, checkpoint.Imported, err)
		}
		if errors.Is(err, domain.ErrParentKeyMismatch) {
			return w.holdBlockedTask(
				ctx, task, checkpoint.Imported,
				"Publication is durably held because this published run lacks a clean, candidate-bound review record under the current trust-approved reviewer configuration. Restore the approved reviewer configuration or disposition the run manually.",
				domain.HoldTrustBlocked,
			)
		}
		return productionTaskOutcome{}, err
	}
	readiness, _, err = w.withPublishedHandoff(ctx, task, binding, readiness)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	yieldHistory, err := w.reviewYieldHistory(ctx, task.RunID)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	readyExists, err := w.hasCompatibleReadyItem(
		ctx, task, binding, checkpoint, published, readiness, yieldHistory,
	)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if !readyExists {
		recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
		if err != nil {
			return productionTaskOutcome{}, err
		}
		recipe, err := binding.boundRecipe()
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if !recipes[recipe] {
			return w.holdBlockedTask(
				ctx, task, checkpoint.Imported,
				"Publication is durably held because current trust no longer approves the verification recipe that authorized the candidate. Restore that approval before creating readiness.",
				domain.HoldRecipeRevoked,
			)
		}
		if err := persistReadiness(ctx); err != nil {
			return productionTaskOutcome{}, err
		}
		ready, err := w.readyItem(ctx, task, binding.checksOnly(), checkpoint, published, readiness, yieldHistory)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if err := runDurableTransitionHook(w.transitionHook,
			DurableTransitionReadyItem, DurableTransitionBefore); err != nil {
			return productionTaskOutcome{}, err
		}
		if err := w.attention.PutItem(ctx, ready); err != nil {
			return productionTaskOutcome{}, err
		}
		if err := runDurableTransitionHook(w.transitionHook,
			DurableTransitionReadyItem, DurableTransitionAfter); err != nil {
			return productionTaskOutcome{}, err
		}
	}
	if err := w.recordReadyItemPRBinding(ctx, task, binding, published); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.recordWorkUnitPRBinding(ctx, task, binding.admission.Base, published.PRNumber); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.armReadyItemWatches(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.appendPublicationMilestone(ctx, task, domain.MilestonePublicationReady, nil); err != nil {
		return productionTaskOutcome{}, err
	}
	if w.afterReady != nil {
		if err := w.afterReady(); err != nil {
			return productionTaskOutcome{}, fmt.Errorf("after production ready item: %w",
				errors.Join(err, errProductionCrashSeam))
		}
	}
	readyID := task.readyItemID()
	if err := w.supersedeBlockedHold(ctx, task, blockedHoldReadyReason, &readyID); err != nil {
		return productionTaskOutcome{}, err
	}
	accepted, err := w.recordCompletedTerminalAtBoundary(
		ctx, binding.run, task, signet.PublicationReevaluationPublished)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if w.afterTerminal != nil {
		if err := w.afterTerminal(); err != nil {
			return productionTaskOutcome{}, fmt.Errorf("after production terminal: %w",
				errors.Join(err, errProductionCrashSeam))
		}
	}
	if err := w.finishPublishedTask(ctx, task, binding); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{
		completed: true, accepted: accepted, readiness: &readiness.verdict, prNumber: published.PRNumber,
	}, nil
}

func (w *productionPublicationWorkflow) holdReviewConfigurationMismatch(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
	err error,
) (productionTaskOutcome, error) {
	return w.holdBlockedTask(
		ctx, task, imported,
		fmt.Sprintf(
			"Publication is durably held because the reviewer configuration lacks approval under the current trust-approved reviewer configuration: %v. Restore the approved reviewer configuration or disposition the run manually.",
			err,
		),
		domain.HoldTrustBlocked,
	)
}

func (w *productionPublicationWorkflow) holdDispositionHistoryMismatch(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
) (productionTaskOutcome, error) {
	return w.holdBlockedTask(
		ctx, task, imported,
		"Publication is durably held because its disposition history no longer matches the current review and readiness authority.",
		domain.HoldTrustBlocked,
	)
}

func (w *productionPublicationWorkflow) hasCompatibleReadyItem(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	published publish.Result,
	readiness productionReadiness,
	yieldHistory domain.ReviewYieldHistory,
) (bool, error) {
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return false, err
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return false, err
	}
	approved := recipes[recipe]
	historicalRecipes := recipes
	historicalRecipes[recipe] = true
	expectedReady, err := w.readyItemWithRecipes(
		ctx, task, checkpoint, published, readiness, yieldHistory, historicalRecipes,
	)
	if err != nil {
		return false, err
	}
	var expectedRedacted domain.AttentionItem
	if !approved {
		redactedCheckpoint := checkpoint
		redactedCheckpoint.Artifacts = nil
		expectedRedacted, err = w.readyItemWithRecipes(
			ctx, task, redactedCheckpoint, published, readiness, yieldHistory, historicalRecipes,
		)
		if err != nil {
			return false, err
		}
	}
	var current domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		current, err = tx.GetAttentionItemRecord(ctx, expectedReady.ID)
		return err
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if compatibleTerminalItem(expectedReady, current) ||
		(expectedRedacted.ID != "" && compatibleTerminalItem(expectedRedacted, current)) {
		return true, nil
	}
	return false, fmt.Errorf("ready item %q disagrees with finalized publication: %w",
		expectedReady.ID, domain.ErrParentKeyMismatch)
}

func heldCardWaits(current, item domain.AttentionItem) (bool, error) {
	if current.ProjectID == item.ProjectID && current.Subject.Type == item.Subject.Type &&
		current.Subject.ID == item.Subject.ID && current.Subject.RunID != nil &&
		item.Subject.RunID != nil && *current.Subject.RunID == *item.Subject.RunID &&
		current.Type == item.Type && current.PRHeadSHA == item.PRHeadSHA {
		if recoverableBlock(current) {
			return true, nil
		}
		if current.Status == domain.StatusOpen {
			return false, nil
		}
	}
	return false, fmt.Errorf("production publication hold %q disagrees with task: %w",
		item.ID, domain.ErrParentKeyMismatch)
}

func (w *productionPublicationWorkflow) holdBlockedTask(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
	reason string,
	cause domain.RunHoldReason,
) (productionTaskOutcome, error) {
	var current domain.AttentionItem
	currentErr := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		current, err = tx.GetAttentionItemRecord(ctx, task.blockedItemID())
		return err
	})
	if currentErr != nil && !errors.Is(currentErr, store.ErrNotFound) {
		return productionTaskOutcome{}, currentErr
	}
	currentFound := currentErr == nil
	pull, err := w.heldPullRequest(ctx, task, current, currentFound, cause)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordRunHold(ctx, tx, task.RunID, task.PublicationID, cause, holdDetail{}, w.now().UTC())
	}); err != nil {
		return productionTaskOutcome{}, err
	}
	item, err := w.blockedHoldItem(ctx, task, imported, reason, cause, pull)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	outcome := productionTaskOutcome{blocked: !currentFound}
	if currentFound {
		waits, err := heldCardWaits(current, item)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if waits {
			w.deferHeldTask(task)
			return productionTaskOutcome{}, nil
		}
		unchanged := current.Reason == item.Reason &&
			slices.Equal(current.RequestedDecision, item.RequestedDecision) &&
			reflect.DeepEqual(current.AgentClaims, item.AgentClaims) &&
			reflect.DeepEqual(current.CommitPlanNotice, item.CommitPlanNotice) &&
			reflect.DeepEqual(current.PRReference, item.PRReference)
		if !unchanged {
			item.ItemVersion = current.ItemVersion + 1
			item.Timing = current.Timing
			item.ConversationID = current.ConversationID
			item.CreatedAt = current.CreatedAt
			item.ExpiresWhen = current.ExpiresWhen
			if err := w.attention.PutItem(ctx, item); err != nil {
				return productionTaskOutcome{}, err
			}
		}
	} else if err := w.attention.PutItem(ctx, item); err != nil {
		return productionTaskOutcome{}, err
	}
	if pull != nil {
		if err := w.recordHeldItemPRBinding(ctx, task, *pull); err != nil {
			return productionTaskOutcome{}, err
		}
		if err := w.recordWorkUnitPRBinding(ctx, task, pull.base, pull.number); err != nil {
			return productionTaskOutcome{}, err
		}
	}
	w.deferHeldTask(task)
	return outcome, nil
}

type recordedPullRequest struct {
	identity domain.Digest
	base     domain.BaseRevision
	number   int
	producer domain.InvocationID
}

func (p recordedPullRequest) reference() domain.PRReference {
	return domain.PRReference{Repo: p.base.Repo, Number: p.number}
}

func (w *productionPublicationWorkflow) heldPullRequest(
	ctx context.Context,
	task productionPublicationTask,
	current domain.AttentionItem,
	currentFound bool,
	cause domain.RunHoldReason,
) (*recordedPullRequest, error) {
	carried := currentFound && current.PRReference != nil
	if !carried && cause == domain.HoldExternalConflict {
		return nil, nil
	}
	pull, err := w.recordedPullRequest(ctx, task)
	if err != nil {
		return nil, err
	}
	if carried && (pull == nil || pull.reference() != *current.PRReference) {
		return nil, fmt.Errorf(
			"production publication hold %q carries a pull request the publication records no longer prove: %w",
			current.ID, domain.ErrParentKeyMismatch,
		)
	}
	return pull, nil
}

func (w *productionPublicationWorkflow) recordedPullRequest(
	ctx context.Context, task productionPublicationTask,
) (*recordedPullRequest, error) {
	if task.reentersInPlace() {
		return w.reentryPullRequest(ctx, task)
	}
	intentKey, err := publish.IntentKey(task.PublicationID, publish.IntentKindPublication)
	if err != nil {
		return nil, err
	}
	var found *recordedPullRequest
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, intentKey)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IdempotencyKey != intentKey {
			return fmt.Errorf("production publication intent read back the wrong key: %w",
				domain.ErrParentKeyMismatch)
		}
		if entry.Kind != publish.IntentKindPublication || !entry.Dispatched() {
			return nil
		}
		intent, err := publish.DecodeStoredIntent(entry)
		if err != nil {
			return fmt.Errorf("decode durable production publication intent: %w",
				errors.Join(err, domain.ErrParentKeyMismatch))
		}
		if intent.InvocationID != task.PublicationID || intent.SourceHeadSHA != task.HeadSHA ||
			intent.ProducingInvocationID != task.ProducingInvocationID ||
			intent.ReservationRunID != task.RunID {
			return fmt.Errorf("production publication intent disagrees with task: %w",
				domain.ErrParentKeyMismatch)
		}
		outcomeKey := publicationrecord.OutcomeKey(intent.Identity)
		outcomeEntry, err := tx.GetInbox(ctx, outcomeKey)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if outcomeEntry.IdempotencyKey != outcomeKey || outcomeEntry.Kind != publish.IntentKindOutcome {
			return fmt.Errorf("production publication outcome %q has kind %q: %w",
				outcomeKey, outcomeEntry.Kind, domain.ErrParentKeyMismatch)
		}
		outcome, err := publish.DecodeOutcome(outcomeEntry.Payload)
		if err != nil {
			return fmt.Errorf("decode durable production publication outcome: %w",
				errors.Join(err, domain.ErrParentKeyMismatch))
		}
		if outcome.Identity != intent.Identity || outcome.Repo != intent.Repo ||
			outcome.BaseRef != intent.BaseRef || outcome.HeadSHA != task.HeadSHA ||
			outcome.Branch != publicationrecord.ExpectedBranch(intent) ||
			!reflect.DeepEqual(outcome.Successor, intent.Successor) {
			return fmt.Errorf("production publication outcome disagrees with its intent: %w",
				domain.ErrParentKeyMismatch)
		}
		admission, err := tx.GetExecutionAdmissionRecord(ctx, task.ProducingInvocationID)
		if err != nil {
			return fmt.Errorf("production publication producing admission: %w", err)
		}
		if admission.RunID != task.RunID || admission.Base.Repo != intent.Repo ||
			admission.Base.BaseRef != intent.BaseRef {
			return fmt.Errorf("production publication intent disagrees with its admission: %w",
				domain.ErrParentKeyMismatch)
		}
		found = &recordedPullRequest{
			identity: intent.Identity, base: admission.Base, number: outcome.PRNumber,
			producer: task.ProducingInvocationID,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

func (w *productionPublicationWorkflow) appendPublicationMilestone(
	ctx context.Context, task productionPublicationTask,
	kind domain.RunMilestoneKind, cause *domain.RunHoldReason,
) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		invocation := task.PublicationID
		if kind == domain.MilestonePublicationBlocked {
			invocation = task.blockedMilestoneInvocationID()
		}
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: task.RunID, Kind: kind,
			InvocationID: &invocation, Reason: cause,
			RecordedAt: w.now().UTC(),
		})
	})
}

func (w *productionPublicationWorkflow) recordWorkUnitPRBinding(
	ctx context.Context,
	task productionPublicationTask,
	base domain.BaseRevision,
	prNumber int,
) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, task.RunID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		record := domain.WorkUnitPRBinding{
			UnitID:       declaration.ID,
			Repo:         base.Repo,
			RepositoryID: base.RepositoryID,
			PRNumber:     prNumber,
			BaseRef:      base.BaseRef,
			HeadSHA:      task.HeadSHA,
			RecordedAt:   w.now().UTC(),
		}
		existing, err := tx.GetWorkUnitPRBinding(ctx, declaration.ID)
		switch {
		case err == nil:
			want := record
			want.RecordedAt = existing.RecordedAt
			if task.Successor != nil {
				if err := authenticateTaskSuccessor(ctx, &tx.ReadTx, task); err != nil {
					return err
				}
				want.HeadSHA = existing.HeadSHA
			}
			if want != existing {
				return fmt.Errorf("stored work-unit pr binding disagrees with the published state: %w",
					store.ErrImmutableConflict)
			}
			return nil
		case errors.Is(err, store.ErrNotFound):
			return tx.RecordWorkUnitPRBinding(ctx, record)
		default:
			return err
		}
	})
}

func (w *productionPublicationWorkflow) recordReadyItemPRBinding(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	published publish.Result,
) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		record := domain.ReadyItemPRBinding{
			ItemID:                  task.readyItemID(),
			RunID:                   task.RunID,
			ProducingInvocationID:   task.ProducingInvocationID,
			PublicationInvocationID: task.PublicationID,
			PublicationIdentity:     published.Identity.Digest(),
			Repo:                    binding.admission.Base.Repo,
			RepositoryID:            binding.admission.Base.RepositoryID,
			PRNumber:                published.PRNumber,
			BaseRef:                 binding.admission.Base.BaseRef,
			HeadSHA:                 task.HeadSHA,
			RecordedAt:              w.now().UTC(),
		}
		existing, err := tx.GetReadyItemPRBinding(ctx, record.ItemID)
		switch {
		case err == nil:
			want := record
			want.RecordedAt = existing.RecordedAt
			if want != existing {
				return fmt.Errorf("stored ready-item pr binding disagrees with the published state: %w",
					store.ErrImmutableConflict)
			}
			return nil
		case errors.Is(err, store.ErrNotFound):
			return tx.RecordReadyItemPRBinding(ctx, record)
		default:
			return err
		}
	})
}

func (w *productionPublicationWorkflow) recordHeldItemPRBinding(
	ctx context.Context,
	task productionPublicationTask,
	pull recordedPullRequest,
) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		record := domain.HeldItemPRBinding{
			ItemID:                  task.blockedItemID(),
			RunID:                   task.RunID,
			ProducingInvocationID:   pull.producer,
			PublicationInvocationID: task.PublicationID,
			PublicationIdentity:     pull.identity,
			Repo:                    pull.base.Repo,
			RepositoryID:            pull.base.RepositoryID,
			PRNumber:                pull.number,
			BaseRef:                 pull.base.BaseRef,
			HeadSHA:                 task.HeadSHA,
			RecordedAt:              w.now().UTC(),
		}
		existing, err := tx.GetHeldItemPRBinding(ctx, record.ItemID)
		switch {
		case err == nil:
			want := record
			want.RecordedAt = existing.RecordedAt
			if want != existing {
				return fmt.Errorf("stored held-item pr binding disagrees with the published state: %w",
					store.ErrImmutableConflict)
			}
			return nil
		case errors.Is(err, store.ErrNotFound):
			return tx.RecordHeldItemPRBinding(ctx, record)
		default:
			return err
		}
	})
}

func (w *productionPublicationWorkflow) holdLaggingSuccessorObservation(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
	err error,
) (productionTaskOutcome, error) {
	if w.countLaggingSuccessorObservation(task) <= successorObservationPendingTolerance {
		return productionTaskOutcome{}, err
	}
	reason := productionBlockSuccessorPRNotListed
	if errors.Is(err, publish.ErrSuccessorPRHeadLagging) {
		reason = productionBlockSuccessorHeadLagging
	}
	return w.holdBlockedTask(ctx, task, imported, reason, domain.HoldExternalConflict)
}

const blockedHoldReadyReason = "Superseded when the run became ready for final review."

func (w *productionPublicationWorkflow) supersedeBlockedHold(
	ctx context.Context,
	task productionPublicationTask,
	reason string,
	successor *domain.ItemID,
) error {
	var item domain.AttentionItem
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(ctx, task.blockedItemID())
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.ProjectID != task.ProjectID || item.Subject.Type != domain.SubjectRun ||
		item.Subject.ID != domain.SubjectID(task.RunID) || item.Subject.RunID == nil ||
		*item.Subject.RunID != task.RunID || item.Type != domain.AttentionPublishBlocked {
		return fmt.Errorf(
			"production publication hold %q disagrees with task: %w",
			item.ID, domain.ErrParentKeyMismatch,
		)
	}
	if item.Status != domain.StatusOpen {
		return nil
	}
	item.ItemVersion++
	item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, w.now().UTC(), reason, successor)
	if err != nil {
		return err
	}
	return w.attention.PutItem(ctx, item)
}

func (w *productionPublicationWorkflow) composePublicationCandidate(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	adoptedProfile *domain.Digest,
	report []byte,
	reviewInstructions exec.ReviewInstructionBinding,
	handoff *domain.HandoffCheck,
) (publish.Candidate, *productionTaskOutcome, error) {
	candidate, err := w.productionCandidate(ctx, task, binding, checkpoint, adoptedProfile, nil, report)
	if err != nil {
		if productionPublicationRetryableFailure(err) {
			return publish.Candidate{}, nil, err
		}
		held, holdErr := w.holdPublicMetadataTask(ctx, task, checkpoint.Imported, err)
		return publish.Candidate{}, &held, holdErr
	}
	if handoff != nil {
		candidate.BaseSHA = handoff.TipSHA
		candidate.HandoffCheck = handoff
	}
	if err := w.bindSuccessorCandidate(ctx, task, &candidate); err != nil {
		return publish.Candidate{}, nil, err
	}
	history, err := publish.LoadDispositionHistory(
		ctx, w.store, candidate, reviewInstructions.ResultDigest,
	)
	if err != nil {
		var held productionTaskOutcome
		switch {
		case errors.Is(err, domain.ErrReviewConfigurationUnapproved):
			held, err = w.holdReviewConfigurationMismatch(ctx, task, checkpoint.Imported, err)
		case errors.Is(err, domain.ErrParentKeyMismatch):
			held, err = w.holdDispositionHistoryMismatch(ctx, task, checkpoint.Imported)
		default:
			return publish.Candidate{}, nil, fmt.Errorf("load publication disposition history: %w", err)
		}
		return publish.Candidate{}, &held, err
	}
	candidate.DispositionHistory = &history
	return candidate, nil, nil
}

func (w *productionPublicationWorkflow) productionCandidate(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	adoptedProfile *domain.Digest,
	dispositionHistory *publish.DispositionHistory,
	report []byte,
) (publish.Candidate, error) {
	title, body, err := w.publicationTitleBody(ctx, task, binding, checkpoint)
	if err != nil {
		return publish.Candidate{}, err
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return publish.Candidate{}, err
	}
	authorization := checkpoint.Authorization.ID
	profile := binding.profile.ProfileDigest
	candidate := publish.Candidate{
		Repo: binding.admission.Base.Repo, BaseRef: binding.admission.Base.BaseRef,
		BaseSHA: binding.admission.Base.BaseSHA,
		HeadSHA: task.HeadSHA, Title: title, Branch: task.Publication.Branch,
		Body: body, DispositionHistory: dispositionHistory,
		VerificationReport: report, ImportResult: &checkpoint.Imported,
		ScopeDecision: task.scopeDecision,
		Advisories:    publish.AdvisoryFindings(checkpoint.Authorization.Findings),
		Artifacts:     checkpoint.Artifacts, RecipeDigest: &recipe,
		InvocationID: task.PublicationID, RunID: task.RunID,
		AuthorizationID: &authorization, TrustProfileDigest: &profile,
		AdoptedTrustProfileDigest: adoptedProfile,
	}
	if err := w.applyClosureReference(ctx, task, &candidate); err != nil {
		return publish.Candidate{}, err
	}
	return candidate, nil
}

func (w *productionPublicationWorkflow) adoptedReviewProfileDigest(
	ctx context.Context, binding productionBinding,
) (*domain.Digest, error) {
	transition, adopted, err := w.reviewConfigurationAdoption(ctx, binding)
	if err != nil || !adopted {
		return nil, err
	}
	digest := transition.SupersedingProfileDigest
	return &digest, nil
}

func (w *productionPublicationWorkflow) readyItem(
	ctx context.Context,
	task productionPublicationTask,
	checksOnly bool,
	checkpoint productionVerificationCheckpoint,
	published publish.Result,
	readiness productionReadiness,
	yieldHistory domain.ReviewYieldHistory,
) (domain.AttentionItem, error) {
	recipes, err := w.recipes(ctx, task.RunID, checksOnly)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return w.readyItemWithRecipes(
		ctx, task, checkpoint, published, readiness, yieldHistory, recipes,
	)
}

func (w *productionPublicationWorkflow) readyItemWithRecipes(
	ctx context.Context,
	task productionPublicationTask,
	checkpoint productionVerificationCheckpoint,
	published publish.Result,
	readiness productionReadiness,
	yieldHistory domain.ReviewYieldHistory,
	approvedRecipes map[domain.Digest]bool,
) (domain.AttentionItem, error) {
	runID := task.RunID
	createdAt := w.attentionCreatedAt()
	subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(task.RunID), RunID: &runID}
	names, err := displayNames(ctx, w.store, task.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	actions := []domain.Action{
		domain.ActionOpenPR, domain.ActionReturnToAgent, domain.ActionMarkSeen,
		domain.ActionDismiss, domain.ActionStop,
	}
	if task.reentersInPlace() {
		actions = []domain.Action{
			domain.ActionOpenPR, domain.ActionMarkSeen, domain.ActionDismiss, domain.ActionStop,
		}
	}
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID: task.readyItemID(), ProjectID: task.ProjectID,
		Subject: subject,
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason: fmt.Sprintf("Published %s#%d and completed production verification.",
			checkpoint.Authorization.Repo, published.PRNumber),
		RequestedDecision: actions,
		EvidenceSnapshot:  checkpoint.Artifacts,
		AgentClaims: normalizeSummaryClaims(
			checkpoint.Imported.Claims, task.ProducingInvocationID),
		PRHeadSHA: checkpoint.Imported.CommitSHA,
		PRReference: &domain.PRReference{
			Repo: checkpoint.Authorization.Repo, Number: published.PRNumber,
		},
		Readiness: &domain.ReadinessSummary{
			Class: readiness.verdict.Class, EvaluationSetDigest: readiness.verdict.EvaluationSetDigest,
		},
		ReadinessDetail:   &readiness.detail,
		YieldHistory:      &yieldHistory,
		DiffStats:         checkpoint.DiffStats,
		ReviewGuide:       checkpoint.ReviewGuide,
		ReviewGuideNotice: checkpoint.Imported.ReviewGuideNotice,
		DisplayNames:      names,
		CommitPlanNotice:  checkpoint.Imported.CommitPlanNotice,
		ScopeDecision:     task.scopeDecision,
		ItemVersion:       1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &createdAt,
		Status:    domain.StatusOpen,
	}, approvedRecipes)
}

func (w *productionPublicationWorkflow) blockedItemWithActionsAndRecipes(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
	artifacts []domain.Artifact,
	reason string,
	actions []domain.Action,
	approvedRecipes map[domain.Digest]bool,
	facts *domain.PublishBlockFacts,
) (domain.AttentionItem, error) {
	return w.newBlockedItem(
		ctx, task, imported, artifacts, reason, actions, approvedRecipes, facts, nil,
	)
}

func (w *productionPublicationWorkflow) blockedItem(
	ctx context.Context,
	task productionPublicationTask,
	checksOnly bool,
	imported importer.Result,
	artifacts []domain.Artifact,
	reason string,
) (domain.AttentionItem, error) {
	recipes, err := w.recipes(ctx, task.RunID, checksOnly)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return w.blockedItemWithActionsAndRecipes(
		ctx, task, imported, artifacts, reason,
		productionShadowStopBlockActions, recipes, nil,
	)
}

var (
	productionRerunnableBlockActions = []domain.Action{
		domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
	}
	productionShadowStopBlockActions = []domain.Action{
		domain.ActionInspectTrustFailure, domain.ActionStop,
	}
)

func (w *productionPublicationWorkflow) blockedHoldItem(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
	reason string,
	cause domain.RunHoldReason,
	pull *recordedPullRequest,
) (domain.AttentionItem, error) {
	actions := []domain.Action{domain.ActionInspectTrustFailure}
	var reference *domain.PRReference
	if pull != nil {
		actions = append(actions, domain.ActionOpenPR)
		value := pull.reference()
		reference = &value
	}
	return w.newBlockedItem(
		ctx, task, imported, nil, reason, actions,
		w.operatorRecipes, publishBlockHoldReason(cause), reference,
	)
}

func (w *productionPublicationWorkflow) newBlockedItem(
	ctx context.Context,
	task productionPublicationTask,
	imported importer.Result,
	artifacts []domain.Artifact,
	reason string,
	actions []domain.Action,
	approvedRecipes map[domain.Digest]bool,
	facts *domain.PublishBlockFacts,
	reference *domain.PRReference,
) (domain.AttentionItem, error) {
	runID := task.RunID
	createdAt := w.attentionCreatedAt()
	subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(task.RunID), RunID: &runID}
	names, err := displayNames(ctx, w.store, task.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID: task.blockedItemID(), ProjectID: task.ProjectID,
		Subject: subject,
		Type:    domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason:            reason,
		RequestedDecision: actions,
		EvidenceSnapshot:  artifacts,
		AgentClaims:       normalizeSummaryClaims(imported.Claims, task.ProducingInvocationID),
		PRHeadSHA:         imported.CommitSHA,
		PRReference:       reference,
		CommitPlanNotice:  imported.CommitPlanNotice,
		PublishBlock:      facts,
		DisplayNames:      names,
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Status:    domain.StatusOpen,
	}, approvedRecipes)
}

func definitiveBlockDecisions(decisions []domain.Action) bool {
	return slices.Equal(decisions, productionRerunnableBlockActions) ||
		slices.Equal(decisions, productionShadowStopBlockActions)
}

func recoverableBlockReason(reason string) bool {
	return domain.IsDefaultBranchRecipeUnreadableBlock(reason) || slices.Contains([]string{
		productionBlockRecipeRevoked,
		productionBlockVerification,
		productionBlockTrust,
		productionBlockBaseAdvanced,
		productionBlockHandoffConflict,
		productionBlockHandoffVerification,
		productionBlockReentryConflict,
		productionBlockReentryVerification,
		productionBlockReentryRoundLimit,
		productionBlockMemoryLimit,
	}, reason)
}

func recoverableBlock(card domain.AttentionItem) bool {
	return definitiveBlockDecisions(card.RequestedDecision) && recoverableBlockReason(card.Reason)
}

func (w *productionPublicationWorkflow) recoverDefinitiveBlockedTask(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	imported importer.Result,
	checkpoint productionVerificationCheckpoint,
	progress productionPublicationProgress,
) (*productionTaskOutcome, error) {
	var current domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		current, err = tx.GetAttentionItemRecord(ctx, task.blockedItemID())
		return err
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if signet.PublicationHoldDecision(current) {
		return nil, nil
	}
	if !definitiveBlockDecisions(current.RequestedDecision) {
		return nil, fmt.Errorf("production blocked item %q has unexpected decisions: %w",
			current.ID, domain.ErrParentKeyMismatch)
	}
	if progress == productionPublicationProgressReady {
		return nil, fmt.Errorf("run %q has both ready and definitive blocked items: %w",
			task.RunID, domain.ErrParentKeyMismatch)
	}
	if !recoverableBlockReason(current.Reason) {
		return nil, fmt.Errorf("production blocked item %q has unexpected reason: %w",
			current.ID, domain.ErrParentKeyMismatch)
	}
	var artifacts []domain.Artifact
	switch current.Reason {
	case productionBlockRecipeRevoked:
	case productionBlockVerification:
		if !progress.hasCheckpoint() || checkpoint.Authorization.AuthorizesPublication {
			return nil, fmt.Errorf("production blocked item %q has an impossible verification reason: %w",
				current.ID, domain.ErrParentKeyMismatch)
		}
		compared, err := w.withBaseComparison(ctx, task.verificationCheckpointKey(), task,
			checkpoint.Authorization.BaseSHA, checkpoint.Artifacts)
		if err != nil {
			return nil, err
		}
		artifacts = compared
	case productionBlockHandoffVerification:
		if !progress.hasCheckpoint() || !checkpoint.Authorization.AuthorizesPublication {
			return nil, fmt.Errorf("production blocked item %q has an impossible handoff reason: %w",
				current.ID, domain.ErrParentKeyMismatch)
		}
		handoffArtifacts, err := w.handoffBlockArtifacts(ctx, task, binding)
		if err != nil {
			return nil, err
		}
		artifacts = handoffArtifacts
	case productionBlockTrust, productionBlockBaseAdvanced, productionBlockHandoffConflict,
		productionBlockReentryConflict, productionBlockReentryVerification, productionBlockReentryRoundLimit:
		if !progress.hasCheckpoint() || !checkpoint.Authorization.AuthorizesPublication {
			return nil, fmt.Errorf("production blocked item %q has an impossible publication reason: %w",
				current.ID, domain.ErrParentKeyMismatch)
		}
		artifacts = checkpoint.Artifacts
	case productionBlockMemoryLimit:
		if progress.hasCheckpoint() {
			if !checkpoint.Authorization.AuthorizesPublication {
				return nil, fmt.Errorf("production blocked item %q has an impossible memory-limit reason: %w",
					current.ID, domain.ErrParentKeyMismatch)
			}
			artifacts = checkpoint.Artifacts
		}
	default:
		if !domain.IsDefaultBranchRecipeUnreadableBlock(current.Reason) {
			return nil, fmt.Errorf("production blocked item %q has no reason contract: %w",
				current.ID, domain.ErrParentKeyMismatch)
		}
		if progress.hasCheckpoint() {
			artifacts = checkpoint.Artifacts
		}
	}
	historicalRecipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return nil, err
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return nil, err
	}
	historicalRecipes[recipe] = true
	facts, err := definitivePublishBlockFacts(current.Reason)
	if err != nil {
		return nil, fmt.Errorf("production blocked item %q has no fact contract: %w", current.ID, err)
	}
	expected, err := w.blockedItemWithActionsAndRecipes(
		ctx, task, imported, artifacts, current.Reason, current.RequestedDecision, historicalRecipes,
		facts,
	)
	if err != nil {
		return nil, err
	}
	if !compatibleTerminalItem(expected, current) {
		return nil, fmt.Errorf("production blocked item %q disagrees with task: %w",
			current.ID, domain.ErrParentKeyMismatch)
	}
	if cause, ok := productionBlockReason(current.Reason); ok {
		if err := w.appendPublicationMilestone(
			ctx, task, domain.MilestonePublicationBlocked, &cause); err != nil {
			return nil, err
		}
	}
	accepted, err := w.recordCompletedTerminalAtBoundary(
		ctx, binding.run, task, signet.PublicationReevaluationBlocked)
	if err != nil {
		return nil, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		hold, held, err := tx.GetRunHold(ctx, task.RunID)
		if err != nil {
			return err
		}
		if held && hold.InvocationID != nil &&
			(*hold.InvocationID == task.PublicationID ||
				*hold.InvocationID == task.verificationInvocationID()) {
			if err := tx.ClearRunHold(ctx, task.RunID); err != nil {
				return err
			}
		}
		return tx.MarkOutboxDispatched(ctx, task.intentKey())
	}); err != nil {
		return nil, err
	}
	return &productionTaskOutcome{completed: true, accepted: accepted, blocked: true}, nil
}

const closureBlockedReason = "Superseded because the publication was blocked; a rerun that publishes proposes closure again."

func (w *productionPublicationWorkflow) retireBlockedClosureProposals(ctx context.Context, runID domain.RunID) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.RetireOpenClosureProposals(ctx, runID, closureBlockedReason, w.now().UTC())
		return err
	})
}

func (w *productionPublicationWorkflow) completeBlockedTask(
	ctx context.Context,
	task productionPublicationTask,
	run domain.Run,
	checksOnly bool,
	imported importer.Result,
	artifacts []domain.Artifact,
	reason string,
	actions []domain.Action,
	facts *domain.PublishBlockFacts,
) (productionTaskOutcome, error) {
	recipes, err := w.recipes(ctx, task.RunID, checksOnly)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	item, err := w.newBlockedItem(ctx, task, imported, artifacts, reason, actions, recipes, facts, nil)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.retireBlockedClosureProposals(ctx, task.RunID); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.putTerminalItem(ctx, item); err != nil {
		return productionTaskOutcome{}, err
	}
	cause, ok := productionBlockReason(reason)
	if !ok {
		return productionTaskOutcome{}, fmt.Errorf(
			"production blocked reason %q has no observation code: %w",
			reason, domain.ErrInvalidRunHoldReason)
	}
	if err := w.appendPublicationMilestone(ctx, task, domain.MilestonePublicationBlocked, &cause); err != nil {
		return productionTaskOutcome{}, err
	}
	if w.afterBlocked != nil {
		if err := w.afterBlocked(); err != nil {
			return productionTaskOutcome{}, fmt.Errorf("after production blocked item: %w",
				errors.Join(err, errProductionCrashSeam))
		}
	}
	accepted, err := w.recordCompletedTerminalAtBoundary(
		ctx, run, task, signet.PublicationReevaluationBlocked)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.finishTask(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{completed: true, accepted: accepted, blocked: true}, nil
}

func (w *productionPublicationWorkflow) putTerminalItem(
	ctx context.Context, item domain.AttentionItem,
) error {
	err := w.attention.PutItem(ctx, item)
	if err == nil {
		return nil
	}
	if !errors.Is(err, store.ErrStaleWrite) && !errors.Is(err, store.ErrImmutableConflict) {
		return err
	}
	var current domain.AttentionItem
	if readErr := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		current, err = tx.GetAttentionItemRecord(ctx, item.ID)
		return err
	}); readErr != nil {
		return errors.Join(err, readErr)
	}
	if item.Subject.TaskID == nil {
		item.Subject.TaskID = current.Subject.TaskID
	}
	if current.Status == domain.StatusOpen && current.DecidedAt == nil &&
		slices.Equal(current.RequestedDecision, []domain.Action{domain.ActionInspectTrustFailure}) &&
		current.ProjectID == item.ProjectID && current.Type == item.Type &&
		reflect.DeepEqual(current.Subject, item.Subject) && current.PRHeadSHA == item.PRHeadSHA {
		item.ItemVersion = current.ItemVersion + 1
		item.Timing = current.Timing
		item.ConversationID = current.ConversationID
		item.CreatedAt = current.CreatedAt
		item.ExpiresWhen = current.ExpiresWhen
		return w.attention.PutItem(ctx, item)
	}
	if !compatibleTerminalItem(item, current) {
		return err
	}
	return nil
}

func (w *productionPublicationWorkflow) recordCompletedTerminal(
	ctx context.Context,
	run domain.Run,
	task productionPublicationTask,
	completion *signet.PublicationReevaluationCompletion,
) (bool, error) {
	stage, ok := productionStageForInvocation(run, task.ProducingInvocationID)
	if !ok {
		return false, domain.ErrParentKeyMismatch
	}
	return (&Engine{store: w.store}).recordProductionTerminalWithCompletion(ctx, run, productionTerminalRecord{
		InvocationID: task.ProducingInvocationID, RunID: task.RunID,
		StageID: stage.ID, Status: exec.StatusCompleted,
		HeadSHA: task.HeadSHA, Artifacts: slices.Clone(task.Artifacts), Summary: task.Summary,
	}, false, completion, false)
}

func (w *productionPublicationWorkflow) recordCompletedTerminalAtBoundary(
	ctx context.Context,
	run domain.Run,
	task productionPublicationTask,
	outcome signet.PublicationReevaluationOutcome,
) (bool, error) {
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionTerminalCompletion, DurableTransitionBefore); err != nil {
		return false, err
	}
	completion, err := w.publicationReevaluationCompletion(
		ctx, task, outcome)
	if err != nil {
		return false, err
	}
	accepted, err := w.recordCompletedTerminal(ctx, run, task, completion)
	if err != nil {
		return false, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionTerminalCompletion, DurableTransitionAfter); err != nil {
		return false, err
	}
	return accepted, nil
}

func (w *productionPublicationWorkflow) publicationReevaluationCompletion(
	ctx context.Context,
	task productionPublicationTask,
	outcome signet.PublicationReevaluationOutcome,
) (*signet.PublicationReevaluationCompletion, error) {
	if task.reevaluation == nil {
		return nil, nil
	}
	evidenceItemID, err := w.reevaluationSourceItemID(ctx, task)
	if err != nil {
		return nil, err
	}
	var item domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(ctx, evidenceItemID)
		return err
	}); err != nil {
		return nil, err
	}
	completion := &signet.PublicationReevaluationCompletion{
		RunID: task.RunID, CommandID: task.reevaluation.CommandID,
		IntentKey: task.reevaluation.IntentKey, Outcome: outcome,
		PRHeadSHA: task.HeadSHA, EvidenceItemID: item.ID,
		EvidenceItemVersion: item.ItemVersion,
		TerminalInvocationID: signet.PublicationReevaluationTerminalInvocationID(
			task.reevaluation.CommandID),
	}
	if _, err := signet.EncodePublicationReevaluationCompletion(*completion); err != nil {
		return nil, err
	}
	return completion, nil
}

func (w *productionPublicationWorkflow) reevaluationSourceItemID(
	ctx context.Context, task productionPublicationTask,
) (domain.ItemID, error) {
	if task.reevaluation == nil {
		return "", nil
	}
	var entry store.QueueEntry
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(ctx, task.reevaluation.IntentKey)
		return err
	}); err != nil {
		return "", err
	}
	request, err := signet.DecodePublicationReevaluationRequest(entry.Payload)
	if err != nil || request.CommandID != task.reevaluation.CommandID || request.RunID != task.RunID {
		return "", errors.Join(err, domain.ErrParentKeyMismatch)
	}
	return request.ItemID, nil
}

func (w *productionPublicationWorkflow) finishTask(
	ctx context.Context, task productionPublicationTask,
) error {
	return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkOutboxDispatched(ctx, task.intentKey())
	})
}
