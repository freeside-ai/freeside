package ward

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

type CodexReviewSourceConfig struct {
	Lifecycle            *CodexReviewLifecycle
	Review               CodexReviewConfig
	Journal              CodexReviewJournal
	WorkspaceSizeMB      int64
	AuthMode             CodexAuthMode
	AuthIdentityID       domain.AuthIdentityID
	AuthSnapshot         string
	InstructionArtifacts CodexReviewInstructionArtifacts
	ConfigurationDigest  domain.Digest
	CostOwner            string
	Now                  func() time.Time
	Admit                func(context.Context, exec.ReviewRequest) error
	Credential           func(context.Context, domain.ReviewAdmission) (ReviewCredential, error)

	provider reviewProvider
}

type CodexReviewSource struct {
	cfg           CodexReviewSourceConfig
	mu            sync.Mutex
	launches      map[domain.InvocationID]*CodexReviewLaunch
	beginTaskWork func(context.Context, domain.RunID) (context.Context, func(), error)
}

func (s *CodexReviewSource) SetTaskWorkGuard(begin func(context.Context, domain.RunID) (context.Context, func(), error)) {
	s.beginTaskWork = begin
}

var _ exec.ReviewSource = (*CodexReviewSource)(nil)

func NewCodexReviewSource(cfg CodexReviewSourceConfig) (*CodexReviewSource, error) {
	if !cfg.Lifecycle.valid() {
		return nil, fmt.Errorf("codex review source: %w: lifecycle is not initialized", ErrInvalidConfig)
	}
	if cfg.provider == nil {
		cfg.provider = codexReviewProvider{}
	}
	if lifecycleProvider := cfg.Lifecycle.reviewProvider(); lifecycleProvider.SourceLabel() != cfg.provider.SourceLabel() {
		return nil, fmt.Errorf(
			"codex review source: %w: lifecycle provider %q does not match source provider %q",
			ErrInvalidConfig, lifecycleProvider.SourceLabel(), cfg.provider.SourceLabel(),
		)
	}
	if cfg.Journal == nil || cfg.Review.Journal != cfg.Journal ||
		cfg.Review.VolumeLifecycleLeaser == nil || cfg.WorkspaceSizeMB <= 0 ||
		cfg.AuthIdentityID == "" ||
		(cfg.AuthSnapshot == "") != (cfg.provider.credentialDelivery() == deliverCLIHeldHome) ||
		cfg.InstructionArtifacts == nil ||
		!contentaddr.Valid(string(cfg.ConfigurationDigest)) || cfg.CostOwner == "" {
		return nil, errors.New("codex review source: incomplete configuration")
	}
	digest, err := reviewConfigurationDigest(
		cfg.provider, cfg.Review, cfg.WorkspaceSizeMB, cfg.AuthMode, cfg.AuthIdentityID,
		cfg.CostOwner,
	)
	if err != nil || digest != cfg.ConfigurationDigest {
		return nil, fmt.Errorf("codex review source: configuration digest mismatch: %w",
			errors.Join(err, ErrInvalidCodexReviewSpec))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &CodexReviewSource{cfg: cfg, launches: make(map[domain.InvocationID]*CodexReviewLaunch)}, nil
}

func (s *CodexReviewSource) RequestReview(
	ctx context.Context, id domain.InvocationID, req exec.ReviewRequest,
) error {
	if err := req.Validate(); err != nil || !runIDPattern.MatchString(string(id)) {
		return &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureConfiguration,
			Err:   errors.Join(err, ErrInvalidCodexReviewSpec),
		}
	}
	if err := refuseCordonedRequest(req); err != nil {
		return err
	}
	if _, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id)); err == nil {
		return fmt.Errorf("codex review request %s: %w", id, exec.ErrDuplicateStart)
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		if errors.Is(err, ErrCodexReviewRequestRejected) {
			return s.rejectPersistedRequest(ctx, id, err)
		}
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	}
	if s.cfg.Admit != nil {
		if err := s.cfg.Admit(ctx, req); err != nil {
			return &exec.ReviewSourceFailure{Class: domain.ReviewFailureConfiguration, Err: err}
		}
	}
	launch, err := s.requestLaunch(ctx, req)
	if err != nil {
		return requestLaunchFailure(err)
	}
	if err := s.cfg.Journal.PutCodexReviewRequest(ctx, string(id), req); err != nil {
		return &exec.ReviewSourceFailure{Class: classifyCodexObservationFailure(err), Err: err}
	}
	if err := s.startRequestedReview(ctx, id, req, launch); err != nil {
		return err
	}
	return nil
}

type reviewLaunch struct {
	review     CodexReviewConfig
	identity   domain.AuthIdentityID
	snapshot   string
	credential *ReviewCredential
	home       *ReviewHome
}

func (s *CodexReviewSource) requestLaunch(ctx context.Context, req exec.ReviewRequest) (reviewLaunch, error) {
	launch := reviewLaunch{review: s.cfg.Review, identity: s.cfg.AuthIdentityID, snapshot: s.cfg.AuthSnapshot}
	admission := req.Admission
	launch.review.Model = admission.AgentBinding.RouteModelID
	launch.review.ReasoningEffort = admission.AgentBinding.NativeEffort
	if s.reviewProvider().credentialDelivery() == deliverCLIHeldHome {
		home := ReviewHome{
			EnrollmentID: admission.AgentBinding.EnrollmentID,
			Generation:   admission.AgentBinding.EnrollmentGeneration,
			Volume:       admission.AgentBinding.AuthStoreVolume,
		}
		if err := home.validate(); err != nil {
			return reviewLaunch{}, fmt.Errorf("the admission names no CLI-held home: %w", err)
		}
		launch.identity, launch.snapshot, launch.home = admission.AuthIdentityID, "", &home
		return launch, nil
	}
	if admission.AuthIdentityID == s.cfg.AuthIdentityID {
		return launch, nil
	}
	if s.cfg.Credential == nil {
		return reviewLaunch{}, fmt.Errorf(
			"%w: the request was admitted under identity %s, and this source delivers only %s's credential",
			ErrInvalidCodexReviewSpec, admission.AuthIdentityID, s.cfg.AuthIdentityID)
	}
	credential, err := s.cfg.Credential(ctx, admission)
	if err != nil {
		return reviewLaunch{}, fmt.Errorf("%w: credential of identity %s: %w",
			ErrInvalidCodexReviewSpec, admission.AuthIdentityID, err)
	}
	launch.identity, launch.snapshot, launch.credential = admission.AuthIdentityID, "", &credential
	return launch, nil
}

