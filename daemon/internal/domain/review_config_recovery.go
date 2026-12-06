package domain

import (
	"fmt"
	"time"
)

type ReviewConfigurationRecoveryBinding struct {
	RunID                   RunID        `json:"run_id"`
	InvocationID            InvocationID `json:"invocation_id"`
	Round                   int          `json:"round"`
	BaseSHA                 string       `json:"base_sha"`
	HeadSHA                 string       `json:"head_sha"`
	FailureDigest           Digest       `json:"failure_digest"`
	Repo                    string       `json:"repo"`
	RepositoryID            int64        `json:"repository_id"`
	SupersededProfileDigest Digest       `json:"superseded_profile_digest"`
}

func (b ReviewConfigurationRecoveryBinding) Validate() error {
	if b.RunID == "" || b.InvocationID == "" {
		return fmt.Errorf("review configuration recovery identity: %w", ErrEmptyID)
	}
	if b.Round < 1 {
		return fmt.Errorf("review configuration recovery round %d: %w", b.Round, ErrNonPositive)
	}
	if b.BaseSHA == "" || b.HeadSHA == "" || b.FailureDigest == "" ||
		b.Repo == "" || b.SupersededProfileDigest == "" {
		return fmt.Errorf("review configuration recovery binding: %w", ErrEmptyField)
	}
	if b.RepositoryID <= 0 {
		return fmt.Errorf("review configuration recovery repository_id %d: %w",
			b.RepositoryID, ErrNonPositive)
	}
	return nil
}

func (b ReviewConfigurationRecoveryBinding) Matches(failure ReviewFailure, digest Digest) bool {
	return b.RunID == failure.RunID &&
		b.InvocationID == failure.InvocationID &&
		b.Round == failure.Round &&
		b.BaseSHA == failure.BaseSHA &&
		b.HeadSHA == failure.HeadSHA &&
		b.FailureDigest == digest
}

type ReviewConfigurationRecoveryTransition struct {
	RunID                    RunID        `json:"run_id"`
	InvocationID             InvocationID `json:"invocation_id"`
	Round                    int          `json:"round"`
	BaseSHA                  string       `json:"base_sha"`
	HeadSHA                  string       `json:"head_sha"`
	FailureDigest            Digest       `json:"failure_digest"`
	Repo                     string       `json:"repo"`
	RepositoryID             int64        `json:"repository_id"`
	SupersededProfileDigest  Digest       `json:"superseded_profile_digest"`
	SupersedingProfileDigest Digest       `json:"superseding_profile_digest"`
	CommandID                *string      `json:"command_id"`
	Reason                   string       `json:"reason"`
	OccurredAt               time.Time    `json:"occurred_at"`
}

func (t ReviewConfigurationRecoveryTransition) Binding() ReviewConfigurationRecoveryBinding {
	return ReviewConfigurationRecoveryBinding{
		RunID: t.RunID, InvocationID: t.InvocationID, Round: t.Round,
		BaseSHA: t.BaseSHA, HeadSHA: t.HeadSHA, FailureDigest: t.FailureDigest,
		Repo: t.Repo, RepositoryID: t.RepositoryID,
		SupersededProfileDigest: t.SupersededProfileDigest,
	}
}

func (ReviewConfigurationRecoveryTransition) AuthorizingAction() Action {
	return ActionAdoptReviewConfiguration
}

func (t ReviewConfigurationRecoveryTransition) Validate() error {
	if err := t.Binding().Validate(); err != nil {
		return err
	}
	if t.SupersedingProfileDigest == "" {
		return fmt.Errorf("review configuration recovery superseding profile: %w", ErrEmptyField)
	}
	if t.CommandID == nil || *t.CommandID == "" {
		return fmt.Errorf("review configuration recovery transition: %w", ErrTransitionUnbacked)
	}
	if t.Reason == "" {
		return fmt.Errorf("review configuration recovery reason: %w", ErrEmptyField)
	}
	if t.OccurredAt.IsZero() {
		return fmt.Errorf("review configuration recovery occurred_at: %w", ErrMissingTimestamp)
	}
	if t.OccurredAt.Location() != time.UTC {
		return fmt.Errorf("review configuration recovery occurred_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

func ReviewConfigurationOnlySupersession(superseded, superseding AutomationTrustProfile) (bool, error) {
	if err := superseded.Validate(); err != nil {
		return false, fmt.Errorf("superseded trust profile: %w", err)
	}
	if err := superseding.Validate(); err != nil {
		return false, fmt.Errorf("superseding trust profile: %w", err)
	}
	overlay := superseding
	overlay.Review.ConfigDigest = superseded.Review.ConfigDigest
	digest, err := overlay.ComputeDigest()
	if err != nil {
		return false, err
	}
	return digest == superseded.ProfileDigest, nil
}
