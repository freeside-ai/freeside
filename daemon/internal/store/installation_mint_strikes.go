package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

type InstallationMintStrike struct {
	InstallationID int64
	RegistrationID int64
	RequestedAt    time.Time
	HeldUntil      time.Time
}

type InstallationMintStrikeLimitError struct {
	InstallationID int64
	HeldUntil      time.Time
}

func (e *InstallationMintStrikeLimitError) Error() string {
	return fmt.Sprintf("installation %d has no free mint strike until %s", e.InstallationID, formatTime(e.HeldUntil))
}

const (
	recordInstallationMintStrikeSQL = `
INSERT INTO publish_installation_mint_strikes (installation_id, registration_id, requested_at, held_until)
VALUES (?, ?, ?, ?)`
	releaseInstallationMintStrikeSQL = `
DELETE FROM publish_installation_mint_strikes WHERE installation_id = ? AND requested_at = ?`
	readInstallationMintStrikesSQL = `
SELECT registration_id, requested_at, held_until
FROM publish_installation_mint_strikes WHERE installation_id = ?`
)

func (strike InstallationMintStrike) validate() error {
	if strike.InstallationID <= 0 {
		return fmt.Errorf("installation id %d is not positive", strike.InstallationID)
	}
	if strike.RegistrationID <= 0 {
		return fmt.Errorf("registration id %d is not positive", strike.RegistrationID)
	}
	if strike.RequestedAt.IsZero() || strike.HeldUntil.IsZero() {
		return errors.New("zero time")
	}
	if !strike.HeldUntil.After(strike.RequestedAt) {
		return errors.New("deadline is not after the request")
	}
	return nil
}

func (tx *InternalTx) RecordInstallationMintStrike(ctx context.Context, strike InstallationMintStrike, limit int) error {
	if err := strike.validate(); err != nil {
		return fmt.Errorf("record installation mint strike: %w", err)
	}
	if limit <= 0 {
		return fmt.Errorf("record installation mint strike: limit %d is not positive", limit)
	}
	existing, err := tx.InstallationMintStrikes(ctx, strike.InstallationID)
	if err != nil {
		return fmt.Errorf("record installation mint strike: %w", err)
	}
	var unexpiredEnds []time.Time
	for _, prior := range existing {
		if !prior.HeldUntil.After(strike.RequestedAt) {
			if err := tx.ReleaseInstallationMintStrike(ctx, prior.InstallationID, prior.RequestedAt); err != nil {
				return fmt.Errorf("record installation mint strike: drop an expired one: %w", err)
			}
			continue
		}
		unexpiredEnds = append(unexpiredEnds, prior.HeldUntil)
	}
	if len(unexpiredEnds) >= limit {
		slices.SortFunc(unexpiredEnds, time.Time.Compare)
		belowLimitAt := unexpiredEnds[len(unexpiredEnds)-limit]
		return &InstallationMintStrikeLimitError{InstallationID: strike.InstallationID, HeldUntil: belowLimitAt}
	}
	if _, err := tx.tx.ExecContext(ctx, recordInstallationMintStrikeSQL,
		strike.InstallationID, strike.RegistrationID,
		formatTime(strike.RequestedAt), formatTime(strike.HeldUntil)); err != nil {
		return fmt.Errorf("record installation mint strike: %w", err)
	}
	return nil
}

func (tx *InternalTx) ReleaseInstallationMintStrike(ctx context.Context, installationID int64, requestedAt time.Time) error {
	if _, err := tx.tx.ExecContext(ctx, releaseInstallationMintStrikeSQL, installationID, formatTime(requestedAt)); err != nil {
		return fmt.Errorf("release installation mint strike: %w", err)
	}
	return nil
}

func (tx *ReadTx) InstallationMintStrikes(ctx context.Context, installationID int64) ([]InstallationMintStrike, error) {
	rows, err := tx.tx.QueryContext(ctx, readInstallationMintStrikesSQL, installationID)
	if err != nil {
		return nil, fmt.Errorf("read installation mint strikes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var strikes []InstallationMintStrike
	for rows.Next() {
		strike := InstallationMintStrike{InstallationID: installationID}
		var requestedAt, heldUntil string
		if err := rows.Scan(&strike.RegistrationID, &requestedAt, &heldUntil); err != nil {
			return nil, fmt.Errorf("read installation mint strikes: %w", err)
		}
		if strike.RequestedAt, err = parseTime(requestedAt); err != nil {
			return nil, fmt.Errorf("read installation mint strikes: stored requested_at invalid: %w", err)
		}
		if strike.HeldUntil, err = parseTime(heldUntil); err != nil {
			return nil, fmt.Errorf("read installation mint strikes: stored held_until invalid: %w", err)
		}
		if err := strike.validate(); err != nil {
			return nil, fmt.Errorf("read installation mint strikes: stored row invalid: %w", err)
		}
		strikes = append(strikes, strike)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read installation mint strikes: %w", err)
	}
	slices.SortFunc(strikes, func(a, b InstallationMintStrike) int { return a.RequestedAt.Compare(b.RequestedAt) })
	return strikes, nil
}