func requestLaunchFailure(err error) error {
	class := domain.ReviewFailureConfiguration
	var failure *exec.ReviewSourceFailure
	if errors.As(err, &failure) && failure.Class != "" {
		class = failure.Class
	}
	return &exec.ReviewSourceFailure{Class: class, Err: err}
}

var ErrCordonedReviewInWard = errors.New("a cordoned review's request reached the warded review source")

func refuseCordonedRequest(req exec.ReviewRequest) error {
	if !req.Admission.Cordoned() {
		return nil
	}
	return &exec.ReviewSourceFailure{Class: domain.ReviewFailureConfiguration, Err: ErrCordonedReviewInWard}
}

func (s *CodexReviewSource) startRequestedReview(
	ctx context.Context, id domain.InvocationID, req exec.ReviewRequest, run reviewLaunch,
) (err error) {
	defer func() {
		if err != nil {
			recordLaunch(s.cfg.Lifecycle.cfg.Logger, string(id), LaunchReview, DefaultLaunchSize(LaunchReview), err,
				launchObservation{memoryLimitKill: errors.Is(err, ErrMemoryLimit)})
		}
	}()
	if s.beginTaskWork != nil {
		workCtx, finish, err := s.beginTaskWork(ctx, req.RunID)
		if err != nil {
			return err
		}
		defer finish()
		ctx = workCtx
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	releaseRun, err := s.cfg.Lifecycle.acquireCodexReviewRun(ctx, string(id))
	if err != nil {
		return &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureTransient,
			Err:   codexReviewOperationalf("acquire Codex review source run gate: %v", err),
		}
	}
	defer releaseRun()
	defer func() {
		if err != nil {
			s.releaseFailedLaunch(ctx, string(id))
		}
	}()
	if err := codexReviewOutcomeFence(ctx, s.reviewProvider(), s.cfg.Journal, string(id)); err != nil {
		return &exec.ReviewSourceFailure{Class: classifyCodexLaunchFailure(err), Err: err}
	}
	if err := s.cfg.Lifecycle.authorizeRuntime(
		ctx, reviewRuntimeResourceNamesFor(s.reviewProvider(), string(id)),
	); err != nil {
		return &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureTransient,
			Err:   codexReviewOperationalf("authorize Codex review runtime resources: %v", err),
		}
	}
	candidate := domain.BaseRevision{
		Repo: req.Repo, RepositoryID: req.RepositoryID, BaseRef: req.BaseRef, BaseSHA: req.HeadSHA,
	}
	var removedPaths []string
	if s.reviewProvider().stripsRepositoryConfig() {
		removedPaths, err = antigravityReviewRemovalSet(ctx, req.Workspace, req.HeadSHA, s.cfg.Lifecycle.cfg.ScratchParent)
		if err != nil {
			return &exec.ReviewSourceFailure{Class: removalSetFailureClass(err), Err: err}
		}
	}
	workspace, err := s.cfg.Journal.GetCodexReviewWorkspaceBinding(ctx, string(id))
	if errors.Is(err, ErrCodexReviewWorkspaceNotFound) ||
		(err == nil && workspace.CreationFingerprint == "") {
		workspace, err = s.cfg.Lifecycle.prepareReviewWorkspace(
			ctx, s.cfg.Journal, string(id), req.Workspace, candidate, s.cfg.WorkspaceSizeMB, removedPaths,
		)
	}
	if err != nil {
		return &exec.ReviewSourceFailure{Class: classifyCodexLaunchFailure(err), Err: err}
	}
	instructions, instructionFile, err := s.materializeReviewInstructions(ctx, id, req.Instructions)
	if err != nil {
		class := classifyCodexInstructionMaterializationFailure(err)
		if class == domain.ReviewFailureTransient {
			if cleanupErr := removeCodexReviewInstructionSnapshot(
				s.cfg.Review.InputRoot, string(id),
			); cleanupErr != nil {
				return codexReviewLaunchCleanupFailure(err, cleanupErr)
			}
			return &exec.ReviewSourceFailure{Class: class, Err: err}
		}
		cleanupErr := s.cfg.Lifecycle.cleanupOrphanedCodexReviewWorkspace(
			context.WithoutCancel(ctx), s.cfg.Journal, string(id))
		if cleanupErr != nil {
			return codexReviewLaunchCleanupFailure(err, cleanupErr)
		}
		return &exec.ReviewSourceFailure{Class: class, Err: err}
	}
	expectedBase := ""
	if s.reviewProvider().vendor() == domain.AgentVendorCodex {
		expectedBase = req.BaseSHA
	}
	launch, err := s.cfg.Lifecycle.codexReview(ctx, run.review, CodexReviewLaunchSpec{
		RunID: string(id), WorkflowRunID: req.RunID, Image: s.cfg.Review.ApprovedImage,
		WorkspaceSourceRunID: string(id), WorkspaceVolume: workspace.Volume,
		ExpectedHead: req.HeadSHA, ExpectedBase: expectedBase,
		Prompt:   s.reviewProvider().reviewPrompt(req),
		Boundary: CodexReviewFreshStart, AuthMode: s.cfg.AuthMode,
		AuthIdentityID: run.identity, AuthSnapshot: run.snapshot, Credential: run.credential, Home: run.home,
		Instructions: instructions, InstructionFile: instructionFile,
		InstructionBinding: req.Instructions, ConfigurationDigest: s.cfg.ConfigurationDigest,
		Inputs: codexReviewLaunchInputs(req.Inputs), RemovedPaths: removedPaths,
	})
	if err != nil {
		if classifyCodexLaunchFailure(err) == domain.ReviewFailureTransient {
			if cleanupErr := removeCodexReviewInstructionSnapshot(s.cfg.Review.InputRoot, string(id)); cleanupErr != nil {
				return codexReviewLaunchCleanupFailure(err, cleanupErr)
			}
			return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
		}
		cleanupErr := s.cfg.Lifecycle.CleanupCodexReviewWorkspace(
			context.WithoutCancel(ctx), s.cfg.Journal, string(id))
		if cleanupErr != nil {
			return codexReviewLaunchCleanupFailure(err, cleanupErr)
		}
		instructionCleanupErr := removeCodexReviewInstructionSnapshot(s.cfg.Review.InputRoot, string(id))
		if instructionCleanupErr != nil {
			return codexReviewLaunchCleanupFailure(err, instructionCleanupErr)
		}
		return &exec.ReviewSourceFailure{
			Class: classifyCodexLaunchFailure(err),
			Err:   err,
		}
	}
	s.mu.Lock()
	s.launches[id] = launch
	s.mu.Unlock()
	return nil
}

