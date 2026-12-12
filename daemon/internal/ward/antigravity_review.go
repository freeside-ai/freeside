package ward

import (
	"errors"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const (
	antigravityReviewConfigTarget  = antigravityHomeTarget + "/.gemini"
	antigravityReviewSnapshotInstr = "GEMINI.md"
	antigravityReviewSettingsPath  = codexReviewOutputDir + "/agy-settings.json"

	antigravityReviewSettings = `{"permissions":{"allow":["command(git)"],` +
		`"deny":["write_file(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)"]}}`

	antigravityExitTrailer = "freeside-agy-exit:"
)

type antigravityReviewProvider struct {
	reviewjournal.AntigravityReviewReading
}

var _ reviewProvider = antigravityReviewProvider{}

func (antigravityReviewProvider) configurationVersion() string {
	return "antigravity-review-configuration-v1"
}

func (antigravityReviewProvider) promptProtocol() string {
	return "antigravity-production-review-prompt-v1"
}

func (antigravityReviewProvider) reviewCommand(workspaceTarget, model, _, prompt, _, _ string) []string {
	return antigravityReviewCommand(workspaceTarget, model, prompt)
}

func (antigravityReviewProvider) vendor() domain.AgentVendor { return domain.AgentVendorAntigravity }

func (antigravityReviewProvider) reviewPrompt(req exec.ReviewRequest) string {
	return codexProductionReviewPrompt(req)
}

func (antigravityReviewProvider) reviewContainerSuffix() string { return "-" + wardname.Agy }

func (antigravityReviewProvider) homeTarget() string       { return antigravityHomeTarget }
func (antigravityReviewProvider) configHomeTarget() string { return antigravityReviewConfigTarget }

func (antigravityReviewProvider) containerEnv() []string { return slices.Clone(antigravityGuestEnv) }

func (antigravityReviewProvider) snapshotCredentialName() string { return "" }

func (antigravityReviewProvider) snapshotInstructionName() string {
	return antigravityReviewSnapshotInstr
}

func (antigravityReviewProvider) requiresExpiringCredential() bool { return false }

func (antigravityReviewProvider) requiresReasoningEffort() bool { return false }

func (antigravityReviewProvider) stripsRepositoryConfig() bool { return true }

func (antigravityReviewProvider) acceptsAuthMode(mode CodexAuthMode) bool {
	return mode == CodexAuthCLIHeld
}

func (antigravityReviewProvider) inspectAgentAuthSnapshot(CodexAuthMode, []byte) ([]byte, *time.Time, error) {
	return nil, nil, errors.New("the Antigravity review reads no credential snapshot")
}

func (antigravityReviewProvider) newCredentialStrategy(lc *CodexReviewLifecycle) credentialStrategy {
	return cliHeldCredentialStrategy{lc: lc}
}

func (antigravityReviewProvider) credentialDelivery() reviewCredentialDelivery {
	return deliverCLIHeldHome
}

func antigravityReviewCommand(workspaceTarget, model, prompt string) []string {
	events := shellQuote(codexReviewEventsPath)
	command := "set -e; mkdir -p " + shellQuote(codexReviewOutputDir) + "; " +
		"printf '%s' " + shellQuote(antigravityReviewSettings) + " > " + shellQuote(antigravityReviewSettingsPath) + "; " +
		"printf '%s' " + shellQuote(reviewFindingsJSONSchema) + " > " + shellQuote(codexReviewSchemaPath) + "; " +
		"cd " + shellQuote(workspaceTarget) + "; " +
		": > " + events + "; set +e; captured=$( { { agy -p \"$1\"" +
		" --output-format stream-json" +
		" --json-schema " + shellQuote(codexReviewSchemaPath) +
		" --model " + shellQuote(model) +
		" --settings " + shellQuote(antigravityReviewSettingsPath) +
		" --add-dir " + shellQuote(codexReviewSnapshotTarget) +
		" 4>&- 2>> " + events + "; printf '" + antigravityExitTrailer + "%s\\n' \"$?\" >&4; } | tee -a " + events + "; } 4>&1" +
		" | grep -E " + shellQuote("^"+antigravityExitTrailer+"[0-9]+$|\"event\": *\"result\"") + " ); " +
		"review_status=$(printf '%s\\n' \"$captured\" | sed -n " +
		shellQuote("s/^"+antigravityExitTrailer+"\\([0-9][0-9]*\\)$/\\1/p") + " | tail -n 1); " +
		"[ -n \"$review_status\" ] || review_status=1; " +
		"rm -f -- " + shellQuote(codexReviewResultPath) + " " + shellQuote(codexReviewStatusPath) + "; " +
		"printf '%s\\n' \"$captured\" | grep -v " + shellQuote("^"+antigravityExitTrailer) +
		" | tail -n 1 > " + shellQuote(codexReviewResultPath) + "; " +
		"printf '%s\\n' \"$review_status\" > " + shellQuote(codexReviewStatusPath) +
		"; exit \"$review_status\""
	return []string{"sh", "-c", command, "freeside-antigravity-review", prompt}
}

func AntigravityReviewEndpoints() []string { return slices.Clone(antigravityEgressHosts) }

func NewAntigravityReviewLifecycle(
	rt Runtime, cfg Config, authorizeRuntimeResources RuntimeResourceAuthorizer,
) (*CodexReviewLifecycle, error) {
	return newReviewLifecycle(antigravityReviewProvider{}, rt, cfg, authorizeRuntimeResources)
}

func NewAntigravityReviewSource(cfg CodexReviewSourceConfig) (*CodexReviewSource, error) {
	cfg.provider = antigravityReviewProvider{}
	return NewCodexReviewSource(cfg)
}
