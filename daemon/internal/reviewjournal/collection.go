package reviewjournal

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	MaxReviewResultBytes = 1 << 20
	MaxReviewEventsBytes = 8 << 20
)

type CodexReviewCollection struct {
	ExitStatus          int
	Result              []byte
	Events              []byte
	ConfigurationDigest domain.Digest
}

func (c CodexReviewCollection) Retained() CodexReviewRetainedCollection {
	return CodexReviewRetainedCollection{ExitStatus: c.ExitStatus, Result: c.Result, Events: c.Events}
}

type CodexReviewRetainedCollection struct {
	ExitStatus int    `json:"exit_status"`
	Result     []byte `json:"result"`
	Events     []byte `json:"events"`
}

func (c CodexReviewRetainedCollection) Validate() error {
	if c.ExitStatus < 0 || c.ExitStatus > 255 ||
		len(c.Events) > MaxReviewEventsBytes || len(c.Result) > MaxReviewResultBytes {
		return domain.ErrInvalidReviewCompletionEvidence
	}
	return nil
}