func (s *CodexReviewSource) releaseFailedLaunch(ctx context.Context, runID string) {
	lifecycle := s.cfg.Lifecycle
	if lifecycle.cfg.ReleaseRuntime == nil {
		return
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycle.cfg.TeardownTimeout)
	defer cancel()
	intent, err := s.cfg.Journal.GetCodexReviewIntent(readCtx, runID)
	switch {
	case errors.Is(err, ErrCodexReviewIntentNotFound):
	case err != nil:
		if lifecycle.cfg.Logger != nil {
			lifecycle.cfg.Logger.Warn("rig runtime names stay bound after a failed release",
				"run", runID, "error", err)
		}
		return
	case intent.State != CodexReviewIntentClosed:
		return
	}
	releaseAfterClose(ctx, lifecycle.rt, lifecycle.cfg.ReleaseRuntime, lifecycle.cfg.TeardownTimeout,
		lifecycle.cfg.Logger, runID, reviewRuntimeResourceNamesFor(s.reviewProvider(), runID))
}

func (s *CodexReviewSource) materializeReviewInstructions(
	ctx context.Context,
	id domain.InvocationID,
	binding exec.ReviewInstructionBinding,
) (VendorInstructions, string, error) {
	reconstructed, err := s.reconstructReviewInstructions(ctx, binding)
	if err != nil {
		return VendorInstructions{}, "", err
	}
	path, err := s.writeReviewInstructionFile(id, reconstructed)
	if err != nil {
		return VendorInstructions{}, "", err
	}
	return VendorInstructions{
		Vendor:   s.reviewProvider().vendor(),
		Delivery: domain.VendorInstructionDeliveryAppendFile,
		Present:  true, Digest: binding.ResultDigest, Body: reconstructed,
	}, path, nil
}

func (s *CodexReviewSource) reconstructReviewInstructions(
	ctx context.Context,
	binding exec.ReviewInstructionBinding,
) ([]byte, error) {
	body, _, err := reviewjournal.ReconstructReviewInstructions(ctx, s.cfg.InstructionArtifacts, binding)
	return body, err
}

func (s *CodexReviewSource) writeReviewInstructionFile(
	id domain.InvocationID, body []byte,
) (string, error) {
	target := s.instructionFile(id)
	directory := filepath.Dir(target)
	if err := ensureCodexReviewInstructionRoot(s.cfg.Review.InputRoot); err != nil {
		return "", err
	}
	if err := removeCodexReviewInstructionSnapshot(s.cfg.Review.InputRoot, string(id)); err != nil {
		return "", err
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		return "", errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("create review instruction snapshot directory: %w", err))
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // target is an owned deterministic snapshot path
	if err != nil {
		_ = os.Remove(directory)
		return "", errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("create review instruction snapshot: %w", err))
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(target)
		_ = os.Remove(directory)
		return "", errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("protect review instruction snapshot: %w", err))
	}
	if _, err := file.Write(body); err != nil {
		_ = file.Close()
		_ = os.Remove(target)
		_ = os.Remove(directory)
		return "", errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("write review instruction snapshot: %w", err))
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(target)
		_ = os.Remove(directory)
		return "", errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("close review instruction snapshot: %w", err))
	}
	return target, nil
}

func (s *CodexReviewSource) instructionFile(id domain.InvocationID) string {
	return filepath.Join(s.instructionRoot(), string(id), "AGENTS.md")
}

func (s *CodexReviewSource) instructionRoot() string {
	return codexReviewInstructionRoot(s.cfg.Review.InputRoot)
}

func codexReviewInstructionRoot(inputRoot string) string {
	return filepath.Join(inputRoot, ".freeside-review-instructions")
}

func ensureCodexReviewInstructionRoot(inputRoot string) error {
	rootInfo, err := os.Lstat(inputRoot)
	if err != nil {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("inspect review input root: %w", err))
	}
	rootStat, rootOwned := rootInfo.Sys().(*syscall.Stat_t)
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 || rootInfo.Mode().Perm()&0o077 != 0 ||
		!rootOwned || !codexReviewUIDMatches(rootStat, os.Geteuid()) {
		return errors.New("review input root is not a private daemon-owned directory")
	}
	root := codexReviewInstructionRoot(inputRoot)
	if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("create review instruction root: %w", err))
	}
	info, err := os.Lstat(root)
	if err != nil {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("inspect review instruction root: %w", err))
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 ||
		!owned || !codexReviewUIDMatches(stat, os.Geteuid()) {
		return errors.New("review instruction root is not a private daemon-owned directory")
	}
	return nil
}

