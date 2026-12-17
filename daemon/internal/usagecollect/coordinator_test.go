package usagecollect

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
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

func TestALapseFoundByTheReadingKeepsTheReasonItFailed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const enrollment, pool = domain.ClientEnrollmentID("enroll-agy"), domain.UsagePoolID("pool-agy")
		f := newStoppedFixture(t)
		at := time.Now().UTC()
		if err := f.st.Write(t.Context(), func(tx *store.WriteTx) error {
			if err := tx.RecordAuthIdentity(t.Context(), domain.AuthIdentity{
				ID: "auth-agy", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-agy", UsagePool: string(pool),
				AuthStoreMutationLease: true, Enabled: true,
			}, at); err != nil {
				return err
			}
			return tx.RecordClientEnrollment(t.Context(), domain.ClientEnrollment{
				ID: enrollment, AuthIdentityID: "auth-agy", HarnessClient: domain.HarnessClientAntigravityCLI,
				Route: "google-antigravity", AuthMethod: domain.AuthMethodCLIHeld,
				CredentialMode: domain.CredentialSubscriptionContained, RefreshStrategy: domain.RefreshExternal,
				AccountBinding: "acct-agy",
			}, at)
		}); err != nil {
			t.Fatal(err)
		}
		storetest.SignInAntigravity(
			t, f.st, enrollment, domain.DaemonHostID, "agy-home", at, domain.AntigravityCallUsageReading)
		f.start()
		f.coord.collectors[domain.HarnessClientAntigravityCLI] = f.collector
		f.collector.set(func(request runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
			if err := f.st.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
				return tx.RecordSignInLapse(context.Background(), domain.SignInLapse{
					EnrollmentID: request.Enrollment.ID, Generation: request.Generation, ObservedAt: time.Now().UTC(),
				})
			}); err != nil {
				return runnerio.UsageCollection{}, err
			}
			return runnerio.UsageCollection{}, errors.New("signed out")
		})
		if got := f.refresh(pool); got.Outcome != OutcomeFailed || got.Observation.LastAttempt.Detail != "signed out" {
			t.Fatalf("report = %+v, want the failure that found the lapse", got)
		}
		time.Sleep(DefaultBackoffBase)
		if got := f.refresh(pool); got.Outcome != OutcomeFailed ||
			!strings.Contains(got.Observation.LastAttempt.Detail, "freesided auth re-enroll") {
			t.Fatalf("report after the lapse = %+v, want it to say to sign in again", got)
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

func TestCodexPartialPreservesOnlyActiveDenials(t *testing.T) {
	t.Parallel()
	reset := applyAt.Add(time.Hour)
	window := domain.WindowReading{
		Window: "codex_primary", EnrollmentID: enrollFirst, Generation: 1, ObservedAt: applyAt,
		Status: domain.WindowStatusExhausted, Length: new(5 * time.Hour), ResetsAt: &reset, UsedPercent: new(42),
	}
	prior := domain.PoolUsageObservation{Collector: enrollFirst, LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: applyAt}, Windows: []domain.WindowReading{window}}
	update := window
	update.Length = nil
	update.ResetsAt = new(reset.Add(5 * time.Hour))
	update.Status = domain.WindowStatusAllowed
	update.UsedPercent = new(5)
	update.ObservedAt = applyAt.Add(time.Minute)
	kept, ok := applyPartial(prior, update, domain.HarnessClientCodexCLI)
	if !ok || kept.Windows[0].Status != domain.WindowStatusExhausted || !kept.Windows[0].ResetsAt.Equal(reset) {
		t.Fatal("partial cleared or extended provider denial")
	}
	update.ObservedAt = reset.Add(time.Minute)
	after, ok := applyPartial(kept, update, domain.HarnessClientCodexCLI)
	if !ok || after.Windows[0].Status != domain.WindowStatusAllowed || *after.Windows[0].Length != 5*time.Hour {
		t.Fatal("expired refusal carried over the reset")
	}
	update.ResetsAt = nil
	update.Status = domain.WindowStatusExhausted
	update.UsedPercent = new(100)
	fresh, ok := applyPartial(kept, update, domain.HarnessClientCodexCLI)
	if !ok || fresh.Windows[0].ResetsAt != nil || len(fresh.ExhaustedMarks(update.ObservedAt)) != 1 {
		t.Fatal("expired reset suppressed a new exhaustion")
	}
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

func TestCollectorChangeDiscardsInFlightUsage(t *testing.T) {
	t.Parallel()
	for _, final := range []domain.ClientEnrollmentID{enrollSecond, enrollFirst} {
		t.Run(string(final), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				gate := f.collector.block()
				running, _, err := f.coord.start(sharedPool, false)
				if err != nil || running == nil {
					t.Fatal("start collection", err)
				}
				synctest.Wait()
				if asked := f.collector.requests(); len(asked) != 1 || asked[0].Enrollment.ID != enrollFirst {
					t.Fatal("first collector not in flight")
				}
				f.tick()
				if _, err := f.coord.SetCollector(t.Context(), sharedPool, enrollSecond); err != nil {
					t.Fatal(err)
				}
				if final == enrollFirst {
					f.tick()
					if _, err := f.coord.SetCollector(t.Context(), sharedPool, enrollFirst); err != nil {
						t.Fatal(err)
					}
				}
				f.tick()
				close(gate)
				synctest.Wait()
				record := f.record(sharedPool)
				<-running.done
				if running.err != nil || running.report.Outcome != OutcomeDiscarded || len(record.Windows) != 1 || record.Windows[0].EnrollmentID != final {
					t.Fatalf("in-flight result = %s, %v, final readings = %v", running.report.Outcome, running.err, record.Windows)
				}
			})
		})
	}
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
