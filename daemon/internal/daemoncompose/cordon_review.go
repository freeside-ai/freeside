package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type cordonReviewer interface {
	Review(context.Context, cordon.ReviewRequest) (cordon.LaunchResult, error)
	CodexReview(context.Context, cordon.CodexReviewRequest) (cordon.LaunchResult, error)
	CodexReviewPaths(string) cordon.CodexReviewPaths
	HasCodexCLI() bool
	AntigravityReview(context.Context, cordon.AntigravityReviewRequest) (cordon.LaunchResult, error)
	HasAntigravityCLI() bool
	AntigravityReviewMarkerPaths(string) []string
	RecoverReview(context.Context, string) (cordon.LaunchResult, error)
	Started(context.Context, string) (bool, error)
	RequestCancellation(context.Context, string) error
	ReleaseFinished(context.Context, []string) error
	ReviewInputDir(string) string
}

type cordonedReviewConfig struct {
	vendor              cordonedReviewVendor
	backend             cordonReviewer
	journal             reviewjournal.Journal
	artifacts           reviewjournal.CodexReviewInstructionArtifacts
	inputBlobs          runnerio.InputBlobSource
	admit               func(context.Context, exec.ReviewRequest) error
	readToken           func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error)
	codexAccess         codexAccessFunc
	codexIdentity       domain.AuthIdentityID
	antigravity         *antigravityReviews
	prove               func(context.Context) error
	settle              func(context.Context, error) error
	configurationDigest domain.Digest
	holdBeforeLift      *atomic.Bool
	updateDrainInForce  func(context.Context) (bool, error)
	now                 func() time.Time
	logger              *slog.Logger
}

type runningReview struct {
	stopLaunch context.CancelFunc
	stopped    bool
}

type cordonedReviewSource struct {
	cfg           cordonedReviewConfig
	beginTaskWork func(context.Context, domain.RunID) (context.Context, func(), error)
	mu            sync.Mutex
	running       map[domain.InvocationID]runningReview
}

var (
	_ exec.ReviewSource                      = (*cordonedReviewSource)(nil)
	_ exec.ReviewRequestAuthorityVerifier    = (*cordonedReviewSource)(nil)
	_ exec.ReviewRequestSupersessionVerifier = (*cordonedReviewSource)(nil)
)

var errCordonedReviewRunNotEnded = errors.New("the cordoned review's run hasn't ended")

func newCordonedReviewSource(cfg cordonedReviewConfig) (*cordonedReviewSource, error) {
	if cfg.vendor.launch == nil || !cfg.vendor.credentialed(cfg) ||
		cfg.backend == nil || cfg.journal == nil || cfg.artifacts == nil ||
		cfg.prove == nil || cfg.settle == nil || cfg.now == nil || cfg.logger == nil ||
		cfg.configurationDigest == "" {
		return nil, errors.New("cordoned review source: incomplete configuration")
	}
	return &cordonedReviewSource{cfg: cfg, running: make(map[domain.InvocationID]runningReview)}, nil
}

func cordonedReviewRunID(id domain.InvocationID) string { return "review-" + string(id) }

func (s *cordonedReviewSource) SetTaskWorkGuard(begin func(context.Context, domain.RunID) (context.Context, func(), error)) {
	s.beginTaskWork = begin
}

func (s *cordonedReviewSource) refuseWhileHeldBeforeLift() error {
	if s.cfg.holdBeforeLift != nil && s.cfg.holdBeforeLift.Load() {
		return transientReviewFailure(errors.New("cordoned review runs stay untouched until the update drain lifts"))
	}
	return nil
}

func (s *cordonedReviewSource) RequestReview(ctx context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	if err := req.Validate(); err != nil || req.Admission.Automation != nil || !cordon.ValidRunID(cordonedReviewRunID(id)) || !req.Admission.Cordoned() ||
		req.Admission.Host() != domain.DaemonHostID {
		return &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureConfiguration,
			Err:   errors.Join(err, fmt.Errorf("cordoned review %s: the request isn't a cordoned review on the daemon's host", id)),
		}
	}
	if _, err := s.cfg.journal.GetCodexReviewRequest(ctx, string(id)); err == nil {
		return fmt.Errorf("cordoned review request %s: %w", id, exec.ErrDuplicateStart)
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		return transientReviewFailure(err)
	}
	if err := s.admit(ctx, req); err != nil {
		return err
	}
	if err := s.cfg.journal.PutCodexReviewRequest(ctx, string(id), req); err != nil {
		return transientReviewFailure(err)
	}
	return s.start(ctx, id, req)
}

func (s *cordonedReviewSource) admit(ctx context.Context, req exec.ReviewRequest) error {
	if s.cfg.admit == nil {
		return nil
	}
	if err := s.cfg.admit(ctx, req); err != nil {
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureConfiguration, Err: err}
	}
	return nil
}

