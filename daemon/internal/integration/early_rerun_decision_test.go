package integration_test

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// setOutboxStatus changes one outbox row's status under the engine, to reach
// a state no write order of the daemon's own leaves behind.
func setOutboxStatus(t *testing.T, p *productionPublicationHarness, key, status string) {
	t.Helper()
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	result, err := raw.ExecContext(p.ctx,
		`UPDATE outbox SET status = ? WHERE idempotency_key = ?`, status, key)
	if closeErr := raw.Close(); err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}
	if updated, err := result.RowsAffected(); err != nil || updated != 1 {
		t.Fatalf("set %d rows %s, %v, want 1", updated, status, err)
	}
}

func outboxRow(t *testing.T, p *productionPublicationHarness, key string) store.QueueEntry {
	t.Helper()
	var entry store.QueueEntry
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(p.ctx, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return entry
}

// assertRowPending checks that nothing has claimed, finished, or quarantined key.
func assertRowPending(t *testing.T, p *productionPublicationHarness, key string) {
	t.Helper()
	if entry := outboxRow(t, p, key); entry.Status != "pending" {
		t.Fatalf("row %s is %s, want pending", key, entry.Status)
	}
}

// publishThroughRerun runs passes until the queued rerun opens its pull
// request. A pass reads every pending row before it runs any task, so a
// predecessor that finishes in one pass lets the rerun start in the next.
func publishThroughRerun(t *testing.T, p *productionPublicationHarness) {
	t.Helper()
	ready := 0
	for range 5 {
		result, err := p.reconcileLanes()
		if err != nil {
			t.Fatal(err)
		}
		ready += result.ReadyItemsCreated
	}
	if refs, prs := p.forge.Counts(); ready != 1 || refs != 1 || prs != 1 {
		t.Fatalf("rerun published %d ready items, %d refs, %d PRs, want one of each", ready, refs, prs)
	}
}

// earlyRerunBlocks are the two ways a task reaches its card: the whole
// publication pass, and the recovery of a profile this build can't read.
var earlyRerunBlocks = []struct {
	name  string
	stale bool
}{
	{name: "verification"},
	{name: "unreadable admitted profile", stale: true},
}

// TestRerunDecidedBeforeItsTaskFinishes: a task opens its block card before it
// finishes its own row, so the owner can answer in between. The rerun waits,
// without a lane error, and publishes once the task has finished (#3494).
func TestRerunDecidedBeforeItsTaskFinishes(t *testing.T) {
	t.Parallel()
	for _, tc := range earlyRerunBlocks {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			p.startAndRecordExport(t)
			if tc.stale {
				staleAdmittedTrustProfile(t, p)
			} else {
				p.room.fail = true
			}
			opened, release := make(chan struct{}), make(chan struct{})
			var openOnce, releaseOnce sync.Once
			p.workflow = p.newEngine(t, productionCrashSeams{afterBlocked: func() error {
				openOnce.Do(func() { close(opened) })
				<-release
				return nil
			}}, true)
			type passResult struct {
				result engine.ReconcileResult
				err    error
			}
			finished := make(chan passResult, 1)
			var pass sync.WaitGroup
			pass.Go(func() {
				result, err := p.reconcileLanes()
				finished <- passResult{result, err}
			})
			// A failed assertion must not leave the pass holding the store.
			t.Cleanup(func() {
				releaseOnce.Do(func() { close(release) })
				pass.Wait()
			})
			select {
			case <-opened:
			case pass := <-finished:
				t.Fatalf("pass ended before the block opened: %#v, %v", pass.result, pass.err)
			}

			blocked, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
			if err != nil {
				t.Fatal(err)
			}
			repairPublicationTrustProfile(t, p)
			const commandID = "rerun-before-finish"
			submitPublicationRerun(t, p, blocked, commandID)
			before, err := p.store.ServerState(p.ctx)
			if err != nil {
				t.Fatal(err)
			}
			waited, err := p.workflow.ReconcileProductionPublications(p.ctx)
			if err != nil || waited != (engine.ReconcileResult{}) {
				t.Fatalf("pass over an unfinished task = %#v, %v, want no work and no error", waited, err)
			}
			assertRowPending(t, p, signet.PublicationReevaluationKey(p.runID, commandID))
			if after, err := p.store.ServerState(p.ctx); err != nil || after != before {
				t.Fatalf("waiting changed the server state from %#v to %#v, %v", before, after, err)
			}

			releaseOnce.Do(func() { close(release) })
			if pass := <-finished; pass.err != nil || pass.result.BlockedItemsCreated != 1 {
				t.Fatalf("blocked pass = %#v, %v", pass.result, pass.err)
			}
			p.room.fail = false
			publishThroughRerun(t, p)
		})
	}
}

