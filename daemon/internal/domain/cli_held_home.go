package domain

import (
	"fmt"
	"time"
)

type CLIHeldHomeLease struct {
	EnrollmentID    ClientEnrollmentID
	ExecutionHostID ExecutionHostID
	Holder          InvocationID
	Fence           int64
	Generation      int
	AuthStoreVolume string
	AcquiredAt      time.Time
	ExpiresAt       time.Time
	ReleasedAt      *time.Time
}

func (l CLIHeldHomeLease) Validate() error {
	if err := validateCLIHeldHome("lease", l.EnrollmentID, l.ExecutionHostID, l.Holder); err != nil {
		return err
	}
	if l.Fence < 1 {
		return fmt.Errorf("cli-held home lease %s on %s fence %d: %w", l.EnrollmentID, l.ExecutionHostID, l.Fence, ErrNonPositive)
	}
	if l.Generation < 0 {
		return fmt.Errorf("cli-held home lease %s on %s generation %d: %w",
			l.EnrollmentID, l.ExecutionHostID, l.Generation, ErrNonPositive)
	}
	if l.AuthStoreVolume == "" {
		return fmt.Errorf("cli-held home lease %s on %s auth_store_volume: %w", l.EnrollmentID, l.ExecutionHostID, ErrEmptyField)
	}
	return validateCLIHeldWindow("lease", l.AcquiredAt, &l.ExpiresAt, l.ReleasedAt)
}

func (l CLIHeldHomeLease) HeldAt(now time.Time) bool {
	return l.ReleasedAt == nil && !now.Before(l.AcquiredAt) && now.Before(l.ExpiresAt)
}

type CLIHeldHomeHold struct {
	EnrollmentID    ClientEnrollmentID
	ExecutionHostID ExecutionHostID
	Holder          InvocationID
	Generation      int
	AcquiredAt      time.Time
	ExpiresAt       *time.Time
	ReleasedAt      *time.Time
}

func (h CLIHeldHomeHold) Validate() error {
	if err := validateCLIHeldHome("hold", h.EnrollmentID, h.ExecutionHostID, h.Holder); err != nil {
		return err
	}
	if h.Generation < 1 {
		return fmt.Errorf("cli-held home hold %s on %s generation %d: %w",
			h.EnrollmentID, h.ExecutionHostID, h.Generation, ErrNonPositive)
	}
	return validateCLIHeldWindow("hold", h.AcquiredAt, h.ExpiresAt, h.ReleasedAt)
}

func (h CLIHeldHomeHold) HeldAt(now time.Time) bool {
	return h.ReleasedAt == nil && !now.Before(h.AcquiredAt) && (h.ExpiresAt == nil || now.Before(*h.ExpiresAt))
}

type SignInLapse struct {
	EnrollmentID ClientEnrollmentID
	Generation   int
	ObservedAt   time.Time
}

func (l SignInLapse) Validate() error {
	if l.EnrollmentID == "" {
		return fmt.Errorf("sign-in lapse enrollment_id: %w", ErrEmptyID)
	}
	if l.Generation < 1 {
		return fmt.Errorf("sign-in lapse %s generation %d: %w", l.EnrollmentID, l.Generation, ErrNonPositive)
	}
	return validateUTC("sign-in lapse observed_at", l.ObservedAt)
}

func validateCLIHeldHome(
	record string, enrollment ClientEnrollmentID, host ExecutionHostID, holder InvocationID,
) error {
	switch {
	case enrollment == "":
		return fmt.Errorf("cli-held home %s enrollment_id: %w", record, ErrEmptyID)
	case host == "":
		return fmt.Errorf("cli-held home %s %s execution_host_id: %w", record, enrollment, ErrEmptyID)
	case holder == "":
		return fmt.Errorf("cli-held home %s %s on %s holder: %w", record, enrollment, host, ErrEmptyID)
	}
	return nil
}

func validateCLIHeldWindow(record string, acquiredAt time.Time, expiresAt, releasedAt *time.Time) error {
	if err := validateUTC("cli-held home "+record+" acquired_at", acquiredAt); err != nil {
		return err
	}
	if expiresAt != nil {
		if err := validateUTC("cli-held home "+record+" expires_at", *expiresAt); err != nil {
			return err
		}
		if !expiresAt.After(acquiredAt) {
			return fmt.Errorf("cli-held home %s expires_at %s, acquired_at %s: %w",
				record, *expiresAt, acquiredAt, ErrTimestampOutOfOrder)
		}
	}
	if releasedAt != nil {
		if err := validateUTC("cli-held home "+record+" released_at", *releasedAt); err != nil {
			return err
		}
		if releasedAt.Before(acquiredAt) || (expiresAt != nil && releasedAt.After(*expiresAt)) {
			return fmt.Errorf("cli-held home %s released_at %s is outside the window from %s: %w",
				record, *releasedAt, acquiredAt, ErrTimestampOutOfOrder)
		}
	}
	return nil
}