func removeCodexReviewInstructionSnapshot(inputRoot string, id string) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("review instruction snapshot id is invalid: %w", ErrConformance)
	}
	root := codexReviewInstructionRoot(inputRoot)
	rootInfo, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("inspect review instruction root: %w", err))
	}
	rootStat, rootOwned := rootInfo.Sys().(*syscall.Stat_t)
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 || rootInfo.Mode().Perm()&0o077 != 0 ||
		!rootOwned || !codexReviewUIDMatches(rootStat, os.Geteuid()) {
		return fmt.Errorf("review instruction root is not a private daemon-owned directory: %w", ErrConformance)
	}
	directory := filepath.Join(root, id)
	directoryInfo, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("inspect review instruction snapshot directory: %w", err))
	}
	directoryStat, directoryOwned := directoryInfo.Sys().(*syscall.Stat_t)
	if !directoryInfo.IsDir() || directoryInfo.Mode()&os.ModeSymlink != 0 ||
		directoryInfo.Mode().Perm()&0o077 != 0 || !directoryOwned ||
		!codexReviewUIDMatches(directoryStat, os.Geteuid()) {
		return fmt.Errorf("review instruction snapshot directory is not a private daemon-owned directory: %w", ErrConformance)
	}
	target := filepath.Join(directory, "AGENTS.md")
	targetInfo, err := os.Lstat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("inspect review instruction snapshot: %w", err))
	}
	if err == nil {
		targetStat, targetOwned := targetInfo.Sys().(*syscall.Stat_t)
		if !targetInfo.Mode().IsRegular() || targetInfo.Mode()&os.ModeSymlink != 0 ||
			targetInfo.Mode().Perm()&0o077 != 0 || !targetOwned ||
			!codexReviewUIDMatches(targetStat, os.Geteuid()) {
			return fmt.Errorf("review instruction snapshot is not a private daemon-owned regular file: %w",
				ErrConformance)
		}
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("remove review instruction snapshot: %w", err))
	}
	if err := os.Remove(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, syscall.ENOTEMPTY) {
			return fmt.Errorf("review instruction snapshot directory contains unexpected entries: %w",
				ErrConformance)
		}
		return errors.Join(ErrCodexReviewOperational,
			fmt.Errorf("remove review instruction snapshot directory: %w", err))
	}
	return nil
}

func codexReviewLaunchCleanupFailure(launchErr, cleanupErr error) error {
	class := classifyCodexObservationFailure(cleanupErr)
	if class == domain.ReviewFailureTransient {
		return &exec.ReviewSourceFailure{Class: class, Err: errors.Join(launchErr, cleanupErr)}
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureContradiction, Err: errors.Join(launchErr, cleanupErr),
	}
}

func codexProductionReviewPrompt(req exec.ReviewRequest) string {
	return reviewjournal.CodexReviewPromptWithInputsAt(req, InputFilesTarget)
}

func (s *CodexReviewSource) ReadLiveReviewTranscript(
	ctx context.Context, id domain.InvocationID, offset int64, maxBytes int,
) ([]byte, error) {
	s.mu.Lock()
	launch := s.launches[id]
	s.mu.Unlock()
	if launch == nil {
		return nil, ErrNoLiveWriter
	}
	return s.cfg.Lifecycle.ReadLiveCodexReview(ctx, s.cfg.Review, string(id), offset, maxBytes)
}