// TestRerunDecidedBeforeACrashedTaskFinishes: the daemon dies after the card
// opens and before its task finishes, and the owner's answer is already
// queued when it starts again. The restarted lane finishes the blocked task
// first, then publishes.
func TestRerunDecidedBeforeACrashedTaskFinishes(t *testing.T) {
	t.Parallel()
	for _, tc := range earlyRerunBlocks {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			p.startAndRecordExport(t)
			if tc.stale {
				staleAdmittedTrustProfile(t, p)
			} else {
				p.room.fail = true
			}
			lost := errors.New("stop after blocked item")
			p.workflow = p.newEngine(t, productionCrashSeams{
				afterBlocked: func() error { return lost },
			}, true)
			if _, err := p.reconcileLanes(); !errors.Is(err, lost) {
				t.Fatalf("interrupted pass: %v, want the seam's error", err)
			}
			blocked, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
			if err != nil {
				t.Fatal(err)
			}
			repairPublicationTrustProfile(t, p)
			const commandID = "rerun-before-restart"
			submitPublicationRerun(t, p, blocked, commandID)
			p.room.fail = false
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			recovered, err := p.reconcileLanes()
			if err != nil || recovered.PublicationTasksCompleted != 1 || recovered.BlockedItemsCreated != 1 {
				t.Fatalf("restarted pass = %#v, %v, want the blocked task finished", recovered, err)
			}
			assertRowPending(t, p, signet.PublicationReevaluationKey(p.runID, commandID))
			publishThroughRerun(t, p)
		})
	}
}

// assertRunReadable checks that the run reads with the wanted outcome and
// lifecycle from the detail and the listing, and that neither the listing nor
// an earlier one opened a projection health card.
func assertRunReadable(
	t *testing.T, p *productionPublicationHarness, outcome domain.RunOutcome, lifecycle domain.RunLifecycle,
) {
	t.Helper()
	detail, err := p.attention.GetRun(p.ctx, p.runID)
	if err != nil || detail.Run.Outcome != outcome || detail.Run.Lifecycle != lifecycle {
		t.Fatalf("run reads %s in %s, %v, want %s in %s",
			detail.Run.Outcome, detail.Run.Lifecycle, err, outcome, lifecycle)
	}
	runs, err := p.attention.ListRuns(p.ctx)
	if err != nil || len(runs) != 1 || runs[0].Run.ID != p.runID || runs[0].Run.Outcome != outcome {
		t.Fatalf("run listing = %#v, %v, want run %s with outcome %s", runs, err, p.runID, outcome)
	}
	items, err := p.attention.ListAttentionItems(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if strings.HasPrefix(string(item.Item.ID), "system-health-run-projection-") {
			t.Fatalf("the run's projection opened health card %s", item.Item.ID)
		}
	}
}

// unfinishedRerun is a run whose first rerun blocked again and opened a card,
// but fails before its terminal record, so its row stays pending.
type unfinishedRerun struct {
	p *productionPublicationHarness
	// card is the card the first rerun opened.
	card signet.AttentionItemSnapshot
	// failAgain runs a pass in which the first rerun fails once more, and
	// checks that it has failed want times in all. Only two failures are
	// planned; the pass after them finishes the rerun.
	failAgain func(want int)
}

const unfinishedRerunCommand = "rerun-first"

