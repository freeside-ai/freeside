package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

const (
	ReviewFindingsJSONSchema = reviewFindingsJSONSchema
	MaxReviewEventsBytes     = maxCodexReviewEventsBytes
	MaxReviewResultBytes     = maxCodexReviewResultBytes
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
	s := &CodexReviewSource{cfg: CodexReviewSourceConfig{provider: codexReviewProvider{}, Now: now}}
	return s.normalizeCollection(id, req, collection)
}

func CodexReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return codexUsageMeasurements(events, observedAt)
}

func CodexReviewTerminalFailure(events []byte) string {
	return codexTerminalFailureMessage(events)
}

func (o CodexReviewSourceOutcome) VerifyCodexEvidence() error {
	return errors.Join(o.Validate(), o.verifyCompletionEvidence(codexReviewProvider{}))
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
		if RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &event) != nil {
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

func NormalizeClaudeReview(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection, now func() time.Time,
) CodexReviewSourceOutcome {
	s := &CodexReviewSource{cfg: CodexReviewSourceConfig{provider: claudeReviewProvider{}, Now: now}}
	return s.normalizeCollection(id, req, collection)
}

func ClaudeReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return claudeReviewProvider{}.usageMeasurements(events, observedAt)
}

func (o CodexReviewSourceOutcome) VerifyClaudeEvidence() error {
	return errors.Join(o.Validate(), o.verifyCompletionEvidence(claudeReviewProvider{}))
}

func (o CodexReviewSourceOutcome) VerifyReturnedAdmission(request exec.ReviewRequest) error {
	return o.verifyReturnedAdmission(request)
}

func ReconstructReviewInstructions(
	ctx context.Context, artifacts CodexReviewInstructionArtifacts, binding exec.ReviewInstructionBinding,
) ([]byte, domain.ReviewFailureClass, error) {
	s := &CodexReviewSource{cfg: CodexReviewSourceConfig{InstructionArtifacts: artifacts}}
	body, err := s.reconstructReviewInstructions(ctx, binding)
	if err != nil {
		return nil, classifyCodexInstructionMaterializationFailure(err), err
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
		if RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &result) != nil || result.Type != "result" {
			continue
		}
		found = nil
		if len(result.StructuredOutput) > 0 && !bytes.Equal(result.StructuredOutput, []byte("null")) {
			found = bytes.Clone(result.StructuredOutput)
		}
	}
	return found
}
