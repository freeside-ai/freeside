package domain

import (
	"fmt"
	"time"
)

type DeviceNotificationPreference struct {
	DeviceID  DeviceID  `json:"device_id"`
	Enabled   bool      `json:"enabled"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (p DeviceNotificationPreference) Validate() error {
	if p.DeviceID == "" {
		return fmt.Errorf("device notification preference device_id: %w", ErrEmptyID)
	}
	if p.UpdatedAt.IsZero() {
		return fmt.Errorf("device notification preference updated_at: %w", ErrMissingTimestamp)
	}
	return nil
}
