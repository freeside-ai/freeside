package usagecollect

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var applyAt = time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

func heldRecord() domain.PoolUsageObservation {
	return domain.PoolUsageObservation{
		Pool: sharedPool, Collector: enrollFirst, Plan: new("max"),
		LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: applyAt},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: enrollSecond, Answer: domain.AvailabilityUnsupported, ObservedAt: applyAt},
		},
		ModelWindows: []domain.ModelWindow{{RouteModelID: "model-a", Window: "seven_day"}},
		Windows: []domain.WindowReading{{
			Window: "five_hour", EnrollmentID: enrollFirst, Generation: 1,
			Status: domain.WindowStatusAllowed, ResetsAt: new(applyAt.Add(time.Hour)), ObservedAt: applyAt,
		}},
		RefusalMarks: []domain.RefusalMark{{
			Window: "seven_day", InvocationID: "inv-1", ResetsAt: new(applyAt.Add(30 * time.Minute)), SetAt: applyAt,
		}},
	}
}

func TestFreshnessShowsAStaleReadingAsObserved(t *testing.T) {
	t.Parallel()
	record := heldRecord()
	age := 24 * time.Hour
	for _, tc := range []struct {
		name string
		now  time.Time
		want Freshness
	}{
		{"fresh", applyAt.Add(time.Minute), FreshnessFresh},
		{"at its reset", applyAt.Add(time.Hour), FreshnessStaleReset},
	} {
		got := windowsFreshness(record, tc.now, age)
		if len(got) != 1 || got[0].Freshness != tc.want || !got[0].ObservedAt.Equal(applyAt) {
			t.Errorf("%s: %+v, want %s observed at %s", tc.name, got, tc.want, applyAt)
		}
	}
	record.Windows[0].ResetsAt = nil
	if got := windowsFreshness(record, applyAt.Add(age+time.Second), age); got[0].Freshness != FreshnessStaleAge {
		t.Errorf("past the refresh age: %+v", got)
	}
}

func TestApplyCollectionAnswers(t *testing.T) {
	t.Parallel()
	at := applyAt.Add(time.Hour)
	unsupported := applyCollection(heldRecord(), runnerio.UsageCollection{
		Availability: domain.AvailabilityUnsupported, Detail: "no usage endpoint",
	}, nil, at)
	if unsupported.Windows != nil || unsupported.LastAttempt.Status != domain.CollectionAttemptUnsupported ||
		unsupported.RefusalMarks == nil || unsupported.Plan == nil {
		t.Errorf("unsupported = %+v", unsupported)
	}

	failed := applyCollection(heldRecord(), runnerio.UsageCollection{}, errors.New("boom"), at)
	want := heldRecord()
	want.LastAttempt = &domain.CollectionAttempt{Status: domain.CollectionAttemptFailed, At: at, Detail: "boom"}
	want.Enrollments = []domain.EnrollmentAvailability{
		{EnrollmentID: enrollFirst, Answer: domain.AvailabilityFailed, ObservedAt: at},
		want.Enrollments[0],
	}
	if !reflect.DeepEqual(failed, want) {
		t.Errorf("failed = %+v, want %+v", failed, want)
	}
}