func (s *CodexReviewSource) Inspect(
	ctx context.Context, id domain.InvocationID,
) (exec.Status, error) {
	outcome, ready, err := s.cfg.Journal.GetCodexReviewOutcome(ctx, string(id))
	if err == nil {
		if err := errors.Join(outcome.Validate(), outcome.VerifyCompletionEvidence(s.reviewProvider())); err != nil {
			return "", &exec.ReviewSourceFailure{Class: domain.ReviewFailureContradiction, Err: err}
		}
		if outcome.InvocationID != id {
			return "", &exec.ReviewSourceFailure{
				Class: domain.ReviewFailureContradiction, Err: domain.ErrParentKeyMismatch,
			}
		}
		if !ready {
			if err := s.finishCleanup(ctx, id, outcome.AbortRequired); err != nil {
				return codexReviewCleanupStatus(err)
			}
		}
		if outcome.Result != nil {
			return exec.StatusCompleted, nil
		}
		return exec.StatusFailed, nil
	}
	if !errors.Is(err, ErrCodexReviewOutcomeNotFound) {
		if errors.Is(err, ErrCodexReviewOutcomeRejected) {
			return s.rejectedOutcomeStatus(ctx, id, err)
		}
		return "", &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	}
	request, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id))
	if err != nil {
		if errors.Is(err, ErrCodexReviewRequestRejected) {
			rejectErr := s.rejectPersistedRequest(ctx, id, err)
			return "", rejectErr
		}
		if !errors.Is(err, exec.ErrUnknownInvocation) {
			return "", &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
		}
		return "", err
	}
	if err := request.Validate(); err != nil {
		rejectErr := s.rejectPersistedRequest(ctx, id, err)
		if rejectErr != nil {
			return "", rejectErr
		}
	}
	intent, intentErr := s.cfg.Journal.GetCodexReviewIntent(ctx, string(id))
	if intentErr == nil && intent.validateIdentity(string(id)) != nil {
		return "", &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureContradiction,
			Err:   errors.New("persisted Codex review launch intent is invalid"),
		}
	}
	if errors.Is(intentErr, ErrCodexReviewIntentNotFound) ||
		(intentErr == nil && intent.State != CodexReviewIntentStarted) {
		if err := refuseCordonedRequest(request); err != nil {
			return "", err
		}
		if s.cfg.Admit != nil {
			if err := s.cfg.Admit(ctx, request); err != nil {
				return "", &exec.ReviewSourceFailure{Class: domain.ReviewFailureConfiguration, Err: err}
			}
		}
		launch, err := s.requestLaunch(ctx, request)
		if err != nil {
			return "", requestLaunchFailure(err)
		}
		if err := s.startRequestedReview(ctx, id, request, launch); err != nil {
			return "", err
		}
		return exec.StatusRunning, nil
	}
	if intentErr != nil {
		return "", &exec.ReviewSourceFailure{
			Class: classifyCodexObservationFailure(intentErr), Err: intentErr,
		}
	}
	state, err := s.cfg.Lifecycle.InspectCodexReview(ctx, s.cfg.Review, string(id))
	if err != nil {
		return "", &exec.ReviewSourceFailure{Class: classifyCodexObservationFailure(err), Err: err}
	}
	if state == StateRunning {
		s.mu.Lock()
		launch := s.launches[id]
		s.mu.Unlock()
		if launch == nil {
			outcome = CodexReviewSourceOutcome{
				InvocationID:  id,
				FailureClass:  domain.ReviewFailureTransient,
				Failure:       "daemon restarted while Codex review was running; the invocation proxy was lost",
				AbortRequired: true,
			}
			if err := s.cfg.Journal.PutCodexReviewOutcome(ctx, string(id), outcome); err != nil {
				return "", codexReviewOutcomeWriteFailure(err)
			}
			if err := s.finishCleanup(ctx, id, true); err != nil {
				return codexReviewCleanupStatus(err)
			}
			return exec.StatusFailed, nil
		}
		return exec.StatusRunning, nil
	}
	collection, err := s.cfg.Lifecycle.CollectCodexReview(ctx, s.cfg.Review, string(id))
	if err != nil && !errors.Is(err, ErrMemoryLimit) && !errors.Is(err, ErrCodexReviewOutputInvalid) {
		return "", &exec.ReviewSourceFailure{Class: classifyCodexObservationFailure(err), Err: err}
	}
	if collection.ConfigurationDigest != s.cfg.ConfigurationDigest {
		outcome = s.otherConfigurationOutcome(id, collection)
	} else if err != nil {
		class, failure := domain.ReviewFailureContradiction, fmt.Sprintf("Codex review returned invalid raw output: %v", err)
		if errors.Is(err, ErrMemoryLimit) {
			class, failure = domain.ReviewFailureConfiguration,
				fmt.Sprintf("review failed at its container memory limit: %v", err)
			if reported, message := classifyReviewTerminalFailure(s.reviewProvider(), collection.Result, collection.Events); reported != domain.ReviewFailureTransient {
				class, failure = reported, fmt.Sprintf("%s (the review container was also killed at its memory limit: %v)", message, err)
			}
		}
		outcome = CodexReviewSourceOutcome{
			InvocationID: id, FailureClass: class, Failure: failure,
			Usage: s.reviewUsageMeasurements(collection.Events),
		}
		if collection.Events != nil {
			retained := collection.Retained()
			if retained.Validate() == nil {
				outcome.Collection = &retained
				outcome.CollectionEvidence = collectionEvidence(s.reviewProvider(), retained)
			}
		}
	} else {
		outcome = s.normalizeCollection(id, request, collection)
		if err := errors.Join(outcome.Validate(), outcome.VerifyCompletionEvidence(s.reviewProvider())); err != nil {
			usage := outcome.Usage
			if outcome.Result != nil {
				usage = outcome.Result.Usage
			}
			outcome = CodexReviewSourceOutcome{
				InvocationID:       id,
				FailureClass:       domain.ReviewFailureContradiction,
				Failure:            fmt.Sprintf("Codex review returned an invalid collected result: %v", err),
				CollectionEvidence: outcome.CollectionEvidence,
				Collection:         outcome.Collection,
				Usage:              usage,
			}
		}
	}
	if err := s.cfg.Journal.PutCodexReviewOutcome(ctx, string(id), outcome); err != nil {
		return "", codexReviewOutcomeWriteFailure(err)
	}
	if err := s.finishCleanup(ctx, id, false); err != nil {
		return codexReviewCleanupStatus(err)
	}
	if outcome.Result != nil {
		return exec.StatusCompleted, nil
	}
	return exec.StatusFailed, nil
}

func (s *CodexReviewSource) otherConfigurationOutcome(
	id domain.InvocationID, collection CodexReviewCollection,
) CodexReviewSourceOutcome {
	launched := "a binding that predates the launch configuration record"
	if collection.ConfigurationDigest != "" {
		launched = "configuration " + string(collection.ConfigurationDigest)
	}
	outcome := CodexReviewSourceOutcome{
		InvocationID: id, FailureClass: domain.ReviewFailureTransient,
		Failure: fmt.Sprintf("review launched under %s, but the daemon now runs configuration %s",
			launched, s.cfg.ConfigurationDigest),
		Usage: s.reviewUsageMeasurements(collection.Events),
	}
	if collection.Events != nil {
		retained := collection.Retained()
		if retained.Validate() == nil {
			outcome.Collection = &retained
			outcome.CollectionEvidence = collectionEvidence(s.reviewProvider(), retained)
		}
	}
	return outcome
}

func codexReviewOutcomeWriteFailure(err error) error {
	return &exec.ReviewSourceFailure{
		Class: classifyCodexObservationFailure(err),
		Err:   fmt.Errorf("persist Codex review outcome: %w", err),
	}
}

func codexReviewCleanupStatus(err error) (exec.Status, error) {
	class := classifyCodexObservationFailure(err)
	return "", &exec.ReviewSourceFailure{Class: class, Err: err}
}

func (s *CodexReviewSource) finishCleanup(
	ctx context.Context, id domain.InvocationID, abort bool,
) error {
	s.mu.Lock()
	launch := s.launches[id]
	delete(s.launches, id)
	s.mu.Unlock()
	if launch != nil {
		_ = launch.Close()
	}
	var err error
	if abort {
		err = s.cfg.Lifecycle.AbortCodexReview(ctx, s.cfg.Review, string(id))
	} else {
		err = s.cfg.Lifecycle.CleanupCodexReview(ctx, s.cfg.Review, string(id))
	}
	if err != nil {
		return err
	}
	if err := removeCodexReviewInstructionSnapshot(s.cfg.Review.InputRoot, string(id)); err != nil {
		return err
	}
	return s.cfg.Journal.MarkCodexReviewOutcomeReady(ctx, string(id))
}

func (s *CodexReviewSource) reviewProvider() reviewProvider {
	if s.cfg.provider != nil {
		return s.cfg.provider
	}
	return codexReviewProvider{}
}

func (s *CodexReviewSource) normalizeCollection(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection,
) CodexReviewSourceOutcome {
	return reviewjournal.NormalizeCollection(s.reviewProvider(), s.cfg.Now, id, req, collection)
}

