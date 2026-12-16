package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	drainOldBuild domain.Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	drainNewBuild domain.Digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

var drainEpoch = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

type drainLogRow struct {
	State  domain.UpdateDrainState
	Build  domain.Digest
	Forced bool
}

func readDrainLog(t *testing.T, dbPath string) []drainLogRow {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // test cleanup
	rows, err := db.QueryContext(t.Context(), `SELECT state, build, forced FROM update_drain_transitions ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck // test cleanup
	log := []drainLogRow{}
	for rows.Next() {
		var row drainLogRow
		if err := rows.Scan(&row.State, &row.Build, &row.Forced); err != nil {
			t.Fatal(err)
		}
		log = append(log, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return log
}

func drainRevision(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var revision int64
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		state, err := tx.ServerState(t.Context())
		revision = state.Revision
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return revision
}

func drainState(t *testing.T, st *store.Store) *domain.UpdateDrainTransition {
	t.Helper()
	var drain *domain.UpdateDrainTransition
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		drain, err = tx.UpdateDrainInForce(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return drain
}

func newDrain(st *store.Store, build domain.Digest, now *time.Time) UpdateDrain {
	return UpdateDrain{Store: st, Build: build, Now: func() time.Time { return *now }}
}

func TestUpdateDrainRequestKeepsTheDrainInForce(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	now := drainEpoch
	drain := newDrain(st, drainOldBuild, &now)

	before := drainRevision(t, st)
	first, err := drain.Request(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := domain.UpdateDrainTransition{State: domain.UpdateDrainDraining, Build: drainOldBuild, OccurredAt: drainEpoch}
	if first != want {
		t.Fatalf("request = %+v, want %+v", first, want)
	}
	requested := drainRevision(t, st)
	if requested <= before {
		t.Fatalf("revision after request = %d, want past %d", requested, before)
	}
	now = drainEpoch.Add(time.Minute)
	second, err := drain.Request(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second != want {
		t.Fatalf("second request = %+v, want the first drain %+v", second, want)
	}
	if got := drainRevision(t, st); got != requested {
		t.Fatalf("revision after a repeated request = %d, want %d", got, requested)
	}
	if log := readDrainLog(t, dbPath); len(log) != 1 {
		t.Fatalf("drain log = %+v, want one row", log)
	}
}

func TestUpdateDrainCancelLiftsOnlyADrainInForce(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	runID := domain.RunID("run-drained")
	inv := domain.InvocationID("inv-drained")
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), domain.Run{
			ID: runID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
			RunID: runID, InvocationID: &inv, Reason: domain.HoldUpdateDrain,
			FirstObservedAt: drainEpoch, LastObservedAt: drainEpoch,
		})
	}); err != nil {
		t.Fatal(err)
	}
	now := drainEpoch
	drain := newDrain(st, drainOldBuild, &now)

	before := drainRevision(t, st)
	lifted, err := drain.Cancel(t.Context())
	if err != nil || lifted {
		t.Fatalf("cancel with no drain = %v, %v; want false, nil", lifted, err)
	}
	if got := drainRevision(t, st); got != before {
		t.Fatalf("revision after an empty cancel = %d, want %d", got, before)
	}
	if _, err := drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	requested := drainRevision(t, st)
	lifted, err = drain.Cancel(t.Context())
	if err != nil || !lifted {
		t.Fatalf("cancel = %v, %v; want true, nil", lifted, err)
	}
	if got := drainState(t, st); got != nil {
		t.Fatalf("drain after cancel = %+v, want none", got)
	}
	if got := drainRevision(t, st); got <= requested {
		t.Fatalf("revision after cancel = %d, want past %d", got, requested)
	}
	if hold := storedRunHold(t, st, runID); hold != nil {
		t.Fatalf("hold after cancel = %+v, want none", hold)
	}
}

func TestUpdateDrainLiftForBuild(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	now := drainEpoch
	before := serverRevision(t, st)
	if _, err := newDrain(st, drainOldBuild, &now).Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	requested := serverRevision(t, st)
	if requested <= before {
		t.Fatalf("the request left the revision at %d", requested)
	}
	lifted, err := newDrain(st, drainOldBuild, &now).LiftForBuild(t.Context())
	if err != nil || lifted {
		t.Fatalf("same-build lift = %v, %v; want false, nil", lifted, err)
	}
	if drainState(t, st) == nil {
		t.Fatal("the same build lifted its own drain")
	}
	lifted, err = newDrain(st, drainNewBuild, &now).LiftForBuild(t.Context())
	if err != nil || !lifted {
		t.Fatalf("new-build lift = %v, %v; want true, nil", lifted, err)
	}
	if after := serverRevision(t, st); after <= requested {
		t.Fatalf("the lift left the revision at %d", after)
	}
	want := []drainLogRow{
		{State: domain.UpdateDrainDraining, Build: drainOldBuild},
		{State: domain.UpdateDrainLifted, Build: drainNewBuild},
	}
	if log := readDrainLog(t, dbPath); !reflect.DeepEqual(log, want) {
		t.Fatalf("drain log = %+v, want %+v", log, want)
	}
	lifted, err = newDrain(st, drainNewBuild, &now).LiftForBuild(t.Context())
	if err != nil || lifted {
		t.Fatalf("lift with no drain = %v, %v; want false, nil", lifted, err)
	}
}

func TestUpdateDrainTransitionsSurviveACrashOnEitherSide(t *testing.T) {
	t.Parallel()
	type step struct {
		transition DurableTransition
		setup      func(UpdateDrain) error
		run        func(UpdateDrain) error
		build      domain.Digest
		want       []drainLogRow
	}
	request := func(d UpdateDrain) error { _, err := d.Request(t.Context()); return err }
	force := func(d UpdateDrain) error {
		_, err := d.Force(t.Context(), func(context.Context) error { return nil })
		return err
	}
	cancel := func(d UpdateDrain) error { _, err := d.Cancel(t.Context()); return err }
	lift := func(d UpdateDrain) error { _, err := d.LiftForBuild(t.Context()); return err }
	none := func(UpdateDrain) error { return nil }
	drained := []drainLogRow{{State: domain.UpdateDrainDraining, Build: drainOldBuild}}
	steps := []step{
		{DurableTransitionUpdateDrainRequest, none, request, drainOldBuild, drained},
		{
			DurableTransitionUpdateDrainRequest, request, force, drainOldBuild,
			append(drained[:1:1], drainLogRow{State: domain.UpdateDrainDraining, Build: drainOldBuild, Forced: true}),
		},
		{
			DurableTransitionUpdateDrainCancel, request, cancel, drainOldBuild,
			append(drained[:1:1], drainLogRow{State: domain.UpdateDrainLifted, Build: drainOldBuild}),
		},
		{
			DurableTransitionUpdateDrainLift, request, lift, drainNewBuild,
			append(drained[:1:1], drainLogRow{State: domain.UpdateDrainLifted, Build: drainNewBuild}),
		},
	}
	for _, s := range steps {
		for _, side := range []DurableTransitionSide{DurableTransitionBefore, DurableTransitionAfter} {
			t.Run(string(s.transition)+"/"+string(side), func(t *testing.T) {
				t.Parallel()
				dbPath := filepath.Join(t.TempDir(), "freeside.db")
				storetest.Copy(t, dbPath)
				crashed, err := store.Open(t.Context(), dbPath, store.Options{})
				if err != nil {
					t.Fatal(err)
				}
				now := drainEpoch
				if err := s.setup(newDrain(crashed, drainOldBuild, &now)); err != nil {
					t.Fatal(err)
				}
				injected := errors.New("injected process loss")
				drain := newDrain(crashed, s.build, &now)
				drain.TransitionHook = func(transition DurableTransition, at DurableTransitionSide) error {
					if transition == s.transition && at == side {
						return injected
					}
					return nil
				}
				if err := s.run(drain); !errors.Is(err, injected) {
					t.Fatalf("crash at %s = %v, want the injected loss", side, err)
				}
				if err := crashed.Close(); err != nil {
					t.Fatal(err)
				}
				wantAtCrash := s.want[:len(s.want)-1]
				if side == DurableTransitionAfter {
					wantAtCrash = s.want
				}
				if log := readDrainLog(t, dbPath); !reflect.DeepEqual(log, wantAtCrash) {
					t.Fatalf("log at the crash = %+v, want %+v", log, wantAtCrash)
				}
				reopened := storetest.Open(t, dbPath, store.Options{})
				if err := s.run(newDrain(reopened, s.build, &now)); err != nil {
					t.Fatalf("repeat after reopen: %v", err)
				}
				if log := readDrainLog(t, dbPath); !reflect.DeepEqual(log, s.want) {
					t.Fatalf("log after the repeat = %+v, want %+v", log, s.want)
				}
			})
		}
	}
}

func TestRunningWorkCountsUntilEnd(t *testing.T) {
	t.Parallel()
	running := NewRunningWork()
	first := running.Begin(domain.RestartBlockerProbe, OperationWork("model-discovery"))
	second := running.Begin(domain.RestartBlockerProbe, OperationWork("model-discovery"))
	third := running.Begin(domain.RestartBlockerPublication, RunWork("run-a"))
	want := []store.RestartBlockerDetail{
		{Kind: domain.RestartBlockerProbe, ID: "model-discovery:1"},
		{Kind: domain.RestartBlockerProbe, ID: "model-discovery:2"},
		{Kind: domain.RestartBlockerPublication, ID: "run:run-a"},
	}
	if got := sortedDetails(running); !reflect.DeepEqual(got, want) {
		t.Fatalf("details = %+v, want %+v", got, want)
	}
	if got := running.Counts(); got[domain.RestartBlockerProbe] != 2 || got[domain.RestartBlockerPublication] != 1 {
		t.Fatalf("counts = %v, want two probes and one publication", got)
	}
	first()
	first()
	third()
	if got := sortedDetails(running); !reflect.DeepEqual(got, want[1:2]) {
		t.Fatalf("details after one end twice and another once = %+v, want %+v", got, want[1:2])
	}
	again := running.Begin(domain.RestartBlockerProbe, OperationWork("model-discovery"))
	if got := sortedDetails(running); !reflect.DeepEqual(got, want[:2]) {
		t.Fatalf("details after the same operation begins again = %+v, want %+v", got, want[:2])
	}
	second()
	again()
	if got := running.Counts(); len(got) != 0 {
		t.Fatalf("counts after every end = %v, want none", got)
	}
	var unset *RunningWork
	unset.Begin(domain.RestartBlockerProbe, OperationWork("model-discovery"))()
	if got := unset.Counts(); got != nil {
		t.Fatalf("nil counter counts = %v, want nil", got)
	}
}

func sortedDetails(running *RunningWork) []store.RestartBlockerDetail {
	details := running.Details()
	slices.SortFunc(details, func(a, b store.RestartBlockerDetail) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	return details
}

func TestBeginUnlessDrainingEndsTheCountOnRefusal(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	running := NewRunningWork()
	end, err := running.BeginUnlessDraining(t.Context(), st, domain.RestartBlockerImageBuild, ReservationWork("image-build-a"))
	if err != nil {
		t.Fatal(err)
	}
	if got := running.Counts(); got[domain.RestartBlockerImageBuild] != 1 {
		t.Fatalf("counts = %v, want one image build", got)
	}
	end()
	now := drainEpoch
	if _, err := newDrain(st, drainOldBuild, &now).Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := running.BeginUnlessDraining(t.Context(), st, domain.RestartBlockerImageBuild, ReservationWork("image-build-a")); !errors.Is(
		err, store.ErrUpdateDrainInForce) {
		t.Fatalf("begin while draining = %v, want ErrUpdateDrainInForce", err)
	}
	if got := running.Counts(); len(got) != 0 {
		t.Fatalf("counts after a refusal = %v, want none", got)
	}
}

func TestUpdateDrainForceWritesOneForcedRow(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	now := drainEpoch
	drain := newDrain(st, drainOldBuild, &now)
	cancels := 0
	cancel := func(context.Context) error { cancels++; return nil }
	if _, err := drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	forced, err := drain.Force(t.Context(), cancel)
	if err != nil || !forced.Forced || !forced.OccurredAt.Equal(now) {
		t.Fatalf("force over a plain drain = %+v, %v; want a forced drain from %s", forced, err, now)
	}
	now = now.Add(time.Minute)
	again, err := drain.Force(t.Context(), cancel)
	if err != nil || again != forced {
		t.Fatalf("repeated force = %+v, %v; want the first forced drain %+v", again, err, forced)
	}
	if kept, err := drain.Request(t.Context()); err != nil || kept != forced {
		t.Fatalf("request over a forced drain = %+v, %v; want the forced drain %+v", kept, err, forced)
	}
	want := []drainLogRow{
		{State: domain.UpdateDrainDraining, Build: drainOldBuild},
		{State: domain.UpdateDrainDraining, Build: drainOldBuild, Forced: true},
	}
	if log := readDrainLog(t, dbPath); !reflect.DeepEqual(log, want) {
		t.Fatalf("drain log = %+v, want %+v", log, want)
	}
	if cancels != 2 {
		t.Fatalf("cancellation ran %d times, want once per force", cancels)
	}
}

func TestForcedDrainCancelsAndHoldsTheRerun(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t)
	drain := UpdateDrain{Store: f.store, Build: drainOldBuild, Now: func() time.Time { return f.now.UTC() }}
	if _, err := drain.Force(t.Context(), f.engine.CancelRootImplementations); err != nil {
		t.Fatal(err)
	}
	f.collect(t, f.run, f.attempt)
	second := f.wantRerun(t, 2, f.run, daemonCancelRerunReason)
	if losses := f.chainLosses(t, second); losses != 0 {
		t.Fatalf("chain losses after a forced drain = %d, want 0", losses)
	}

	f.driver.Script(productionInvocationID(second.ID), stillRunning)
	if err := dispatchParked(t, f, second); !errors.Is(err, store.ErrUpdateDrainInForce) {
		t.Fatalf("dispatch under the drain = %v, want ErrUpdateDrainInForce", err)
	}
	if hold, held := holdOn(t, f, second.ID); !held || hold.Reason != domain.HoldUpdateDrain {
		t.Fatalf("re-run hold = %+v (held %t), want update_drain", hold, held)
	}
	if _, err := drain.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := dispatchParked(t, f, second); err != nil {
		t.Fatalf("dispatch after the lift = %v, want the re-run to start", err)
	}
}

func TestForcedDrainLiftsOnNewBuildAndStartsRerunOnce(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t)
	attentionItemIDs := func() []domain.ItemID {
		var ids []domain.ItemID
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			items, err := tx.ListAttentionItems(t.Context())
			if err != nil {
				return err
			}
			ids = make([]domain.ItemID, len(items))
			for i, item := range items {
				ids[i] = item.Value.ID
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	pendingProductionOutbox := func() []store.QueueEntry {
		var pending []store.QueueEntry
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			pending, err = tx.ListPendingOutbox(t.Context(), KindProductionInvocationRequested)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return pending
	}

	baselineItems := attentionItemIDs()

	oldDrain := UpdateDrain{Store: f.store, Build: drainOldBuild, Now: func() time.Time { return f.now.UTC() }}
	forced, err := oldDrain.Force(t.Context(), f.engine.CancelRootImplementations)
	if err != nil || !forced.Forced || forced.Build != drainOldBuild {
		t.Fatalf("force drain = %+v, %v; want a forced drain on %s", forced, err, drainOldBuild)
	}
	f.collect(t, f.run, f.attempt)
	second := f.wantRerun(t, 2, f.run, daemonCancelRerunReason)
	if losses := f.chainLosses(t, second); losses != 0 {
		t.Fatalf("chain losses after a forced drain = %d, want 0", losses)
	}

	secondInv := productionInvocationID(second.ID)
	f.driver.Script(secondInv, stillRunning)
	if err := dispatchParked(t, f, second); !errors.Is(err, store.ErrUpdateDrainInForce) {
		t.Fatalf("dispatch under the drain = %v, want ErrUpdateDrainInForce", err)
	}
	if hold, held := holdOn(t, f, second.ID); !held || hold.Reason != domain.HoldUpdateDrain {
		t.Fatalf("re-run hold = %+v (held %t), want update_drain", hold, held)
	}
	if inspection, err := f.driver.Inspect(t.Context(), secondInv); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("held re-run inspection = %+v, %v; want ErrUnknownInvocation", inspection, err)
	}

	f = f.restart(t)
	restarted := UpdateDrain{Store: f.store, Build: drainNewBuild, Now: func() time.Time { return f.now.UTC() }}
	if lifted, err := restarted.LiftForBuild(t.Context()); err != nil || !lifted {
		t.Fatalf("new-build lift = %t, %v; want true, nil", lifted, err)
	}
	if drain := drainState(t, f.store); drain != nil {
		t.Fatalf("drain after new-build lift = %+v, want none", drain)
	}
	if hold, held := holdOn(t, f, second.ID); held {
		t.Fatalf("hold after new-build lift = %+v, want none", hold)
	}
	wantLog := []drainLogRow{
		{State: domain.UpdateDrainDraining, Build: drainOldBuild, Forced: true},
		{State: domain.UpdateDrainLifted, Build: drainNewBuild},
	}
	if log := readDrainLog(t, f.dbPath); !reflect.DeepEqual(log, wantLog) {
		t.Fatalf("drain log = %+v, want %+v", log, wantLog)
	}

	if pending := pendingProductionOutbox(); len(pending) != 1 || pending[0].IdempotencyKey != string(secondInv) {
		t.Fatalf("pending production outbox before dispatch = %+v, want one entry for %s", pending, secondInv)
	}
	if err := dispatchParked(t, f, second); err != nil {
		t.Fatalf("dispatch after new-build lift = %v, want the re-run to start", err)
	}
	if inspection, err := f.driver.Inspect(t.Context(), secondInv); err != nil || inspection.Status != exec.StatusRunning {
		t.Fatalf("re-run inspection = %+v, %v; want running, nil", inspection, err)
	}
	started, err := f.specificationFixture.run(second.ID)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok := findProductionStage(started)
	if !ok || len(stage.Attempts) != 1 || stage.Attempts[0].InvocationID != secondInv {
		t.Fatalf("started re-run stages = %+v, want one attempt %s", started.Stages, secondInv)
	}
	if pending := pendingProductionOutbox(); len(pending) != 0 {
		t.Fatalf("pending production outbox after dispatch = %+v, want none", pending)
	}
	if _, found := f.attemptRun(t, 3); found {
		t.Fatal("new-build lift allocated a duplicate re-run")
	}
	if got := attentionItemIDs(); !reflect.DeepEqual(got, baselineItems) {
		t.Fatalf("attention items = %v, want baseline %v", got, baselineItems)
	}
	if f.hasCard(t, secondInv) {
		t.Fatalf("re-run %s raised an execution_failure card", secondInv)
	}
}

func TestForcedDrainSurvivesACrashOnEitherSide(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		side   DurableTransitionSide
		reason string
		losses int
	}{
		{DurableTransitionBefore, daemonLossRerunReason, 1},
		{DurableTransitionAfter, daemonCancelRerunReason, 0},
	} {
		t.Run(string(tc.side), func(t *testing.T) {
			t.Parallel()
			f := newRunningCampaignFixture(t)
			injected := errors.New("injected process loss")
			drain := UpdateDrain{
				Store: f.store, Build: drainOldBuild, Now: func() time.Time { return f.now.UTC() },
				TransitionHook: func(transition DurableTransition, side DurableTransitionSide) error {
					if transition == DurableTransitionUpdateDrainForce && side == tc.side {
						return injected
					}
					return nil
				},
			}
			if _, err := drain.Force(t.Context(), f.engine.CancelRootImplementations); !errors.Is(err, injected) {
				t.Fatalf("force with a crash %s = %v, want the injected loss", tc.side, err)
			}
			f = f.restart(t)
			restarted := UpdateDrain{Store: f.store, Build: drainOldBuild, Now: func() time.Time { return f.now.UTC() }}
			if lifted, err := restarted.LiftForBuild(t.Context()); err != nil || lifted {
				t.Fatalf("same-build lift = %t, %v; want the drain kept", lifted, err)
			}
			if drain := drainState(t, f.store); drain == nil || !drain.Forced {
				t.Fatalf("drain after the restart = %+v, want the forced drain in force", drain)
			}
			f.collect(t, f.run, f.attempt)
			second := f.wantRerun(t, 2, f.run, tc.reason)
			if losses := f.chainLosses(t, second); losses != tc.losses {
				t.Fatalf("chain losses = %d, want %d", losses, tc.losses)
			}
			if _, err := restarted.Force(t.Context(), f.engine.CancelRootImplementations); err != nil {
				t.Fatalf("repeat force after the restart = %v", err)
			}
			f.collect(t, f.run, f.attempt)
			if _, found := f.attemptRun(t, 3); found {
				t.Fatal("the repeat allocated a second re-run")
			}
			f.driver.Script(productionInvocationID(second.ID), stillRunning)
			if err := dispatchParked(t, f, second); !errors.Is(err, store.ErrUpdateDrainInForce) {
				t.Fatalf("dispatch under the drain = %v, want ErrUpdateDrainInForce", err)
			}
		})
	}
}

func TestRunningWorkCountsReturnsACopy(t *testing.T) {
	t.Parallel()
	running := NewRunningWork()
	end := running.Begin(domain.RestartBlockerProbe, OperationWork("model-discovery"))
	defer end()
	counts := running.Counts()
	counts[domain.RestartBlockerProbe] = 9
	delete(counts, domain.RestartBlockerProbe)
	if got := running.Counts(); got[domain.RestartBlockerProbe] != 1 {
		t.Fatalf("counts after editing a returned copy = %v, want one probe", got)
	}
}

type unknownCancelDriver struct{ exec.StageDriver }

func (unknownCancelDriver) Cancel(context.Context, domain.InvocationID) error {
	return exec.ErrUnknownInvocation
}

func TestCancelRootImplementationsSkipsAnInvocationWithNoStageIntent(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t)
	f.engine.driver = unknownCancelDriver{f.engine.driver}
	if err := f.engine.CancelRootImplementations(t.Context()); err != nil {
		t.Fatalf("cancel of an invocation with no stage intent = %v, want it skipped", err)
	}
}

func TestCancelRootImplementationsCancelsPastAnUndecodableMarker(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t)
	const undecodable = "inv-undecodable-root"
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(t.Context(), undecodable, KindProductionInvocationRequested, []byte(`{}`)); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(t.Context(), undecodable)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.CancelRootImplementations(t.Context()); err == nil || !strings.Contains(err.Error(), undecodable) {
		t.Fatalf("cancel past an undecodable marker = %v, want an error naming %s", err, undecodable)
	}
	f.collect(t, f.run, f.attempt)
	f.wantRerun(t, 2, f.run, daemonCancelRerunReason)
}
