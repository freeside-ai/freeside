package usagecollect

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestReadingsDueAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	window := func(name string, age time.Duration, resetsIn *time.Duration) domain.WindowReading {
		reading := domain.WindowReading{Window: name, ObservedAt: now.Add(-age)}
		if resetsIn != nil {
			reading.ResetsAt = new(now.Add(*resetsIn))
		}
		return reading
	}
	for _, tc := range []struct {
		name       string
		record     domain.PoolUsageObservation
		refreshAge time.Duration
		want       bool
	}{
		{name: "no windows", want: true},
		{
			name:   "just before the read age",
			record: domain.PoolUsageObservation{Windows: []domain.WindowReading{window("five_hour", PeriodicReadAge-time.Nanosecond, nil)}},
		},
		{
			name:   "at the read age",
			record: domain.PoolUsageObservation{Windows: []domain.WindowReading{window("five_hour", PeriodicReadAge, nil)}},
			want:   true,
		},
		{
			name:   "reset reached before the read age",
			record: domain.PoolUsageObservation{Windows: []domain.WindowReading{window("five_hour", time.Minute, new(time.Duration(0)))}},
			want:   true,
		},
		{
			name:   "reset still ahead",
			record: domain.PoolUsageObservation{Windows: []domain.WindowReading{window("five_hour", time.Minute, new(time.Nanosecond))}},
		},
		{
			name:       "stale time before the read age",
			record:     domain.PoolUsageObservation{Windows: []domain.WindowReading{window("five_hour", 10*time.Minute, nil)}},
			refreshAge: 10 * time.Minute,
			want:       true,
		},
		{
			name: "a recent partial update beside an old window",
			record: domain.PoolUsageObservation{Windows: []domain.WindowReading{
				window("five_hour", time.Minute, nil), window("seven_day", PeriodicReadAge, nil),
			}},
			want: true,
		},
		{
			name: "a recent attempt over old readings",
			record: domain.PoolUsageObservation{
				Windows:     []domain.WindowReading{window("five_hour", PeriodicReadAge, nil)},
				LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: now},
			},
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refreshAge := cmp.Or(tc.refreshAge, DefaultRefreshAge)
			if got := !now.Before(readingsDueAt(tc.record, refreshAge)); got != tc.want {
				t.Fatalf("due = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestPeriodicCheckReadsEachDueCodexPoolThroughItsCollector(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newPeriodicFixture(t)
		if asked := f.asked(); !slices.Equal(asked, []domain.ClientEnrollmentID{enrollFirst, enrollOther}) {
			t.Fatalf("startup asked %v, want each Codex pool's collector once", asked)
		}
		if f.hasRecord(claudePool) {
			t.Fatal("the periodic check read a pool with no Codex collector")
		}

		time.Sleep(PeriodicReadAge - time.Second)
		synctest.Wait()
		if calls := len(f.collector.requests()); calls != 2 {
			t.Fatalf("collected %d times before the readings were due, want 2", calls)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if calls := len(f.collector.requests()); calls != 4 {
			t.Fatalf("collected %d times once the readings were due, want 4", calls)
		}

		f.enroll("auth-late", "enroll-late", "pool-late", domain.HarnessClientCodexCLI)
		f.disable("auth-first")
		time.Sleep(PeriodicReadAge)
		synctest.Wait()
		want := []domain.ClientEnrollmentID{enrollFirst, enrollFirst, "enroll-late", enrollOther, enrollOther, enrollOther}
		if asked := f.asked(); !slices.Equal(asked, want) {
			t.Fatalf("asked %v, want %v: a late pool read and no sibling standing in for a disabled collector", asked, want)
		}
	})
}

func TestPeriodicReadJoinsOtherTriggersAndAStaleDispatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newStoppedFixture(t)
		gate := f.collector.blockEnrollment(enrollFirst)
		f.startWith(Config{RefreshAge: 24 * time.Hour, Periodic: true})
		if !f.hasRecord(otherPool) || f.hasRecord(sharedPool) {
			t.Fatal("a blocked pool held back another pool's read")
		}

		var (
			report Report
			wg     sync.WaitGroup
		)
		wg.Go(func() { report = f.refresh(sharedPool) })
		f.coord.RequestRefresh(sharedPool)
		if err := f.coord.CollectAll(context.Background()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PeriodicInterval)
		synctest.Wait()
		close(gate)
		wg.Wait()
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 1 {
			t.Fatalf("collector asked %d times, want periodic, CLI, client, and doctor reads joined into one", calls)
		}
		if report.Outcome != OutcomeCollected {
			t.Fatalf("joined refresh = %+v", report)
		}

		if _, _, err := f.coord.begin(sharedPool, func(*collection) {}, true); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 1 {
			t.Fatalf("a dispatch from a scan taken before the read finished asked again: %d calls", calls)
		}
	})
}