func (s *cordonedReviewSource) start(ctx context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	if s.beginTaskWork != nil {
		workCtx, finish, err := s.beginTaskWork(ctx, req.RunID)
		if err != nil {
			return err
		}
		defer finish()
		ctx = workCtx
	}
	launchCtx, stopLaunch := context.WithCancel(context.WithoutCancel(ctx))
	if !s.claim(id, stopLaunch) {
		stopLaunch()
		return nil
	}
	if _, _, err := s.cfg.journal.GetCodexReviewOutcome(ctx, string(id)); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
		s.unclaim(id)
		if err == nil || errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected) {
			return nil
		}
		return transientReviewFailure(err)
	}
	launch, err := s.launchRequest(ctx, id, req)
	if err != nil {
		s.unclaim(id)
		return s.refuseStart(ctx, id, err)
	}
	go s.run(context.WithoutCancel(ctx), id, req, func(runCtx context.Context) (cordon.LaunchResult, error) {
		res, err := launch(launchCtx)
		if err != nil && !errors.Is(err, cordon.ErrDetached) {
			if settleErr := s.cfg.settle(runCtx, err); settleErr != nil {
				s.cfg.logger.Warn("settle the daemon host's proof condition after a failed review", "error", settleErr)
			}
		}
		return res, err
	})
	return nil
}

func (s *cordonedReviewSource) refuseStart(ctx context.Context, id domain.InvocationID, cause error) error {
	if exec.ClassifyReviewSourceFailure(cause) == domain.ReviewFailureTransient {
		return cause
	}
	outcome := reviewjournal.CodexReviewSourceOutcome{
		InvocationID: id, FailureClass: exec.ClassifyReviewSourceFailure(cause),
		Failure: fmt.Sprintf("the cordoned review didn't start: %v", cause),
	}
	if _, err := s.finish(ctx, id, outcome, true); err != nil {
		return transientReviewFailure(errors.Join(cause, err))
	}
	return cause
}

type cordonedReviewLaunch func(context.Context) (cordon.LaunchResult, error)

type cordonedReviewStart struct {
	req          exec.ReviewRequest
	runID        string
	instructions []byte
	args         []string
	inputs       []runnerio.InputFile
}

type cordonedReviewVendor struct {
	credentialed func(cordonedReviewConfig) bool
	args         func(*cordonedReviewSource, exec.ReviewRequest, string) ([]string, error)
	launch       func(context.Context, *cordonedReviewSource, cordonedReviewStart) (cordonedReviewLaunch, error)
	usage        func([]byte, time.Time) []exec.UsageMeasurement
	result       func([]byte) []byte
	normalize    func(domain.InvocationID, exec.ReviewRequest, reviewjournal.CodexReviewCollection, func() time.Time) reviewjournal.CodexReviewSourceOutcome
	verify       func(reviewjournal.CodexReviewSourceOutcome) error
	confirm      func(context.Context, *cordonedReviewSource, domain.InvocationID, cordon.LaunchResult) error
}

var claudeCordonedReview = cordonedReviewVendor{
	credentialed: func(cfg cordonedReviewConfig) bool { return cfg.readToken != nil },
	args: func(_ *cordonedReviewSource, req exec.ReviewRequest, _ string) ([]string, error) {
		return claude.CordonReviewArgs(req.Admission.AgentBinding.RouteModelID, req.Admission.AgentBinding.NativeEffort)
	},
	launch:    launchClaudeCordonedReview,
	usage:     reviewjournal.ClaudeReviewUsage,
	result:    reviewjournal.ClaudeReviewStructuredOutput,
	normalize: reviewjournal.NormalizeClaudeReview,
	verify:    reviewjournal.CodexReviewSourceOutcome.VerifyClaudeEvidence,
}

func (s *cordonedReviewSource) launchRequest(
	ctx context.Context, id domain.InvocationID, req exec.ReviewRequest,
) (cordonedReviewLaunch, error) {
	instructions, class, err := reviewjournal.ReconstructReviewInstructions(ctx, s.cfg.artifacts, req.Instructions)
	if err != nil {
		return nil, &exec.ReviewSourceFailure{
			Class: class, Err: fmt.Errorf("reconstruct the review's instructions: %w", err),
		}
	}
	runID := cordonedReviewRunID(id)
	args, err := s.cfg.vendor.args(s, req, runID)
	if err != nil {
		return nil, &exec.ReviewSourceFailure{Class: domain.ReviewFailureConfiguration, Err: err}
	}
	if err := s.cfg.prove(ctx); err != nil {
		return nil, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureTransient, Err: fmt.Errorf("prove the daemon host's cordon: %w", err),
		}
	}
	inputs := make([]runnerio.InputFile, len(req.Inputs))
	for i, a := range req.Inputs {
		inputs[i] = runnerio.InputFile{Name: a.Name, Digest: a.Digest, SizeBytes: a.SizeBytes}
	}
	return s.cfg.vendor.launch(ctx, s, cordonedReviewStart{
		req: req, runID: runID, instructions: instructions, args: args, inputs: inputs,
	})
}

