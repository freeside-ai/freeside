package domain

import (
	"fmt"
	"time"
)

type PairingCode struct {
	CodeHash   Digest      `json:"code_hash"`
	CreatedAt  time.Time   `json:"created_at"`
	ExpiresAt  time.Time   `json:"expires_at"`
	ConsumedAt *time.Time  `json:"consumed_at"`
	DeviceID   *DeviceID   `json:"device_id"`
	Scope      DeviceScope `json:"scope"`
}

func (p PairingCode) Validate() error {
	if p.CodeHash == "" {
		return fmt.Errorf("pairing code code_hash: %w", ErrEmptyID)
	}
	if !isSHA256Digest(string(p.CodeHash)) {
		return fmt.Errorf("pairing code code_hash: %w", ErrPlaintextCredential)
	}
	if !p.Scope.valid() {
		return fmt.Errorf("pairing code scope %q: %w", p.Scope, ErrInvalidDeviceScope)
	}
	if p.CreatedAt.IsZero() {
		return fmt.Errorf("pairing code created_at: %w", ErrMissingTimestamp)
	}
	if p.ExpiresAt.IsZero() {
		return fmt.Errorf("pairing code expires_at: %w", ErrMissingTimestamp)
	}
	if !p.ExpiresAt.After(p.CreatedAt) {
		return fmt.Errorf("pairing code expires_at not after created_at: %w", ErrTimestampOutOfOrder)
	}
	if (p.ConsumedAt == nil) != (p.DeviceID == nil) {
		return fmt.Errorf("pairing code consumption pair: %w", ErrConsumptionInconsistent)
	}
	if p.ConsumedAt != nil {
		if p.ConsumedAt.IsZero() {
			return fmt.Errorf("pairing code consumed_at: %w", ErrMissingTimestamp)
		}
		if p.ConsumedAt.Before(p.CreatedAt) {
			return fmt.Errorf("pairing code consumed_at before created_at: %w", ErrTimestampOutOfOrder)
		}
		if *p.DeviceID == "" {
			return fmt.Errorf("pairing code device_id: %w", ErrEmptyID)
		}
	}
	return nil
}
