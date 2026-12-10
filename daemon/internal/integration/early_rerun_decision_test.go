package integration_test

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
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

func assertRowPending(t *testing.T, p *productionPublicationHarness, key string) {
	t.Helper()
	if entry := outboxRow(t, p, key); entry.Status != "pending" {
		t.Fatalf("row %s is %s, want pending", key, entry.Status)
	}
}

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

var earlyRerunBlocks = []struct {
	name  string
	stale bool
}{
	{name: "verification"},
	{name: "unreadable admitted profile", stale: true},
}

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

type unfinishedRerun struct {
	p         *productionPublicationHarness
	card      signet.AttentionItemSnapshot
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

func rerunOverNewProfile(
	t *testing.T, p *productionPublicationHarness, card signet.AttentionItemSnapshot, commandID string,
) {
	t.Helper()
	reviseTrustProfile(t, p, p.now.Add(2*time.Hour), func(input *domain.AutomationTrustProfileInput) {
		input.AllowEnvironmentSecrets = !input.AllowEnvironmentSecrets
	})
	submitPublicationRerun(t, p, card, commandID)
}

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
					Scope: domain.DeviceScopeOperator,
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

func stopBlockedTask(
	t *testing.T, seams func(error) productionCrashSeams,
) (*productionPublicationHarness, signet.AttentionItemSnapshot) {
	t.Helper()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	p.room.fail = true
	lost := errors.New("stop before the blocked task finishes")
	p.workflow = p.newEngine(t, seams(lost), true)
	if _, err := p.reconcileLanes(); !errors.Is(err, lost) {
		t.Fatalf("interrupted pass: %v, want the seam's error", err)
	}
	blocked, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
	if err != nil {
		t.Fatal(err)
	}
	return p, blocked
}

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
			p, blocked := stopBlockedTask(t, tc.seams)
			blockedID := blocked.Item.ID
			repairPublicationTrustProfile(t, p)
			const commandID = "rerun-over-refusal"
			submitPublicationRerun(t, p, blocked, commandID)
			p.room.fail = false
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			tc.step.refuse(p, true)
			assertBlockWaits(t, p, blockedID, domain.StatusResolved, tc.step.cause,
				"production-publication/"+string(p.runID),
				signet.PublicationReevaluationKey(p.runID, commandID))
			if _, err := p.attention.GetRun(p.ctx, p.runID); err != nil {
				t.Fatalf("waiting run doesn't read: %v", err)
			}
			if _, err := p.attention.ListRuns(p.ctx); err != nil {
				t.Fatalf("runs don't list beside a waiting run: %v", err)
			}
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

func TestHoldOverAnOpenBlockWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		seams func(error) productionCrashSeams
	}{
		{"milestone recorded", stopAfterBlocked},
		{"terminal recorded", stopAfterTerminal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, blocked := stopBlockedTask(t, tc.seams)
			before, err := p.attention.GetRun(p.ctx, p.runID)
			if err != nil {
				t.Fatal(err)
			}
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			missingBase.refuse(p, true)
			assertBlockWaits(t, p, blocked.Item.ID, domain.StatusOpen, missingBase.cause,
				"production-publication/"+string(p.runID))
			assertRunReadable(t, p, before.Run.Outcome, before.Run.Lifecycle)

			assertWaitingBlockFinishes(t, p, missingBase)
		})
	}
}

func TestUnreadableProfileOverAWaitingBlockHolds(t *testing.T) {
	t.Parallel()
	for _, decided := range []bool{false, true} {
		t.Run(fmt.Sprintf("decided %t", decided), func(t *testing.T) {
			t.Parallel()
			p, blocked := stopBlockedTask(t, stopAfterTerminal)
			status := domain.StatusOpen
			if decided {
				status = domain.StatusResolved
				repairPublicationTrustProfile(t, p)
				submitPublicationRerun(t, p, blocked, "rerun-before-unreadable-profile")
			}
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			missingBase.refuse(p, true)
			row := "production-publication/" + string(p.runID)
			assertBlockWaits(t, p, blocked.Item.ID, status, missingBase.cause, row)
			missingBase.refuse(p, false)
			staleAdmittedTrustProfile(t, p)
			assertBlockWaits(t, p, blocked.Item.ID, status, domain.HoldTrustBlocked, row)
			if _, err := p.attention.GetRun(p.ctx, p.runID); err != nil {
				t.Fatalf("waiting run doesn't read: %v", err)
			}
			if refs, prs := p.forge.Counts(); refs != 0 || prs != 0 {
				t.Fatalf("unreadable profile reached the forge: %d refs, %d PRs", refs, prs)
			}
		})
	}
}

