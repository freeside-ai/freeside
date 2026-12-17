package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errNoCordonedAntigravityCLI = errors.New("the daemon's host pins no Antigravity CLI for a cordoned review")

var antigravityCordonedReview = cordonedReviewVendor{
	credentialed: func(cfg cordonedReviewConfig) bool { return cfg.antigravity != nil && cfg.antigravity.public != nil },
	args:         antigravityCordonedReviewArgs,
	launch:       launchAntigravityCordonedReview,
	usage:        reviewjournal.AntigravityReviewUsage,
	result:       reviewjournal.AntigravityReviewResultLine,
	normalize:    reviewjournal.NormalizeAntigravityReview,
	verify:       reviewjournal.CodexReviewSourceOutcome.VerifyAntigravityEvidence,
	confirm: func(ctx context.Context, s *cordonedReviewSource, id domain.InvocationID, res cordon.LaunchResult) error {
		return s.cfg.antigravity.confirm(ctx, id, res)
	},
}

func antigravityCordonedReviewArgs(s *cordonedReviewSource, req exec.ReviewRequest, _ string) ([]string, error) {
	if !s.cfg.backend.HasAntigravityCLI() {
		return nil, errNoCordonedAntigravityCLI
	}
	binding := req.Admission.AgentBinding
	if effort, ok := domain.AntigravityModelEffort(binding.RouteModelID); ok && effort != binding.NativeEffort {
		return nil, fmt.Errorf("the review was admitted at effort %s, but model %s runs at %s",
			binding.NativeEffort, binding.RouteModelID, effort)
	}
	return nil, nil
}

func launchAntigravityCordonedReview(
	ctx context.Context, s *cordonedReviewSource, start cordonedReviewStart,
) (cordonedReviewLaunch, error) {
	req, reviews := start.req, s.cfg.antigravity
	if err := reviews.public(ctx, req.RepositoryID); err != nil {
		return nil, antigravityReviewFailure(err)
	}
	hold, err := reviews.acquire(ctx, req.Admission, domain.InvocationID(start.runID))
	if err != nil {
		return nil, antigravityReviewFailure(err)
	}
	launch := cordon.AntigravityReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: start.runID,
		Repository: req.Repo, BaseRef: req.BaseRef, HeadSHA: req.HeadSHA,
		Prompt:       []byte(reviewjournal.CodexReviewPromptWithInputsAt(req, s.cfg.backend.ReviewInputDir(start.runID))),
		Instructions: start.instructions, Model: req.Admission.AgentBinding.RouteModelID, Home: hold.home,
		RequireProof: true, Checkout: workspaceSeeder{workspace: req.Workspace},
		Inputs: start.inputs, InputBlobs: s.cfg.inputBlobs,
	}
	return func(ctx context.Context) (cordon.LaunchResult, error) {
		res, err := s.cfg.backend.AntigravityReview(ctx, launch)
		if errors.Is(err, cordon.ErrAntigravitySignedOut) {
			err = reviews.homes.confirm(context.WithoutCancel(ctx), hold, true)
		}
		if err != nil {
			return res, antigravityReviewFailure(err)
		}
		return res, nil
	}, nil
}

func antigravityReviewFailure(err error) error {
	class := domain.ReviewFailureTransient
	for _, refused := range []error{
		domain.ErrNoAntigravitySignIn, domain.ErrAntigravityCallNotApproved, domain.ErrEnrollmentPairing,
		cordon.ErrAntigravitySignedOut, cordon.ErrAntigravityHome, cordon.ErrAntigravityHomeNotSetUp,
		cordon.ErrAntigravityTrustedWorkspace, cordon.ErrAntigravityCreditsOn, cordon.ErrAntigravityCheckout,
		cordon.ErrNoAntigravityCLI, errAntigravityPrivateContent,
	} {
		if errors.Is(err, refused) {
			class = domain.ReviewFailureConfiguration
		}
	}
	return &exec.ReviewSourceFailure{Class: class, Err: err}
}

type antigravityReviews struct {
	homes    antigravityHomes
	admitted func(context.Context, domain.InvocationID) (domain.ReviewAdmission, bool, error)
	public   publicRepositoryCheck
}

func newAntigravityReviews(st *store.Store, now func() time.Time) *antigravityReviews {
	return &antigravityReviews{
		homes: antigravityHomes{store: st, now: now}, admitted: storedReviewAdmission(st),
		public: anonymousPublicRepositoryCheck(&http.Client{Timeout: 30 * time.Second}, DefaultGitHubAPIBase),
	}
}

