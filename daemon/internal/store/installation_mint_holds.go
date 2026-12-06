package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type InstallationMintHold struct {
	InstallationID int64
	RegistrationID int64
	RequestedAt    time.Time
	HeldUntil      time.Time
}

const (
	recordInstallationMintHoldSQL = `
INSERT INTO publish_installation_mint_holds (installation_id, registration_id, requested_at, held_until)
VALUES (?, ?, ?, ?)
ON CONFLICT (installation_id) DO UPDATE SET
    registration_id = excluded.registration_id,
    requested_at    = excluded.requested_at,
    held_until      = excluded.held_until`
	releaseInstallationMintHoldSQL = `
DELETE FROM publish_installation_mint_holds WHERE installation_id = ?`
	readInstallationMintHoldSQL = `
SELECT registration_id, requested_at, held_until
FROM publish_installation_mint_holds WHERE installation_id = ?`
)

func (hold InstallationMintHold) validate() error {
	if hold.InstallationID <= 0 {
		return fmt.Errorf("installation id %d is not positive", hold.InstallationID)
	}
	if hold.RegistrationID <= 0 {
		return fmt.Errorf("registration id %d is not positive", hold.RegistrationID)
	}
	if hold.RequestedAt.IsZero() || hold.HeldUntil.IsZero() {
		return errors.New("zero time")
	}
	if !hold.HeldUntil.After(hold.RequestedAt) {
		return errors.New("deadline is not after the request")
	}
	return nil
}

func (tx *InternalTx) RecordInstallationMintHold(ctx context.Context, hold InstallationMintHold) error {
	if err := hold.validate(); err != nil {
		return fmt.Errorf("record installation mint hold: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordInstallationMintHoldSQL,
		hold.InstallationID, hold.RegistrationID,
		formatTime(hold.RequestedAt), formatTime(hold.HeldUntil)); err != nil {
		return fmt.Errorf("record installation mint hold: %w", err)
	}
	return nil
}

func (tx *InternalTx) ReleaseInstallationMintHold(ctx context.Context, installationID int64) error {
	if _, err := tx.tx.ExecContext(ctx, releaseInstallationMintHoldSQL, installationID); err != nil {
		return fmt.Errorf("release installation mint hold: %w", err)
	}
	return nil
}

func (tx *ReadTx) InstallationMintHold(ctx context.Context, installationID int64) (InstallationMintHold, bool, error) {
	hold := InstallationMintHold{InstallationID: installationID}
	var requestedAt, heldUntil string
	err := tx.tx.QueryRowContext(ctx, readInstallationMintHoldSQL, installationID).
		Scan(&hold.RegistrationID, &requestedAt, &heldUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return InstallationMintHold{}, false, nil
	}
	if err != nil {
		return InstallationMintHold{}, false, fmt.Errorf("read installation mint hold: %w", err)
	}
	if hold.RequestedAt, err = parseTime(requestedAt); err != nil {
		return InstallationMintHold{}, false, fmt.Errorf("read installation mint hold: stored requested_at invalid: %w", err)
	}
	if hold.HeldUntil, err = parseTime(heldUntil); err != nil {
		return InstallationMintHold{}, false, fmt.Errorf("read installation mint hold: stored held_until invalid: %w", err)
	}
	if err := hold.validate(); err != nil {
		return InstallationMintHold{}, false, fmt.Errorf("read installation mint hold: stored row invalid: %w", err)
	}
	return hold, true, nil
}
