package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const mintPairingCodeSQL = `
INSERT INTO pairing_codes (code_hash, created_at, expires_at, consumed_at, device_id, body)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (code_hash) DO NOTHING`

func (tx *InternalTx) MintPairingCode(ctx context.Context, code domain.PairingCode) error {
	if code.ConsumedAt != nil || code.DeviceID != nil {
		return fmt.Errorf("mint pairing code %q: a minted code must be unconsumed: %w",
			code.CodeHash, ErrImmutableConflict)
	}
	body, err := encode(code)
	if err != nil {
		return fmt.Errorf("mint pairing code %q: %w", code.CodeHash, err)
	}
	if err := tx.putImmutable(ctx, mintPairingCodeSQL,
		[]any{
			code.CodeHash, formatTime(code.CreatedAt), formatTime(code.ExpiresAt),
			formatTimePtr(code.ConsumedAt), code.DeviceID, body,
		},
		`SELECT body FROM pairing_codes WHERE code_hash = ?`, []any{code.CodeHash}, body); err != nil {
		return fmt.Errorf("mint pairing code %q: %w", code.CodeHash, err)
	}
	return nil
}

const consumePairingCodeSQL = `
UPDATE pairing_codes
SET consumed_at = ?, device_id = ?, body = ?
WHERE code_hash = ? AND device_id IS NULL`

func (tx *InternalTx) ConsumePairingCode(ctx context.Context, codeHash domain.Digest, deviceID domain.DeviceID, consumedAt time.Time) error {
	stored, err := tx.GetPairingCode(ctx, codeHash)
	if err != nil {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, err)
	}
	updated := stored
	updated.ConsumedAt = &consumedAt
	updated.DeviceID = &deviceID
	body, err := encode(updated)
	if err != nil {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, err)
	}
	if err := domain.ValidatePairingCodeTransition(stored, updated); err != nil {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, mapTransition(err))
	}
	if stored.ConsumedAt != nil {
		return nil
	}
	var occupied int
	err = tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pairing_codes WHERE device_id = ?`, deviceID).Scan(&occupied)
	if err != nil {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, err)
	}
	if occupied > 0 {
		return fmt.Errorf("consume pairing code %q: device %q already consumed a code: %w",
			codeHash, deviceID, ErrImmutableConflict)
	}
	res, err := tx.tx.ExecContext(ctx, consumePairingCodeSQL,
		formatTime(consumedAt), deviceID, body, codeHash)
	if err != nil {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, err)
	}
	if affected != 1 {
		return fmt.Errorf("consume pairing code %q: %w", codeHash, ErrImmutableConflict)
	}
	return nil
}

func (tx *ReadTx) GetPairingCode(ctx context.Context, codeHash domain.Digest) (domain.PairingCode, error) {
	var (
		createdAt  string
		expiresAt  string
		consumedAt sql.NullString
		deviceID   sql.NullString
		body       []byte
	)
	err := tx.tx.QueryRowContext(ctx,
		`SELECT created_at, expires_at, consumed_at, device_id, body FROM pairing_codes WHERE code_hash = ?`, codeHash).
		Scan(&createdAt, &expiresAt, &consumedAt, &deviceID, &body)
	if err != nil {
		return domain.PairingCode{}, fmt.Errorf("get pairing code %q: %w", codeHash, notFoundOr(err))
	}
	code, err := decode[domain.PairingCode](body)
	if err != nil {
		return domain.PairingCode{}, fmt.Errorf("get pairing code %q: %w", codeHash, err)
	}
	consistent := code.CodeHash == codeHash &&
		timeColumnEqual(createdAt, code.CreatedAt) &&
		timeColumnEqual(expiresAt, code.ExpiresAt) &&
		optionalTimeColumnEqual(consumedAt, code.ConsumedAt)
	if deviceID.Valid {
		consistent = consistent && code.DeviceID != nil && *code.DeviceID == domain.DeviceID(deviceID.String)
	} else {
		consistent = consistent && code.DeviceID == nil
	}
	if !consistent {
		return domain.PairingCode{}, fmt.Errorf("get pairing code %q: %w", codeHash, errRowInconsistent)
	}
	return code, nil
}

//nolint:gosec // constant SQL over the verifier-material table; no credential value appears
const recordDeviceCredentialSQL = `
INSERT INTO device_credentials (device_id, credential_kind, credential)
VALUES (?, ?, ?)
ON CONFLICT (device_id) DO NOTHING`

func (tx *InternalTx) RecordDeviceCredential(ctx context.Context, credential domain.DeviceCredential) error {
	if err := credential.Validate(); err != nil {
		return fmt.Errorf("record device credential %q: %w", credential.DeviceID, err)
	}
	res, err := tx.tx.ExecContext(ctx, recordDeviceCredentialSQL,
		credential.DeviceID, string(credential.Kind), credential.Credential)
	if err != nil {
		return fmt.Errorf("record device credential %q: %w", credential.DeviceID, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record device credential %q: %w", credential.DeviceID, err)
	}
	if inserted > 0 {
		return nil
	}
	existing, err := tx.GetDeviceCredential(ctx, credential.DeviceID)
	if err != nil {
		return fmt.Errorf("record device credential %q: %w", credential.DeviceID, err)
	}
	if existing != credential {
		return fmt.Errorf("record device credential %q: %w", credential.DeviceID, ErrImmutableConflict)
	}
	return nil
}

func (tx *ReadTx) GetDeviceCredential(ctx context.Context, deviceID domain.DeviceID) (domain.DeviceCredential, error) {
	var kind, material string
	err := tx.tx.QueryRowContext(ctx,
		`SELECT credential_kind, credential FROM device_credentials WHERE device_id = ?`, deviceID).
		Scan(&kind, &material)
	if err != nil {
		return domain.DeviceCredential{}, fmt.Errorf("get device credential %q: %w", deviceID, notFoundOr(err))
	}
	credential := domain.DeviceCredential{
		DeviceID: deviceID, Kind: domain.DeviceCredentialKind(kind), Credential: material,
	}
	if err := credential.Validate(); err != nil {
		return domain.DeviceCredential{}, fmt.Errorf("get device credential %q: %w", deviceID, err)
	}
	return credential, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func formatTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

func parseTime(column string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, column)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse RFC3339Nano timestamp: %w", err)
	}
	return t.UTC(), nil
}

func timeColumnEqual(column string, want time.Time) bool {
	parsed, err := parseTime(column)
	if err != nil {
		return false
	}
	return parsed.Equal(want)
}

func optionalTimeColumnEqual(column sql.NullString, want *time.Time) bool {
	if !column.Valid || want == nil {
		return !column.Valid && want == nil
	}
	return timeColumnEqual(column.String, *want)
}
