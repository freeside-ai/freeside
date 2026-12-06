package ward

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const reviewFindingsJSONSchema = `{"type":"object","properties":{"findings":{"type":"array","items":{"type":"object","properties":{"severity":{"type":"string","enum":["P0","P1","P2","P3"]},"location":{"description":"Use a canonical repository-relative path in the exact reviewed diff. Concrete ranges are inclusive, 1-based candidate-side lines, with end_line >= start_line, and must overlap at least one changed line. Anchor on the causal change, not an unchanged failure site; do not pad a range. When a relevant candidate-side changed line exists, use a concrete range, not whole_file.","anyOf":[{"type":"object","properties":{"path":{"type":"string"},"start_line":{"type":"integer","minimum":1},"end_line":{"type":"integer","minimum":1}},"required":["path","start_line","end_line"],"additionalProperties":false},{"type":"object","properties":{"path":{"type":"string"},"whole_file":{"type":"boolean","enum":[true],"description":"Set true for a finding caused by a pure-deletion hunk with no relevant candidate-side changed line: use the touched path and identify the removed code and its causal failure precisely in the explanation. Also allowed for a candidate-deleted file (no new-side line) or an otherwise wholly file-level finding on a changed file. When a relevant candidate-side changed line exists, use a concrete range; never substitute whole_file for a concrete location that fails overlap."}},"required":["path","whole_file"],"additionalProperties":false}]},"explanation":{"type":"string"}},"required":["severity","location","explanation"],"additionalProperties":false}}},"required":["findings"],"additionalProperties":false}`

type reviewProvider interface {
	sourceLabel() string
	topologyVersion() string
	completionEvidenceVersion() string
	resultEvidenceVersion() string
	configurationVersion() string
	promptProtocol() string
	reviewCommand(workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA string) []string
	vendor() domain.AgentVendor
	reviewPrompt(req exec.ReviewRequest) string
	terminalFailureMessage(result, events []byte) string
	usageMeasurements(events []byte, observedAt time.Time) []exec.UsageMeasurement
	reviewContainerSuffix() string
	homeTarget() string
	configHomeTarget() string
	containerEnv() []string
	snapshotCredentialName() string
	snapshotInstructionName() string
	requiresExpiringCredential() bool
	acceptsAuthMode(mode CodexAuthMode) bool
	inspectAgentAuthSnapshot(mode CodexAuthMode, body []byte) ([]byte, *time.Time, error)
	newCredentialStrategy(lc *CodexReviewLifecycle) credentialStrategy
	credentialDelivery() reviewCredentialDelivery
	requiresReasoningEffort() bool
	stripsRepositoryConfig() bool
	reviewFindingsDocument(result, events []byte) ([]byte, *reviewDocumentFailure)
}

type reviewDocumentFailure struct {
	class   domain.ReviewFailureClass
	message string
}

type reviewCredentialDelivery string

const (
	deliverSnapshot    reviewCredentialDelivery = "snapshot"
	deliverCLIHeldHome reviewCredentialDelivery = "cli_held_home"
)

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
	return []reviewProvider{codexReviewProvider{}, claudeReviewProvider{}, antigravityReviewProvider{}}
}

type codexReviewProvider struct{}

var _ reviewProvider = codexReviewProvider{}

func (codexReviewProvider) sourceLabel() string { return "codex_local" }

func (codexReviewProvider) topologyVersion() string { return codexReviewTopologyVersion }

func (codexReviewProvider) completionEvidenceVersion() string { return "codex-review-completion-v1" }
func (codexReviewProvider) resultEvidenceVersion() string     { return "codex-review-result-v5" }
func (codexReviewProvider) configurationVersion() string      { return "codex-review-configuration-v4" }

func (codexReviewProvider) promptProtocol() string { return codexProductionReviewPromptVersion }

func (codexReviewProvider) reviewCommand(
	workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA string,
) []string {
	return codexReviewCommand(workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA)
}

func (codexReviewProvider) vendor() domain.AgentVendor { return domain.AgentVendorCodex }

func (codexReviewProvider) reviewPrompt(req exec.ReviewRequest) string {
	return codexProductionReviewPrompt(req)
}

func (codexReviewProvider) terminalFailureMessage(_, events []byte) string {
	return codexTerminalFailureMessage(events)
}

func (codexReviewProvider) usageMeasurements(
	events []byte, observedAt time.Time,
) []exec.UsageMeasurement {
	return codexUsageMeasurements(events, observedAt)
}

func (codexReviewProvider) reviewContainerSuffix() string { return "-" + wardname.Codex }

