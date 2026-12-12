package usagecollect

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestScheduledPassCollectsEveryPool(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		generations := f.generations()
		before, err := f.st.ServerState(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		if err := f.coord.CollectAll(context.Background()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		asked := []domain.ClientEnrollmentID{}
		for _, request := range f.collector.requests() {
			asked = append(asked, request.Enrollment.ID)
		}
		slices.Sort(asked)
		if want := []domain.ClientEnrollmentID{enrollFirst, enrollOther}; !slices.Equal(asked, want) {
			t.Fatalf("asked %v, want %v", asked, want)
		}
		for _, pool := range []domain.UsagePoolID{sharedPool, otherPool} {
			record := f.record(pool)
			if record.LastAttempt == nil || record.LastAttempt.Status != domain.CollectionAttemptSucceeded ||
				!slices.Equal(windowNames(record), []string{"five_hour"}) {
				t.Fatalf("%s record = %+v", pool, record)
			}
		}
		if f.hasRecord(claudePool) {
			t.Fatal("a pool with no harness collector gained a record")
		}
		after, err := f.st.ServerState(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if after.Revision != before.Revision+2 {
			t.Fatalf("revision %d -> %d, want one bump per collection write", before.Revision, after.Revision)
		}
		if got := f.generations(); !maps.Equal(got, generations) {
			t.Fatalf("generations changed: %v -> %v", generations, got)
		}
	})
}

func TestRefreshJoinsTheCollectionInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		gate := f.collector.block()
		reports := make([]Report, 2)
		var wg sync.WaitGroup
		for i := range reports {
			wg.Go(func() { reports[i] = f.refresh(sharedPool) })
		}
		synctest.Wait()
		f.coord.RateLimitEvent(sharedPool)
		close(gate)
		wg.Wait()
		synctest.Wait()

		if calls := len(f.collector.requests()); calls != 1 {
			t.Fatalf("collector called %d times, want 1", calls)
		}
		for _, report := range reports {
			if report.Outcome != OutcomeCollected || !report.Outcome.valid() || report.Observation == nil ||
				len(report.Windows) != 1 || report.Windows[0].Freshness != FreshnessFresh || !report.Windows[0].Freshness.valid() {
				t.Fatalf("report = %+v", report)
			}
		}
	})
}

func TestCollectsOnceAfterAWindowReset(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.collector.set(resetting)
		f.refresh(sharedPool)
		f.collector.set(reports("five_hour"))

		synctest.Sleep(time.Hour - time.Second)
		if calls := len(f.collector.requests()); calls != 1 {
			t.Fatalf("collected %d times before the reset, want 1", calls)
		}
		synctest.Sleep(2 * time.Second)
		if calls := len(f.collector.requests()); calls != 2 {
			t.Fatalf("collected %d times after the reset, want 2", calls)
		}
	})
}

func TestFailedRefreshKeepsReadingsAndBacksOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		collected := f.refresh(sharedPool).Observation
		f.tick()
		f.collector.set(func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
			return runnerio.UsageCollection{}, &runnerio.UsageThrottleError{RetryAfter: DefaultBackoffBase, Detail: "provider unavailable"}
		})

		failed := f.refresh(sharedPool)
		if failed.Outcome != OutcomeFailed {
			t.Fatalf("outcome = %s", failed.Outcome)
		}
		record := f.record(sharedPool)
		if !slices.EqualFunc(record.Windows, collected.Windows, func(left, right domain.WindowReading) bool {
			return left.Window == right.Window && left.ObservedAt.Equal(right.ObservedAt)
		}) {
			t.Fatalf("windows %+v, want the kept %+v", record.Windows, collected.Windows)
		}

		failedAt := time.Now()
		held := f.refresh(sharedPool)
		if held.Outcome != OutcomeBackingOff || !held.BackoffUntil.Equal(failedAt.Add(DefaultBackoffBase)) {
			t.Fatalf("report during backoff = %+v", held)
		}
		time.Sleep(DefaultBackoffBase)
		f.collector.set(reports("five_hour"))
		if ok := f.refresh(sharedPool); ok.Outcome != OutcomeCollected {
			t.Fatalf("outcome after backoff = %s", ok.Outcome)
		}
	})
}

func TestPartialUpdateTouchesOneWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		request := runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: enrollFirst}, Generation: 1}
		f.collector.set(reports("five_hour", "seven_day"))
		before := f.refresh(sharedPool).Observation
		f.tick()
		update := reading(request, "seven_day")
		update.Status = domain.WindowStatusExhausted
		applied, err := f.coord.ApplyPartial(context.Background(), sharedPool, update)
		if err != nil || !applied {
			t.Fatalf("partial = %v, %v", applied, err)
		}
		record := f.record(sharedPool)
		if !reflect.DeepEqual(record.Windows[0], before.Windows[0]) || record.Windows[1].Status != domain.WindowStatusExhausted {
			t.Fatalf("windows = %+v", record.Windows)
		}
	})
}

func TestReplacedGenerationDiscardsTheReading(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.refresh(sharedPool)
		before := f.record(sharedPool)
		f.tick()

		f.collector.set(func(request runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
			f.appendGeneration(enrollFirst)
			return reports("five_hour", "seven_day")(request)
		})
		if report := f.refresh(sharedPool); report.Outcome != OutcomeDiscarded {
			t.Fatalf("outcome = %s, want discarded", report.Outcome)
		}
		if got := f.record(sharedPool); !reflect.DeepEqual(got, before) {
			t.Fatalf("record changed: %+v", got)
		}
	})
}

func TestSetCollectorReassigns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.refresh(sharedPool)
		f.tick()

		if _, err := f.coord.SetCollector(context.Background(), sharedPool, enrollOther); !errors.Is(err, store.ErrEnrollmentNotOnPool) {
			t.Fatalf("reassign off the pool = %v, want ErrEnrollmentNotOnPool", err)
		}
		gate := f.collector.block()
		result, err := f.coord.SetCollector(context.Background(), sharedPool, enrollSecond)
		if err != nil {
			t.Fatal(err)
		}
		if result != (Reassignment{Pool: sharedPool, PreviousCollector: enrollFirst, Collector: enrollSecond, Recorded: true}) {
			t.Fatalf("result = %+v", result)
		}
		f.tick()
		close(gate)
		synctest.Wait()
		record := f.record(sharedPool)
		if record.Collector != enrollSecond || !slices.Equal(windowNames(record), []string{"five_hour"}) {
			t.Fatalf("record after reassignment = %+v", record)
		}
	})
}

func (f *fixture) generations() map[domain.ClientEnrollmentID]int {
	f.t.Helper()
	generations := map[domain.ClientEnrollmentID]int{}
	if err := f.st.Read(context.Background(), func(tx *store.ReadTx) error {
		for _, id := range []domain.ClientEnrollmentID{enrollFirst, enrollSecond, enrollOther, enrollClaude} {
			current, err := tx.CurrentEnrollmentGeneration(context.Background(), id)
			if err != nil {
				return err
			}
			generations[id] = current.Ordinal
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return generations
}

func resetting(request runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	window := reading(request, "five_hour")
	window.ResetsAt = new(time.Now().UTC().Add(time.Hour))
	return runnerio.UsageCollection{Availability: domain.AvailabilitySupported, Windows: []domain.WindowReading{window}}, nil
}
