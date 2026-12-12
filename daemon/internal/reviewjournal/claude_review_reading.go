package reviewjournal

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const ClaudeReviewTopologyVersion = "claude_review_read_only_v1"

type ClaudeReviewReading struct{}

var _ ReviewReading = ClaudeReviewReading{}

func (ClaudeReviewReading) SourceLabel() string { return "claude_local" }

func (ClaudeReviewReading) TopologyVersion() string { return ClaudeReviewTopologyVersion }

func (ClaudeReviewReading) CompletionEvidenceVersion() string { return "claude-review-completion-v1" }

func (ClaudeReviewReading) ResultEvidenceVersion() string { return "claude-review-result-v2" }

func (ClaudeReviewReading) TerminalFailureMessage(_, events []byte) string {
	var message string
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		var terminal struct {
			Type    string `json:"type"`
			IsError bool   `json:"is_error"`
			Result  string `json:"result"`
		}
		if err := strictjson.RejectDuplicateJSONKeys(line); err != nil {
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

func (ClaudeReviewReading) UsageMeasurements(
	events []byte, observedAt time.Time,
) []exec.UsageMeasurement {
	return exec.ExtractClaudeUsage(
		events, observedAt, domain.UsageSourceReviewSource, strictjson.RejectDuplicateJSONKeys,
	)
}

func (ClaudeReviewReading) ReviewFindingsDocument(result, _ []byte) ([]byte, *ReviewDocumentFailure) {
	return result, nil
}