func launchClaudeCordonedReview(
	ctx context.Context, s *cordonedReviewSource, start cordonedReviewStart,
) (cordonedReviewLaunch, error) {
	req, binding := start.req, start.req.Admission.AgentBinding
	token, err := s.cfg.readToken(ctx, binding.EnrollmentID, binding.EnrollmentGeneration)
	if err != nil {
		return nil, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureConfiguration,
			Err:   fmt.Errorf("enrollment %s generation %d: %w", binding.EnrollmentID, binding.EnrollmentGeneration, err),
		}
	}
	launch := cordon.ReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: start.runID,
		Repository: req.Repo, BaseRef: req.BaseRef, HeadSHA: req.HeadSHA,
		Prompt:       []byte(reviewjournal.ClaudeReviewPromptWithInputsAt(req, s.cfg.backend.ReviewInputDir(start.runID))),
		Instructions: start.instructions, Args: start.args, Token: token, RequireProof: true,
		Configuration: s.cfg.configurationDigest,
		Checkout:      workspaceSeeder{workspace: req.Workspace},
		Inputs:        start.inputs, InputBlobs: s.cfg.inputBlobs,
	}
	return func(ctx context.Context) (cordon.LaunchResult, error) { return s.cfg.backend.Review(ctx, launch) }, nil
}

func (s *cordonedReviewSource) claim(id domain.InvocationID, stopLaunch context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[id]; ok {
		return false
	}
	s.running[id] = runningReview{stopLaunch: stopLaunch}
	return true
}

func (s *cordonedReviewSource) unclaim(id domain.InvocationID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.running[id]
	if entry.stopLaunch != nil {
		entry.stopLaunch()
	}
	delete(s.running, id)
	return entry.stopped
}

func (s *cordonedReviewSource) stopRunning(id domain.InvocationID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.running[id]
	if !ok {
		return false
	}
	entry.stopped = true
	s.running[id] = entry
	if entry.stopLaunch != nil {
		entry.stopLaunch()
	}
	return true
}

func (s *cordonedReviewSource) isStopped(id domain.InvocationID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[id].stopped
}

func (s *cordonedReviewSource) isRunning(id domain.InvocationID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.running[id]
	return ok
}

func (s *cordonedReviewSource) run(
	ctx context.Context, id domain.InvocationID, req exec.ReviewRequest,
	launch func(context.Context) (cordon.LaunchResult, error),
) {
	var keptUnderDrain bool
	defer func() {
		if s.unclaim(id) && keptUnderDrain {
			if err := s.release(context.WithoutCancel(ctx), id); err != nil {
				s.cfg.logger.Warn("release a stopped cordoned review", "invocation", id, "error", err)
			}
		}
	}()
	res, err := launch(ctx)
	if errors.Is(err, cordon.ErrDetached) {
		return
	}
	if err != nil {
		started, startedErr := s.cfg.backend.Started(ctx, cordonedReviewRunID(id))
		if startedErr != nil || started {
			res, err = s.cfg.backend.RecoverReview(ctx, cordonedReviewRunID(id))
			if errors.Is(err, cordon.ErrDetached) {
				return
			}
		}
	}
	keptUnderDrain, err = s.finish(ctx, id, s.outcome(ctx, id, req, res, err), req.Admission.Automation == nil)
	if err != nil {
		s.cfg.logger.Warn("finish a cordoned review", "invocation", id, "error", err)
	}
}