func (codexReviewProvider) homeTarget() string       { return CodexContainerHomeTarget }
func (codexReviewProvider) configHomeTarget() string { return CodexHomeTarget }

func (codexReviewProvider) containerEnv() []string {
	return []string{"HOME=" + CodexContainerHomeTarget, "CODEX_HOME=" + CodexHomeTarget}
}

func (codexReviewProvider) snapshotCredentialName() string  { return codexReviewSnapshotAuthName }
func (codexReviewProvider) snapshotInstructionName() string { return codexReviewSnapshotInstrName }

func (codexReviewProvider) requiresExpiringCredential() bool { return true }

func (codexReviewProvider) acceptsAuthMode(mode CodexAuthMode) bool {
	return mode == CodexAuthSubscription || mode == CodexAuthAPIKey
}

func (codexReviewProvider) inspectAgentAuthSnapshot(
	mode CodexAuthMode, body []byte,
) ([]byte, *time.Time, error) {
	return codexReviewAgentAuthSnapshot(mode, body)
}

func (codexReviewProvider) newCredentialStrategy(lc *CodexReviewLifecycle) credentialStrategy {
	return codexCredentialStrategy{lc: lc}
}

func (codexReviewProvider) credentialDelivery() reviewCredentialDelivery { return deliverSnapshot }

func (codexReviewProvider) requiresReasoningEffort() bool { return true }

func (codexReviewProvider) stripsRepositoryConfig() bool { return false }

func (codexReviewProvider) reviewFindingsDocument(result, _ []byte) ([]byte, *reviewDocumentFailure) {
	return result, nil
}

type codexCredentialStrategy struct {
	lc *CodexReviewLifecycle
}

var _ credentialStrategy = codexCredentialStrategy{}

func (s codexCredentialStrategy) checkLaunchAdmission(
	ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) error {
	return checkCodexAuthReenrollment(ctx, cfg, launch)
}

func (s codexCredentialStrategy) acquireLease(
	ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) (reviewAuthLease, error) {
	guard, err := s.lc.acquireCodexReviewAuth(ctx, cfg, launch)
	if err != nil {
		return nil, err
	}
	return codexAuthLease{lc: s.lc, cfg: cfg, launch: launch, guard: guard}, nil
}

type codexAuthLease struct {
	lc     *CodexReviewLifecycle
	cfg    CodexReviewConfig
	launch CodexReviewLaunchSpec
	guard  *codexAuthLeaseGuard
}

var _ reviewAuthLease = codexAuthLease{}

func (l codexAuthLease) verifyStillAdmissible(ctx context.Context) error {
	return verifyCodexAuthLaunchAdmission(ctx, l.cfg, l.launch, l.guard)
}

func (l codexAuthLease) reserveStartAdmission(
	ctx context.Context,
) (context.Context, context.CancelFunc, error) {
	return reserveCodexAuthStartAdmission(ctx, l.cfg, l.launch, l.guard)
}

func (l codexAuthLease) release(ctx context.Context) error {
	return l.lc.releaseCodexReviewAuthLease(ctx, l.guard)
}

type RoutedReviewProvider struct {
	HarnessClient domain.HarnessClientKind
	Vendor        domain.AgentVendor
	CLI           string

	provider reviewProvider
}

func LookupRoutedReviewProvider(client domain.HarnessClientKind) (RoutedReviewProvider, bool) {
	switch client {
	case domain.HarnessClientCodexCLI:
		return RoutedReviewProvider{
			HarnessClient: client, Vendor: domain.AgentVendorCodex, CLI: "codex",
			provider: codexReviewProvider{},
		}, true
	case domain.HarnessClientClaudeCode:
		return RoutedReviewProvider{
			HarnessClient: client, Vendor: domain.AgentVendorClaude, CLI: "claude",
			provider: claudeReviewProvider{},
		}, true
	case domain.HarnessClientAntigravityCLI:
		return RoutedReviewProvider{
			HarnessClient: client, Vendor: domain.AgentVendorAntigravity, CLI: "agy",
			provider: antigravityReviewProvider{},
		}, true
	}
	return RoutedReviewProvider{}, false
}

func (p RoutedReviewProvider) AcceptsAuthMode(mode CodexAuthMode) bool {
	return p.provider != nil && p.provider.acceptsAuthMode(mode)
}

func (p RoutedReviewProvider) ConfigurationDigest(
	cfg CodexReviewConfig,
	workspaceSizeMB int64,
	authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	if p.provider == nil {
		return "", errors.New("no routed review provider")
	}
	return reviewConfigurationDigest(p.provider, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner)
}
