package domain

import (
	"fmt"
	"time"
)

// ControlPlaneMode is how the control plane holds its durability frontier and
// its one seat of authority (plan §5.9, issue #265). The zero value is
// invalid.
type ControlPlaneMode string

const (
	// ControlPlaneStandalone: local SQLite and artifacts are the durable
	// frontier, and the active epoch is implicit. The default, and the only
	// mode Phase 1 runs.
	ControlPlaneStandalone ControlPlaneMode = "standalone"
	// ControlPlanePortable: a remote head holds the durability frontier,
	// the active host, and the active epoch. Only a completed activation
	// ceremony enters it.
	ControlPlanePortable ControlPlaneMode = "portable"
)

// AllControlPlaneModes is the single registration point for control-plane
// modes.
var AllControlPlaneModes = []ControlPlaneMode{ControlPlaneStandalone, ControlPlanePortable}

func (m ControlPlaneMode) valid() bool {
	switch m {
	case ControlPlaneStandalone, ControlPlanePortable:
		return true
	default:
		return false
	}
}

// ControlPlane is this installation's one logical control plane: its stable
// id and its operating mode (plan §5.9). The store holds exactly one, seeded
// standalone. It holds no epoch and no head: in portable mode authority comes
// only from a head observed now (ControlPlane.Seat), so no stored bit can go
// stale.
type ControlPlane struct {
	ID   ControlPlaneID   `json:"id"`
	Mode ControlPlaneMode `json:"mode"`
}

// Validate reports whether the record has an id and a known mode.
func (c ControlPlane) Validate() error {
	if c.ID == "" {
		return fmt.Errorf("control plane id: %w", ErrEmptyID)
	}
	if !c.Mode.valid() {
		return fmt.Errorf("control plane %q mode %q: %w", c.ID, c.Mode, ErrInvalidControlPlane)
	}
	return nil
}

// EnrolledHost is a machine enrolled to hold the control plane's seat (plan
// §5.9, "Enrolled host identity is cryptographically backed"). It is not an
// execution host: one of those runs cordoned launches under the seat, never
// holds it, and carries no such key. The private key stays in the host's
// protected storage. Which enrolled host this machine is stays out of the
// database, because a takeover restores the whole database onto another
// machine.
type EnrolledHost struct {
	ID EnrolledHostID `json:"id"`
	// PublicKey is opaque here: non-empty and one line. The enrollment unit
	// picks the algorithm and tightens the check.
	PublicKey  string    `json:"public_key"`
	EnrolledAt time.Time `json:"enrolled_at"`
}

// Validate reports whether the record has an id, a single-line public key,
// and a UTC enrollment time.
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
