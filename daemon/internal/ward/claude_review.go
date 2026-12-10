package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const (
	claudeReviewTopologyVersion = "claude_review_read_only_v1"

	claudeReviewConfigTarget = "/var/lib/freeside/claude-review-config"
	claudeReviewHome         = "/var/lib/freeside/claude-review-home"

	claudeReviewSnapshotTokenName = "token"
	claudeReviewSnapshotInstrName = "CLAUDE.md"

	claudeReviewSnapshotTokenSource = codexReviewSnapshotTarget + "/" + claudeReviewSnapshotTokenName
	claudeReviewSnapshotInstrSource = codexReviewSnapshotTarget + "/" + claudeReviewSnapshotInstrName

	claudeReviewStderrPath = codexReviewOutputDir + "/stderr.log"

	claudeReviewSingleTerminalAnswer = `[inputs | select(.type == "result")] | if length == 1 then .[0].structured_output else empty end`
)

type claudeReviewProvider struct{}

var _ reviewProvider = claudeReviewProvider{}

func (claudeReviewProvider) sourceLabel() string { return "claude_local" }

func (claudeReviewProvider) topologyVersion() string { return claudeReviewTopologyVersion }

func (claudeReviewProvider) completionEvidenceVersion() string { return "claude-review-completion-v1" }
func (claudeReviewProvider) resultEvidenceVersion() string     { return "claude-review-result-v2" }
func (claudeReviewProvider) configurationVersion() string      { return "claude-review-configuration-v1" }

func (claudeReviewProvider) promptProtocol() string { return "claude-production-review-prompt-v4" }

func (claudeReviewProvider) reviewCommand(
	workspaceTarget, model, reasoningEffort, prompt, _, _ string,
) []string {
	return claudeReviewCommand(workspaceTarget, model, reasoningEffort, prompt)
}

func (claudeReviewProvider) vendor() domain.AgentVendor { return domain.AgentVendorClaude }

func (claudeReviewProvider) reviewPrompt(req exec.ReviewRequest) string {
	return codexProductionReviewPrompt(req)
}

func (claudeReviewProvider) terminalFailureMessage(_, events []byte) string {
	var message string
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		var terminal struct {
			Type    string `json:"type"`
			IsError bool   `json:"is_error"`
			Result  string `json:"result"`
		}
		if err := RejectDuplicateJSONKeys(line); err != nil {
			continue
		}
		if err := json.Unmarshal(line, &terminal); err != nil ||
			terminal.Type != "result" || !terminal.IsError {
			continue
		}
		message = terminal.Result
	}
	return message
}

func (claudeReviewProvider) usageMeasurements(
	events []byte, observedAt time.Time,
) []exec.UsageMeasurement {
	return exec.ExtractClaudeUsage(
		events, observedAt, domain.UsageSourceReviewSource, RejectDuplicateJSONKeys,
	)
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

func (claudeReviewProvider) requiresExpiringCredential() bool { return false }

func (claudeReviewProvider) acceptsAuthMode(mode CodexAuthMode) bool {
	return mode == CodexAuthSetupToken
}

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

func (claudeReviewProvider) credentialDelivery() reviewCredentialDelivery { return deliverSnapshot }

func (claudeReviewProvider) requiresReasoningEffort() bool { return true }

func (claudeReviewProvider) stripsRepositoryConfig() bool { return false }

func (claudeReviewProvider) reviewFindingsDocument(result, _ []byte) ([]byte, *reviewDocumentFailure) {
	return result, nil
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

func claudeReviewCommand(workspaceTarget, model, reasoningEffort, prompt string) []string {
	command := "set -e; mkdir -p " + shellQuote(claudeReviewHome) + "; " +
		"mkdir -p " + shellQuote(claudeReviewConfigTarget) + "; " +
		"mkdir -p " + shellQuote(codexReviewOutputDir) + "; " +
		"cd " + shellQuote(workspaceTarget) + "; " +
		"set +e; token=\"$(cat " + shellQuote(claudeReviewSnapshotTokenSource) + ")\"; " +
		"CLAUDE_CODE_OAUTH_TOKEN=\"$token\" claude -p \"$1\"" +
		" --output-format stream-json --verbose" +
		" --json-schema " + shellQuote(reviewFindingsJSONSchema) +
		" --model " + shellQuote(model) +
		" --effort " + shellQuote(reasoningEffort) +
		" --no-session-persistence" +
		" --append-system-prompt-file " + shellQuote(claudeReviewSnapshotInstrSource) +
		" --safe-mode" +
		" --dangerously-skip-permissions" +
		" --allowedTools Read Grep Glob" +
		" > " + shellQuote(codexReviewEventsPath) + " 2> " + shellQuote(claudeReviewStderrPath) + "; " +
		"review_status=$?; unset token; " +
		"jq -n -e " + shellQuote(claudeReviewSingleTerminalAnswer) + " " + shellQuote(codexReviewEventsPath) +
		" > " + shellQuote(codexReviewResultPath) + " 2>/dev/null; " +
		"cat " + shellQuote(claudeReviewStderrPath) + " >> " + shellQuote(codexReviewEventsPath) + "; " +
		"rm -f " + shellQuote(claudeReviewStderrPath) + "; " +
		"printf '%s\\n' \"$review_status\" > " + shellQuote(codexReviewStatusPath) +
		"; exit \"$review_status\""
	return []string{"sh", "-c", command, "freeside-claude-review", prompt}
}

func NewClaudeReviewLifecycle(
	rt Runtime, cfg Config, authorizeRuntimeResources RuntimeResourceAuthorizer,
) (*CodexReviewLifecycle, error) {
	return newReviewLifecycle(claudeReviewProvider{}, rt, cfg, authorizeRuntimeResources)
}

func NewClaudeReviewSource(cfg CodexReviewSourceConfig) (*CodexReviewSource, error) {
	cfg.provider = claudeReviewProvider{}
	return NewCodexReviewSource(cfg)
}

func ClaudeReviewConfigurationDigest(
	cfg CodexReviewConfig,
	workspaceSizeMB int64,
	authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	return reviewConfigurationDigest(
		claudeReviewProvider{}, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner,
	)
}