func (s *CodexReviewSource) reviewUsageMeasurements(
	events []byte,
) []exec.UsageMeasurement {
	_, usage := reviewjournal.ReviewUsageMeasurementsAt(s.reviewProvider(), s.cfg.Now, events)
	return usage
}

type codexReviewConfigurationEnvelope struct {
	Version                     string                `json:"version"`
	Topology                    string                `json:"topology"`
	ApprovedImage               string                `json:"approved_image"`
	ObserverImage               string                `json:"observer_image"`
	WorkspaceTarget             string                `json:"workspace_target"`
	WorkspaceSizeMB             int64                 `json:"workspace_size_mb"`
	ProviderEndpoints           []string              `json:"provider_endpoints"`
	Model                       string                `json:"model"`
	ReasoningEffort             string                `json:"reasoning_effort"`
	AccessTokenLifetimeFloor    int64                 `json:"access_token_lifetime_floor_ns"`
	AccessTokenRefreshThreshold int64                 `json:"access_token_refresh_threshold_ns"`
	AuthMode                    CodexAuthMode         `json:"auth_mode"`
	AuthIdentityID              domain.AuthIdentityID `json:"auth_identity_id"`
	CostOwner                   string                `json:"cost_owner"`
	CommandTemplateDigest       string                `json:"command_template_digest"`
	PromptProtocol              string                `json:"prompt_protocol"`
}

func newCodexReviewConfigurationEnvelope(
	provider reviewProvider,
	cfg CodexReviewConfig,
	workspaceSizeMB int64,
	authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (codexReviewConfigurationEnvelope, error) {
	if cfg.WorkspaceTarget == "" || !digestPinnedImagePattern.MatchString(cfg.ApprovedImage) ||
		!digestPinnedImagePattern.MatchString(cfg.ObserverImage) || cfg.Model == "" ||
		(cfg.ReasoningEffort == "" && provider.requiresReasoningEffort()) || len(cfg.ProviderEndpoints) == 0 ||
		workspaceSizeMB <= 0 || !authMode.Valid() || !provider.acceptsAuthMode(authMode) ||
		authIdentityID == "" || costOwner == "" {
		return codexReviewConfigurationEnvelope{}, ErrInvalidCodexReviewSpec
	}
	if provider.requiresExpiringCredential() &&
		(cfg.AccessTokenLifetimeFloor <= 0 || codexAuthRefreshThreshold(cfg) <= cfg.AccessTokenLifetimeFloor) {
		return codexReviewConfigurationEnvelope{}, ErrInvalidCodexReviewSpec
	}
	endpoints := slices.Clone(cfg.ProviderEndpoints)
	slices.Sort(endpoints)
	template := provider.reviewCommand(
		cfg.WorkspaceTarget, cfg.Model, cfg.ReasoningEffort, "<runtime-review-prompt>",
		"<bound-base-sha>", "<bound-head-sha>")
	return codexReviewConfigurationEnvelope{
		Version: provider.configurationVersion(), Topology: provider.TopologyVersion(),
		ApprovedImage: cfg.ApprovedImage, ObserverImage: cfg.ObserverImage,
		WorkspaceTarget: cfg.WorkspaceTarget, WorkspaceSizeMB: workspaceSizeMB,
		ProviderEndpoints: endpoints, Model: cfg.Model, ReasoningEffort: cfg.ReasoningEffort,
		AccessTokenLifetimeFloor:    int64(cfg.AccessTokenLifetimeFloor),
		AccessTokenRefreshThreshold: int64(codexAuthRefreshThreshold(cfg)), AuthMode: authMode,
		AuthIdentityID: authIdentityID, CostOwner: costOwner,
		CommandTemplateDigest: digestStrings(template),
		PromptProtocol:        provider.promptProtocol(),
	}, nil
}

func digestCodexReviewConfigurationEnvelope(
	envelope codexReviewConfigurationEnvelope,
) (domain.Digest, error) {
	body, err := json.Marshal(envelope)
	if err != nil {
		return "", err
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

func CodexReviewConfigurationDigest(
	cfg CodexReviewConfig,
	workspaceSizeMB int64,
	authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	return reviewConfigurationDigest(
		codexReviewProvider{}, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner,
	)
}

func reviewConfigurationDigest(
	provider reviewProvider,
	cfg CodexReviewConfig,
	workspaceSizeMB int64,
	authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	envelope, err := newCodexReviewConfigurationEnvelope(
		provider, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner,
	)
	if err != nil {
		return "", err
	}
	return digestCodexReviewConfigurationEnvelope(envelope)
}

func (s *CodexReviewSource) Poll(
	ctx context.Context, id domain.InvocationID,
) (exec.ReviewResult, error) {
	outcome, ready, err := s.cfg.Journal.GetCodexReviewOutcome(ctx, string(id))
	if errors.Is(err, ErrCodexReviewOutcomeNotFound) {
		if _, requestErr := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id)); requestErr != nil {
			if errors.Is(requestErr, exec.ErrUnknownInvocation) {
				return exec.ReviewResult{}, requestErr
			}
			if errors.Is(requestErr, ErrCodexReviewRequestRejected) {
				return exec.ReviewResult{}, s.rejectPersistedRequest(ctx, id, requestErr)
			}
			return exec.ReviewResult{}, codexReviewResultNotReady(requestErr)
		}
		return exec.ReviewResult{}, exec.ErrResultNotReady
	}
	if err != nil {
		if errors.Is(err, ErrCodexReviewOutcomeRejected) {
			return exec.ReviewResult{}, s.rejectPersistedOutcome(ctx, id, err)
		}
		return exec.ReviewResult{}, codexReviewResultNotReady(err)
	}
	if err := errors.Join(outcome.Validate(), outcome.VerifyCompletionEvidence(s.reviewProvider())); err != nil {
		return exec.ReviewResult{}, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureContradiction, Err: err,
		}
	}
	if outcome.InvocationID != id {
		return exec.ReviewResult{}, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureContradiction, Err: domain.ErrParentKeyMismatch,
		}
	}
	if !ready {
		return exec.ReviewResult{}, exec.ErrResultNotReady
	}
	if outcome.Result == nil {
		return exec.ReviewResult{}, errors.Join(exec.ErrNoResult,
			&exec.ReviewSourceFailure{
				Class: outcome.FailureClass, Err: errors.New(outcome.Failure), Usage: outcome.Usage,
			})
	}
	return *outcome.Result, nil
}

