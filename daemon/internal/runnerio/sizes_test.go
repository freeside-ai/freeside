package runnerio

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var testContainerSize = DefaultLaunchSize(LaunchConformance)

func TestLaunchClassesAreValidAndSized(t *testing.T) {
	t.Parallel()
	for _, class := range AllLaunchClasses {
		if !class.valid() {
			t.Errorf("%q is registered but invalid", class)
		}
		if err := DefaultLaunchSize(class).Validate(); err != nil {
			t.Errorf("default size of %q: %v", class, err)
		}
	}
	if LaunchClass("").valid() {
		t.Error("the zero class is valid")
	}
	if DefaultLaunchSize("") != (ContainerSize{}) {
		t.Error("the zero class has a default size")
	}
}

func TestResolveLaunchSizesDefaultsWithoutSizeKeys(t *testing.T) {
	t.Parallel()
	sizes, err := ResolveLaunchSizes([]domain.PolicyKey{{Key: "paths", Value: "daemon/**"}}, LaunchBound{})
	if err != nil {
		t.Fatal(err)
	}
	want := LaunchSizes{
		Writer:       DefaultLaunchSize(LaunchWriter),
		Verification: DefaultLaunchSize(LaunchVerification),
	}
	if sizes != want {
		t.Fatalf("sizes = %+v, want %+v", sizes, want)
	}
}

func TestResolveLaunchSizesRaisesOnlyTheNamedClass(t *testing.T) {
	t.Parallel()
	sizes, err := ResolveLaunchSizes([]domain.PolicyKey{
		{Key: PolicyWriterCPUs, Value: "6"},
		{Key: PolicyWriterMemoryMiB, Value: "8192"},
	}, LaunchBound{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (ContainerSize{CPUs: 6, MemoryMiB: 8192}); sizes.Writer != want {
		t.Fatalf("writer = %s, want %s", sizes.Writer, want)
	}
	if sizes.Verification != DefaultLaunchSize(LaunchVerification) {
		t.Fatalf("verification = %s, want the default", sizes.Verification)
	}
}

func TestResolveLaunchSizesRefusesMalformedOrLoweredValues(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]domain.PolicyKey{
		"below writer memory default":       {Key: PolicyWriterMemoryMiB, Value: "1024"},
		"below verification cpus default":   {Key: PolicyVerificationCPUs, Value: "2"},
		"zero":                              {Key: PolicyWriterCPUs, Value: "0"},
		"negative":                          {Key: PolicyWriterCPUs, Value: "-4"},
		"unit suffix":                       {Key: PolicyWriterMemoryMiB, Value: "4096M"},
		"sign":                              {Key: PolicyWriterCPUs, Value: "+8"},
		"leading zero":                      {Key: PolicyVerificationMemoryMiB, Value: "04096"},
		"fraction":                          {Key: PolicyVerificationCPUs, Value: "4.5"},
		"empty":                             {Key: PolicyWriterCPUs, Value: ""},
		"whitespace":                        {Key: PolicyWriterCPUs, Value: " 8"},
		"overflow":                          {Key: PolicyWriterMemoryMiB, Value: "99999999999999999999"},
		"verification memory below default": {Key: PolicyVerificationMemoryMiB, Value: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ResolveLaunchSizes([]domain.PolicyKey{key}, LaunchBound{})
			if !errors.Is(err, ErrLaunchSizePolicy) {
				t.Fatalf("err = %v, want ErrLaunchSizePolicy", err)
			}
		})
	}
}

func TestResolveLaunchSizesRefusesARepeatedKey(t *testing.T) {
	t.Parallel()
	_, err := ResolveLaunchSizes([]domain.PolicyKey{
		{Key: PolicyWriterCPUs, Value: "8"},
		{Key: PolicyWriterCPUs, Value: "4"},
	}, LaunchBound{})
	if !errors.Is(err, ErrLaunchSizePolicy) {
		t.Fatalf("err = %v, want ErrLaunchSizePolicy", err)
	}
}