func (r *antigravityReviews) acquire(
	ctx context.Context, admission domain.ReviewAdmission, holder domain.InvocationID,
) (antigravityHold, error) {
	binding := admission.AgentBinding
	if err := r.releaseHolder(ctx, binding.EnrollmentID, admission.Host(), holder); err != nil {
		return antigravityHold{}, err
	}
	return r.homes.acquire(ctx, antigravitySignIn{
		enrollment: binding.EnrollmentID, identity: admission.AuthIdentityID,
		host: admission.Host(), generation: binding.EnrollmentGeneration,
	}, domain.AntigravityCallReview, holder, antigravityUntilReleased)
}

func (r *antigravityReviews) confirm(ctx context.Context, id domain.InvocationID, res cordon.LaunchResult) error {
	signedOut, err := cordon.AntigravitySignedOut(res)
	if err != nil {
		return transientReviewFailure(err)
	}
	admission, err := r.admission(ctx, id)
	if err != nil {
		return transientReviewFailure(err)
	}
	var held domain.CLIHeldHomeHold
	if err := r.homes.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		held, err = tx.GetCLIHeldHomeHold(ctx, admission.AgentBinding.EnrollmentID, admission.Host(),
			domain.InvocationID(cordonedReviewRunID(id)))
		return err
	}); err != nil {
		return transientReviewFailure(err)
	}
	hold := antigravityHold{CLIHeldHomeHold: held, kind: domain.AntigravityCallReview}
	if err := r.homes.confirm(ctx, hold, signedOut); err != nil {
		return antigravityReviewFailure(err)
	}
	return nil
}

func (r *antigravityReviews) release(ctx context.Context, id domain.InvocationID) error {
	admission, err := r.admission(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.releaseHolder(ctx, admission.AgentBinding.EnrollmentID, admission.Host(),
		domain.InvocationID(cordonedReviewRunID(id)))
}

func (r *antigravityReviews) admission(ctx context.Context, id domain.InvocationID) (domain.ReviewAdmission, error) {
	admission, found, err := r.admitted(ctx, id)
	if err == nil && !found {
		err = fmt.Errorf("review %s has no admission: %w", id, store.ErrNotFound)
	}
	return admission, err
}

func (r *antigravityReviews) releaseHolder(
	ctx context.Context, enrollment domain.ClientEnrollmentID, host domain.ExecutionHostID, holder domain.InvocationID,
) error {
	var held domain.CLIHeldHomeHold
	err := r.homes.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		held, err = tx.GetCLIHeldHomeHold(ctx, enrollment, host, holder)
		return err
	})
	if errors.Is(err, store.ErrNotFound) || err == nil && held.ReleasedAt != nil {
		return nil
	}
	if err != nil {
		return err
	}
	return r.homes.release(ctx, antigravityHold{CLIHeldHomeHold: held})
}

type antigravityReviewConfiguration struct {
	Version        string                 `json:"version"`
	Topology       string                 `json:"topology"`
	Launch         domain.Digest          `json:"launch"`
	PromptProtocol string                 `json:"prompt_protocol"`
	Model          string                 `json:"model"`
	NativeEffort   string                 `json:"native_effort"`
	AuthMode       runnerio.CodexAuthMode `json:"auth_mode"`
	AuthIdentityID domain.AuthIdentityID  `json:"auth_identity_id"`
	CostOwner      string                 `json:"cost_owner"`
}

func antigravityReviewConfigurationDigest(cfg ClaudeDriverConfig) (domain.Digest, error) {
	if cfg.ReviewAuthMode != runnerio.CodexAuthCLIHeld || cfg.ReviewModel == "" ||
		cfg.ReviewAuthIdentityID == "" || cfg.ReviewCostOwner == "" {
		return "", errors.New("the Antigravity review configuration needs a CLI-held sign-in, a model, an identity, and a cost owner")
	}
	body, err := json.Marshal(antigravityReviewConfiguration{
		Version: "antigravity-cordoned-review-configuration-v1", Topology: reviewjournal.AntigravityReviewTopologyVersion,
		Launch: cordon.AntigravityReviewLaunchDigest(), PromptProtocol: reviewjournal.CodexProductionReviewPromptVersion,
		Model: cfg.ReviewModel, NativeEffort: cfg.ReviewReasoningEffort,
		AuthMode: cfg.ReviewAuthMode, AuthIdentityID: cfg.ReviewAuthIdentityID, CostOwner: cfg.ReviewCostOwner,
	})
	if err != nil {
		return "", fmt.Errorf("digest the Antigravity review configuration: %w", err)
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}