func (s *cordonedReviewSource) outcome(
	ctx context.Context, id domain.InvocationID, req exec.ReviewRequest, res cordon.LaunchResult, launchErr error,
) reviewjournal.CodexReviewSourceOutcome {
	failed := func(class domain.ReviewFailureClass, format string, args ...any) reviewjournal.CodexReviewSourceOutcome {
		return reviewjournal.CodexReviewSourceOutcome{InvocationID: id, FailureClass: class, Failure: fmt.Sprintf(format, args...)}
	}
	if launchErr != nil {
		class := domain.ReviewFailureTransient
		var refused *exec.ReviewSourceFailure
		if errors.As(launchErr, &refused) {
			class = refused.Class
		}
		return failed(class, "the cordoned review didn't run to its end: %v", launchErr)
	}
	events, err := readReviewTranscript(res.TranscriptPath)
	if err != nil {
		return failed(domain.ReviewFailureContradiction, "read the cordoned review's transcript: %v", err)
	}
	usage := s.cfg.vendor.usage(events, s.cfg.now().UTC())
	if s.cfg.vendor.confirm != nil {
		if err := s.cfg.vendor.confirm(ctx, s, id, res); err != nil {
			outcome := failed(exec.ClassifyReviewSourceFailure(err), "the cordoned review's answer was discarded: %v", err)
			outcome.Usage = usage
			return outcome
		}
	}
	if res.EndedBy != cordon.EndedByExited {
		outcome := failed(domain.ReviewFailureTransient, "the cordoned review ended by %s", res.EndedBy)
		outcome.Usage = usage
		return outcome
	}
	if res.Configuration != s.cfg.configurationDigest {
		outcome := failed(domain.ReviewFailureTransient,
			"the cordoned review's answer was discarded: the review ran under configuration %q, and the approved one is %s",
			res.Configuration, s.cfg.configurationDigest)
		outcome.Usage = usage
		return outcome
	}
	result := s.cfg.vendor.result(events)
	if len(result) > reviewjournal.MaxReviewResultBytes || res.ExitCode < 0 || res.ExitCode > 255 {
		outcome := failed(domain.ReviewFailureContradiction, "the cordoned review returned an out-of-bounds result")
		outcome.Usage = usage
		return outcome
	}
	outcome := s.cfg.vendor.normalize(id, req, reviewjournal.CodexReviewCollection{
		ExitStatus: res.ExitCode, Result: result, Events: events, ConfigurationDigest: res.Configuration,
	}, s.cfg.now)
	if err := errors.Join(s.cfg.vendor.verify(outcome), outcome.VerifyReturnedAdmission(req)); err != nil || outcome.InvocationID != id {
		if outcome.Result != nil {
			usage = outcome.Result.Usage
		}
		return reviewjournal.CodexReviewSourceOutcome{
			InvocationID: id, FailureClass: domain.ReviewFailureContradiction,
			Failure: fmt.Sprintf("the cordoned review returned an invalid collected result: %v", err),
			Usage:   usage,
		}
	}
	return outcome
}

func readReviewTranscript(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > reviewjournal.MaxReviewEventsBytes {
		return nil, fmt.Errorf("the transcript isn't a regular file within %d bytes", reviewjournal.MaxReviewEventsBytes)
	}
	f, err := os.Open(path) //nolint:gosec // G304: a path the cordon derived from its runs root
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(io.LimitReader(f, reviewjournal.MaxReviewEventsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > reviewjournal.MaxReviewEventsBytes {
		return nil, fmt.Errorf("the transcript grew past %d bytes", reviewjournal.MaxReviewEventsBytes)
	}
	return body, nil
}

func (s *cordonedReviewSource) finish(
	ctx context.Context, id domain.InvocationID, outcome reviewjournal.CodexReviewSourceOutcome, canHandOver bool,
) (keptUnderDrain bool, err error) {
	existing, _, err := s.cfg.journal.GetCodexReviewOutcome(ctx, string(id))
	switch {
	case errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound):
		if err := s.cfg.journal.PutCodexReviewOutcome(ctx, string(id), outcome); err != nil {
			return false, fmt.Errorf("persist the cordoned review's outcome: %w", err)
		}
		existing = outcome
	case err != nil:
		return false, err
	}
	if canHandOver && !existing.AbortRequired && !s.isStopped(id) && s.cfg.updateDrainInForce != nil {
		draining, err := s.cfg.updateDrainInForce(ctx)
		if err != nil {
			return false, fmt.Errorf("check update drain before releasing cordoned review: %w", err)
		}
		if draining {
			return true, nil
		}
	}
	return false, s.release(ctx, id)
}

func (s *cordonedReviewSource) release(ctx context.Context, id domain.InvocationID) error {
	runID := cordonedReviewRunID(id)
	if err := s.cfg.backend.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	started, err := s.cfg.backend.Started(ctx, runID)
	if err != nil {
		return err
	}
	if started {
		return errCordonedReviewRunNotEnded
	}
	if s.cfg.antigravity != nil {
		if err := s.cfg.antigravity.release(ctx, id); err != nil {
			return err
		}
	}
	return s.cfg.journal.MarkCodexReviewOutcomeReady(ctx, string(id))
}

func (s *cordonedReviewSource) Inspect(ctx context.Context, id domain.InvocationID) (exec.Status, error) {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return "", err
	}
	outcome, ready, err := s.cfg.journal.GetCodexReviewOutcome(ctx, string(id))
	if err == nil {
		if err := s.validOutcome(id, outcome); err != nil {
			return "", err
		}
		if !ready {
			if s.isRunning(id) {
				return exec.StatusRunning, nil
			}
			if err := s.endAndRelease(ctx, id); err != nil {
				return "", err
			}
		}
		if outcome.Result != nil && outcome.Result.ConfigurationDigest == s.cfg.configurationDigest {
			return exec.StatusCompleted, nil
		}
		return exec.StatusFailed, nil
	}
	if errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected) {
		return "", s.rejectedOutcome(ctx, id, err)
	}
	if !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
		return "", transientReviewFailure(err)
	}
	request, err := s.request(ctx, id)
	if err != nil {
		return "", err
	}
	if s.isRunning(id) {
		return exec.StatusRunning, nil
	}
	started, err := s.cfg.backend.Started(ctx, cordonedReviewRunID(id))
	if err != nil {
		return "", transientReviewFailure(err)
	}
	if !started {
		if request.Admission.Automation != nil {
			return "", exec.ErrUnknownInvocation
		}
		if err := s.admit(ctx, request); err != nil {
			return "", s.refuseStart(ctx, id, err)
		}
		if err := s.start(ctx, id, request); err != nil {
			return "", err
		}
		return exec.StatusRunning, nil
	}
	if s.claim(id, nil) {
		go func() {
			runCtx := context.WithoutCancel(ctx)
			if request.Admission.Automation != nil {
				stop := s.limitOccurrenceReview(runCtx, id, request.Admission.Automation.Deadline)
				defer stop()
			}
			s.run(runCtx, id, request, func(runCtx context.Context) (cordon.LaunchResult, error) {
				return s.cfg.backend.RecoverReview(runCtx, cordonedReviewRunID(id))
			})
		}()
	}
	return exec.StatusRunning, nil
}

