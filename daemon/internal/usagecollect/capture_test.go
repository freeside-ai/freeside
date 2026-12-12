package usagecollect

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func failing(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	return runnerio.UsageCollection{}, errors.New("no writer turn has reported usage")
}

func (f *fixture) captureArrived(pool domain.UsagePoolID, enrollment domain.ClientEnrollmentID, generation int) {
	f.t.Helper()
	if err := f.coord.CaptureArrived(context.Background(), pool, enrollment, generation); err != nil {
		f.t.Fatalf("capture arrived: %v", err)
	}
	synctest.Wait()
}

func TestCaptureArrivedCollectsDuringBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.collector.set(failing)
		if report := f.refresh(sharedPool); report.Outcome != OutcomeFailed {
			t.Fatalf("outcome = %s, want failed", report.Outcome)
		}
		if report := f.refresh(sharedPool); report.Outcome != OutcomeBackingOff {
			t.Fatalf("outcome = %s, want backing off", report.Outcome)
		}

		f.collector.set(reports("seven_day"))
		f.tick()
		f.captureArrived(sharedPool, enrollFirst, 1)
		if calls := len(f.collector.requests()); calls != 2 {
			t.Fatalf("collector called %d times, want the capture's collection", calls)
		}
		record := f.record(sharedPool)
		if got := windowNames(record); !slices.Equal(got, []string{"seven_day"}) ||
			record.LastAttempt.Status != domain.CollectionAttemptSucceeded {
			t.Fatalf("record = %+v, want the captured window", record)
		}
	})
}