func newUnfinishedRerun(t *testing.T) unfinishedRerun {
	t.Helper()
	p := newProductionPublicationHarness(t, "")
	p.room.fail = true
	p.startAndRecordExport(t)
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("initial block = %#v, %v", result, err)
	}
	original, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
	if err != nil {
		t.Fatal(err)
	}
	repairPublicationTrustProfile(t, p)
	submitPublicationRerun(t, p, original, unfinishedRerunCommand)

	lost := errors.New("stop before the rerun's terminal record")
	failures := 0
	p.workflow = p.newEngine(t, productionCrashSeams{
		transitionHook: func(transition engine.DurableTransition, side engine.DurableTransitionSide) error {
			if transition != engine.DurableTransitionTerminalCompletion ||
				side != engine.DurableTransitionBefore || failures == 2 {
				return nil
			}
			failures++
			return lost
		},
	}, true)
	firstKey := signet.PublicationReevaluationKey(p.runID, unfinishedRerunCommand)
	failFirst := func(want int) {
		t.Helper()
		if _, err := p.reconcileLanes(); err != nil && !errors.Is(err, lost) {
			t.Fatal(err)
		}
		if failures != want {
			t.Fatalf("first rerun failed %d times, want %d", failures, want)
		}
		if outboxRow(t, p, firstKey).Dispatched() {
			t.Fatal("first rerun finished, so the second has nothing to wait for")
		}
	}
	failFirst(1)

	card, err := p.attention.GetAttentionItem(
		p.ctx, signet.ReevaluatedBlockedItemID(p.runID, unfinishedRerunCommand))
	if err != nil {
		t.Fatal(err)
	}
	return unfinishedRerun{p: p, card: card, failAgain: failFirst}
}

// rerunOverNewProfile decides a rerun on card after a trust profile revision,
// because a profile the run has already been evaluated on refuses the decision.
func rerunOverNewProfile(
	t *testing.T, p *productionPublicationHarness, card signet.AttentionItemSnapshot, commandID string,
) {
	t.Helper()
	reviseTrustProfile(t, p, p.now.Add(2*time.Hour), func(input *domain.AutomationTrustProfileInput) {
		input.AllowEnvironmentSecrets = !input.AllowEnvironmentSecrets
	})
	submitPublicationRerun(t, p, card, commandID)
}

// TestRerunOfAnUnfinishedRerunWaits: a rerun that blocks again opens a card of
// its own before it finishes. A rerun decided on that card waits for it, even
// though the publication task that started the chain finished long ago, and
// even when the earlier rerun fails once more first. The run reads as it did
// before the decision the whole time (#3866).
func TestRerunOfAnUnfinishedRerunWaits(t *testing.T) {
	t.Parallel()
	unfinished := newUnfinishedRerun(t)
	p, rerun, failFirst := unfinished.p, unfinished.card, unfinished.failAgain
	before, err := p.attention.GetRun(p.ctx, p.runID)
	if err != nil {
		t.Fatal(err)
	}
	const second = "rerun-second"
	secondKey := signet.PublicationReevaluationKey(p.runID, second)
	rerunOverNewProfile(t, p, rerun, second)
	assertRunReadable(t, p, domain.RunOutcomePending, before.Run.Lifecycle)
	p.room.fail = false
	verified := p.room.runs
	failFirst(2)
	assertRowPending(t, p, secondKey)
	if refs, prs := p.forge.Counts(); p.room.runs != verified || refs != 0 || prs != 0 {
		t.Fatalf("second rerun started over the unfinished first: %d verifications, %d refs, %d PRs",
			p.room.runs-verified, refs, prs)
	}
	assertRunReadable(t, p, domain.RunOutcomePending, before.Run.Lifecycle)

	result, err := p.reconcileLanes()
	if err != nil || result.PublicationTasksCompleted != 1 || result.BlockedItemsCreated != 1 {
		t.Fatalf("first rerun's recovery = %#v, %v", result, err)
	}
	assertRowPending(t, p, secondKey)
	publishThroughRerun(t, p)
}

