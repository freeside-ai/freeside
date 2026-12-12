package runnerio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type ProbeUsage struct {
	InputTokens  *int64  `json:"input_tokens"`
	OutputTokens *int64  `json:"output_tokens"`
	CostUSD      *string `json:"cost_usd"`
}

type claudeAnswerEnvelope struct {
	Type         string       `json:"type"`
	IsError      *bool        `json:"is_error"`
	Result       string       `json:"result"`
	TotalCostUSD *json.Number `json:"total_cost_usd"`
	Usage        *struct {
		InputTokens  *int64 `json:"input_tokens"`
		OutputTokens *int64 `json:"output_tokens"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

func JudgeClaudeAnswer(model string, stdout []byte, exitStatus int) (bool, string, ProbeUsage) {
	var envelope claudeAnswerEnvelope
	found := false
	for line := range bytes.SplitSeq(stdout, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || strictjson.RejectDuplicateJSONKeys(line) != nil {
			continue
		}
		var candidate claudeAnswerEnvelope
		if json.Unmarshal(line, &candidate) != nil || candidate.Type != "result" {
			continue
		}
		envelope, found = candidate, true
	}
	if !found {
		return false, "", ProbeUsage{}
	}
	var usage ProbeUsage
	if envelope.Usage != nil {
		usage.InputTokens, usage.OutputTokens = envelope.Usage.InputTokens, envelope.Usage.OutputTokens
	}
	if envelope.TotalCostUSD != nil {
		cost := envelope.TotalCostUSD.String()
		usage.CostUSD = &cost
	}
	if envelope.IsError == nil || *envelope.IsError {
		return false, envelope.Result, usage
	}
	if exitStatus != 0 {
		return false, fmt.Sprintf("the CLI exited %d after a result that is not an error", exitStatus), usage
	}
	if model == "" {
		return true, "", usage
	}
	answered := make([]string, 0, len(envelope.ModelUsage))
	for key := range envelope.ModelUsage {
		if key == model || strings.HasPrefix(key, model+"[") {
			return true, "", usage
		}
		answered = append(answered, key)
	}
	return false, fmt.Sprintf("the CLI answered with %q, not %q", answered, model), usage
}

const ProbeRefusalCap = 1024

func TruncateProbeRefusal(refusal string) string { return truncateText(refusal, ProbeRefusalCap) }

func ProbeRefusal(refusal string, stdout, stderr []byte, exitStatus int) string {
	if refusal == "" {
		refusal = LastLines(stderr)
	}
	if refusal == "" {
		refusal = LastLines(stdout)
	}
	if refusal == "" {
		refusal = fmt.Sprintf("the CLI exited %d with no error message", exitStatus)
	}
	return TruncateProbeRefusal(refusal)
}

func FirstLine(b []byte) string {
	line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
	return truncateText(strings.TrimSpace(string(line)), 256)
}

func LastLines(b []byte) string {
	b = bytes.TrimSpace(b)
	if len(b) > ProbeRefusalCap {
		b = b[len(b)-ProbeRefusalCap:]
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

func truncateText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
