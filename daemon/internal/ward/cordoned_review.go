package ward

import (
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