// TestAnsweredCardOfAnUnfinishedRerunNeedsItsRerun: an answered card over an
// unfinished rerun reads as live only when an accepted rerun decision answered
// it and that decision's intent authenticates (#3866).
func TestAnsweredCardOfAnUnfinishedRerunNeedsItsRerun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(*testing.T, unfinishedRerun)
	}{
		{name: "stop", answer: func(t *testing.T, u unfinishedRerun) {
			const deviceID = domain.DeviceID("device-stop-unfinished-rerun")
			if err := u.p.store.Write(u.p.ctx, func(tx *store.WriteTx) error {
				return tx.PutDevice(u.p.ctx, domain.Device{
					ID: deviceID, DisplayName: "Stop unfinished rerun device",
					Status: domain.DeviceActive, PairedAt: u.p.now,
				})
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := u.p.attention.Submit(u.p.ctx, signet.ClientCommand{
				CommandID: "stop-unfinished-rerun", DeviceID: deviceID,
				ExpectedEntityVersion: u.card.EntityVersion,
				Payload: signet.DecisionPayload{
					ItemID: u.card.Item.ID, ItemVersion: u.card.Item.ItemVersion,
					PRHeadSHA: u.card.Item.PRHeadSHA, ArtifactDigests: u.card.Item.ArtifactDigests,
					Action: domain.ActionStop,
				},
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "rerun with a quarantined intent", answer: func(t *testing.T, u unfinishedRerun) {
			const second = "rerun-quarantined"
			rerunOverNewProfile(t, u.p, u.card, second)
			setOutboxStatus(t, u.p, signet.PublicationReevaluationKey(u.p.runID, second), "quarantined")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := newUnfinishedRerun(t)
			tc.answer(t, u)
			card, err := u.p.attention.GetAttentionItem(u.p.ctx, u.card.Item.ID)
			if err != nil || card.Item.Status != domain.StatusResolved {
				t.Fatalf("answered card is %s, %v, want resolved", card.Item.Status, err)
			}
			if run, err := u.p.attention.GetRun(u.p.ctx, u.p.runID); !errors.Is(err, signet.ErrRunObservationIntegrity) {
				t.Fatalf("run reads %s in %s, %v, want an observation integrity failure",
					run.Run.Outcome, run.Run.Lifecycle, err)
			}
		})
	}
}

// runHold reads the run's current hold, nil when it has none.
func runHold(t *testing.T, p *productionPublicationHarness) *domain.RunHoldObservation {
	t.Helper()
	var hold *domain.RunHoldObservation
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		observation, err := tx.ObserveRun(p.ctx, p.runID)
		hold = observation.Hold
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return hold
}

// refusedStep is a refusal a pass can meet between its start and the recovery
// of a blocked task. refuse starts or ends it.
type refusedStep struct {
	cause  domain.RunHoldReason
	refuse func(p *productionPublicationHarness, refused bool)
}

var (
	missingBase         = refusedFetch(domain.HoldExternalConflict, publish.ErrRemoteMissingBase)
	trustProfileDrift   = refusedFetch(domain.HoldTrustBlocked, publish.ErrTrustProfileDrift)
	instructionsRefused = refusedStep{
		cause: domain.HoldTrustBlocked,
		refuse: func(p *productionPublicationHarness, refused bool) {
			p.transport.MaterializeBaseErr = nil
			if refused {
				p.transport.MaterializeBaseErr = publish.ErrMaterializationRefused
			}
		},
	}
)

func refusedFetch(cause domain.RunHoldReason, refusal error) refusedStep {
	return refusedStep{cause: cause, refuse: func(p *productionPublicationHarness, refused bool) {
		p.transport.FailFetch(nil)
		if refused {
			p.transport.FailFetch(refusal)
		}
	}}
}

func stopAfterBlocked(lost error) productionCrashSeams {
	return productionCrashSeams{afterBlocked: func() error { return lost }}
}

func stopAfterTerminal(lost error) productionCrashSeams {
	return productionCrashSeams{transitionHook: func(
		transition engine.DurableTransition, side engine.DurableTransitionSide,
	) error {
		if transition == engine.DurableTransitionTerminalCompletion && side == engine.DurableTransitionAfter {
			return lost
		}
		return nil
	}}
}

// TestHoldOverADecidedBlockWaits: the daemon dies after a block's card opens
// and before its task finishes, the owner answers with a rerun, and the
// restarted lane can't reach the recovery because an earlier step is refused.
// The task waits under its run's hold, with no lane error, and finishes once
// the step is allowed again (#3867).
func TestHoldOverADecidedBlockWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		seams func(error) productionCrashSeams
		step  refusedStep
	}{
		{"missing base", stopAfterBlocked, missingBase},
		{"trust profile drift", stopAfterBlocked, trustProfileDrift},
		{"instruction materialization", stopAfterBlocked, instructionsRefused},
		{"terminal already recorded", stopAfterTerminal, missingBase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			p.startAndRecordExport(t)
			p.room.fail = true
			lost := errors.New("stop before the blocked task finishes")
			p.workflow = p.newEngine(t, tc.seams(lost), true)
			if _, err := p.reconcileLanes(); !errors.Is(err, lost) {
				t.Fatalf("interrupted pass: %v, want the seam's error", err)
			}
			blockedID := domain.ProductionBlockedItemID(p.runID)
			blocked, err := p.attention.GetAttentionItem(p.ctx, blockedID)
			if err != nil {
				t.Fatal(err)
			}
			repairPublicationTrustProfile(t, p)
			const commandID = "rerun-over-refusal"
			submitPublicationRerun(t, p, blocked, commandID)
			p.room.fail = false
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			tc.step.refuse(p, true)
			assertDecidedBlockWaits(t, p, blockedID, tc.step.cause,
				"production-publication/"+string(p.runID),
				signet.PublicationReevaluationKey(p.runID, commandID))
			if _, err := p.attention.GetRun(p.ctx, p.runID); err != nil {
				t.Fatalf("waiting run doesn't read: %v", err)
			}
			if _, err := p.attention.ListRuns(p.ctx); err != nil {
				t.Fatalf("runs don't list beside a waiting run: %v", err)
			}
			// Other work starts in the same passes that keep this task waiting.
			unrelated := p.submitUnrelatedRun(t, "run-unrelated-to-waiting-block")
			p.driver.Script(unrelated, fake.StageScript{PendingInspects: 100, Outcome: fake.OutcomeComplete})
			p.now = p.now.Add(time.Minute)
			if result, err := p.reconcileLanes(); err != nil || result.InvocationsStarted != 1 {
				t.Fatalf("unrelated run beside a waiting block = %#v, %v, want it started", result, err)
			}

			assertWaitingBlockFinishes(t, p, tc.step)
			publishThroughRerun(t, p)
		})
	}
}

// TestHoldOverADecidedRerunBlockWaits: a rerun's own block waits the same way.
// Its milestone and its run's terminal were recorded before the hold, so
// neither clears it.
func TestHoldOverADecidedRerunBlockWaits(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.room.fail = true
	p.startAndRecordExport(t)
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("initial block = %#v, %v", result, err)
	}
	original, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
	if err != nil {
		t.Fatal(err)
	}
	repairPublicationTrustProfile(t, p)
	const first, second = "rerun-first-refused", "rerun-second-refused"
	submitPublicationRerun(t, p, original, first)
	lost := errors.New("stop before the rerun finishes")
	p.workflow = p.newEngine(t, stopAfterBlocked(lost), true)
	if _, err := p.reconcileLanes(); !errors.Is(err, lost) {
		t.Fatalf("interrupted rerun: %v, want the seam's error", err)
	}
	blockedID := signet.ReevaluatedBlockedItemID(p.runID, first)
	blocked, err := p.attention.GetAttentionItem(p.ctx, blockedID)
	if err != nil {
		t.Fatal(err)
	}
	reviseTrustProfile(t, p, p.now.Add(2*time.Hour), func(input *domain.AutomationTrustProfileInput) {
		input.AllowEnvironmentSecrets = !input.AllowEnvironmentSecrets
	})
	submitPublicationRerun(t, p, blocked, second)
	p.room.fail = false
	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	missingBase.refuse(p, true)
	assertDecidedBlockWaits(t, p, blockedID, missingBase.cause,
		signet.PublicationReevaluationKey(p.runID, first),
		signet.PublicationReevaluationKey(p.runID, second))
	assertWaitingBlockFinishes(t, p, missingBase)
	publishThroughRerun(t, p)
}

