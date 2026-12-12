package reviewjournal

import (
	"errors"
)

var ErrCodexReviewOperational = errors.New("codex review operational failure")

var ErrCodexReviewRequestRejected = errors.New("codex review persisted request rejected")

var ErrCodexReviewOutcomeRejected = errors.New("codex review persisted outcome rejected")

var ErrCodexReviewOutcomeNotFound = errors.New("codex review outcome not found")
