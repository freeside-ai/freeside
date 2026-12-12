package reviewjournal

import (
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type ReviewReading interface {
	SourceLabel() string
	TopologyVersion() string
	CompletionEvidenceVersion() string
	ResultEvidenceVersion() string
	TerminalFailureMessage(result, events []byte) string
	UsageMeasurements(events []byte, observedAt time.Time) []exec.UsageMeasurement
	ReviewFindingsDocument(result, events []byte) ([]byte, *ReviewDocumentFailure)
}

type ReviewDocumentFailure struct {
	Class   domain.ReviewFailureClass
	Message string
}

func AllReviewReadings() []ReviewReading {
	return []ReviewReading{CodexReviewReading{}, ClaudeReviewReading{}, AntigravityReviewReading{}}
}

const CodexReviewTopologyVersion = "codex_review_read_only_v3"

type CodexReviewReading struct{}

var _ ReviewReading = CodexReviewReading{}

func (CodexReviewReading) SourceLabel() string { return "codex_local" }

func (CodexReviewReading) TopologyVersion() string { return CodexReviewTopologyVersion }

func (CodexReviewReading) CompletionEvidenceVersion() string { return "codex-review-completion-v1" }

func (CodexReviewReading) ResultEvidenceVersion() string { return "codex-review-result-v5" }

func (CodexReviewReading) TerminalFailureMessage(_, events []byte) string {
	return codexTerminalFailureMessage(events)
}

func (CodexReviewReading) UsageMeasurements(
	events []byte, observedAt time.Time,
) []exec.UsageMeasurement {
	return codexUsageMeasurements(events, observedAt)
}

func (CodexReviewReading) ReviewFindingsDocument(result, _ []byte) ([]byte, *ReviewDocumentFailure) {
	return result, nil
}
