package ward

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

type claudeReviewProvider struct {
	reviewjournal.ClaudeRoutedReview
}

var _ reviewProvider = claudeReviewProvider{}

func (claudeReviewProvider) vendor() domain.AgentVendor { return domain.AgentVendorClaude }

func (claudeReviewProvider) reviewPrompt(req exec.ReviewRequest) string {
	return codexProductionReviewPrompt(req)
}

func (claudeReviewProvider) reviewContainerSuffix() string { return "-" + wardname.Claude }

func (claudeReviewProvider) homeTarget() string       { return claudeReviewHome }
func (claudeReviewProvider) configHomeTarget() string { return claudeReviewConfigTarget }

func (claudeReviewProvider) containerEnv() []string {
	return []string{
		"HOME=" + claudeReviewHome,
		"CLAUDE_CONFIG_DIR=" + claudeReviewConfigTarget,
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"IS_SANDBOX=1",
	}
}

func (claudeReviewProvider) snapshotCredentialName() string { return claudeReviewSnapshotTokenName }

func (claudeReviewProvider) snapshotInstructionName() string { return claudeReviewSnapshotInstrName }

func (claudeReviewProvider) inspectAgentAuthSnapshot(
	mode CodexAuthMode, body []byte,
) ([]byte, *time.Time, error) {
	if mode != CodexAuthSetupToken {
		return nil, nil, errors.New("claude review requires the setup-token auth mode")
	}
	token, err := inspectClaudeSetupToken(body)
	if err != nil {
		return nil, nil, err
	}
	return token, nil, nil
}

func (claudeReviewProvider) newCredentialStrategy(*CodexReviewLifecycle) credentialStrategy {
	return claudeCredentialStrategy{}
}

func inspectClaudeSetupToken(body []byte) ([]byte, error) {
	token := body
	if n := len(token); n > 0 && token[n-1] == '\n' {
		token = token[:n-1]
	}
	switch {
	case len(token) == 0:
		return nil, errors.New("setup-token snapshot is empty")
	case len(token) > maxCodexAuthSnapshotBytes:
		return nil, errors.New("setup-token snapshot exceeds the maximum size")
	}
	for _, b := range token {
		if b < 0x20 || b == 0x7f {
			return nil, errors.New("setup-token snapshot carries a control character")
		}
	}
	return bytes.Clone(token), nil
}

type claudeCredentialStrategy struct{}

var _ credentialStrategy = claudeCredentialStrategy{}

func (claudeCredentialStrategy) checkLaunchAdmission(
	context.Context, CodexReviewConfig, CodexReviewLaunchSpec,
) error {
	return nil
}

func (claudeCredentialStrategy) acquireLease(
	context.Context, CodexReviewConfig, CodexReviewLaunchSpec,
) (reviewAuthLease, error) {
	return claudeAuthLease{}, nil
}

type claudeAuthLease struct{}

var _ reviewAuthLease = claudeAuthLease{}

func (claudeAuthLease) verifyStillAdmissible(context.Context) error { return nil }

func (claudeAuthLease) reserveStartAdmission(
	ctx context.Context,
) (context.Context, context.CancelFunc, error) {
	startCtx, cancel := context.WithCancel(ctx)
	return startCtx, cancel, nil
}

func (claudeAuthLease) release(context.Context) error { return nil }

func NewClaudeReviewLifecycle(
	rt Runtime, cfg Config, authorizeRuntimeResources RuntimeResourceAuthorizer,
) (*CodexReviewLifecycle, error) {
	return newReviewLifecycle(claudeReviewProvider{}, rt, cfg, authorizeRuntimeResources)
}

func NewClaudeReviewSource(cfg CodexReviewSourceConfig) (*CodexReviewSource, error) {
	cfg.provider = claudeReviewProvider{}
	return NewCodexReviewSource(cfg)
}
