package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	sqlite "modernc.org/sqlite"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordReviewConfigRecoveryTransitionSQL = `
INSERT INTO review_configuration_recovery_transitions
    (run_id, invocation_id, round, base_sha, head_sha, failure_digest,
     repo, repository_id, superseded_profile_digest, superseding_profile_digest,
     command_id, reason, occurred_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	latestReviewConfigRecoveryTransitionSQL = `
SELECT run_id, invocation_id, round, base_sha, head_sha, failure_digest,
       repo, repository_id, superseded_profile_digest, superseding_profile_digest,
       command_id, reason, occurred_at
FROM review_configuration_recovery_transitions WHERE run_id = ? ORDER BY id DESC LIMIT 1`
)

func (tx *InternalTx) RecordReviewConfigurationRecoveryTransition(
	ctx context.Context, transition domain.ReviewConfigurationRecoveryTransition,
) error {
	if err := transition.Validate(); err != nil {
		return fmt.Errorf("record review configuration recovery transition: %w", err)
	}
	if err := tx.requireReviewConfigurationRecoveryCommand(ctx, transition); err != nil {
		return fmt.Errorf("record review configuration recovery transition: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordReviewConfigRecoveryTransitionSQL,
		transition.RunID, transition.InvocationID, transition.Round,
		transition.BaseSHA, transition.HeadSHA, transition.FailureDigest,
		transition.Repo, transition.RepositoryID,
		transition.SupersededProfileDigest, transition.SupersedingProfileDigest,
		*transition.CommandID, transition.Reason, formatTime(transition.OccurredAt)); err != nil {
		return fmt.Errorf("record review configuration recovery transition: %w", err)
	}
	return nil
}

func (tx *ReadTx) requireReviewConfigurationRecoveryCommand(
	ctx context.Context, transition domain.ReviewConfigurationRecoveryTransition,
) error {
	command, _, err := tx.GetCommandSnapshot(ctx, *transition.CommandID)
	if err != nil {
		return fmt.Errorf("review configuration recovery command %q: %w", *transition.CommandID, err)
	}
	if command.Action != transition.AuthorizingAction() {
		return fmt.Errorf("review configuration recovery backed by command %q with action %q: %w",
			command.CommandID, command.Action, domain.ErrTransitionCommandMismatch)
	}
	item, _, err := tx.GetAttentionItemSnapshot(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("review configuration recovery command %q item %q: %w",
			command.CommandID, command.ItemID, err)
	}
	if item.ReviewConfigurationRecovery == nil ||
		*item.ReviewConfigurationRecovery != transition.Binding() {
		return fmt.Errorf("review configuration recovery command %q item %q binding: %w",
			command.CommandID, item.ID, domain.ErrReviewConfigRecoveryBindingMismatch)
	}
	failure, err := tx.GetReviewFailure(ctx, transition.InvocationID)
	if err != nil {
		return fmt.Errorf("review configuration recovery failure %q: %w", transition.InvocationID, err)
	}
	digest, err := tx.ReviewFailureBodyDigest(ctx, transition.InvocationID)
	if err != nil {
		return err
	}
	if failure.Class != domain.ReviewFailureConfiguration ||
		!transition.Binding().Matches(failure, digest) {
		return fmt.Errorf("review configuration recovery failure %q binding: %w",
			transition.InvocationID, domain.ErrReviewConfigRecoveryBindingMismatch)
	}
	superseded, err := tx.GetTrustProfile(ctx, transition.SupersededProfileDigest)
	if err != nil {
		return fmt.Errorf("review configuration recovery superseded profile %q: %w",
			transition.SupersededProfileDigest, err)
	}
	superseding, err := tx.GetTrustProfile(ctx, transition.SupersedingProfileDigest)
	if err != nil {
		return fmt.Errorf("review configuration recovery superseding profile %q: %w",
			transition.SupersedingProfileDigest, err)
	}
	latest, err := tx.LatestTrustProfile(ctx, transition.Repo)
	if err != nil {
		return fmt.Errorf("review configuration recovery latest profile for %q: %w",
			transition.Repo, err)
	}
	if latest.ProfileDigest != superseding.ProfileDigest ||
		superseding.Repo != transition.Repo || superseding.RepositoryID != transition.RepositoryID ||
		superseded.Repo != transition.Repo || superseded.RepositoryID != transition.RepositoryID {
		return fmt.Errorf("review configuration recovery profile %q is not %q's latest: %w",
			transition.SupersedingProfileDigest, transition.Repo,
			domain.ErrReviewConfigRecoveryBindingMismatch)
	}
	reviewOnly, err := domain.ReviewConfigurationOnlySupersession(superseded, superseding)
	if err != nil {
		return fmt.Errorf("review configuration recovery supersession: %w", err)
	}
	if !reviewOnly {
		return fmt.Errorf("review configuration recovery %q -> %q: %w",
			transition.SupersededProfileDigest, transition.SupersedingProfileDigest,
			domain.ErrReviewConfigSupersessionInvalid)
	}
	return nil
}

func reviewConfigRecoveryEnvironmental(err error) bool {
	var driverErr *sqlite.Error
	return errors.As(err, &driverErr) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, sql.ErrTxDone)
}

func ineffectiveReviewConfigRecovery(runID domain.RunID, err error) error {
	return fmt.Errorf("latest review configuration recovery transition %q: %w: %w",
		runID, domain.ErrReviewConfigRecoveryIneffective, err)
}

func (tx *ReadTx) LatestReviewConfigurationRecoveryTransition(
	ctx context.Context, runID domain.RunID,
) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
	var (
		storedRunID, invocationID, baseSHA, headSHA, failureDigest string
		repo, supersededDigest, supersedingDigest                  string
		repositoryID                                               int64
		commandID                                                  sql.NullString
		round                                                      int
		reason, occurredAt                                         string
	)
	err := tx.tx.QueryRowContext(ctx, latestReviewConfigRecoveryTransitionSQL, runID).Scan(
		&storedRunID, &invocationID, &round, &baseSHA, &headSHA, &failureDigest,
		&repo, &repositoryID, &supersededDigest, &supersedingDigest,
		&commandID, &reason, &occurredAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ReviewConfigurationRecoveryTransition{}, false, nil
	case err != nil:
		return domain.ReviewConfigurationRecoveryTransition{}, false,
			fmt.Errorf("latest review configuration recovery transition %q: %w", runID, err)
	}
	at, err := parseTime(occurredAt)
	if err != nil {
		return domain.ReviewConfigurationRecoveryTransition{}, false,
			ineffectiveReviewConfigRecovery(runID, fmt.Errorf("occurred_at %q: %w", occurredAt, err))
	}
	transition := domain.ReviewConfigurationRecoveryTransition{
		RunID: domain.RunID(storedRunID), InvocationID: domain.InvocationID(invocationID),
		Round: round, BaseSHA: baseSHA, HeadSHA: headSHA,
		FailureDigest: domain.Digest(failureDigest),
		Repo:          repo, RepositoryID: repositoryID,
		SupersededProfileDigest:  domain.Digest(supersededDigest),
		SupersedingProfileDigest: domain.Digest(supersedingDigest),
		Reason:                   reason, OccurredAt: at,
	}
	if commandID.Valid {
		transition.CommandID = &commandID.String
	}
	if transition.RunID != runID {
		return domain.ReviewConfigurationRecoveryTransition{}, false,
			ineffectiveReviewConfigRecovery(runID, errRowInconsistent)
	}
	if err := transition.Validate(); err != nil {
		return domain.ReviewConfigurationRecoveryTransition{}, false,
			ineffectiveReviewConfigRecovery(runID, err)
	}
	if err := tx.requireReviewConfigurationRecoveryCommand(ctx, transition); err != nil {
		if reviewConfigRecoveryEnvironmental(err) {
			return domain.ReviewConfigurationRecoveryTransition{}, false,
				fmt.Errorf("latest review configuration recovery transition %q: %w", runID, err)
		}
		return domain.ReviewConfigurationRecoveryTransition{}, false,
			ineffectiveReviewConfigRecovery(runID, err)
	}
	return transition, true, nil
}

func (tx *ReadTx) HasReviewConfigurationRecoveryTransition(
	ctx context.Context, runID domain.RunID, invocationID domain.InvocationID, failureDigest domain.Digest,
) (bool, error) {
	var one int
	err := tx.tx.QueryRowContext(ctx, `
SELECT 1 FROM review_configuration_recovery_transitions
WHERE run_id = ? AND invocation_id = ? AND failure_digest = ? LIMIT 1`,
		runID, invocationID, failureDigest).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("review configuration recovery presence %q: %w", runID, err)
	}
	return true, nil
}