func (s *cordonedReviewSource) endAndRelease(ctx context.Context, id domain.InvocationID) error {
	err := s.release(ctx, id)
	if errors.Is(err, errCordonedReviewRunNotEnded) {
		if cancelErr := s.cfg.backend.RequestCancellation(ctx, cordonedReviewRunID(id)); cancelErr != nil &&
			!errors.Is(cancelErr, cordon.ErrNoRun) {
			err = errors.Join(err, cancelErr)
		}
		if s.claim(id, nil) {
			go s.awaitEndAndRelease(context.WithoutCancel(ctx), id)
		}
	}
	if err != nil {
		return transientReviewFailure(err)
	}
	return nil
}

func (s *cordonedReviewSource) awaitEndAndRelease(ctx context.Context, id domain.InvocationID) {
	defer s.unclaim(id)
	_, err := s.cfg.backend.RecoverReview(ctx, cordonedReviewRunID(id))
	if err == nil {
		err = s.release(ctx, id)
	}
	if err != nil {
		s.cfg.logger.Warn("release a stopped cordoned review", "invocation", id, "error", err)
	}
}

func (s *cordonedReviewSource) validOutcome(id domain.InvocationID, outcome reviewjournal.CodexReviewSourceOutcome) error {
	if err := s.cfg.vendor.verify(outcome); err != nil {
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureContradiction, Err: err}
	}
	if outcome.InvocationID != id {
		return &exec.ReviewSourceFailure{Class: domain.ReviewFailureContradiction, Err: domain.ErrParentKeyMismatch}
	}
	return nil
}

func (s *cordonedReviewSource) request(ctx context.Context, id domain.InvocationID) (exec.ReviewRequest, error) {
	request, err := s.cfg.journal.GetCodexReviewRequest(ctx, string(id))
	if err != nil {
		if errors.Is(err, exec.ErrUnknownInvocation) {
			return exec.ReviewRequest{}, err
		}
		if errors.Is(err, reviewjournal.ErrCodexReviewRequestRejected) {
			return exec.ReviewRequest{}, s.reject(ctx, id, err)
		}
		return exec.ReviewRequest{}, transientReviewFailure(err)
	}
	if err := request.Validate(); err != nil {
		return exec.ReviewRequest{}, s.reject(ctx, id, err)
	}
	if !request.Admission.Cordoned() {
		return exec.ReviewRequest{}, s.reject(ctx, id, errors.New("the stored request isn't a cordoned review"))
	}
	return request, nil
}

func (s *cordonedReviewSource) reject(ctx context.Context, id domain.InvocationID, cause error) error {
	if err := s.stop(ctx, id, reviewjournal.CodexReviewSourceOutcome{
		InvocationID: id, FailureClass: domain.ReviewFailureContradiction,
		Failure:       "persisted cordoned review request was rejected; its run is canceled",
		AbortRequired: true,
	}); err != nil {
		return errors.Join(err, cause)
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureContradiction, Err: errors.Join(reviewjournal.ErrCodexReviewRequestRejected, cause),
	}
}

