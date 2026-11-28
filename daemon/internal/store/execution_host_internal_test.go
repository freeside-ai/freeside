package store

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestRemoveExecutionHostRefusesAHostThatHoldsALaunch: a launch admitted
// onto a host, queued or dispatched, with no export or outcome, keeps the
// host; its outcome releases it. A launch on another host never holds it.
func TestRemoveExecutionHostRefusesAHostThatHoldsALaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := cordonedCapStore(t, "1-held", "2-elsewhere")
	account := "agent"
	host := domain.ExecutionHost{
		ID: "h0123456789abcdef", Name: "studio",
		RunAccount: domain.HostRunAccount{Name: &account},
		Reach:      &domain.HostReach{Address: "studio.lan", HostKey: "ssh-ed25519 AAAA"},
		Conditions: []domain.HostObservedCondition{},
	}
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.AddExecutionHost(ctx, host) }); err != nil {
		t.Fatal(err)
	}
	setCordonedCap(t, st, 2)
	held := cordonedCapAdmissionOn(t, "1-held", domain.BackendCordonedHostProcess, host.ID)
	if err := admitCordonedCap(t, st, held); err != nil {
		t.Fatal(err)
	}
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "2-elsewhere", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatal(err)
	}
	remove := func() error {
		return st.Write(ctx, func(tx *WriteTx) error { return tx.RemoveExecutionHost(ctx, host.ID) })
	}
	if err := remove(); !errors.Is(err, ErrExecutionHostHoldsLaunch) {
		t.Fatalf("remove a host holding a launch = %v, want ErrExecutionHostHoldsLaunch", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE outbox SET status = ? WHERE idempotency_key = ?`,
		outboxStatusPending, held.InvocationID); err != nil {
		t.Fatal(err)
	}
	if err := remove(); !errors.Is(err, ErrExecutionHostHoldsLaunch) {
		t.Fatalf("remove a host holding a queued launch = %v, want ErrExecutionHostHoldsLaunch", err)
	}
	stored, err := readAdmission(t, st, held.InvocationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: held.InvocationID, AdmissionID: stored.ID,
			Status: domain.ExecutionOutcomeCanceled, Summary: "canceled",
			RecordedAt: cordonedCapAt.Add(time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil {
		t.Fatalf("remove a host whose launch ended = %v", err)
	}
}

func readAdmission(t *testing.T, st *Store, id domain.InvocationID) (domain.ExecutionAdmission, error) {
	t.Helper()
	var admission domain.ExecutionAdmission
	err := st.Read(t.Context(), func(tx *ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(t.Context(), id)
		return err
	})
	return admission, err
}
