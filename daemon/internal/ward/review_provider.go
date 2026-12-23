package ward

import (
	"context"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

type reviewProvider interface {
	reviewjournal.RoutedReview
	vendor() domain.AgentVendor
	reviewPrompt(req exec.ReviewRequest) string
	reviewContainerSuffix() string
	homeTarget() string
	configHomeTarget() string
	containerEnv() []string
	snapshotCredentialName() string
	snapshotInstructionName() string
	inspectAgentAuthSnapshot(mode CodexAuthMode, body []byte) ([]byte, *time.Time, error)
	newCredentialStrategy(lc *CodexReviewLifecycle) credentialStrategy
}

type credentialStrategy interface {
	checkLaunchAdmission(ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec) error
	acquireLease(ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec) (reviewAuthLease, error)
}

type reviewAuthLease interface {
	verifyStillAdmissible(ctx context.Context) error
	reserveStartAdmission(ctx context.Context) (context.Context, context.CancelFunc, error)
	release(ctx context.Context) error
}

func allReviewProviders() []reviewProvider {
	return []reviewProvider{codexReviewProvider{}, claudeReviewProvider{}}
}

type codexReviewProvider struct {
	reviewjournal.CodexRoutedReview
}

var _ reviewProvider = codexReviewProvider{}

func (codexReviewProvider) vendor() domain.AgentVendor { return domain.AgentVendorCodex }

func (codexReviewProvider) reviewPrompt(req exec.ReviewRequest) string {
	return codexProductionReviewPrompt(req)
}

func (codexReviewProvider) reviewContainerSuffix() string { return "-" + wardname.Codex }

func (codexReviewProvider) homeTarget() string       { return CodexContainerHomeTarget }
func (codexReviewProvider) configHomeTarget() string { return CodexHomeTarget }

func (codexReviewProvider) containerEnv() []string {
	return []string{"HOME=" + CodexContainerHomeTarget, "CODEX_HOME=" + CodexHomeTarget}
}

func (codexReviewProvider) snapshotCredentialName() string  { return codexReviewSnapshotAuthName }
func (codexReviewProvider) snapshotInstructionName() string { return codexReviewSnapshotInstrName }

func (codexReviewProvider) inspectAgentAuthSnapshot(
	mode CodexAuthMode, body []byte,
) ([]byte, *time.Time, error) {
	return codexReviewAgentAuthSnapshot(mode, body)
}

func (codexReviewProvider) newCredentialStrategy(lc *CodexReviewLifecycle) credentialStrategy {
	return codexCredentialStrategy{lc: lc}
}

type codexCredentialStrategy struct {
	lc *CodexReviewLifecycle
}

var _ credentialStrategy = codexCredentialStrategy{}

func (s codexCredentialStrategy) checkLaunchAdmission(
	ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) error {
	return credential.CheckCodexAuthReenrollment(ctx, cfg.AuthState, codexAuthLaunch(launch))
}

func (s codexCredentialStrategy) acquireLease(
	ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) (reviewAuthLease, error) {
	guard, err := s.lc.acquireCodexReviewAuth(ctx, cfg, launch)
	if err != nil {
		return nil, err
	}
	return codexAuthLease{launch: codexAuthLaunch(launch), guard: guard}, nil
}

type codexAuthLease struct {
	launch credential.CodexAuthLaunch
	guard  *credential.CodexAuthLease
}

var _ reviewAuthLease = codexAuthLease{}

func (l codexAuthLease) verifyStillAdmissible(ctx context.Context) error {
	return l.guard.VerifyAdmission(ctx, l.launch)
}

func (l codexAuthLease) reserveStartAdmission(
	ctx context.Context,
) (context.Context, context.CancelFunc, error) {
	return l.guard.ReserveStartAdmission(ctx, l.launch)
}

func (l codexAuthLease) release(ctx context.Context) error {
	return l.guard.Release(ctx)
}
