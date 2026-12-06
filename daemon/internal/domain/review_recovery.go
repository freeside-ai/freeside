package domain

import (
	"fmt"
	"time"
)

type ReviewRecoveryBinding struct {
	RunID         RunID        `json:"run_id"`
	InvocationID  InvocationID `json:"invocation_id"`
	Round         int          `json:"round"`
	BaseSHA       string       `json:"base_sha"`
	HeadSHA       string       `json:"head_sha"`
	FailureDigest Digest       `json:"failure_digest"`
}

func (b ReviewRecoveryBinding) Validate() error {
	if b.RunID == "" || b.InvocationID == "" {
		return fmt.Errorf("review recovery identity: %w", ErrEmptyID)
	}
	if b.Round < 1 {
		return fmt.Errorf("review recovery round %d: %w", b.Round, ErrNonPositive)
	}
	if b.BaseSHA == "" || b.HeadSHA == "" || b.FailureDigest == "" {
		return fmt.Errorf("review recovery binding: %w", ErrEmptyField)
	}
	return nil
}

func (b ReviewRecoveryBinding) Matches(failure ReviewFailure, digest Digest) bool {
	return b.RunID == failure.RunID &&
		b.InvocationID == failure.InvocationID &&
		b.Round == failure.Round &&
		b.BaseSHA == failure.BaseSHA &&
		b.HeadSHA == failure.HeadSHA &&
		b.FailureDigest == digest
}

type ReviewRecoveryTransition struct {
	RunID         RunID        `json:"run_id"`
	InvocationID  InvocationID `json:"invocation_id"`
	Round         int          `json:"round"`
	BaseSHA       string       `json:"base_sha"`
	HeadSHA       string       `json:"head_sha"`
	FailureDigest Digest       `json:"failure_digest"`
	CommandID     *string      `json:"command_id"`
	Reason        string       `json:"reason"`
	OccurredAt    time.Time    `json:"occurred_at"`
}

func (t ReviewRecoveryTransition) Binding() ReviewRecoveryBinding {
	return ReviewRecoveryBinding{
		RunID: t.RunID, InvocationID: t.InvocationID, Round: t.Round,
		BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, FailureDigest: t.FailureDigest,
	}
}

func (ReviewRecoveryTransition) AuthorizingAction() Action { return ActionRecoverReview }

func (t ReviewRecoveryTransition) Validate() error {
	if err := t.Binding().Validate(); err != nil {
		return err
	}
	if t.CommandID == nil || *t.CommandID == "" {
		return fmt.Errorf("review recovery transition: %w", ErrTransitionUnbacked)
	}
	if t.Reason == "" {
		return fmt.Errorf("review recovery reason: %w", ErrEmptyField)
	}
	if t.OccurredAt.IsZero() {
		return fmt.Errorf("review recovery occurred_at: %w", ErrMissingTimestamp)
	}
	if t.OccurredAt.Location() != time.UTC {
		return fmt.Errorf("review recovery occurred_at: %w", ErrTimestampNotUTC)
	}
	return nil
}