func TestPeriodicCheckReadsAtTheStaleTimeBeforeTheReadAge(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newStoppedFixture(t)
		f.startWith(Config{RefreshAge: 10 * time.Minute, Periodic: true})
		time.Sleep(10*time.Minute - time.Second)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 1 {
			t.Fatalf("collected %d times before the stale time, want 1", calls)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 2 {
			t.Fatalf("collected %d times at the stale time, want 2", calls)
		}
	})
}

func TestOperatorRefreshRerunsAfterAJoinedReadIsDiscarded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newStoppedFixture(t)
		gate := f.collector.blockEnrollment(enrollFirst)
		f.startWith(Config{RefreshAge: 24 * time.Hour, Periodic: true})
		f.coord.RequestRefresh(sharedPool)
		f.appendGeneration(enrollFirst)
		close(gate)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 2 {
			t.Fatalf("collected %d times, want the discarded read followed by the operator's", calls)
		}
		if record := f.record(sharedPool); len(record.Windows) != 1 || record.Windows[0].Generation != 2 {
			t.Fatalf("record = %+v, want a reading under the new generation", record)
		}
	})
}

func TestPeriodicCheckHonorsBackoffAndBoundsEmptyAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newPeriodicFixture(t)
		before := f.record(sharedPool)
		retryAfter := DefaultBackoffCap + 2*time.Hour
		f.collector.set(func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
			return runnerio.UsageCollection{}, &runnerio.UsageThrottleError{RetryAfter: retryAfter, Detail: "slow down"}
		})

		time.Sleep(PeriodicReadAge)
		synctest.Wait()
		failed := f.record(sharedPool)
		if failed.LastAttempt == nil || failed.LastAttempt.Status != domain.CollectionAttemptFailed ||
			!slices.EqualFunc(failed.Windows, before.Windows, func(left, right domain.WindowReading) bool {
				return left.Window == right.Window && left.ObservedAt.Equal(right.ObservedAt)
			}) {
			t.Fatalf("record after a failed read = %+v, want the earlier windows and times kept", failed)
		}
		time.Sleep(retryAfter - time.Second)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 2 {
			t.Fatalf("collected %d times during the provider's delay, want 2", calls)
		}

		f.collector.set(func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
			return runnerio.UsageCollection{Availability: domain.AvailabilitySupported}, nil
		})
		time.Sleep(time.Second)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 3 {
			t.Fatalf("collected %d times once the delay passed, want 3", calls)
		}
		time.Sleep(PeriodicReadAge - time.Second)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 3 {
			t.Fatalf("an empty answer was read again after %s: %d calls", PeriodicReadAge-time.Second, calls)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 4 {
			t.Fatalf("collected %d times after the read age, want 4", calls)
		}
	})
}