// TestAnswerDuringAHoldsCardWriteWaits: a hold meets its run's open definitive
// block, and the owner answers it after the hold reads the card and before it
// writes the card's next version. The pass waits on the answered card as if
// the answer had come before the read (#3888).
func TestAnswerDuringAHoldsCardWriteWaits(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	p.room.fail = true
	lost := errors.New("stop before the blocked task finishes")
	p.workflow = p.newEngine(t, stopAfterBlocked(lost), true)
	if _, err := p.reconcileLanes(); !errors.Is(err, lost) {
		t.Fatalf("interrupted pass: %v, want the seam's error", err)
	}
	blockedID := domain.ProductionBlockedItemID(p.runID)
	blocked, err := p.attention.GetAttentionItem(p.ctx, blockedID)
	if err != nil {
		t.Fatal(err)
	}
	p.room.fail = false
	p.restartDurableState(t)
	opened, release := make(chan struct{}), make(chan struct{})
	var openOnce, releaseOnce sync.Once
	p.workflow = p.newEngine(t, productionCrashSeams{beforeHeldCardWrite: func() error {
		openOnce.Do(func() { close(opened) })
		<-release
		return nil
	}}, true)
	missingBase.refuse(p, true)
	type passResult struct {
		result engine.ReconcileResult
		err    error
	}
	finished := make(chan passResult, 1)
	var pass sync.WaitGroup
	pass.Go(func() {
		result, err := p.reconcileLanes()
		finished <- passResult{result, err}
	})
	// A failed assertion must not leave the pass holding the store.
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		pass.Wait()
	})
	select {
	case <-opened:
	case pass := <-finished:
		t.Fatalf("pass ended before the hold's card write: %#v, %v", pass.result, pass.err)
	}

	repairPublicationTrustProfile(t, p)
	const commandID = "rerun-during-hold-write"
	submitPublicationRerun(t, p, blocked, commandID)
	answered, err := p.attention.GetAttentionItem(p.ctx, blockedID)
	if err != nil || answered.Item.Status != domain.StatusResolved ||
		answered.Item.ItemVersion <= blocked.Item.ItemVersion {
		t.Fatalf("answered block = %#v, %v, want it resolved at a later version", answered, err)
	}
	releaseOnce.Do(func() { close(release) })
	if pass := <-finished; pass.err != nil || pass.result != (engine.ReconcileResult{}) {
		t.Fatalf("pass over an answered card = %#v, %v, want no work and no error", pass.result, pass.err)
	}
	if card, err := p.attention.GetAttentionItem(p.ctx, blockedID); err != nil ||
		!reflect.DeepEqual(card.Item, answered.Item) {
		t.Fatalf("waiting changed the answered block to %#v, %v", card, err)
	}
	assertRowPending(t, p, "production-publication/"+string(p.runID))
	assertRowPending(t, p, signet.PublicationReevaluationKey(p.runID, commandID))
	if hold := runHold(t, p); hold == nil || hold.Reason != missingBase.cause {
		t.Fatalf("waiting run's hold = %#v, want %s", hold, missingBase.cause)
	}

	// The next pass is inside the retry window the wait set.
	assertWaitingBlockFinishes(t, p, missingBase)
	publishThroughRerun(t, p)
}

