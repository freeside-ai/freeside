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
	read := func(keep domain.KeepCordonedLaunches) RestartReadinessReport {
		t.Helper()
		var report RestartReadinessReport
		if err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			report, err = tx.RestartReadinessReport(ctx, slotAt.Add(time.Minute), nil, keep)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return report
	}
	want := []domain.RestartBlocker{{Kind: domain.RestartBlockerReviewLaunch, Count: 1}}
	wantDetails := []RestartBlockerDetail{InvocationBlocker(domain.RestartBlockerReviewLaunch, admission.InvocationID)}
	for _, keep := range domain.AllKeepCordonedLaunches {
		got := read(keep)
		if got.Readiness.Ready || !reflect.DeepEqual(got.Readiness.Blockers, want) ||
			!reflect.DeepEqual(got.Details, wantDetails) || got.CordonedLaunchesKept != 0 {
			t.Fatalf("readiness keeping cordoned launches %q = %+v, want not ready with blockers %+v", keep, got, wantDetails)
		}
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.ReleaseReviewSlot(ctx, admission.InvocationID, slotAt)
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(domain.KeepCordonedNone); !got.Readiness.Ready {
		t.Fatalf("readiness after the review slot was released = %+v, want ready", got)
	}
}