func TestPeriodicCheckSuppressesUnsupportedForTheRunAndGeneration(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newStoppedFixture(t)
		f.collector.set(func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
			return runnerio.UsageCollection{Availability: domain.AvailabilityUnsupported, Detail: "no reader"}, nil
		})
		periodic := Config{RefreshAge: 24 * time.Hour, Periodic: true}
		f.startWith(periodic)
		revision := f.revision()

		time.Sleep(time.Hour)
		synctest.Wait()
		if calls, after := len(f.collector.requests()), f.revision(); calls != 2 || after != revision {
			t.Fatalf("an hour after unsupported answers: %d calls, revision %d -> %d; want 2 and unchanged",
				calls, revision, after)
		}
		if report := f.refresh(sharedPool); report.Outcome != OutcomeCollected || f.calls(enrollFirst) != 2 {
			t.Fatalf("manual refresh = %+v after %d calls, want it to read", report, f.calls(enrollFirst))
		}

		f.appendGeneration(enrollFirst)
		time.Sleep(PeriodicInterval)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 3 {
			t.Fatalf("collected %d times after a generation change, want 3", calls)
		}

		f.stop()
		f.startWith(periodic)
		if first, other := f.calls(enrollFirst), f.calls(enrollOther); first != 4 || other != 2 {
			t.Fatalf("restart read the first pool %d and the other %d times, want 4 and 2", first, other)
		}

		f.collector.set(reports("five_hour"))
		time.Sleep(time.Second)
		if report := f.refresh(sharedPool); report.Outcome != OutcomeCollected || len(report.Windows) != 1 {
			t.Fatalf("supported refresh = %+v", report)
		}
		time.Sleep(PeriodicReadAge + PeriodicInterval)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 6 {
			t.Fatalf("collected %d times after a supported answer aged, want 6", calls)
		}
	})
}

func TestPeriodicCheckAfterRestartAndCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.refresh(otherPool)
		time.Sleep(10 * time.Minute)
		f.refresh(sharedPool)
		time.Sleep(PeriodicReadAge - 10*time.Minute + time.Second)
		f.enroll("auth-late", "enroll-late", "pool-late", domain.HarnessClientCodexCLI)
		f.stop()

		f.startWith(Config{RefreshAge: 24 * time.Hour, Periodic: true})
		want := []domain.ClientEnrollmentID{enrollFirst, "enroll-late", enrollOther, enrollOther}
		if asked := f.asked(); !slices.Equal(asked, want) {
			t.Fatalf("asked %v, want %v: the overdue and missing records read, the recent one left", asked, want)
		}

		recent := f.record(sharedPool)
		gate := f.collector.block()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if calls := f.calls(enrollFirst); calls != 2 {
			t.Fatalf("collected %d times, want the recent record's read in flight", calls)
		}
		f.stop()
		close(gate)
		if got := f.record(sharedPool); got.LastAttempt == nil || !got.LastAttempt.At.Equal(recent.LastAttempt.At) {
			t.Fatalf("record after a canceled read = %+v, want %+v", got, recent)
		}
	})
}

func (f *fixture) asked() []domain.ClientEnrollmentID {
	asked := []domain.ClientEnrollmentID{}
	for _, request := range f.collector.requests() {
		asked = append(asked, request.Enrollment.ID)
	}
	slices.Sort(asked)
	return asked
}

func (f *fixture) calls(enrollment domain.ClientEnrollmentID) int {
	calls := 0
	for _, request := range f.collector.requests() {
		if request.Enrollment.ID == enrollment {
			calls++
		}
	}
	return calls
}

func (f *fixture) revision() int64 {
	f.t.Helper()
	state, err := f.st.ServerState(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return state.Revision
}

func (f *fixture) disable(identity domain.AuthIdentityID) {
	f.t.Helper()
	ctx := context.Background()
	if err := f.st.Write(ctx, func(tx *store.WriteTx) error {
		stored, err := tx.GetAuthIdentity(ctx, identity)
		if err != nil {
			return err
		}
		stored.Enabled = false
		return tx.RecordAuthIdentity(ctx, stored, time.Now().UTC().Add(time.Nanosecond))
	}); err != nil {
		f.t.Fatalf("disable %s: %v", identity, err)
	}
}