func TestUnreadableProfileEndsAHeldTask(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	missingBase.refuse(p, true)
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("pass over a refused step = %#v, %v, want a hold", result, err)
	}
	staleAdmittedTrustProfile(t, p)
	p.now = p.now.Add(time.Minute)
	if result, err := p.reconcileLanes(); err != nil || result.PublicationTasksCompleted != 1 {
		t.Fatalf("pass under an unreadable profile = %#v, %v, want the task ended", result, err)
	}
	card, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
	if err != nil || card.Item.Reason != domain.PublicationBlockTrust || signet.PublicationHoldDecision(card.Item) {
		t.Fatalf("ended task's card = %#v, %v, want the trust block", card.Item, err)
	}
}

func TestWaitingBlockClearsOnlyItsOwnHold(t *testing.T) {
	t.Parallel()
	other := domain.InvocationID("inv-other-unfinished-work")
	for _, tc := range []struct {
		name       string
		invocation func(*productionPublicationHarness) *domain.InvocationID
		cleared    bool
	}{
		{"publication", func(p *productionPublicationHarness) *domain.InvocationID {
			id := domain.ProductionPublicationInvocationID(p.runID)
			return &id
		}, true},
		{"verification", func(p *productionPublicationHarness) *domain.InvocationID {
			id := domain.InvocationID("verify-production-" + string(p.runID))
			return &id
		}, true},
		{"other work", func(*productionPublicationHarness) *domain.InvocationID { return &other }, false},
		{"no invocation", func(*productionPublicationHarness) *domain.InvocationID { return nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, blocked := stopBlockedTask(t, stopAfterTerminal)
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			missingBase.refuse(p, true)
			assertBlockWaits(t, p, blocked.Item.ID, domain.StatusOpen, missingBase.cause,
				"production-publication/"+string(p.runID))
			if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
				return tx.RecordRunHold(p.ctx, domain.RunHoldObservation{
					RunID: p.runID, InvocationID: tc.invocation(p), Reason: domain.HoldInputUnavailable,
					FirstObservedAt: p.now, LastObservedAt: p.now,
				})
			}); err != nil {
				t.Fatal(err)
			}
			finishWaitingBlock(t, p, missingBase)
			if hold := runHold(t, p); (hold == nil) != tc.cleared {
				t.Fatalf("finished task left hold %#v, want it cleared: %v", hold, tc.cleared)
			}
		})
	}
}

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
	assertBlockWaits(t, p, blockedID, domain.StatusResolved, missingBase.cause,
		signet.PublicationReevaluationKey(p.runID, first),
		signet.PublicationReevaluationKey(p.runID, second))
	assertWaitingBlockFinishes(t, p, missingBase)
	publishThroughRerun(t, p)
}

func assertBlockWaits(
	t *testing.T, p *productionPublicationHarness, blockedID domain.ItemID,
	status domain.ItemStatus, cause domain.RunHoldReason, rows ...string,
) {
	t.Helper()
	block, err := p.attention.GetAttentionItem(p.ctx, blockedID)
	if err != nil || block.Item.Status != status {
		t.Fatalf("block = %#v, %v, want it %s", block, err, status)
	}
	for range 2 {
		p.now = p.now.Add(time.Minute)
		waited, err := p.reconcileLanes()
		if err != nil || waited != (engine.ReconcileResult{}) {
			t.Fatalf("pass over a refused step = %#v, %v, want no work and no error", waited, err)
		}
		card, err := p.attention.GetAttentionItem(p.ctx, blockedID)
		if err != nil || card.Item.Status != status || card.Item.ItemVersion != block.Item.ItemVersion ||
			card.Item.Reason != block.Item.Reason ||
			!slices.Equal(card.Item.RequestedDecision, block.Item.RequestedDecision) {
			t.Fatalf("waiting changed the block to %#v, %v", card, err)
		}
		for _, row := range rows {
			assertRowPending(t, p, row)
		}
		if hold := runHold(t, p); hold == nil || hold.Reason != cause {
			t.Fatalf("waiting run's hold = %#v, want %s", hold, cause)
		}
	}
}

func finishWaitingBlock(t *testing.T, p *productionPublicationHarness, step refusedStep) {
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
}

func assertWaitingBlockFinishes(t *testing.T, p *productionPublicationHarness, step refusedStep) {
	t.Helper()
	finishWaitingBlock(t, p, step)
	if hold := runHold(t, p); hold != nil {
		t.Fatalf("finished task left its run's hold %#v", hold)
	}
}