func appleBound(budget int) LaunchBound {
	return LaunchBound{BudgetMiB: budget, RuntimeVersion: "apple-container 1.1.0"}
}

func TestLaunchBoundReservesSizePlusOverhead(t *testing.T) {
	t.Parallel()
	size := ContainerSize{CPUs: 4, MemoryMiB: 2048}
	if got, err := appleBound(8192).Reservation(size); err != nil || got != 2048+256 {
		t.Fatalf("reservation = %d, %v; want %d", got, err, 2048+256)
	}
	if got, err := appleBound(2048 + 256).Reservation(size); err != nil || got != 2048+256 {
		t.Fatalf("reservation at the exact budget = %d, %v", got, err)
	}
	if got, err := (LaunchBound{}).Reservation(size); err != nil || got != 0 {
		t.Fatalf("no budget reserves %d, %v; want 0", got, err)
	}
	if got, err := (LaunchBound{BudgetMiB: 4096, RuntimeVersion: RuntimeNone}).Reservation(size); err != nil || got != 2048 {
		t.Fatalf("a VM-less composition reserves %d, %v; want the declared size alone", got, err)
	}
}

func TestLaunchBoundRefusesANeverFittingSizeNamingAllThreeNumbers(t *testing.T) {
	t.Parallel()
	_, err := appleBound(2048).Reservation(ContainerSize{CPUs: 4, MemoryMiB: 2048})
	var never *domain.LaunchNeverFitsError
	if !errors.As(err, &never) || *never != (domain.LaunchNeverFitsError{SizeMiB: 2048, OverheadMiB: 256, BudgetMiB: 2048}) {
		t.Fatalf("err = %v, want a never-fits refusal naming 2048, 256, and 2048", err)
	}
	for _, number := range []string{"2048 MiB declared", "256 MiB per-VM overhead", "2048 MiB budget"} {
		if !strings.Contains(err.Error(), number) {
			t.Errorf("%q does not name %q", err, number)
		}
	}
}

func TestLaunchBoundRefusesAnUnrecordedRuntimeVersion(t *testing.T) {
	t.Parallel()
	bound := LaunchBound{BudgetMiB: 8192, RuntimeVersion: "apple-container 1.2.0"}
	_, err := bound.Reservation(DefaultLaunchSize(LaunchReview))
	var unknown *domain.RuntimeOverheadUnknownError
	if !errors.As(err, &unknown) || unknown.RuntimeVersion != "apple-container 1.2.0" {
		t.Fatalf("err = %v, want the unrecorded version named", err)
	}
	if _, err := (LaunchBound{RuntimeVersion: "apple-container 1.2.0"}).Reservation(testContainerSize); err != nil {
		t.Fatalf("no budget refused an unrecorded runtime: %v", err)
	}
}

func TestResolveLaunchSizesRefusesPolicyThatCanNeverFitTheBudget(t *testing.T) {
	t.Parallel()
	keys := []domain.PolicyKey{{Key: PolicyVerificationMemoryMiB, Value: "8192"}}
	if _, err := ResolveLaunchSizes(keys, appleBound(8192+256)); err != nil {
		t.Fatalf("a reservation equal to the budget is refused: %v", err)
	}
	_, err := ResolveLaunchSizes(keys, appleBound(8192))
	if !errors.Is(err, ErrLaunchSizePolicy) || !errors.Is(err, domain.ErrLaunchNeverFits) {
		t.Fatalf("err = %v, want a policy refusal for a size that never fits", err)
	}
	if !strings.Contains(err.Error(), "8192 MiB declared plus 256 MiB per-VM overhead exceeds the 8192 MiB budget") {
		t.Fatalf("%q does not name the size, overhead, and budget", err)
	}
}

