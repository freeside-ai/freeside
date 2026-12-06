package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMachineCapacityHoldFactMatchesItsReason(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	hold := func(reason RunHoldReason, fact *MachineCapacityHold) RunHoldObservation {
		return RunHoldObservation{
			RunID: "run-1", Reason: reason, MachineCapacity: fact,
			FirstObservedAt: at, LastObservedAt: at,
		}
	}
	waiting := MachineCapacityHold{ReservationMiB: 2304, ReservedMiB: 2304, BudgetMiB: 4096}
	for name, tc := range map[string]struct {
		hold RunHoldObservation
		want error
	}{
		"memory full":           {hold(HoldMachineCapacity, &waiting), nil},
		"fits but one is ahead": {hold(HoldMachineCapacity, &MachineCapacityHold{ReservationMiB: 1280, BudgetMiB: 4096, Ahead: 1}), nil},
		"reason without fact":   {hold(HoldMachineCapacity, nil), ErrHoldDetailMismatch},
		"fact beside another":   {hold(HoldUsagePoolExhausted, &waiting), ErrHoldDetailMismatch},
		"fits with none ahead":  {hold(HoldMachineCapacity, &MachineCapacityHold{ReservationMiB: 1280, BudgetMiB: 4096}), ErrHoldDetailMismatch},
		"never fits":            {hold(HoldMachineCapacity, &MachineCapacityHold{ReservationMiB: 5000, BudgetMiB: 4096}), ErrLaunchNeverFits},
		"no budget":             {hold(HoldMachineCapacity, &MachineCapacityHold{ReservationMiB: 1280}), ErrNonPositive},
		"negative ahead":        {hold(HoldMachineCapacity, &MachineCapacityHold{ReservationMiB: 1280, ReservedMiB: 4096, BudgetMiB: 4096, Ahead: -1}), ErrNegativeSize},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := tc.hold.Validate()
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLaunchReservationValidate(t *testing.T) {
	t.Parallel()
	valid := LaunchReservation{
		InvocationID: "inv-1", RunID: "run-1", Kind: ReservationExecution, MemoryMiB: 4096, OverheadMiB: 256,
	}
	if err := valid.Validate(); err != nil || valid.TotalMiB() != 4352 {
		t.Fatalf("valid reservation: %v, total %d", err, valid.TotalMiB())
	}
	for name, tc := range map[string]struct {
		mutate func(*LaunchReservation)
		want   error
	}{
		"no invocation":     {func(r *LaunchReservation) { r.InvocationID = "" }, ErrEmptyID},
		"no run":            {func(r *LaunchReservation) { r.RunID = "" }, ErrEmptyID},
		"unknown kind":      {func(r *LaunchReservation) { r.Kind = "" }, ErrInvalidLaunchReservationKind},
		"made-up kind":      {func(r *LaunchReservation) { r.Kind = "upkeep" }, ErrInvalidLaunchReservationKind},
		"daemon with a run": {func(r *LaunchReservation) { r.Kind = ReservationProofPass }, ErrDaemonReservationRun},
		"no memory":         {func(r *LaunchReservation) { r.MemoryMiB = 0 }, ErrNonPositive},
		"negative overhead": {func(r *LaunchReservation) { r.OverheadMiB = -1 }, ErrNegativeSize},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := valid
			tc.mutate(&r)
			if err := r.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLaunchReservationKindsSplitByRun(t *testing.T) {
	t.Parallel()
	forRun := map[LaunchReservationKind]bool{
		ReservationExecution: true, ReservationReview: true, ReservationVerification: true,
		ReservationImageBuild: false, ReservationImageRegistry: false, ReservationProofPass: false, ReservationProbe: false,
	}
	if len(forRun) != len(AllLaunchReservationKinds) {
		t.Fatalf("test covers %d kinds, %d registered", len(forRun), len(AllLaunchReservationKinds))
	}
	for _, kind := range AllLaunchReservationKinds {
		want, ok := forRun[kind]
		if !ok || kind.ForRun() != want {
			t.Fatalf("%s.ForRun() = %t, want %t (listed %t)", kind, kind.ForRun(), want, ok)
		}
		r := LaunchReservation{InvocationID: "inv-1", Kind: kind, MemoryMiB: 2048, OverheadMiB: 512}
		if want {
			r.RunID = "run-1"
		}
		if err := r.Validate(); err != nil {
			t.Fatalf("%s reservation: %v", kind, err)
		}
	}
}

func TestCapacityRefusalErrorsMatchTheirSentinelAndNameTheirFacts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err      error
		sentinel error
		names    []string
	}{
		"machine capacity": {
			&MachineCapacityError{Hold: MachineCapacityHold{ReservationMiB: 1280, ReservedMiB: 3072, BudgetMiB: 4096, Ahead: 2}},
			ErrMachineCapacity,
			[]string{"1280 MiB", "3072 of 4096 MiB", "2 launches ahead"},
		},
		"never fits": {
			&LaunchNeverFitsError{SizeMiB: 8192, OverheadMiB: 256, BudgetMiB: 4096},
			ErrLaunchNeverFits,
			[]string{"8192 MiB declared", "256 MiB per-VM overhead", "4096 MiB budget"},
		},
		"unknown overhead": {
			&RuntimeOverheadUnknownError{RuntimeVersion: "apple-container 9.9.9"},
			ErrRuntimeOverheadUnknown,
			[]string{"apple-container 9.9.9"},
		},
	} {
		if !errors.Is(tc.err, tc.sentinel) {
			t.Errorf("%s: errors.Is(%v, %v) = false", name, tc.err, tc.sentinel)
		}
		for _, fact := range tc.names {
			if !strings.Contains(tc.err.Error(), fact) {
				t.Errorf("%s: %q does not name %q", name, tc.err, fact)
			}
		}
	}
}
