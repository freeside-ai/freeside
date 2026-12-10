package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type Device struct {
	ID          DeviceID     `json:"id"`
	DisplayName string       `json:"display_name"`
	Status      DeviceStatus `json:"status"`
	PairedAt    time.Time    `json:"paired_at"`
	RevokedAt   *time.Time   `json:"revoked_at"`
	Scope       DeviceScope  `json:"scope"`
}

func (d Device) Validate() error {
	if d.ID == "" {
		return fmt.Errorf("device id: %w", ErrEmptyID)
	}
	if d.DisplayName == "" {
		return fmt.Errorf("device display_name: %w", ErrEmptyField)
	}
	if !d.Status.valid() {
		return fmt.Errorf("device status %q: %w", d.Status, ErrInvalidDeviceStatus)
	}
	if !d.Scope.valid() {
		return fmt.Errorf("device scope %q: %w", d.Scope, ErrInvalidDeviceScope)
	}
	if d.PairedAt.IsZero() {
		return fmt.Errorf("device paired_at: %w", ErrMissingTimestamp)
	}
	switch d.Status {
	case DeviceActive:
		if d.RevokedAt != nil {
			return fmt.Errorf("device status %q with a revoked_at: %w", d.Status, ErrStatusTimestampTooStrong)
		}
	case DeviceRevoked:
		if d.RevokedAt == nil {
			return fmt.Errorf("device status %q without revoked_at: %w", d.Status, ErrStatusMissingTimestamp)
		}
	}
	if d.RevokedAt != nil {
		if d.RevokedAt.IsZero() {
			return fmt.Errorf("device revoked_at: %w", ErrMissingTimestamp)
		}
		if d.RevokedAt.Before(d.PairedAt) {
			return fmt.Errorf("device revoked_at before paired_at: %w", ErrTimestampOutOfOrder)
		}
	}
	return nil
}

func ParseDeviceScope(value string) (DeviceScope, error) {
	scope := DeviceScope(value)
	if !scope.valid() {
		return "", fmt.Errorf("device scope %q: %w", value, ErrInvalidDeviceScope)
	}
	return scope, nil
}

func (s DeviceScope) MaySend(kind CommandKind) bool {
	switch s {
	case DeviceScopeOperator:
		return true
	case DeviceScopeSubmitOnly:
		return kind == CommandKindSubmitTask
	}
	return false
}

func (s DeviceScope) ReceivesDeliveries() bool {
	switch s {
	case DeviceScopeOperator:
		return true
	case DeviceScopeSubmitOnly:
		return false
	}
	return false
}

func (s DeviceScope) MayNameAttachments() bool {
	switch s {
	case DeviceScopeOperator:
		return true
	case DeviceScopeSubmitOnly:
		return false
	}
	return false
}

type DeviceCredential struct {
	DeviceID   DeviceID             `json:"device_id"`
	Kind       DeviceCredentialKind `json:"kind"`
	Credential string               `json:"credential"`
}

func (c DeviceCredential) Validate() error {
	if c.DeviceID == "" {
		return fmt.Errorf("device credential device_id: %w", ErrEmptyID)
	}
	if !c.Kind.valid() {
		return fmt.Errorf("device credential kind %q: %w", c.Kind, ErrInvalidCredentialKind)
	}
	if c.Credential == "" {
		return fmt.Errorf("device credential material: %w", ErrEmptyField)
	}
	if c.Kind == CredentialHash && !isSHA256Digest(c.Credential) {
		return fmt.Errorf("device credential material: %w", ErrPlaintextCredential)
	}
	return nil
}

func isSHA256Digest(s string) bool {
	return contentaddr.Valid(s)
}