func codexReviewResultNotReady(err error) error {
	return errors.Join(exec.ErrResultNotReady, &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureTransient,
		Err:   err,
	})
}

func (s *CodexReviewSource) Verify(
	ctx context.Context, id domain.InvocationID, expectedBase, expectedHead string,
) error {
	request, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id))
	if err != nil {
		if errors.Is(err, exec.ErrUnknownInvocation) {
			return err
		}
		if errors.Is(err, ErrCodexReviewRequestRejected) {
			return s.rejectPersistedRequest(ctx, id, err)
		}
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	}
	if err := request.Validate(); err != nil {
		return s.rejectPersistedRequest(ctx, id, err)
	}
	result, err := s.Poll(ctx, id)
	if err != nil {
		return err
	}
	if result.InvocationID != id || request.BaseSHA != result.BaseSHA ||
		request.HeadSHA != result.HeadSHA ||
		request.Instructions.ResultDigest != result.InstructionDigest {
		return domain.ErrParentKeyMismatch
	}
	if result.BaseSHA != expectedBase || result.HeadSHA != expectedHead {
		return exec.ErrStaleHead
	}
	return nil
}

func (s *CodexReviewSource) VerifyRequestAuthority(
	ctx context.Context, id domain.InvocationID, expected domain.Digest,
) error {
	request, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id))
	if err != nil {
		if errors.Is(err, exec.ErrUnknownInvocation) {
			return err
		}
		if errors.Is(err, ErrCodexReviewRequestRejected) {
			return s.rejectPersistedRequest(ctx, id, err)
		}
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	}
	authority, err := request.AuthorityDigest()
	if err != nil || authority != expected {
		if reconcileErr := s.reconcileRejectedRequest(ctx, id); reconcileErr != nil {
			return reconcileErr
		}
		return &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureContradiction,
			Err:   errors.Join(err, domain.ErrParentKeyMismatch),
		}
	}
	if _, err := s.reconstructReviewInstructions(ctx, request.Instructions); err != nil {
		class := classifyCodexInstructionMaterializationFailure(err)
		if class == domain.ReviewFailureContradiction {
			if reconcileErr := s.reconcileRejectedRequest(ctx, id); reconcileErr != nil {
				return reconcileErr
			}
		}
		return &exec.ReviewSourceFailure{
			Class: class,
			Err:   fmt.Errorf("reconstruct review instruction authority: %w", err),
		}
	}
	return nil
}

func (s *CodexReviewSource) VerifyReviewRequestSupersession(
	ctx context.Context, id domain.InvocationID, expected exec.ReviewRequest,
) error {
	request, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id))
	if err != nil {
		if errors.Is(err, exec.ErrUnknownInvocation) {
			return err
		}
		if errors.Is(err, ErrCodexReviewRequestRejected) {
			return s.rejectPersistedRequest(ctx, id, err)
		}
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	}
	if err := request.Validate(); err != nil {
		return s.rejectPersistedRequest(ctx, id, err)
	}
	withCurrent := request
	withCurrent.Instructions = expected.Instructions
	currentAuthority, err := withCurrent.AuthorityDigest()
	expectedAuthority, expectedErr := expected.AuthorityDigest()
	if err != nil || expectedErr != nil || currentAuthority != expectedAuthority ||
		SameReviewInstructionBinding(request.Instructions, expected.Instructions) {
		return nil
	}
	if reconcileErr := s.reconcileRejectedRequest(ctx, id); reconcileErr != nil {
		return reconcileErr
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureTransient,
		Err:   exec.ErrSupersededReviewRequest,
	}
}

func (s *CodexReviewSource) rejectPersistedRequest(
	ctx context.Context, id domain.InvocationID, cause error,
) error {
	if reconcileErr := s.reconcileRejectedRequest(ctx, id); reconcileErr != nil {
		return errors.Join(reconcileErr, cause)
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureContradiction,
		Err:   errors.Join(ErrCodexReviewRequestRejected, cause),
	}
}

func (s *CodexReviewSource) rejectPersistedOutcome(
	ctx context.Context, id domain.InvocationID, cause error,
) error {
	if cleanupErr := s.finishCleanup(ctx, id, true); cleanupErr != nil {
		return &exec.ReviewSourceFailure{
			Class: classifyCodexObservationFailure(cleanupErr), Err: cleanupErr,
		}
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureContradiction,
		Err:   errors.Join(ErrCodexReviewOutcomeRejected, cause),
	}
}

func (s *CodexReviewSource) rejectedOutcomeStatus(
	ctx context.Context, id domain.InvocationID, cause error,
) (exec.Status, error) {
	err := s.rejectPersistedOutcome(ctx, id, cause)
	return "", err
}

func (s *CodexReviewSource) reconcileRejectedRequest(
	ctx context.Context, id domain.InvocationID,
) error {
	return s.reconcileAbortedRequest(ctx, id, CodexReviewSourceOutcome{
		InvocationID:  id,
		FailureClass:  domain.ReviewFailureContradiction,
		Failure:       "persisted Codex review request was rejected after launch admission; any prepared invocation is aborted",
		AbortRequired: true,
	})
}

func (s *CodexReviewSource) CancelReview(ctx context.Context, id domain.InvocationID) error {
	if !runIDPattern.MatchString(string(id)) {
		return ErrInvalidCodexReviewSpec
	}
	if _, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id)); err != nil {
		return err
	}
	return s.reconcileAbortedRequest(ctx, id, CodexReviewSourceOutcome{
		InvocationID:  id,
		FailureClass:  domain.ReviewFailureTransient,
		Failure:       "review stopped by task cancellation",
		AbortRequired: true,
	})
}

