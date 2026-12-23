package reviewjournal

import (
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type RoutedReviewProvider struct {
	HarnessClient domain.HarnessClientKind
	Vendor        domain.AgentVendor
	CLI           string

	provider RoutedReview
}

func LookupRoutedReviewProvider(client domain.HarnessClientKind) (RoutedReviewProvider, bool) {
	switch client {
	case domain.HarnessClientCodexCLI:
		return RoutedReviewProvider{
			HarnessClient: client, Vendor: domain.AgentVendorCodex, CLI: "codex",
			provider: CodexRoutedReview{},
		}, true
	case domain.HarnessClientClaudeCode:
		return RoutedReviewProvider{
			HarnessClient: client, Vendor: domain.AgentVendorClaude, CLI: "claude",
			provider: ClaudeRoutedReview{},
		}, true
	case domain.HarnessClientAntigravityCLI:
		return RoutedReviewProvider{
			HarnessClient: client, Vendor: domain.AgentVendorAntigravity, CLI: "agy",
		}, true
	}
	return RoutedReviewProvider{}, false
}

func (p RoutedReviewProvider) AcceptsAuthMode(mode runnerio.CodexAuthMode) bool {
	if p.HarnessClient == domain.HarnessClientAntigravityCLI {
		return mode == runnerio.CodexAuthCLIHeld
	}
	return p.provider != nil && p.provider.AcceptsAuthMode(mode)
}

func (p RoutedReviewProvider) ConfigurationDigest(
	cfg ReviewConfiguration,
	workspaceSizeMB int64,
	authMode runnerio.CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	if p.provider == nil {
		return "", errors.New("no routed review provider")
	}
	return ReviewConfigurationDigest(p.provider, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner)
}