func TestLaunchReservationLeavesTheBudgetFitToTheCapacityGate(t *testing.T) {
	t.Parallel()
	size := ContainerSize{CPUs: 4, MemoryMiB: 8192}
	reservation, ok, err := appleBound(1024).LaunchReservation("inv-1", "run-1", domain.ReservationExecution, size)
	if err != nil || !ok {
		t.Fatalf("over-budget reservation = %t, %v; want it built for the gate to judge", ok, err)
	}
	want := domain.LaunchReservation{
		InvocationID: "inv-1", RunID: "run-1", Kind: domain.ReservationExecution,
		MemoryMiB: 8192, OverheadMiB: 256,
	}
	if reservation != want {
		t.Fatalf("reservation = %+v, want %+v", reservation, want)
	}
}

func TestLaunchReservationReservesNothingWithoutABudget(t *testing.T) {
	t.Parallel()
	bound := LaunchBound{RuntimeVersion: "apple-container 1.2.0"}
	_, ok, err := bound.LaunchReservation("inv-1", "run-1", domain.ReservationExecution, testContainerSize)
	if err != nil || ok {
		t.Fatalf("no-budget reservation = %t, %v; want nothing reserved and no refusal", ok, err)
	}
}

func TestLaunchReservationRefusesARuntimeWithNoRecordedOverhead(t *testing.T) {
	t.Parallel()
	bound := LaunchBound{BudgetMiB: 8192, RuntimeVersion: "apple-container 1.2.0"}
	_, ok, err := bound.LaunchReservation("inv-1", "run-1", domain.ReservationExecution, testContainerSize)
	var unknown *domain.RuntimeOverheadUnknownError
	if !errors.As(err, &unknown) || ok {
		t.Fatalf("reservation = %t, %v; want an unknown-overhead refusal", ok, err)
	}
}

func TestDaemonReservationCountsSizeAndOverheadPerVMAndLeavesTheFitToTheGate(t *testing.T) {
	t.Parallel()
	size := ContainerSize{CPUs: 4, MemoryMiB: 1024}
	reservation, ok, err := appleBound(512).DaemonReservation("proof-pass-1", domain.ReservationProofPass, size, 2)
	if err != nil || !ok {
		t.Fatalf("two-VM reservation = %t, %v; want it built for the gate to judge", ok, err)
	}
	want := domain.LaunchReservation{
		InvocationID: "proof-pass-1", Kind: domain.ReservationProofPass, MemoryMiB: 2048, OverheadMiB: 512,
	}
	if reservation != want {
		t.Fatalf("reservation = %+v, want %+v", reservation, want)
	}
}

func TestDaemonReservationRefusesARunKindAnUnknownKindAndNoVMs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kind domain.LaunchReservationKind
		vms  int
	}{
		"run kind":     {domain.ReservationExecution, 1},
		"unknown kind": {domain.LaunchReservationKind("other"), 1},
		"no vms":       {domain.ReservationProofPass, 0},
	} {
		_, ok, err := (LaunchBound{}).DaemonReservation("proof-pass-1", tc.kind, testContainerSize, tc.vms)
		if !errors.Is(err, domain.ErrInvalidLaunchReservationKind) || ok {
			t.Errorf("%s: reservation = %t, %v; want ErrInvalidLaunchReservationKind", name, ok, err)
		}
	}
}

func TestDaemonReservationReservesNothingWithoutABudgetAndRefusesAnUnrecordedRuntime(t *testing.T) {
	t.Parallel()
	unbudgeted := LaunchBound{RuntimeVersion: "apple-container 1.2.0"}
	if _, ok, err := unbudgeted.DaemonReservation("proof-pass-1", domain.ReservationProofPass, testContainerSize, 1); err != nil || ok {
		t.Fatalf("no-budget reservation = %t, %v; want nothing reserved and no refusal", ok, err)
	}
	budgeted := LaunchBound{BudgetMiB: 8192, RuntimeVersion: "apple-container 1.2.0"}
	_, ok, err := budgeted.DaemonReservation("proof-pass-1", domain.ReservationProofPass, testContainerSize, 1)
	var unknown *domain.RuntimeOverheadUnknownError
	if !errors.As(err, &unknown) || ok {
		t.Fatalf("reservation = %t, %v; want an unknown-overhead refusal", ok, err)
	}
}
