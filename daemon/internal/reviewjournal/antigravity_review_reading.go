package reviewjournal

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	AntigravityReviewTopologyVersion = "antigravity_review_read_only_v1"

	antigravityResultSuccess = "SUCCESS"

	maxAntigravityUsageMetrics = 16
)

type AntigravityReviewReading struct{}

var _ ReviewReading = AntigravityReviewReading{}

func (AntigravityReviewReading) SourceLabel() string { return "antigravity_local" }

func (AntigravityReviewReading) TopologyVersion() string { return AntigravityReviewTopologyVersion }

func (AntigravityReviewReading) CompletionEvidenceVersion() string {
	return "antigravity-review-completion-v1"
}

func (AntigravityReviewReading) ResultEvidenceVersion() string {
	return "antigravity-review-result-v1"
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
	if strictjson.RejectDuplicateJSONKeys(line) != nil || strictjson.DecodeAllowingUnknownFields(
		line, &envelope, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	) != nil || envelope.Event != "result" || envelope.Result == nil {
		return antigravityResultLine{}, false
	}
	return *envelope.Result, true
}

func (AntigravityReviewReading) TerminalFailureMessage(result, _ []byte) string {
	line, ok := decodeAntigravityResultLine(bytes.TrimSpace(result))
	if !ok || line.Status == antigravityResultSuccess {
		return ""
	}
	return line.Response
}

func (p AntigravityReviewReading) ReviewFindingsDocument(
	result, _ []byte,
) ([]byte, *ReviewDocumentFailure) {
	line, ok := decodeAntigravityResultLine(bytes.TrimSpace(result))
	if !ok {
		return nil, &ReviewDocumentFailure{
			Class: domain.ReviewFailureContradiction, Message: "Antigravity review returned no readable result line",
		}
	}
	if line.Status != antigravityResultSuccess {
		class, _ := ClassifyReviewTerminalFailure(p, result, nil)
		message := "Antigravity review reported status " + exec.TruncateFailureSummary(ServableText(line.Status))
		if line.Response != "" {
			message += ": " + exec.TruncateFailureSummary(ServableText(line.Response))
		}
		return nil, &ReviewDocumentFailure{Class: class, Message: message}
	}
	output := bytes.TrimSpace(line.StructuredOutput)
	if len(output) == 0 || bytes.Equal(output, []byte("null")) {
		message := "Antigravity review returned no structured answer"
		if line.Response != "" {
			message += ": " + exec.TruncateFailureSummary(ServableText(line.Response))
		}
		return nil, &ReviewDocumentFailure{Class: domain.ReviewFailureContradiction, Message: message}
	}
	return output, nil
}

func (AntigravityReviewReading) UsageMeasurements(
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
