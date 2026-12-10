package ward

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const (
	antigravityReviewTopologyVersion = "antigravity_review_read_only_v1"

	antigravityReviewConfigTarget  = antigravityHomeTarget + "/.gemini"
	antigravityReviewSnapshotInstr = "GEMINI.md"
	antigravityReviewSettingsPath  = codexReviewOutputDir + "/agy-settings.json"

	antigravityReviewSettings = `{"permissions":{"allow":["command(git)"],` +
		`"deny":["write_file(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)"]}}`

	antigravityResultSuccess = "SUCCESS"

	antigravityExitTrailer = "freeside-agy-exit:"

	maxAntigravityUsageMetrics = 16
)

type antigravityReviewProvider struct{}

var _ reviewProvider = antigravityReviewProvider{}

func (antigravityReviewProvider) sourceLabel() string { return "antigravity_local" }

func (antigravityReviewProvider) topologyVersion() string { return antigravityReviewTopologyVersion }

func (antigravityReviewProvider) completionEvidenceVersion() string {
	return "antigravity-review-completion-v1"
}

func (antigravityReviewProvider) resultEvidenceVersion() string {
	return "antigravity-review-result-v1"
}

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

type antigravityResultLine struct {
	Status           string          `json:"status"`
	Response         string          `json:"response"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

func decodeAntigravityResultLine(line []byte) (antigravityResultLine, bool) {
	var envelope struct {
		Event  string                 `json:"event"`
		Result *antigravityResultLine `json:"result"`
	}
	if RejectDuplicateJSONKeys(line) != nil || strictjson.DecodeAllowingUnknownFields(
		line, &envelope, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	) != nil || envelope.Event != "result" || envelope.Result == nil {
		return antigravityResultLine{}, false
	}
	return *envelope.Result, true
}

func (antigravityReviewProvider) terminalFailureMessage(result, _ []byte) string {
	line, ok := decodeAntigravityResultLine(bytes.TrimSpace(result))
	if !ok || line.Status == antigravityResultSuccess {
		return ""
	}
	return line.Response
}

func (p antigravityReviewProvider) reviewFindingsDocument(
	result, _ []byte,
) ([]byte, *reviewDocumentFailure) {
	line, ok := decodeAntigravityResultLine(bytes.TrimSpace(result))
	if !ok {
		return nil, &reviewDocumentFailure{
			class: domain.ReviewFailureContradiction, message: "Antigravity review returned no readable result line",
		}
	}
	if line.Status != antigravityResultSuccess {
		class, _ := classifyReviewTerminalFailure(p, result, nil)
		message := "Antigravity review reported status " + exec.TruncateFailureSummary(line.Status)
		if line.Response != "" {
			message += ": " + exec.TruncateFailureSummary(line.Response)
		}
		return nil, &reviewDocumentFailure{class: class, message: message}
	}
	output := bytes.TrimSpace(line.StructuredOutput)
	if len(output) == 0 || bytes.Equal(output, []byte("null")) {
		message := "Antigravity review returned no structured answer"
		if line.Response != "" {
			message += ": " + exec.TruncateFailureSummary(line.Response)
		}
		return nil, &reviewDocumentFailure{class: domain.ReviewFailureContradiction, message: message}
	}
	return output, nil
}

func (antigravityReviewProvider) usageMeasurements(
	events []byte, observedAt time.Time,
) []exec.UsageMeasurement {
	var usage map[string]json.RawMessage
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if _, ok := decodeAntigravityResultLine(line); !ok {
			continue
		}
		var envelope struct {
			Result struct {
				Usage map[string]json.RawMessage `json:"usage"`
			} `json:"result"`
		}
		if strictjson.DecodeAllowingUnknownFields(
			line, &envelope, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		) == nil {
			usage = envelope.Result.Usage
		}
	}
	measurements := []exec.UsageMeasurement{}
	for _, metric := range slices.Sorted(maps.Keys(usage)) {
		if !strings.Contains(strings.ToLower(metric), "token") {
			continue
		}
		var quantity int64
		if strictjson.Decode(usage[metric], &quantity, strictjson.RejectInvalidUTF8, strictjson.NoLimit) != nil ||
			quantity < 0 {
			continue
		}
		m := exec.UsageMeasurement{
			Source: domain.UsageSourceReviewSource, Kind: domain.UsageMeasurementReportedUsage,
			Metric: metric, Unit: "tokens", Quantity: quantity, Sequence: 1, ObservedAt: observedAt.UTC(),
		}
		if m.Validate() != nil {
			continue
		}
		measurements = append(measurements, m)
		if len(measurements) == maxAntigravityUsageMetrics {
			break
		}
	}
	if len(measurements) == 0 {
		return nil
	}
	return measurements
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
