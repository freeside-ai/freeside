package reviewjournal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func ClaudeReviewPromptWithInputsAt(req exec.ReviewRequest, inputDir string) string {
	return reviewPromptWithInputsAt(req, inputDir)
}

func CodexReviewPromptWithInputsAt(req exec.ReviewRequest, inputDir string) string {
	return reviewPromptWithInputsAt(req, inputDir)
}

func NormalizeCodexReview(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection, now func() time.Time,
) CodexReviewSourceOutcome {
	return NormalizeCollection(CodexReviewReading{}, now, id, req, collection)
}

func CodexReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return codexUsageMeasurements(events, observedAt)
}

func CodexReviewTerminalFailure(events []byte) string {
	return codexTerminalFailureMessage(events)
}

func (o CodexReviewSourceOutcome) VerifyCodexEvidence() error {
	return errors.Join(o.Validate(), o.VerifyCompletionEvidence(CodexReviewReading{}))
}

func CodexReviewFinalMessage(events []byte) []byte {
	var found []byte
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if strictjson.RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &event) != nil {
			continue
		}
		switch {
		case event.Type == "turn.started":
			found = nil
		case event.Type == "item.completed" && event.Item.Type == "agent_message":
			found = []byte(event.Item.Text)
		}
	}
	return found
}

func NormalizeAntigravityReview(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection, now func() time.Time,
) CodexReviewSourceOutcome {
	return NormalizeCollection(AntigravityReviewReading{}, now, id, req, collection)
}

func AntigravityReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return AntigravityReviewReading{}.UsageMeasurements(events, observedAt)
}

func (o CodexReviewSourceOutcome) VerifyAntigravityEvidence() error {
	return errors.Join(o.Validate(), o.VerifyCompletionEvidence(AntigravityReviewReading{}))
}

func AntigravityReviewResultLine(events []byte) []byte {
	var found []byte
	for line := range bytes.Lines(events) {
		if _, ok := decodeAntigravityResultLine(bytes.TrimSpace(line)); ok {
			found = bytes.Clone(bytes.TrimSpace(line))
		}
	}
	return found
}

func NormalizeClaudeReview(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection, now func() time.Time,
) CodexReviewSourceOutcome {
	return NormalizeCollection(ClaudeReviewReading{}, now, id, req, collection)
}

func ClaudeReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return ClaudeReviewReading{}.UsageMeasurements(events, observedAt)
}

func (o CodexReviewSourceOutcome) VerifyClaudeEvidence() error {
	return errors.Join(o.Validate(), o.VerifyCompletionEvidence(ClaudeReviewReading{}))
}

func (o CodexReviewSourceOutcome) VerifyReturnedAdmission(request exec.ReviewRequest) error {
	return o.verifyReturnedAdmission(request)
}

func ReconstructReviewInstructions(
	ctx context.Context, artifacts CodexReviewInstructionArtifacts, binding exec.ReviewInstructionBinding,
) ([]byte, domain.ReviewFailureClass, error) {
	body, err := reconstructReviewInstructions(ctx, artifacts, binding)
	if err != nil {
		return nil, ClassifyCodexInstructionMaterializationFailure(err), err
	}
	return body, "", nil
}

func SameReviewInstructionBinding(a, b exec.ReviewInstructionBinding) bool {
	return sameReviewInstructionBinding(a, b)
}

func ClaudeReviewStructuredOutput(events []byte) []byte {
	var found []byte
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		var result struct {
			Type             string          `json:"type"`
			StructuredOutput json.RawMessage `json:"structured_output"`
		}
		if strictjson.RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &result) != nil || result.Type != "result" {
			continue
		}
		found = nil
		if len(result.StructuredOutput) > 0 && !bytes.Equal(result.StructuredOutput, []byte("null")) {
			found = bytes.Clone(result.StructuredOutput)
		}
	}
	return found
}
