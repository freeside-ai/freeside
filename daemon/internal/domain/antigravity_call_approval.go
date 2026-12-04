package domain

import (
	"fmt"
	"slices"
	"time"
)

// AntigravityCallKind names one kind of Antigravity call the daemon may start
// with no person behind it (#3946). Each such call runs on the owner's
// personal Google plan, so it needs a standing approval on its enrollment
// that names its kind. The writer's kinds are not here: they are named only
// after the owner's go for phase 2.
type AntigravityCallKind string

const (
	// AntigravityCallReview is an independent review an Antigravity agent runs.
	AntigravityCallReview AntigravityCallKind = "review"
	// AntigravityCallModelList is model discovery: the CLI lists the models
	// the sign-in may run.
	AntigravityCallModelList AntigravityCallKind = "model_list"
	// AntigravityCallUsageReading reads the plan's usage for the operator.
	AntigravityCallUsageReading AntigravityCallKind = "usage_reading"
	// AntigravityCallProofLaunch is a lineup probe or conformance launch.
	AntigravityCallProofLaunch AntigravityCallKind = "proof_launch"
)

// AllAntigravityCallKinds lists every valid AntigravityCallKind: the one
// registration point for a new kind.
var AllAntigravityCallKinds = []AntigravityCallKind{
	AntigravityCallReview, AntigravityCallModelList, AntigravityCallUsageReading, AntigravityCallProofLaunch,
}

func (k AntigravityCallKind) valid() bool {
	switch k {
	case AntigravityCallReview, AntigravityCallModelList, AntigravityCallUsageReading, AntigravityCallProofLaunch:
		return true
	default:
		return false
	}
}

// ParseAntigravityCallKind resolves an operator's or a stored kind. The
// enum predicate is unexported, so the command parser and the store decode
// validate through this; anything outside the enum refuses with
// ErrAntigravityCallKindUnknown.
func ParseAntigravityCallKind(value string) (AntigravityCallKind, error) {
	kind := AntigravityCallKind(value)
	if !kind.valid() {
		return "", fmt.Errorf("antigravity call kind %q: %w", value, ErrAntigravityCallKindUnknown)
	}
	return kind, nil
}

// ValidateAntigravityCallKinds refuses a kind outside the enum
// (ErrAntigravityCallKindUnknown) and a kind named twice
// (ErrAntigravityCallApprovalInvalid). An empty list passes: it is the
// operator's "none", a sign-in with no approval.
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

// AntigravityCallApproval is the owner's standing approval on one
// Antigravity enrollment, given at the sign-in that recorded Generation. It
// names each kind of call it covers; no kind implies another. A re-sign-in
// or the operator's withdraw command ends it by setting WithdrawnAt, and a
// later generation never inherits it, so the store's gate matches it only
// against the enrollment's current generation.
type AntigravityCallApproval struct {
	EnrollmentID ClientEnrollmentID
	Generation   int
	Kinds        []AntigravityCallKind
	ApprovedAt   time.Time
	WithdrawnAt  *time.Time
}

// Validate reports whether the approval is well-formed: a persisted
// generation, at least one kind, every kind in the enum and named once, and
// UTC times. A withdrawal is not ordered against the approval: a clock that
// stepped back must not make an ended approval unreadable.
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

// Covers reports whether the approval is live and names kind. It decides
// nothing about the generation; the store's gate holds the approval to the
// enrollment's current one.
func (a AntigravityCallApproval) Covers(kind AntigravityCallKind) bool {
	return a.WithdrawnAt == nil && kind.valid() && slices.Contains(a.Kinds, kind)
}
