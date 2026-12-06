package ward

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func sizesClaimsCapture(rt *fakeRuntime) *[]ContainerSpec {
	var created []ContainerSpec
	rt.onCreateContainer = func(spec ContainerSpec) error {
		created = append(created, spec)
		return nil
	}
	return &created
}

func TestDefaultLaunchSizesGiveTheBuildClassesTwiceTheRuntimeDefaultMemory(t *testing.T) {
	t.Parallel()
	runtimeDefault := ContainerSize{CPUs: 4, MemoryMiB: 1024}
	for _, class := range []LaunchClass{LaunchReview, LaunchConformance} {
		if got := DefaultLaunchSize(class); got != runtimeDefault {
			t.Errorf("%s default = %s, want the runtime default %s", class, got, runtimeDefault)
		}
	}
	doubled := ContainerSize{CPUs: 4, MemoryMiB: 2048}
	for _, class := range []LaunchClass{LaunchWriter, LaunchVerification} {
		if got := DefaultLaunchSize(class); got != doubled {
			t.Errorf("%s default = %s, want %s", class, got, doubled)
		}
	}
}

func TestSuiteFullAndPreJobCreateEveryContainerAtTheConformanceSize(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	created := sizesClaimsCapture(rt)
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	preJob, preJobRuntime := newSuiteTest(t)
	preJobCreated := sizesClaimsCapture(preJobRuntime)
	if err := preJob.PreJob(context.Background()); err != nil {
		t.Fatalf("PreJob = %v, want nil", err)
	}
	if len(*preJobCreated) == 0 {
		t.Fatal("PreJob created no container")
	}
	*created = append(*created, *preJobCreated...)
	if len(*created) == 0 {
		t.Fatal("the suite created no container")
	}
	for _, spec := range *created {
		if spec.Size != DefaultLaunchSize(LaunchConformance) {
			t.Errorf("%s created at %s, want the conformance size %s",
				spec.Name, spec.Size, DefaultLaunchSize(LaunchConformance))
		}
	}
}

func TestCredentialManifestProbeRunsAtTheConformanceSize(t *testing.T) {
	t.Parallel()
	rt := newFakeRuntime(t)
	created := sizesClaimsCapture(rt)
	_ = InspectCredentialVolumeManifest(
		context.Background(), rt, "registry.test/exporter", preflightCredentialVolume,
		CredentialManifestSetupToken, func(context.Context, RuntimeResourceNames) error { return nil },
	)
	if len(*created) != 1 {
		t.Fatalf("created %d containers, want the one probe", len(*created))
	}
	if got := (*created)[0].Size; got != DefaultLaunchSize(LaunchConformance) {
		t.Fatalf("probe created at %s, want the conformance size %s", got, DefaultLaunchSize(LaunchConformance))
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
