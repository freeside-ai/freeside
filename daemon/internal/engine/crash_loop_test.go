package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func recordStart(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	start := DaemonStart{Store: st, StartedAt: at, Build: drainOldBuild, Now: func() time.Time { return at }}
	if err := start.Record(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func cleanStop(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordCleanStop(t.Context(), at, at.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
}

func checkCrashLoop(t *testing.T, st *store.Store, held bool) domain.ItemID {
	t.Helper()
	ctx := t.Context()
	var id domain.ItemID
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		err := tx.RequireNewWorkOpen(ctx)
		if held {
			if !errors.Is(err, store.ErrCrashLoopHoldInForce) || !store.NewWorkClosed(err) {
				t.Fatalf("launch gate = %v, want crash-loop hold", err)
			}
		} else if err != nil {
			return err
		}
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.HealthDiagnostic == nil || item.HealthDiagnostic.Code != "daemon_crash_loop" {
				continue
			}
			if id != "" || item.Posture == nil || *item.Posture != domain.HealthPostureBlocking ||
				!item.Offers(domain.ActionResumeUnattended) || !item.Offers(domain.ActionAcknowledge) {
				t.Fatalf("unexpected crash-loop item %s after %q", item.ID, id)
			}
			id = item.ID
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if (id != "") != held {
		t.Fatalf("open crash-loop item = %q, want held %t", id, held)
	}
	return id
}

func TestCrashLoopCountsDistinctStartsSinceCleanStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		clean int
		span  time.Duration
		held  bool
	}{
		{"inclusive window", 0, 10 * time.Minute, true},
		{"outside window", 0, 10*time.Minute + time.Nanosecond, false},
		{"clock moved back a day", 0, -24 * time.Hour, false},
		{"first stopped cleanly", 1, 2 * time.Minute, false},
		{"second stopped cleanly", 2, 2 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
			recordStart(t, st, drainEpoch)
			if tc.clean == 1 {
				cleanStop(t, st, drainEpoch)
			}
			second := drainEpoch.Add(time.Minute)
			recordStart(t, st, second)
			cleanStop(t, st, second)
			recordStart(t, st, second)
			checkCrashLoop(t, st, false)
			if tc.clean == 2 {
				cleanStop(t, st, second)
			}
			recordStart(t, st, drainEpoch.Add(tc.span))
			checkCrashLoop(t, st, tc.held)
		})
	}
}

func TestCrashLoopKeepsOneItemAcrossRestarts(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	for i := range 3 {
		recordStart(t, st, drainEpoch.Add(time.Duration(i)*time.Minute))
	}
	id := checkCrashLoop(t, st, true)
	fourth := drainEpoch.Add(3 * time.Minute)
	recordStart(t, st, fourth)
	if checkCrashLoop(t, st, true) != id {
		t.Fatal("unclean restart replaced the item")
	}
	cleanStop(t, st, fourth)
	recordStart(t, st, fourth.Add(time.Hour))
	if checkCrashLoop(t, st, true) != id {
		t.Fatal("clean restart replaced the item")
	}
}

