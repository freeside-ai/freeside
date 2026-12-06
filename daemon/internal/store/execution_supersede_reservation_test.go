package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func supersedeReservationEnqueue(t *testing.T, f supersedeFixture) {
	t.Helper()
	ctx := context.Background()
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, string(f.stale.InvocationID), "agent_invocation_requested", nil)
		return err
	}); err != nil {
		t.Fatalf("enqueue dispatch: %v", err)
	}
}

func supersedeReservationStatus(t *testing.T, f supersedeFixture) string {
	t.Helper()
	ctx := context.Background()
	var status string
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, string(f.stale.InvocationID))
		status = entry.Status
		return err
	}); err != nil {
		t.Fatalf("read dispatch: %v", err)
	}
	return status
}

func TestSupersessionTakesTheFreshCredentialedAdmissionsDispatchReservation(t *testing.T) {
	t.Parallel()
	f := newSupersedeFixture(t, nil, nil, true)
	supersedeReservationEnqueue(t, f)
	if got := supersedeReservationStatus(t, f); got != "pending" {
		t.Fatalf("dispatch before supersession = %q, want pending", got)
	}
	if err := f.supersede(t); err != nil {
		t.Fatalf("supersede: %v", err)
	}
	if got := supersedeReservationStatus(t, f); got != "dispatching" {
		t.Fatalf("dispatch after supersession = %q, want dispatching", got)
	}
}

func TestSupersessionGatesMemoryBeforeItsDispatchReservationCountsAsHolding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const budget = 1024
	f := newSupersedeFixture(t, nil, nil, true)
	supersedeReservationEnqueue(t, f)
	execution := domain.LaunchReservation{
		InvocationID: f.stale.InvocationID, RunID: f.stale.RunID,
		Kind: domain.ReservationExecution, MemoryMiB: 512, OverheadMiB: 256,
	}
	for _, r := range []domain.LaunchReservation{execution, {
		InvocationID: "inv-verify", RunID: f.stale.RunID, Kind: domain.ReservationVerification,
		MemoryMiB: 512, OverheadMiB: 256,
	}} {
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RequireMachineCapacity(ctx, budget, r, admissionEpoch)
		}); err != nil {
			t.Fatalf("reserve %s: %v", r.InvocationID, err)
		}
	}

	err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SupersedeUnstartedExecutionAdmission(ctx, f.stale, store.OfferAdmission(f.fresh),
			&store.MemoryReservation{BudgetMiB: budget, Reservation: execution, At: admissionEpoch})
		return err
	})
	var memory *domain.MachineCapacityError
	if !errors.As(err, &memory) {
		t.Fatalf("supersession over a full budget = %v, want a memory refusal", err)
	}
	f.requireAdmissions(t, f.stale)
}