func (s *cordonedReviewSource) stop(ctx context.Context, id domain.InvocationID, stopped reviewjournal.CodexReviewSourceOutcome) error {
	outcome, ready, err := s.cfg.journal.GetCodexReviewOutcome(ctx, string(id))
	switch {
	case err == nil:
		if err := s.validOutcome(id, outcome); err != nil {
			return err
		}
		if ready {
			return nil
		}
	case errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected):
		return s.rejectedOutcome(ctx, id, err)
	case errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound):
		if err := s.cfg.journal.PutCodexReviewOutcome(ctx, string(id), stopped); err != nil {
			return transientReviewFailure(fmt.Errorf("persist the cordoned review's outcome: %w", err))
		}
	default:
		return transientReviewFailure(err)
	}
	if err := s.cfg.backend.RequestCancellation(ctx, cordonedReviewRunID(id)); err != nil && !errors.Is(err, cordon.ErrNoRun) {
		return transientReviewFailure(err)
	}
	if s.stopRunning(id) {
		return nil
	}
	return s.endAndRelease(ctx, id)
}

func (s *cordonedReviewSource) rejectedOutcome(ctx context.Context, id domain.InvocationID, cause error) error {
	if err := s.cfg.backend.RequestCancellation(ctx, cordonedReviewRunID(id)); err != nil && !errors.Is(err, cordon.ErrNoRun) {
		return transientReviewFailure(errors.Join(err, cause))
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureContradiction, Err: errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, cause),
	}
}

func (s *cordonedReviewSource) Poll(ctx context.Context, id domain.InvocationID) (exec.ReviewResult, error) {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return exec.ReviewResult{}, err
	}
	outcome, ready, err := s.cfg.journal.GetCodexReviewOutcome(ctx, string(id))
	if errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
		if _, err := s.request(ctx, id); err != nil {
			if errors.Is(err, exec.ErrUnknownInvocation) {
				return exec.ReviewResult{}, err
			}
			return exec.ReviewResult{}, errors.Join(exec.ErrResultNotReady, err)
		}
		return exec.ReviewResult{}, exec.ErrResultNotReady
	}
	if errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected) {
		return exec.ReviewResult{}, s.rejectedOutcome(ctx, id, err)
	}
	if err != nil {
		return exec.ReviewResult{}, errors.Join(exec.ErrResultNotReady, transientReviewFailure(err))
	}
	if err := s.validOutcome(id, outcome); err != nil {
		return exec.ReviewResult{}, err
	}
	if !ready {
		return exec.ReviewResult{}, exec.ErrResultNotReady
	}
	if outcome.Result == nil {
		return exec.ReviewResult{}, errors.Join(exec.ErrNoResult, &exec.ReviewSourceFailure{
			Class: outcome.FailureClass, Err: errors.New(outcome.Failure), Usage: outcome.Usage,
		})
	}
	if outcome.Result.ConfigurationDigest != s.cfg.configurationDigest {
		return exec.ReviewResult{}, errors.Join(exec.ErrNoResult, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureTransient,
			Err: fmt.Errorf("the cordoned review's answer was discarded: the review ran under configuration %q, and the approved one is %s",
				outcome.Result.ConfigurationDigest, s.cfg.configurationDigest),
			Usage: outcome.Result.Usage,
		})
	}
	return *outcome.Result, nil
}

func (s *cordonedReviewSource) Verify(ctx context.Context, id domain.InvocationID, expectedBase, expectedHead string) error {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	request, err := s.request(ctx, id)
	if err != nil {
		return err
	}
	result, err := s.Poll(ctx, id)
	if err != nil {
		return err
	}
	if result.InvocationID != id || request.BaseSHA != result.BaseSHA || request.HeadSHA != result.HeadSHA ||
		request.Instructions.ResultDigest != result.InstructionDigest {
		return domain.ErrParentKeyMismatch
	}
	if result.BaseSHA != expectedBase || result.HeadSHA != expectedHead {
		return exec.ErrStaleHead
	}
	return nil
}