func TestCrashLoopHoldsAdmittedReviewEvenDuringDrain(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	st := w.store
	seedHeldReviewSlot(t, st)
	if _, err := newDrain(st, drainOldBuild, &drainEpoch).Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		recordStart(t, st, drainEpoch.Add(time.Duration(i)*time.Minute))
	}
	engine := &Engine{store: st, running: NewRunningWork()}
	if _, run, err := engine.beginPublicationPass(t.Context()); err != nil || run {
		t.Fatalf("publication with a held review during crash loop = %t, %v", run, err)
	}
	recovered := 0
	w.reviewRecoveryPending = true
	w.reviewRecovery = func(context.Context) error {
		recovered++
		return nil
	}
	for range 2 {
		if err := w.recoverHeldPublications(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if recovered != 1 {
		t.Fatalf("review recovery ran %d times, want once", recovered)
	}
}

func TestCrashLoopHoldsRecordedAttendedLaunch(t *testing.T) {
	t.Parallel()
	h := newDrainDispatchFixture(t, func(driver exec.StageDriver) exec.StageDriver {
		return &failFirstStart{StageDriver: driver}
	})
	h.fixture.submit(t)
	if _, err := h.engine.dispatchPendingInvocations(t.Context()); err == nil || !h.attemptRecorded(t) {
		t.Fatalf("want a recorded attempt with a failed start, got %v", err)
	}
	for i := range 3 {
		recordStart(t, h.fixture.store, drainEpoch.Add(time.Duration(i)*time.Minute))
	}
	if started := h.dispatch(t); started != 0 {
		t.Fatalf("started %d recorded attempts during a crash loop", started)
	}
	requirePauseHold(t, h.fixture.store, "specification-run", "crash loop")
}

func TestCrashLoopRecoversExistingWorkWithoutRelaunching(t *testing.T) {
	t.Parallel()
	c := newUnstartedOnStudio(t)
	ctx := t.Context()
	raiseCrashLoop(t, c.specificationFixture)
	err := c.engine.ResumeTaskInvocation(ctx, c.runID, func(context.Context) error {
		t.Fatal("restarted a stage that had not launched")
		return nil
	})
	if !errors.Is(err, stage.ErrRecoveryRetryable) || !errors.Is(err, store.ErrCrashLoopHoldInForce) {
		t.Fatalf("stage recovery = %v, want a retryable crash-loop hold", err)
	}
	if err := c.engine.RecoverTaskInvocation(ctx, c.runID, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("observe existing stage: %v", err)
	}
	if n, err := c.engine.dispatchOrHoldPending(ctx, true); err != nil || n != 0 {
		t.Fatalf("pending dispatch = %d, %v", n, err)
	}
	requirePauseHold(t, c.store, c.runID, "pending attempt")
	setHostCondition(t, c.store, studio, domain.ExecutionHostUnreachable)
	setHostCondition(t, c.store, studio, domain.ExecutionHostLost)
	if n, err := c.engine.dispatchOrHoldPending(ctx, true); err != nil || n != 1 {
		t.Fatalf("lost host recovery = %d, %v", n, err)
	}
	if spec, ok := c.driver.StartSpec(c.id); !ok || spec.ExecutionHostID != studio {
		t.Fatalf("lost attempt was not returned to its own host, got %q", spec.ExecutionHostID)
	}
}

func TestCrashLoopDefersResearchFromRecoveredSpecification(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 4)
	driver := f.newDriver(t)
	first := specificationInvocationID("specification-run", 1)
	if err := specifyfake.Script(driver, first, 0, 0, specify.Output{FetchRequests: []specify.FetchRequest{{
		URL: "https://docs.example/contracts", Purpose: "verify the implementation contract",
	}}}); err != nil {
		t.Fatal(err)
	}
	f.submit(t)
	e := f.newEngine(t, driver)
	if started, err := e.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
		t.Fatalf("first launch = %d, %v", started, err)
	}
	id := raiseCrashLoop(t, f)
	for _, want := range []int64{0, 1} {
		if _, err := e.acceptCompletedInvocations(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.waitOffPass()
		if got := f.fetchCalls.Load(); got != want {
			t.Fatalf("research fetches = %d, want %d", got, want)
		}
		if want == 0 {
			f.requireHold(t, domain.HoldBlockingSystemHealth)
			decideCrashLoop(t, f, id, domain.ActionResumeUnattended)
		}
	}
}

