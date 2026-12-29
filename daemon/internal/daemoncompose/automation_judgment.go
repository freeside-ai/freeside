package daemoncompose

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func composeAutomationJudgments(cfg ClaudeStartupConfig, st *store.Store, c *ClaudeComposition, workflow *engine.Engine, client *inference.Client, blobs engine.ArtifactStore) *engine.AutomationJudgments {
	if cfg.recoveryOnly || cfg.Provisional || cfg.Claude.OperatingMode != domain.ModeUnattended {
		return nil
	}
	s := &engine.AutomationJudgments{Store: st, Now: time.Now, Agents: *c.env.Agents, Client: client}
	if source, ok := c.reviewSource.(*reviewSourceByClass); ok && source.cordoned != nil &&
		cfg.Claude.ReviewProvider.Vendor == domain.AgentVendorClaude && cfg.Claude.ReviewAuthMode == runnerio.CodexAuthSetupToken {
		provider := cfg.Claude.ReviewProvider
		s.Reviewer = &engine.AutomationReviewer{
			ProjectAuthority: c.projectAuthority,
			ApprovedRecipes:  cfg.ApprovedRecipes,
			Role:             ReviewRole(domain.RoleReviewer, provider, RoutedReviewEndpoints(provider, cfg.Claude.ReviewAuthMode)),
			Source:           source.cordoned, Proof: workflow.AutomationReviewProof, Retain: c.publicationTransport.RetainWorktree,
			Artifacts: blobs, Host: c.reviewHostInstructions,
		}
	}
	return s
}

func (c *ClaudeComposition) occurrenceRecoverySource() exec.ReviewSource {
	source, ok := c.reviewSource.(*reviewSourceByClass)
	if !ok || source.cordoned == nil {
		return nil
	}
	if c.served.ReviewProvider.Vendor == domain.AgentVendorClaude {
		return source.cordoned
	}
	cfg := source.cordoned.cfg
	cfg.vendor = claudeCordonedReview
	cfg.antigravity = nil
	return &cordonedReviewSource{cfg: cfg, running: make(map[domain.InvocationID]runningReview)}
}

func (s *cordonedReviewSource) limitOccurrenceReview(ctx context.Context, id domain.InvocationID, deadline time.Time) func() {
	remaining := deadline.Sub(s.cfg.now())
	timer := time.AfterFunc(remaining, func() {
		if err := s.cfg.backend.RequestCancellation(ctx, cordonedReviewRunID(id)); err != nil && !errors.Is(err, cordon.ErrNoRun) {
			s.cfg.logger.Warn("cancel expired occurrence review", "invocation", id, "error", err)
		}
	})
	return func() { timer.Stop() }
}

func (s *cordonedReviewSource) RunOccurrenceReview(ctx context.Context, req exec.ReviewRequest, guard func(context.Context) error) error {
	id := req.Admission.InvocationID
	if req.Admission.Automation == nil || guard == nil || len(req.Inputs) != 0 || req.Validate() != nil || !cordon.ValidRunID(cordonedReviewRunID(id)) {
		return domain.ErrAutomationDenied
	}
	if err := s.refuseWhileHeldBeforeLift(); err != nil {
		return err
	}
	if err := s.admit(ctx, req); err != nil {
		return err
	}
	if !s.claim(id, nil) {
		return exec.ErrDuplicateStart
	}
	if _, err := s.cfg.journal.GetCodexReviewRequest(ctx, string(id)); !errors.Is(err, exec.ErrUnknownInvocation) {
		s.unclaim(id)
		return errors.Join(err, exec.ErrDuplicateStart)
	}
	if err := s.cfg.journal.PutCodexReviewRequest(ctx, string(id), req); err != nil {
		s.unclaim(id)
		return err
	}
	launch, err := s.launchRequest(ctx, id, req)
	if err == nil {
		err = guard(ctx)
	}
	if err != nil {
		s.unclaim(id)
		return err
	}
	stop := s.limitOccurrenceReview(context.WithoutCancel(ctx), id, req.Admission.Automation.Deadline)
	defer stop()
	s.run(context.WithoutCancel(ctx), id, req, func(runCtx context.Context) (cordon.LaunchResult, error) {
		result, err := launch(ctx)
		if err != nil && !errors.Is(err, cordon.ErrDetached) {
			err = errors.Join(err, s.cfg.settle(runCtx, err))
		}
		return result, err
	})
	return nil
}