func (s *cordonedReviewSource) VerifyRequestAuthority(ctx context.Context, id domain.InvocationID, expected domain.Digest) error {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	request, err := s.request(ctx, id)
	if err != nil {
		return err
	}
	authority, err := request.AuthorityDigest()
	if err != nil || authority != expected {
		return s.reject(ctx, id, errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if _, class, err := reviewjournal.ReconstructReviewInstructions(ctx, s.cfg.artifacts, request.Instructions); err != nil {
		if class == domain.ReviewFailureContradiction {
			return s.reject(ctx, id, err)
		}
		return &exec.ReviewSourceFailure{Class: class, Err: fmt.Errorf("reconstruct review instruction authority: %w", err)}
	}
	return nil
}

func (s *cordonedReviewSource) VerifyReviewRequestSupersession(
	ctx context.Context, id domain.InvocationID, expected exec.ReviewRequest,
) error {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	request, err := s.request(ctx, id)
	if err != nil {
		return err
	}
	withCurrent := request
	withCurrent.Instructions = expected.Instructions
	currentAuthority, err := withCurrent.AuthorityDigest()
	expectedAuthority, expectedErr := expected.AuthorityDigest()
	if err != nil || expectedErr != nil || currentAuthority != expectedAuthority ||
		reviewjournal.SameReviewInstructionBinding(request.Instructions, expected.Instructions) {
		return nil
	}
	if err := s.stop(ctx, id, reviewjournal.CodexReviewSourceOutcome{
		InvocationID: id, FailureClass: domain.ReviewFailureContradiction,
		Failure:       "persisted cordoned review request was superseded; its run is canceled",
		AbortRequired: true,
	}); err != nil {
		return err
	}
	return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: exec.ErrSupersededReviewRequest}
}

func (s *cordonedReviewSource) CancelReview(ctx context.Context, id domain.InvocationID) error {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	if _, err := s.cfg.journal.GetCodexReviewRequest(ctx, string(id)); err != nil {
		return err
	}
	return s.stop(ctx, id, reviewjournal.CodexReviewSourceOutcome{
		InvocationID: id, FailureClass: domain.ReviewFailureTransient,
		Failure: "review stopped by task cancellation", AbortRequired: true,
	})
}

func (s *cordonedReviewSource) AbortRecoveredReview(ctx context.Context, id domain.InvocationID) error {
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	if _, err := s.cfg.journal.GetCodexReviewRequest(ctx, string(id)); errors.Is(err, exec.ErrUnknownInvocation) {
		return err
	} else if err != nil && !errors.Is(err, reviewjournal.ErrCodexReviewRequestRejected) {
		return transientReviewFailure(err)
	}
	return s.stop(ctx, id, reviewjournal.CodexReviewSourceOutcome{
		InvocationID: id, FailureClass: domain.ReviewFailureContradiction,
		Failure:       "review contradiction recovered by the operator; its cordoned run was canceled",
		AbortRequired: true,
	})
}

func transientReviewFailure(err error) error {
	return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
}

var cordonedReviewVendors = map[domain.AgentVendor]cordonedReviewVendor{
	domain.AgentVendorClaude:      claudeCordonedReview,
	domain.AgentVendorCodex:       codexCordonedReview,
	domain.AgentVendorAntigravity: antigravityCordonedReview,
}

type noWardedReview struct {
	harness domain.HarnessClientKind
	intents wardedReviewIntents
}

type wardedReviewIntents interface {
	GetCodexReviewIntent(context.Context, string) (store.CodexReviewOpaqueRecord, error)
}

type storedReviewIntents struct{ store *store.Store }

func (s storedReviewIntents) GetCodexReviewIntent(ctx context.Context, id string) (store.CodexReviewOpaqueRecord, error) {
	var record store.CodexReviewOpaqueRecord
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewIntent(ctx, id)
		return err
	})
	return record, err
}

var _ exec.ReviewSource = noWardedReview{}

func (r noWardedReview) refusal() error {
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureConfiguration,
		Err:   fmt.Errorf("harness client %s reviews only under the cordon, and the review wasn't admitted there", r.harness),
	}
}

func (r noWardedReview) launchRefusal() error {
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureConfiguration, Err: errors.Join(domain.ErrWardRetired, r.refusal()),
	}
}

func (r noWardedReview) RequestReview(context.Context, domain.InvocationID, exec.ReviewRequest) error {
	return r.launchRefusal()
}

func (r noWardedReview) Inspect(ctx context.Context, id domain.InvocationID) (exec.Status, error) {
	if _, err := r.intents.GetCodexReviewIntent(ctx, string(id)); errors.Is(err, store.ErrNotFound) {
		return "", r.launchRefusal()
	}
	return "", r.refusal()
}

func (r noWardedReview) Poll(context.Context, domain.InvocationID) (exec.ReviewResult, error) {
	return exec.ReviewResult{}, r.refusal()
}

func (r noWardedReview) Verify(context.Context, domain.InvocationID, string, string) error {
	return r.refusal()
}

func (r noWardedReview) VerifyRequestAuthority(context.Context, domain.InvocationID, domain.Digest) error {
	return r.launchRefusal()
}

func (r noWardedReview) CancelReview(ctx context.Context, id domain.InvocationID) error {
	return r.requireNoOpenWardReview(ctx, id)
}

func (r noWardedReview) AbortRecoveredReview(ctx context.Context, id domain.InvocationID) error {
	return r.requireNoOpenWardReview(ctx, id)
}

func (r noWardedReview) requireNoOpenWardReview(ctx context.Context, id domain.InvocationID) error {
	intent, err := r.intents.GetCodexReviewIntent(ctx, string(id))
	if errors.Is(err, store.ErrNotFound) ||
		(err == nil && intent.State == closedReviewIntent) {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("ward review %s from before this build hasn't ended; finish or stop it with the previous Freeside build", id)
	}
	return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
}

