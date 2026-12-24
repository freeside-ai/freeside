package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRestartReadinessCountsHeldReviewSlot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, admission := reviewSlotFixture(t)
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State:      domain.UpdateDrainDraining,
			Build:      "sha256:2222222222222222222222222222222222222222222222222222222222222222",
			OccurredAt: slotAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	read := func(keep domain.KeepCordonedLaunches, keepReviews bool) RestartReadinessReport {
		t.Helper()
		var report RestartReadinessReport
		if err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			report, err = tx.RestartReadinessReport(ctx, slotAt.Add(time.Minute), nil, keep, keepReviews)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return report
	}
	want := []domain.RestartBlocker{{Kind: domain.RestartBlockerReviewLaunch, Count: 1}}
	wantDetails := []RestartBlockerDetail{InvocationBlocker(domain.RestartBlockerReviewLaunch, admission.InvocationID)}
	for _, keep := range domain.AllKeepCordonedLaunches {
		got := read(keep, false)
		if got.Readiness.Ready || !reflect.DeepEqual(got.Readiness.Blockers, want) ||
			!reflect.DeepEqual(got.Details, wantDetails) || got.CordonedLaunchesKept != 0 || got.CordonedReviewsKept != 0 {
			t.Fatalf("readiness keeping cordoned launches %q = %+v, want not ready with blockers %+v", keep, got, wantDetails)
		}
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.ReleaseReviewSlot(ctx, admission.InvocationID, slotAt)
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(domain.KeepCordonedNone, false); !got.Readiness.Ready {
		t.Fatalf("readiness after the review slot was released = %+v, want ready", got)
	}
}

func TestRestartReadinessKeepsLaunchedCordonedDaemonReviewsOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openSlotStore(t)
	_, runID := seedOriginTestTarget(t, ctx, st)
	recordSlotIdentity(t, st, slotIdentity("auth-1", ""), slotAt)
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State:      domain.UpdateDrainDraining,
			Build:      "sha256:2222222222222222222222222222222222222222222222222222222222222222",
			OccurredAt: slotAt,
		})
	}); err != nil {
		t.Fatal(err)
	}

	admitReview := func(id domain.InvocationID, class domain.RunnerBackendClass, host domain.ExecutionHostID, launched bool) {
		t.Helper()
		admission := storedReviewAdmission(t, domain.RoleReviewer)
		admission.InvocationID = id
		admission.RunID = runID
		admission.RunnerClass = class
		admission.ExecutionHostID = host
		var err error
		admission, err = domain.NewReviewAdmission(admission)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *WriteTx) error {
			return tx.PutReviewAdmission(ctx, admission)
		}); err != nil {
			t.Fatal(err)
		}
		if launched {
			if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
				return tx.RecordCodexReviewRequest(ctx, string(id), []byte(`{"invocation_id":"`+string(id)+`"}`))
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	admitReview("rev-daemon-launched", domain.BackendCordonedHostProcess, domain.DaemonHostID, true)
	admitReview("rev-daemon-unlaunched", domain.BackendCordonedHostProcess, domain.DaemonHostID, false)
	admitReview("rev-uncordoned-launched", "", "", true)

	read := func(keepReviews bool) RestartReadinessReport {
		t.Helper()
		var report RestartReadinessReport
		if err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			report, err = tx.RestartReadinessReport(ctx, slotAt.Add(time.Minute), nil, domain.KeepCordonedDaemonHost, keepReviews)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return report
	}

	if got := read(false); got.CordonedReviewsKept != 0 || len(got.Details) != 3 {
		t.Fatalf("keepReviews=false = %+v, want 0 kept and 3 review blockers", got)
	}
	got := read(true)
	wantBlockers := []RestartBlockerDetail{
		InvocationBlocker(domain.RestartBlockerReviewLaunch, "rev-daemon-unlaunched"),
		InvocationBlocker(domain.RestartBlockerReviewLaunch, "rev-uncordoned-launched"),
	}
	if got.Readiness.Ready || got.CordonedReviewsKept != 1 || !reflect.DeepEqual(got.Details, wantBlockers) {
		t.Fatalf("keepReviews=true = %+v, want 1 kept and blockers %+v", got, wantBlockers)
	}

	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordCodexReviewOutcome(ctx, "rev-daemon-launched", []byte(`{"invocation_id":"rev-daemon-launched"}`))
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(true); got.CordonedReviewsKept != 1 || !reflect.DeepEqual(got.Details, wantBlockers) {
		t.Fatalf("after unready outcome = %+v, want review still kept", got)
	}

	for _, id := range []domain.InvocationID{"rev-daemon-unlaunched", "rev-uncordoned-launched"} {
		if err := st.Write(ctx, func(tx *WriteTx) error {
			return tx.ReleaseReviewSlot(ctx, id, slotAt)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(true); !got.Readiness.Ready || got.CordonedReviewsKept != 1 || len(got.Details) != 0 {
		t.Fatalf("with only kept review remaining = %+v, want ready with 1 kept review", got)
	}
	if got := read(false); got.Readiness.Ready || got.CordonedReviewsKept != 0 || len(got.Details) != 1 {
		t.Fatalf("plain readiness with kept review = %+v, want blocked by review", got)
	}
}
