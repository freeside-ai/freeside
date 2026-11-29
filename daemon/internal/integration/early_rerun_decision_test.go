package integration_test

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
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

// TestRerunOfAnUnfinishedRerunWaits: a rerun that blocks again opens a card of
// its own before it finishes. A rerun decided on that card waits for it, even
// though the publication task that started the chain finished long ago, and
// even when the earlier rerun fails once more first.
func TestRerunOfAnUnfinishedRerunWaits(t *testing.T) {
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
	const first, second = "rerun-first", "rerun-second"
	submitPublicationRerun(t, p, original, first)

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
	firstKey := signet.PublicationReevaluationKey(p.runID, first)
	secondKey := signet.PublicationReevaluationKey(p.runID, second)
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

	rerun, err := p.attention.GetAttentionItem(p.ctx, signet.ReevaluatedBlockedItemID(p.runID, first))
	if err != nil {
		t.Fatal(err)
	}
	reviseTrustProfile(t, p, p.now.Add(2*time.Hour), func(input *domain.AutomationTrustProfileInput) {
		input.AllowEnvironmentSecrets = !input.AllowEnvironmentSecrets
	})
	submitPublicationRerun(t, p, rerun, second)
	p.room.fail = false
	verified := p.room.runs
	failFirst(2)
	assertRowPending(t, p, secondKey)
	if refs, prs := p.forge.Counts(); p.room.runs != verified || refs != 0 || prs != 0 {
		t.Fatalf("second rerun started over the unfinished first: %d verifications, %d refs, %d PRs",
			p.room.runs-verified, refs, prs)
	}

	result, err := p.reconcileLanes()
	if err != nil || result.PublicationTasksCompleted != 1 || result.BlockedItemsCreated != 1 {
		t.Fatalf("first rerun's recovery = %#v, %v", result, err)
	}
	assertRowPending(t, p, secondKey)
	publishThroughRerun(t, p)
}
