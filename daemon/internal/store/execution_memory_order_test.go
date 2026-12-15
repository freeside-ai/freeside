package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const executionMemoryOrderBudgetMiB = 1024

func executionMemoryOrderRun(f admissionFixture, id domain.RunID, invocation domain.InvocationID) domain.Run {
	run := f.run
	run.ID = id
	run.Stages = []domain.Stage{{
		ID: "stage-1", RunID: id, Name: "implementation",
		Attempts: []domain.Attempt{{ID: "attempt-1", StageID: "stage-1", Number: 1, InvocationID: invocation}},
	}}
	return run
}

func executionMemoryOrderFillBudget(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RequireMachineCapacity(ctx, executionMemoryOrderBudgetMiB, domain.LaunchReservation{
			InvocationID: "inv-verify", RunID: "run-1", Kind: domain.ReservationVerification,
			MemoryMiB: 768, OverheadMiB: 256,
		}, admissionEpoch)
	}); err != nil {
		t.Fatalf("fill memory budget: %v", err)
	}
}

func executionMemoryOrderAdmit(s *store.Store, admission domain.ExecutionAdmission) error {
	ctx := context.Background()
	return s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.RecordExecutionAdmissionReserving(ctx, store.OfferAdmission(admission), &store.MemoryReservation{
			BudgetMiB: executionMemoryOrderBudgetMiB,
			Reservation: domain.LaunchReservation{
				InvocationID: admission.InvocationID, RunID: admission.RunID,
				Kind: domain.ReservationExecution, MemoryMiB: 512, OverheadMiB: 256,
			},
			At: admissionEpoch,
		})
		return err
	})
}

func TestExecutionAdmissionWaitingOnItsPoolSlotNeverJoinsTheMemoryOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	f.poolLimit = 1
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	holder := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.InvocationID, in.RunID = "inv-2", "run-2"
	}).admission
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, executionMemoryOrderRun(f, "run-2", "inv-2"))
	}); err != nil {
		t.Fatalf("seed pool holder: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "inv-2", "agent_invocation_requested", nil)
		return err
	}); err != nil {
		t.Fatalf("seed pool holder: %v", err)
	}
	if err := recordAdmission(t, s, holder); err != nil {
		t.Fatalf("record pool holder: %v", err)
	}
	executionMemoryOrderFillBudget(t, s)

	err := executionMemoryOrderAdmit(s, f.admission)
	var pool *domain.UsagePoolExhaustedError
	if !errors.As(err, &pool) {
		t.Fatalf("admission with its pool and memory both full = %v, want the pool refusal", err)
	}
	var memory *domain.MachineCapacityError
	if errors.As(err, &memory) {
		t.Fatalf("admission waiting on its pool slot got a memory refusal: %v", err)
	}
}

func TestExecutionAdmissionWithAFreePoolSlotWaitsOnMemory(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	executionMemoryOrderFillBudget(t, s)

	err := executionMemoryOrderAdmit(s, f.admission)
	var memory *domain.MachineCapacityError
	if !errors.As(err, &memory) {
		t.Fatalf("admission with a free pool slot and a full budget = %v, want a memory refusal", err)
	}
}
