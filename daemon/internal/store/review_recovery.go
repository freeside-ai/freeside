package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordReviewRecoveryTransitionSQL = `
INSERT INTO review_recovery_transitions
    (run_id, invocation_id, round, base_sha, head_sha, failure_digest,
     command_id, reason, occurred_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	latestReviewRecoveryTransitionSQL = `
SELECT run_id, invocation_id, round, base_sha, head_sha, failure_digest,
       command_id, reason, occurred_at
FROM review_recovery_transitions WHERE run_id = ? ORDER BY id DESC LIMIT 1`
)

func (tx *ReadTx) ReviewFailureBodyDigest(
	ctx context.Context, id domain.InvocationID,
) (domain.Digest, error) {
	if _, err := tx.GetReviewFailure(ctx, id); err != nil {
		return "", err
	}
	var digest string
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT body_digest FROM review_failures WHERE invocation_id = ?`, id).Scan(&digest); err != nil {
		return "", fmt.Errorf("review failure body digest %q: %w", id, err)
	}
	if digest == "" {
		return "", fmt.Errorf("review failure body digest %q: %w", id, domain.ErrEmptyField)
	}
	return domain.Digest(digest), nil
}

func (tx *InternalTx) RecordReviewRecoveryTransition(
	ctx context.Context, transition domain.ReviewRecoveryTransition,
) error {
	if err := transition.Validate(); err != nil {
		return fmt.Errorf("record review recovery transition: %w", err)
	}
	if err := tx.requireReviewRecoveryCommand(ctx, transition); err != nil {
		return fmt.Errorf("record review recovery transition: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordReviewRecoveryTransitionSQL,
		transition.RunID, transition.InvocationID, transition.Round,
		transition.BaseSHA, transition.HeadSHA, transition.FailureDigest,
		*transition.CommandID, transition.Reason, formatTime(transition.OccurredAt)); err != nil {
		return fmt.Errorf("record review recovery transition: %w", err)
	}
	return nil
}

func (tx *ReadTx) requireReviewRecoveryCommand(
	ctx context.Context, transition domain.ReviewRecoveryTransition,
) error {
	command, _, err := tx.GetCommandSnapshot(ctx, *transition.CommandID)
	if err != nil {
		return fmt.Errorf("review recovery command %q: %w", *transition.CommandID, err)
	}
	if command.Action != transition.AuthorizingAction() {
		return fmt.Errorf("review recovery backed by command %q with action %q: %w",
			command.CommandID, command.Action, domain.ErrTransitionCommandMismatch)
	}
	item, _, err := tx.GetAttentionItemSnapshot(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("review recovery command %q item %q: %w",
			command.CommandID, command.ItemID, err)
	}
	if item.ReviewRecoveryBinding == nil || *item.ReviewRecoveryBinding != transition.Binding() {
		return fmt.Errorf("review recovery command %q item %q binding: %w",
			command.CommandID, item.ID, domain.ErrReviewRecoveryBindingMismatch)
	}
	failure, err := tx.GetReviewFailure(ctx, transition.InvocationID)
	if err != nil {
		return fmt.Errorf("review recovery failure %q: %w", transition.InvocationID, err)
	}
	digest, err := tx.ReviewFailureBodyDigest(ctx, transition.InvocationID)
	if err != nil {
		return err
	}
	if failure.Class != domain.ReviewFailureContradiction ||
		!transition.Binding().Matches(failure, digest) {
		return fmt.Errorf("review recovery failure %q binding: %w",
			transition.InvocationID, domain.ErrReviewRecoveryBindingMismatch)
	}
	return nil
}

func (tx *ReadTx) LatestReviewRecoveryTransition(
	ctx context.Context, runID domain.RunID,
) (domain.ReviewRecoveryTransition, bool, error) {
	var (
		storedRunID, invocationID, baseSHA, headSHA, failureDigest string
		commandID                                                  sql.NullString
		round                                                      int
		reason, occurredAt                                         string
	)
	err := tx.tx.QueryRowContext(ctx, latestReviewRecoveryTransitionSQL, runID).Scan(
		&storedRunID, &invocationID, &round, &baseSHA, &headSHA, &failureDigest,
		&commandID, &reason, &occurredAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ReviewRecoveryTransition{}, false, nil
	case err != nil:
		return domain.ReviewRecoveryTransition{}, false,
			fmt.Errorf("latest review recovery transition %q: %w", runID, err)
	}
	at, err := parseTime(occurredAt)
	if err != nil {
		return domain.ReviewRecoveryTransition{}, false,
			fmt.Errorf("latest review recovery transition %q occurred_at %q: %w",
				runID, occurredAt, err)
	}
	transition := domain.ReviewRecoveryTransition{
		RunID: domain.RunID(storedRunID), InvocationID: domain.InvocationID(invocationID),
		Round: round, BaseSHA: baseSHA, HeadSHA: headSHA,
		FailureDigest: domain.Digest(failureDigest), Reason: reason, OccurredAt: at,
	}
	if commandID.Valid {
		transition.CommandID = &commandID.String
	}
	if transition.RunID != runID {
		return domain.ReviewRecoveryTransition{}, false,
			fmt.Errorf("latest review recovery transition %q: %w", runID, errRowInconsistent)
	}
	if err := transition.Validate(); err != nil {
		return domain.ReviewRecoveryTransition{}, false,
			fmt.Errorf("latest review recovery transition %q: %w", runID, err)
	}
	if err := tx.requireReviewRecoveryCommand(ctx, transition); err != nil {
		return domain.ReviewRecoveryTransition{}, false,
			fmt.Errorf("latest review recovery transition %q: %w", runID, err)
	}
	return transition, true, nil
}
