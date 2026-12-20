package domain

import (
	"fmt"
	"slices"
	"time"
)

type AntigravityCallKind string

const (
	AntigravityCallReview       AntigravityCallKind = "review"
	AntigravityCallModelList    AntigravityCallKind = "model_list"
	AntigravityCallUsageReading AntigravityCallKind = "usage_reading"
	AntigravityCallProofLaunch  AntigravityCallKind = "proof_launch"
	AntigravityCallWriter       AntigravityCallKind = "writer"
)

var AllAntigravityCallKinds = []AntigravityCallKind{
	AntigravityCallReview, AntigravityCallModelList, AntigravityCallUsageReading, AntigravityCallProofLaunch,
	AntigravityCallWriter,
}

func (k AntigravityCallKind) valid() bool {
	switch k {
	case AntigravityCallReview, AntigravityCallModelList, AntigravityCallUsageReading, AntigravityCallProofLaunch,
		AntigravityCallWriter:
		return true
	default:
		return false
	}
}

func ParseAntigravityCallKind(value string) (AntigravityCallKind, error) {
	kind := AntigravityCallKind(value)
	if !kind.valid() {
		return "", fmt.Errorf("antigravity call kind %q: %w", value, ErrAntigravityCallKindUnknown)
	}
	return kind, nil
}

func ValidateAntigravityCallKinds(kinds []AntigravityCallKind) error {
	for i, kind := range kinds {
		if !kind.valid() {
			return fmt.Errorf("antigravity call kind %q: %w", kind, ErrAntigravityCallKindUnknown)
		}
		if slices.Contains(kinds[:i], kind) {
			return fmt.Errorf("antigravity call kind %q named twice: %w", kind, ErrAntigravityCallApprovalInvalid)
		}
	}
	return nil
}

type AntigravityCallApproval struct {
	EnrollmentID ClientEnrollmentID
	Generation   int
	Kinds        []AntigravityCallKind
	ApprovedAt   time.Time
	WithdrawnAt  *time.Time
}

func (a AntigravityCallApproval) Validate() error {
	if a.EnrollmentID == "" {
		return fmt.Errorf("antigravity call approval enrollment_id: %w", ErrEmptyID)
	}
	if a.Generation < 1 {
		return fmt.Errorf("antigravity call approval %s generation %d: %w",
			a.EnrollmentID, a.Generation, ErrNonPositive)
	}
	if len(a.Kinds) == 0 {
		return fmt.Errorf("antigravity call approval %s names no kind: %w",
			a.EnrollmentID, ErrAntigravityCallApprovalInvalid)
	}
	if err := ValidateAntigravityCallKinds(a.Kinds); err != nil {
		return fmt.Errorf("antigravity call approval %s: %w", a.EnrollmentID, err)
	}
	if err := validateUTC("antigravity call approval approved_at", a.ApprovedAt); err != nil {
		return err
	}
	if a.WithdrawnAt != nil {
		return validateUTC("antigravity call approval withdrawn_at", *a.WithdrawnAt)
	}
	return nil
}

func (a AntigravityCallApproval) Covers(kind AntigravityCallKind) bool {
	return a.WithdrawnAt == nil && kind.valid() && slices.Contains(a.Kinds, kind)
}