type reviewSourceByClass struct {
	warded    exec.ReviewSource
	cordoned  *cordonedReviewSource
	admission func(context.Context, domain.InvocationID) (domain.ReviewAdmission, bool, error)
}

var (
	_ exec.ReviewSource                      = (*reviewSourceByClass)(nil)
	_ exec.ReviewRequestAuthorityVerifier    = (*reviewSourceByClass)(nil)
	_ exec.ReviewRequestSupersessionVerifier = (*reviewSourceByClass)(nil)
)

func storedReviewAdmission(
	st *store.Store,
) func(context.Context, domain.InvocationID) (domain.ReviewAdmission, bool, error) {
	return func(ctx context.Context, id domain.InvocationID) (domain.ReviewAdmission, bool, error) {
		var admission domain.ReviewAdmission
		err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			admission, err = tx.GetReviewAdmission(ctx, id)
			return err
		})
		if errors.Is(err, store.ErrNotFound) {
			return domain.ReviewAdmission{}, false, nil
		}
		return admission, err == nil, err
	}
}

func (r *reviewSourceByClass) sourceFor(ctx context.Context, id domain.InvocationID) (exec.ReviewSource, error) {
	admission, found, err := r.admission(ctx, id)
	if err != nil {
		return nil, transientReviewFailure(fmt.Errorf("read review %s's admission: %w", id, err))
	}
	if found && admission.Cordoned() {
		return r.cordoned, nil
	}
	return r.warded, nil
}

func (r *reviewSourceByClass) SetTaskWorkGuard(begin func(context.Context, domain.RunID) (context.Context, func(), error)) {
	if guarded, ok := r.warded.(interface {
		SetTaskWorkGuard(func(context.Context, domain.RunID) (context.Context, func(), error))
	}); ok {
		guarded.SetTaskWorkGuard(begin)
	}
	r.cordoned.SetTaskWorkGuard(begin)
}

func (r *reviewSourceByClass) RequestReview(ctx context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	if req.Admission.Cordoned() {
		return r.cordoned.RequestReview(ctx, id, req)
	}
	return r.warded.RequestReview(ctx, id, req)
}

func (r *reviewSourceByClass) Inspect(ctx context.Context, id domain.InvocationID) (exec.Status, error) {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return "", err
	}
	return source.Inspect(ctx, id)
}

func (r *reviewSourceByClass) Poll(ctx context.Context, id domain.InvocationID) (exec.ReviewResult, error) {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return exec.ReviewResult{}, err
	}
	return source.Poll(ctx, id)
}

func (r *reviewSourceByClass) Verify(ctx context.Context, id domain.InvocationID, expectedBase, expectedHead string) error {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return err
	}
	return source.Verify(ctx, id, expectedBase, expectedHead)
}

func (r *reviewSourceByClass) VerifyRequestAuthority(ctx context.Context, id domain.InvocationID, expected domain.Digest) error {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return err
	}
	verifier, ok := source.(exec.ReviewRequestAuthorityVerifier)
	if !ok {
		return errors.New("review source verifies no request authority")
	}
	return verifier.VerifyRequestAuthority(ctx, id, expected)
}

func (r *reviewSourceByClass) VerifyReviewRequestSupersession(
	ctx context.Context, id domain.InvocationID, expected exec.ReviewRequest,
) error {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return err
	}
	verifier, ok := source.(exec.ReviewRequestSupersessionVerifier)
	if !ok {
		return nil
	}
	return verifier.VerifyReviewRequestSupersession(ctx, id, expected)
}

func (r *reviewSourceByClass) CancelReview(ctx context.Context, id domain.InvocationID) error {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return err
	}
	adapter, ok := source.(interface {
		CancelReview(context.Context, domain.InvocationID) error
	})
	if !ok {
		return errors.New("review source has no owned cancellation adapter")
	}
	return adapter.CancelReview(ctx, id)
}

func (r *reviewSourceByClass) AbortRecoveredReview(ctx context.Context, id domain.InvocationID) error {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return err
	}
	adapter, ok := source.(interface {
		AbortRecoveredReview(context.Context, domain.InvocationID) error
	})
	if !ok {
		return errors.New("review source has no recovered-review abort adapter")
	}
	return adapter.AbortRecoveredReview(ctx, id)
}

func (r *reviewSourceByClass) ReadLiveReviewTranscript(
	ctx context.Context, id domain.InvocationID, offset int64, maxBytes int,
) ([]byte, error) {
	source, err := r.sourceFor(ctx, id)
	if err != nil {
		return nil, err
	}
	reader, ok := source.(interface {
		ReadLiveReviewTranscript(context.Context, domain.InvocationID, int64, int) ([]byte, error)
	})
	if !ok {
		return nil, runnerio.ErrNoLiveWriter
	}
	return reader.ReadLiveReviewTranscript(ctx, id, offset, maxBytes)
}
