package domain

import "fmt"

type LaunchReservationKind string

const (
	ReservationExecution     LaunchReservationKind = "execution"
	ReservationReview        LaunchReservationKind = "review"
	ReservationVerification  LaunchReservationKind = "verification"
	ReservationImageBuild    LaunchReservationKind = "image_build"
	ReservationImageRegistry LaunchReservationKind = "image_registry"
	ReservationProofPass     LaunchReservationKind = "proof_pass"
	ReservationProbe         LaunchReservationKind = "probe"
)

var AllLaunchReservationKinds = []LaunchReservationKind{
	ReservationExecution, ReservationReview, ReservationVerification,
	ReservationImageBuild, ReservationImageRegistry, ReservationProofPass, ReservationProbe,
}

func (k LaunchReservationKind) valid() bool {
	switch k {
	case ReservationExecution, ReservationReview, ReservationVerification,
		ReservationImageBuild, ReservationImageRegistry, ReservationProofPass, ReservationProbe:
		return true
	default:
		return false
	}
}

func (k LaunchReservationKind) ForRun() bool {
	switch k {
	case ReservationExecution, ReservationReview, ReservationVerification:
		return true
	case ReservationImageBuild, ReservationImageRegistry, ReservationProofPass, ReservationProbe:
		return false
	}
	return false
}

type LaunchReservation struct {
	InvocationID InvocationID          `json:"invocation_id"`
	RunID        RunID                 `json:"run_id"`
	Kind         LaunchReservationKind `json:"kind"`
	MemoryMiB    int                   `json:"memory_mib"`
	OverheadMiB  int                   `json:"overhead_mib"`
}

func (r LaunchReservation) TotalMiB() int { return r.MemoryMiB + r.OverheadMiB }

func (r LaunchReservation) Validate() error {
	if r.InvocationID == "" {
		return fmt.Errorf("launch reservation invocation_id: %w", ErrEmptyID)
	}
	if !r.Kind.valid() {
		return fmt.Errorf("launch reservation %s kind %q: %w", r.InvocationID, r.Kind, ErrInvalidLaunchReservationKind)
	}
	if r.Kind.ForRun() && r.RunID == "" {
		return fmt.Errorf("launch reservation %s run_id: %w", r.InvocationID, ErrEmptyID)
	}
	if !r.Kind.ForRun() && r.RunID != "" {
		return fmt.Errorf("launch reservation %s of kind %s names run %s: %w",
			r.InvocationID, r.Kind, r.RunID, ErrDaemonReservationRun)
	}
	if r.MemoryMiB < 1 {
		return fmt.Errorf("launch reservation %s memory_mib %d: %w", r.InvocationID, r.MemoryMiB, ErrNonPositive)
	}
	if r.OverheadMiB < 0 {
		return fmt.Errorf("launch reservation %s overhead_mib %d: %w", r.InvocationID, r.OverheadMiB, ErrNegativeSize)
	}
	return nil
}

type MachineCapacityHold struct {
	ReservationMiB int `json:"reservation_mib"`
	ReservedMiB    int `json:"reserved_mib"`
	BudgetMiB      int `json:"budget_mib"`
	Ahead          int `json:"ahead"`
}

func (h MachineCapacityHold) Validate() error {
	switch {
	case h.ReservationMiB < 1 || h.BudgetMiB < 1:
		return fmt.Errorf("machine capacity hold reservation %d MiB, budget %d MiB: %w",
			h.ReservationMiB, h.BudgetMiB, ErrNonPositive)
	case h.ReservedMiB < 0 || h.Ahead < 0:
		return fmt.Errorf("machine capacity hold reserved %d MiB, %d ahead: %w",
			h.ReservedMiB, h.Ahead, ErrNegativeSize)
	case h.ReservationMiB > h.BudgetMiB:
		return fmt.Errorf("machine capacity hold reservation %d MiB exceeds budget %d MiB: %w",
			h.ReservationMiB, h.BudgetMiB, ErrLaunchNeverFits)
	case h.Ahead == 0 && h.ReservedMiB+h.ReservationMiB <= h.BudgetMiB:
		return fmt.Errorf("machine capacity hold of %d MiB fits %d of %d MiB with none ahead: %w",
			h.ReservationMiB, h.ReservedMiB, h.BudgetMiB, ErrHoldDetailMismatch)
	}
	return nil
}

type MachineCapacityError struct {
	Hold MachineCapacityHold
}

func (e *MachineCapacityError) Error() string {
	return fmt.Sprintf("%s: %d MiB with %d of %d MiB reserved and %d launches ahead",
		ErrMachineCapacity, e.Hold.ReservationMiB, e.Hold.ReservedMiB, e.Hold.BudgetMiB, e.Hold.Ahead)
}

func (e *MachineCapacityError) Is(target error) bool { return target == ErrMachineCapacity }

type LaunchNeverFitsError struct {
	SizeMiB     int
	OverheadMiB int
	BudgetMiB   int
}

func (e *LaunchNeverFitsError) Error() string {
	return fmt.Sprintf("%s: %d MiB declared plus %d MiB per-VM overhead exceeds the %d MiB budget",
		ErrLaunchNeverFits, e.SizeMiB, e.OverheadMiB, e.BudgetMiB)
}

func (e *LaunchNeverFitsError) Is(target error) bool { return target == ErrLaunchNeverFits }

type RuntimeOverheadUnknownError struct {
	RuntimeVersion string
}

func (e *RuntimeOverheadUnknownError) Error() string {
	return fmt.Sprintf("%s: %s", ErrRuntimeOverheadUnknown, e.RuntimeVersion)
}

func (e *RuntimeOverheadUnknownError) Is(target error) bool {
	return target == ErrRuntimeOverheadUnknown
}