func (s *CodexReviewSource) AbortRecoveredReview(ctx context.Context, id domain.InvocationID) error {
	if !runIDPattern.MatchString(string(id)) {
		return ErrInvalidCodexReviewSpec
	}
	_, ready, err := s.cfg.Journal.GetCodexReviewOutcome(ctx, string(id))
	if err == nil && ready {
		return nil
	}
	if errors.Is(err, ErrCodexReviewOutcomeRejected) {
		if cleanupErr := s.finishCleanup(ctx, id, true); cleanupErr != nil {
			return &exec.ReviewSourceFailure{
				Class: classifyCodexObservationFailure(cleanupErr), Err: cleanupErr,
			}
		}
		return nil
	}
	if _, err := s.cfg.Journal.GetCodexReviewRequest(ctx, string(id)); errors.Is(err, exec.ErrUnknownInvocation) {
		return err
	} else if err != nil && !errors.Is(err, ErrCodexReviewRequestRejected) {
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	}
	return s.reconcileAbortedRequest(ctx, id, CodexReviewSourceOutcome{
		InvocationID:  id,
		FailureClass:  domain.ReviewFailureContradiction,
		Failure:       "review contradiction recovered by the operator; its containers were reaped",
		AbortRequired: true,
	})
}

func (s *CodexReviewSource) reconcileAbortedRequest(
	ctx context.Context, id domain.InvocationID, stopped CodexReviewSourceOutcome,
) error {
	outcome, ready, err := s.cfg.Journal.GetCodexReviewOutcome(ctx, string(id))
	if err == nil {
		if validateErr := errors.Join(outcome.Validate(), outcome.VerifyCompletionEvidence(s.reviewProvider())); validateErr != nil || outcome.InvocationID != id {
			return &exec.ReviewSourceFailure{
				Class: domain.ReviewFailureContradiction,
				Err:   errors.Join(validateErr, domain.ErrParentKeyMismatch),
			}
		}
		if ready {
			return nil
		}
	} else if !errors.Is(err, ErrCodexReviewOutcomeNotFound) {
		if errors.Is(err, ErrCodexReviewOutcomeRejected) {
			return s.rejectPersistedOutcome(ctx, id, err)
		}
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
	} else {
		if err := s.cfg.Journal.PutCodexReviewOutcome(ctx, string(id), stopped); err != nil {
			return codexReviewOutcomeWriteFailure(err)
		}
	}

	releaseRun, err := s.cfg.Lifecycle.acquireCodexReviewRun(ctx, string(id))
	if err != nil {
		return &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureTransient,
			Err:   codexReviewOperationalf("acquire Codex review rejection run gate: %v", err),
		}
	}
	defer releaseRun()
	if cleanupErr := s.finishRejectedRequestCleanup(ctx, id); cleanupErr != nil {
		return &exec.ReviewSourceFailure{
			Class: classifyCodexObservationFailure(cleanupErr), Err: cleanupErr,
		}
	}
	return nil
}

func (s *CodexReviewSource) finishRejectedRequestCleanup(
	ctx context.Context, id domain.InvocationID,
) error {
	intent, err := s.cfg.Journal.GetCodexReviewIntent(ctx, string(id))
	if errors.Is(err, ErrCodexReviewIntentNotFound) {
		if cleanupErr := s.cfg.Lifecycle.CleanupCodexReviewWorkspace(
			ctx, s.cfg.Journal, string(id),
		); cleanupErr != nil && !errors.Is(cleanupErr, ErrCodexReviewWorkspaceNotFound) {
			return cleanupErr
		}
	} else if err != nil {
		return err
	} else if intent.validateIdentity(string(id)) != nil {
		return failf(CheckControlPlaneIsolation, "persisted Codex review launch intent is invalid")
	} else {
		switch intent.State {
		case CodexReviewIntentPreparing, CodexReviewIntentPrepared, CodexReviewIntentStarting:
			if err := s.cfg.Lifecycle.recoverCodexReviewIntent(ctx, s.cfg.Review, intent, true); err != nil {
				return err
			}
		case CodexReviewIntentStarted:
			return s.finishCleanup(ctx, id, true)
		case CodexReviewIntentClosed:
			if cleanupErr := s.cfg.Lifecycle.CleanupCodexReviewWorkspace(
				ctx, s.cfg.Journal, string(id),
			); cleanupErr != nil && !errors.Is(cleanupErr, ErrCodexReviewWorkspaceNotFound) {
				return cleanupErr
			}
		}
	}
	if err := removeCodexReviewInstructionSnapshot(s.cfg.Review.InputRoot, string(id)); err != nil {
		return err
	}
	return s.cfg.Journal.MarkCodexReviewOutcomeReady(ctx, string(id))
}

func codexReviewLaunchInputs(inputs []domain.StageInputAttachment) []InputFile {
	if len(inputs) == 0 {
		return nil
	}
	files := make([]InputFile, len(inputs))
	for i, a := range inputs {
		files[i] = InputFile{Name: a.Name, Digest: a.Digest, SizeBytes: a.SizeBytes}
	}
	return files
}

func classifyCodexLaunchFailure(err error) domain.ReviewFailureClass {
	if errors.Is(err, ErrMemoryLimit) && !errors.Is(err, ErrConformance) {
		return domain.ReviewFailureConfiguration
	}
	if errors.Is(err, ErrCodexReviewOperational) {
		return domain.ReviewFailureTransient
	}
	if errors.Is(err, ErrConformance) {
		return domain.ReviewFailureContradiction
	}
	if errors.Is(err, ErrInvalidCodexReviewSpec) {
		return domain.ReviewFailureConfiguration
	}
	return domain.ReviewFailureTransient
}

func classifyCodexObservationFailure(err error) domain.ReviewFailureClass {
	if errors.Is(err, ErrMemoryLimit) && !errors.Is(err, ErrConformance) {
		return domain.ReviewFailureConfiguration
	}
	if errors.Is(err, ErrCodexReviewOperational) {
		return domain.ReviewFailureTransient
	}
	if errors.Is(err, ErrConformance) {
		return domain.ReviewFailureContradiction
	}
	return domain.ReviewFailureTransient
}
