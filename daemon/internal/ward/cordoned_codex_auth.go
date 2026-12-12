package ward

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type CordonedCodexAuth struct {
	WorkflowRunID  domain.RunID
	AuthMode       CodexAuthMode
	AuthIdentityID domain.AuthIdentityID
	AuthSnapshot   string
}

func (b *CodexReviewLifecycle) CordonedCodexAccessSnapshot(
	ctx context.Context, cfg CodexReviewConfig, auth CordonedCodexAuth,
) (_ CodexAccessSnapshot, retErr error) {
	if auth.AuthMode != CodexAuthSubscription {
		return CodexAccessSnapshot{}, fmt.Errorf(
			"%w: a cordoned Codex review runs only on a subscription identity, not %q",
			ErrInvalidCodexReviewSpec, auth.AuthMode)
	}
	launch := CodexReviewLaunchSpec{
		WorkflowRunID: auth.WorkflowRunID, AuthMode: auth.AuthMode,
		AuthIdentityID: auth.AuthIdentityID, AuthSnapshot: auth.AuthSnapshot,
	}
	guard, err := b.acquireCodexReviewAuth(ctx, cfg, launch)
	if err != nil {
		return CodexAccessSnapshot{}, err
	}
	defer func() {
		if err := b.releaseCodexReviewAuthLease(ctx, guard); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	if err := verifyCodexAuthLaunchAdmission(ctx, cfg, launch, guard); err != nil {
		return CodexAccessSnapshot{}, err
	}
	_, hostBody, err := readCodexReviewInput(cfg.InputRoot, launch.AuthSnapshot, maxCodexAuthSnapshotBytes)
	if err != nil {
		return CodexAccessSnapshot{}, fmt.Errorf("%w: auth snapshot: %w", ErrInvalidCodexReviewSpec, err)
	}
	defer clear(hostBody)
	agentBody, _, err := codexReviewAgentAuthSnapshot(launch.AuthMode, hostBody)
	if err != nil {
		return CodexAccessSnapshot{}, fmt.Errorf("%w: auth snapshot: %w", ErrInvalidCodexReviewSpec, err)
	}
	defer clear(agentBody)
	snapshot, err := NewCodexAccessSnapshot(agentBody)
	if err != nil {
		return CodexAccessSnapshot{}, err
	}
	if err := codexAccessCoversDeadline(ctx, cfg, launch.AuthIdentityID, snapshot.Expires()); err != nil {
		return CodexAccessSnapshot{}, err
	}
	return snapshot, nil
}

func codexAccessCoversDeadline(
	ctx context.Context, cfg CodexReviewConfig, id domain.AuthIdentityID, expires time.Time,
) error {
	until := cfg.Now()
	if deadline, ok := ctx.Deadline(); ok && deadline.After(until) {
		until = deadline
	}
	if expires.Sub(until) < cfg.AccessTokenLifetimeFloor {
		return fmt.Errorf(
			"%w: identity %q access token expires at %s, before %s plus the floor %s",
			ErrInvalidCodexReviewSpec, id, expires.UTC().Format(time.RFC3339),
			until.UTC().Format(time.RFC3339), cfg.AccessTokenLifetimeFloor)
	}
	return nil
}

func ClassifyCodexLaunchFailure(err error) domain.ReviewFailureClass {
	return classifyCodexLaunchFailure(err)
}