// assertDecidedBlockWaits runs two due passes over a refused step and checks
// that both leave the decided card and the rows alone, keep the run's cause,
// and return no error.
func assertDecidedBlockWaits(
	t *testing.T, p *productionPublicationHarness, blockedID domain.ItemID,
	cause domain.RunHoldReason, rows ...string,
) {
	t.Helper()
	decided, err := p.attention.GetAttentionItem(p.ctx, blockedID)
	if err != nil || decided.Item.Status != domain.StatusResolved {
		t.Fatalf("decided block = %#v, %v", decided, err)
	}
	for range 2 {
		p.now = p.now.Add(time.Minute)
		waited, err := p.reconcileLanes()
		if err != nil || waited != (engine.ReconcileResult{}) {
			t.Fatalf("pass over a refused step = %#v, %v, want no work and no error", waited, err)
		}
		if card, err := p.attention.GetAttentionItem(p.ctx, blockedID); err != nil ||
			card.Item.Status != domain.StatusResolved || card.Item.ItemVersion != decided.Item.ItemVersion {
			t.Fatalf("waiting changed the decided block to %#v, %v", card, err)
		}
		for _, row := range rows {
			assertRowPending(t, p, row)
		}
		if hold := runHold(t, p); hold == nil || hold.Reason != cause {
			t.Fatalf("waiting run's hold = %#v, want %s", hold, cause)
		}
	}
}

// assertWaitingBlockFinishes ends the refusal and checks that the next due
// pass finishes the blocked task and leaves its run without a hold.
func assertWaitingBlockFinishes(t *testing.T, p *productionPublicationHarness, step refusedStep) {
	t.Helper()
	step.refuse(p, false)
	if early, err := p.reconcileLanes(); err != nil || early.PublicationTasksCompleted != 0 {
		t.Fatalf("pass inside the retry window = %#v, %v, want the task left waiting", early, err)
	}
	p.now = p.now.Add(time.Minute)
	recovered, err := p.reconcileLanes()
	if err != nil || recovered.PublicationTasksCompleted != 1 || recovered.BlockedItemsCreated != 1 {
		t.Fatalf("pass after the refusal cleared = %#v, %v, want the blocked task finished", recovered, err)
	}
	if hold := runHold(t, p); hold != nil {
		t.Fatalf("finished task left its run's hold %#v", hold)
	}
}
