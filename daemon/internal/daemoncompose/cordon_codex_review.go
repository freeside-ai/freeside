package daemoncompose

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

var errNoCordonedCodexCLI = errors.New("the daemon's host pins no Codex CLI for a cordoned review")

var codexCordonedReview = cordonedReviewVendor{
	credentialed: func(cfg cordonedReviewConfig) bool { return cfg.codexAccess != nil && cfg.codexIdentity != "" },
	args:         codexCordonedReviewArgs,
	launch:       launchCodexCordonedReview,
	usage:        reviewjournal.CodexReviewUsage,
	result:       reviewjournal.CodexReviewFinalMessage,
	normalize:    reviewjournal.NormalizeCodexReview,
	verify:       reviewjournal.CodexReviewSourceOutcome.VerifyCodexEvidence,
	confirm:      confirmCodexReviewConfiguration,
}

func confirmCodexReviewConfiguration(
	_ context.Context, s *cordonedReviewSource, _ domain.InvocationID, res cordon.LaunchResult,
) error {
	if res.EndedBy != cordon.EndedByExited || res.Configuration == s.cfg.configurationDigest {
		return nil
	}
	return &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureTransient,
		Err: fmt.Errorf("the review ran under configuration %q, and the approved one is %s",
			res.Configuration, s.cfg.configurationDigest),
	}
}

func codexCordonedReviewArgs(s *cordonedReviewSource, req exec.ReviewRequest, runID string) ([]string, error) {
	if !s.cfg.backend.HasCodexCLI() {
		return nil, errNoCordonedCodexCLI
	}
	if req.Admission.AuthIdentityID != s.cfg.codexIdentity {
		return nil, fmt.Errorf("the review was admitted under identity %s, and this source delivers only %s's credential",
			req.Admission.AuthIdentityID, s.cfg.codexIdentity)
	}
	paths := s.cfg.backend.CodexReviewPaths(runID)
	binding := req.Admission.AgentBinding
	return codex.CordonReviewArgs(binding.RouteModelID, binding.NativeEffort, paths.Checkout, paths.Schema)
}

func launchCodexCordonedReview(
	ctx context.Context, s *cordonedReviewSource, start cordonedReviewStart,
) (cordonedReviewLaunch, error) {
	req := start.req
	binding := req.Admission.AgentBinding
	snapshot, err := s.cfg.codexAccess(ctx, req.RunID, &credential.CodexAdmissionGeneration{
		EnrollmentID: binding.EnrollmentID, Generation: binding.EnrollmentGeneration,
	})
	if err != nil {
		return nil, &exec.ReviewSourceFailure{
			Class: credential.ClassifyCodexLaunchFailure(err),
			Err:   fmt.Errorf("identity %s's access-only snapshot: %w", s.cfg.codexIdentity, err),
		}
	}
	launch := cordon.CodexReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: start.runID,
		Repository: req.Repo, BaseRef: req.BaseRef, HeadSHA: req.HeadSHA,
		Prompt:       []byte(reviewjournal.CodexReviewPromptWithInputsAt(req, s.cfg.backend.ReviewInputDir(start.runID))),
		Instructions: start.instructions, Args: start.args, Credential: snapshot, RequireProof: true,
		Configuration: s.cfg.configurationDigest,
		Checkout:      workspaceSeeder{workspace: req.Workspace},
		Inputs:        start.inputs, InputBlobs: s.cfg.inputBlobs,
	}
	return func(ctx context.Context) (cordon.LaunchResult, error) { return s.cfg.backend.CodexReview(ctx, launch) }, nil
}