func TestCrashLoopHoldsRestartRerunUntilResume(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t).restart(t)
	id := raiseCrashLoop(t, f.specificationFixture)
	f.collect(t, f.run, f.attempt)
	rerun := f.wantRerun(t, 2, f.run, daemonLossRerunReason)
	inv := productionInvocationID(rerun.ID)
	f.driver.Script(inv, stillRunning)
	if err := dispatchParked(t, f, rerun); !errors.Is(err, store.ErrCrashLoopHoldInForce) {
		t.Fatalf("dispatch under hold = %v", err)
	}
	requirePauseHold(t, f.store, rerun.ID, "restart re-run")
	if _, err := f.driver.Inspect(t.Context(), inv); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("held re-run inspection = %v, want no launch", err)
	}
	decideCrashLoop(t, f.specificationFixture, id, domain.ActionResumeUnattended)
	if err := dispatchParked(t, f, rerun); err != nil {
		t.Fatalf("dispatch after resume: %v", err)
	}
	if _, err := f.driver.Inspect(t.Context(), inv); err != nil {
		t.Fatalf("re-run after resume: %v", err)
	}
}

func raiseCrashLoop(t *testing.T, f specificationFixture) domain.ItemID {
	t.Helper()
	for i := range 3 {
		recordStart(t, f.store, f.now.Add(time.Duration(i-2)*time.Minute))
	}
	return checkCrashLoop(t, f.store, true)
}

func decideCrashLoop(t *testing.T, f specificationFixture, id domain.ItemID, action domain.Action) {
	t.Helper()
	item, snapshot := f.item(t, id)
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: string(action), DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{ItemID: id, Action: action, ItemVersion: item.ItemVersion},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCrashLoopResumeStartsHeldWorkAndKeepsHistory(t *testing.T) {
	t.Parallel()
	f := newCordonedImplementer(t)
	third := f.now.UTC()
	id := raiseCrashLoop(t, f.specificationFixture)
	reconcile := func() {
		t.Helper()
		if _, err := f.engine.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	requirePauseHold(t, f.store, f.runID, "unattended launch")
	decideCrashLoop(t, f.specificationFixture, id, domain.ActionAcknowledge)
	checkCrashLoop(t, f.store, true)
	reconcile()
	if _, started := f.driver.StartSpec(f.id); started {
		t.Fatal("acknowledge released a held launch")
	}
	decideCrashLoop(t, f.specificationFixture, id, domain.ActionResumeUnattended)
	checkCrashLoop(t, f.store, false)
	reconcile()
	if _, started := f.driver.StartSpec(f.id); !started {
		t.Fatalf("no launch after resume, hold %+v", storedRunHold(t, f.store, f.runID))
	}
	recordStart(t, f.store, third)
	checkCrashLoop(t, f.store, false)
	recordStart(t, f.store, third.Add(time.Minute))
	if checkCrashLoop(t, f.store, true) == id {
		t.Fatal("another crash reused the concluded item")
	}
}

func TestDaemonStartSurvivesACrashOnEitherSide(t *testing.T) {
	t.Parallel()
	for _, side := range []DurableTransitionSide{DurableTransitionBefore, DurableTransitionAfter} {
		t.Run(string(side), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "store.db")
			storetest.Copy(t, path)
			st, err := store.Open(t.Context(), path, store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			recordStart(t, st, drainEpoch)
			recordStart(t, st, drainEpoch.Add(time.Minute))
			loss := errors.New("injected process loss")
			third := drainEpoch.Add(2 * time.Minute)
			start := DaemonStart{
				Store: st, StartedAt: third, Build: drainOldBuild, Now: func() time.Time { return third },
				TransitionHook: func(transition DurableTransition, at DurableTransitionSide) error {
					if transition == DurableTransitionDaemonStart && at == side {
						return loss
					}
					return nil
				},
			}
			if err := start.Record(t.Context()); !errors.Is(err, loss) {
				t.Fatalf("record = %v, want injected loss", err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := storetest.Open(t, path, store.Options{})
			committed := side == DurableTransitionAfter
			checkCrashLoop(t, reopened, committed)
			if err := reopened.Read(t.Context(), func(tx *store.ReadTx) error {
				starts, err := tx.RecentDaemonStarts(t.Context())
				if err == nil && (len(starts) == 3) != committed {
					t.Fatalf("starts after %s crash = %v", side, starts)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			recordStart(t, reopened, third.Add(time.Minute))
			checkCrashLoop(t, reopened, true)
		})
	}
}
