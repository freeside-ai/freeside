package domain

import (
	"fmt"
	"time"
)

type ReviewRequestRecord struct {
	InvocationID InvocationID `json:"invocation_id"`
	RunID        RunID        `json:"run_id"`
	Round        int          `json:"round"`
	BaseSHA      string       `json:"base_sha"`
	HeadSHA      string       `json:"head_sha"`
	RequestedAt  time.Time    `json:"requested_at"`
}

func (r ReviewRequestRecord) Validate() error {
	switch {
	case r.InvocationID == "" || r.RunID == "":
		return fmt.Errorf("review request identity: %w", ErrEmptyID)
	case r.Round < 1:
		return fmt.Errorf("review request round: %w", ErrNonPositive)
	case r.BaseSHA == "" || r.HeadSHA == "":
		return fmt.Errorf("review request binding: %w", ErrEmptyField)
	case r.RequestedAt.IsZero():
		return fmt.Errorf("review request time: %w", ErrMissingTimestamp)
	case r.RequestedAt.Location() != time.UTC:
		return fmt.Errorf("review request time: %w", ErrTimestampNotUTC)
	}
	return nil
}

type ReviewProgressState string

const (
	ReviewPending   ReviewProgressState = "pending"
	ReviewRunning   ReviewProgressState = "running"
	ReviewCompleted ReviewProgressState = "completed"
	ReviewFailed    ReviewProgressState = "failed"
)

var AllReviewProgressStates = []ReviewProgressState{ReviewPending, ReviewRunning, ReviewCompleted, ReviewFailed}

type ReviewSourceKind string

const ReviewSourceFreesideInvoked ReviewSourceKind = "freeside_invoked"

var AllReviewSourceKinds = []ReviewSourceKind{ReviewSourceFreesideInvoked}

type ReviewEvidenceAvailability string

const (
	ReviewEvidenceAvailable   ReviewEvidenceAvailability = "available"
	ReviewEvidenceUnavailable ReviewEvidenceAvailability = "unavailable"
	ReviewEvidenceUnknown     ReviewEvidenceAvailability = "unknown"
)

var AllReviewEvidenceAvailabilities = []ReviewEvidenceAvailability{ReviewEvidenceAvailable, ReviewEvidenceUnavailable, ReviewEvidenceUnknown}

type ReviewContentKind string

const ReviewContentReviewerOutput ReviewContentKind = "reviewer_output"

var AllReviewContentKinds = []ReviewContentKind{ReviewContentReviewerOutput}

type ReviewSubjectKind string

const (
	ReviewSubjectImplementation   ReviewSubjectKind = "implementation"
	ReviewSubjectRemediation      ReviewSubjectKind = "remediation"
	ReviewSubjectOperatorFeedback ReviewSubjectKind = "operator_feedback"
)

var AllReviewSubjectKinds = []ReviewSubjectKind{
	ReviewSubjectImplementation, ReviewSubjectRemediation, ReviewSubjectOperatorFeedback,
}
