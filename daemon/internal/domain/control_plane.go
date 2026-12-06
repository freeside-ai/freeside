package domain

import (
	"fmt"
	"time"
)

type ControlPlaneMode string

const (
	ControlPlaneStandalone ControlPlaneMode = "standalone"
	ControlPlanePortable   ControlPlaneMode = "portable"
)

var AllControlPlaneModes = []ControlPlaneMode{ControlPlaneStandalone, ControlPlanePortable}

func (m ControlPlaneMode) valid() bool {
	switch m {
	case ControlPlaneStandalone, ControlPlanePortable:
		return true
	default:
		return false
	}
}

type ControlPlane struct {
	ID   ControlPlaneID   `json:"id"`
	Mode ControlPlaneMode `json:"mode"`
}

func (c ControlPlane) Validate() error {
	if c.ID == "" {
		return fmt.Errorf("control plane id: %w", ErrEmptyID)
	}
	if !c.Mode.valid() {
		return fmt.Errorf("control plane %q mode %q: %w", c.ID, c.Mode, ErrInvalidControlPlane)
	}
	return nil
}

type EnrolledHost struct {
	ID         EnrolledHostID `json:"id"`
	PublicKey  string         `json:"public_key"`
	EnrolledAt time.Time      `json:"enrolled_at"`
}

func (h EnrolledHost) Validate() error {
	if h.ID == "" {
		return fmt.Errorf("enrolled host id: %w", ErrEmptyID)
	}
	if !singleLine(h.PublicKey) {
		return fmt.Errorf("enrolled host %q public key: %w", h.ID, ErrInvalidEnrolledHost)
	}
	if h.EnrolledAt.IsZero() {
		return fmt.Errorf("enrolled host %q enrolled_at: %w", h.ID, ErrMissingTimestamp)
	}
	if h.EnrolledAt.Location() != time.UTC {
		return fmt.Errorf("enrolled host %q enrolled_at: %w", h.ID, ErrTimestampNotUTC)
	}
	return nil
}
