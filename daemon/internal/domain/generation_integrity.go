package domain

import (
	"fmt"
	"time"
)

type CredentialIntegrityFinding string

const (
	CredentialIntegrityTruncation CredentialIntegrityFinding = "truncation"
	CredentialIntegrityCorruption CredentialIntegrityFinding = "corruption"
)

var AllCredentialIntegrityFindings = []CredentialIntegrityFinding{
	CredentialIntegrityTruncation, CredentialIntegrityCorruption,
}

func (f CredentialIntegrityFinding) valid() bool {
	switch f {
	case CredentialIntegrityTruncation, CredentialIntegrityCorruption:
		return true
	default:
		return false
	}
}

type GenerationIntegrityMark struct {
	EnrollmentID ClientEnrollmentID         `json:"enrollment_id"`
	Ordinal      int                        `json:"ordinal"`
	Finding      CredentialIntegrityFinding `json:"finding"`
	ObservedAt   time.Time                  `json:"observed_at"`
}

func (m GenerationIntegrityMark) Validate() error {
	if m.EnrollmentID == "" {
		return fmt.Errorf("generation integrity mark enrollment_id: %w", ErrEmptyID)
	}
	if m.Ordinal < 1 {
		return fmt.Errorf("generation integrity mark %s ordinal %d: %w", m.EnrollmentID, m.Ordinal, ErrNonPositive)
	}
	if !m.Finding.valid() {
		return fmt.Errorf("generation integrity mark %s/%d finding %q: %w",
			m.EnrollmentID, m.Ordinal, m.Finding, ErrInvalidCredentialIntegrityFinding)
	}
	if m.ObservedAt.IsZero() {
		return fmt.Errorf("generation integrity mark %s/%d observed_at: %w",
			m.EnrollmentID, m.Ordinal, ErrMissingTimestamp)
	}
	if m.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("generation integrity mark %s/%d observed_at: %w",
			m.EnrollmentID, m.Ordinal, ErrTimestampNotUTC)
	}
	return nil
}

type GenerationIntegrityMarkedError struct {
	Mark GenerationIntegrityMark
}

func (e *GenerationIntegrityMarkedError) Error() string {
	return fmt.Sprintf("enrollment %s generation %d is marked %s: %v",
		e.Mark.EnrollmentID, e.Mark.Ordinal, e.Mark.Finding, ErrGenerationIntegrityMarked)
}

func (e *GenerationIntegrityMarkedError) Is(target error) bool {
	return target == ErrGenerationIntegrityMarked
}
