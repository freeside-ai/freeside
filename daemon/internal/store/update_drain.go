package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordUpdateDrainTransitionSQL = `
INSERT INTO update_drain_transitions (state, build, forced, occurred_at)
VALUES (?, ?, ?, ?)`
	latestUpdateDrainTransitionSQL = `
SELECT state, build, forced, occurred_at
FROM update_drain_transitions ORDER BY id DESC LIMIT 1`
)

func (tx *InternalTx) RecordUpdateDrainTransition(
	ctx context.Context, transition domain.UpdateDrainTransition,
) error {
	if err := transition.Validate(); err != nil {
		return fmt.Errorf("record update drain transition: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordUpdateDrainTransitionSQL,
		transition.State, transition.Build, transition.Forced,
		formatTime(transition.OccurredAt)); err != nil {
		return fmt.Errorf("record update drain transition: %w", err)
	}
	return nil
}

var ErrUpdateDrainInForce = errors.New("an update drain is in force")

func (tx *ReadTx) RequireNoUpdateDrain(ctx context.Context) error {
	drain, err := tx.UpdateDrainInForce(ctx)
	if err != nil {
		return err
	}
	if drain != nil {
		return ErrUpdateDrainInForce
	}
	return nil
}

func (tx *WriteTx) ClearUpdateDrainHolds(ctx context.Context) error {
	if err := tx.recordEndedRunHolds(ctx, time.Now().UTC(),
		selectEndingHoldsOfReasonSQL, domain.HoldUpdateDrain); err != nil {
		return fmt.Errorf("clear update drain holds: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx,
		`DELETE FROM run_hold_observations WHERE reason = ?`, domain.HoldUpdateDrain); err != nil {
		return fmt.Errorf("clear update drain holds: %w", err)
	}
	return nil
}

func (tx *ReadTx) UpdateDrainInForce(ctx context.Context) (*domain.UpdateDrainTransition, error) {
	latest, found, err := tx.latestUpdateDrainTransition(ctx)
	if err != nil || !found || latest.State != domain.UpdateDrainDraining {
		return nil, err
	}
	return &latest, nil
}

func (tx *ReadTx) latestUpdateDrainTransition(
	ctx context.Context,
) (domain.UpdateDrainTransition, bool, error) {
	transition, err := scanUpdateDrainTransition(tx.tx.QueryRowContext(ctx, latestUpdateDrainTransitionSQL))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.UpdateDrainTransition{}, false, nil
	case err != nil:
		return domain.UpdateDrainTransition{}, false, fmt.Errorf("latest update drain transition: %w", err)
	}
	return transition, true, nil
}

func scanUpdateDrainTransition(row scanner) (domain.UpdateDrainTransition, error) {
	var (
		state      string
		build      string
		forced     bool
		occurredAt string
	)
	if err := row.Scan(&state, &build, &forced, &occurredAt); err != nil {
		return domain.UpdateDrainTransition{}, err
	}
	at, err := parseTime(occurredAt)
	if err != nil {
		return domain.UpdateDrainTransition{}, fmt.Errorf("occurred_at %q: %w", occurredAt, err)
	}
	transition := domain.UpdateDrainTransition{
		State:      domain.UpdateDrainState(state),
		Build:      domain.Digest(build),
		Forced:     forced,
		OccurredAt: at,
	}
	if err := transition.Validate(); err != nil {
		return domain.UpdateDrainTransition{}, err
	}
	return transition, nil
}
