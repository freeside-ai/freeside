package ward

import (
	"context"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type (
	CodexAuthRefresher = credential.CodexAuthRefresher
	CodexAuthState     = credential.CodexAuthState
)

func codexAuthRefreshThreshold(cfg CodexReviewConfig) time.Duration {
	return runnerio.CodexAuthRefreshThreshold(cfg.AccessTokenLifetimeFloor, cfg.AccessTokenRefreshThreshold)
}

func codexAuthLaunch(launch CodexReviewLaunchSpec) credential.CodexAuthLaunch {
	return credential.CodexAuthLaunch{
		WorkflowRunID: launch.WorkflowRunID, AuthMode: launch.AuthMode,
		AuthIdentityID: launch.AuthIdentityID, AuthSnapshot: launch.AuthSnapshot,
	}
}

func (b *CodexReviewLifecycle) codexAuthConfig(cfg CodexReviewConfig) credential.CodexAuthConfig {
	return credential.CodexAuthConfig{
		InputRoot:                   cfg.InputRoot,
		AccessTokenLifetimeFloor:    cfg.AccessTokenLifetimeFloor,
		AccessTokenRefreshThreshold: cfg.AccessTokenRefreshThreshold,
		AuthStoreLeaser:             cfg.AuthStoreLeaser,
		AuthRefresher:               cfg.AuthRefresher,
		AuthState:                   cfg.AuthState,
		Now:                         cfg.Now,
		LeaseDuration:               b.cfg.HandoffTimeout,
		ReleaseTimeout:              b.cfg.TeardownTimeout,
	}
}

func (b *CodexReviewLifecycle) acquireCodexReviewAuth(
	ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) (*credential.CodexAuthLease, error) {
	return credential.AcquireCodexAuth(ctx, b.codexAuthConfig(cfg), codexAuthLaunch(launch))
}
