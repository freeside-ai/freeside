package reviewjournal

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type Journal interface {
	PutCodexReviewRequest(context.Context, string, exec.ReviewRequest) error
	GetCodexReviewRequest(context.Context, string) (exec.ReviewRequest, error)
	PutCodexReviewOutcome(context.Context, string, CodexReviewSourceOutcome) error
	GetCodexReviewOutcome(context.Context, string) (CodexReviewSourceOutcome, bool, error)
	MarkCodexReviewOutcomeReady(context.Context, string) error
}

var ErrCodexReviewOperational = errors.New("codex review operational failure")

var ErrCodexReviewRequestRejected = errors.New("codex review persisted request rejected")

var ErrCodexReviewOutcomeRejected = errors.New("codex review persisted outcome rejected")

var ErrCodexReviewOutcomeNotFound = errors.New("codex review outcome not found")
