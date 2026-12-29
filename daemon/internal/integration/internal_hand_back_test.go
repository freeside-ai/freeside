package integration_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func seedInternalHandBack(t *testing.T, p *productionPublicationHarness, first domain.AttentionItem, head string, judgment bool) domain.AutomationProof {
	var clear domain.AutomationProof
	t.Helper()
	ctx := p.ctx
	now := time.Now().UTC().Truncate(time.Second)
	digest := func(v any) domain.Digest {
		id, err := domain.AutomationDigest(v)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	must(p.store.Write(ctx, func(tx *store.WriteTx) error {
		decl, err := tx.GetWorkUnitDeclarationByRun(ctx, p.runID)
		must(err)
		b, err := tx.EffectiveWorkUnitPRBinding(ctx, decl.ID)
		must(err)
		scope := domain.AutomationScope{Project: first.ProjectID, RepositoryID: b.RepositoryID, Role: domain.LandApprovedPRs}
		holder := domain.AutomationHolder{Scope: scope, Generation: 1, Operator: "owner", Installation: "local", BotID: 5, AppID: 6, AppInstallationID: 7, OwnerID: 8}
		must(tx.SetAutomationControl(ctx, domain.AutomationControl{Designation: holder, Consent: holder, Enabled: true, Revision: 1}))
		d := digest("policy")
		bounds := domain.AutomationBounds{Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d, Constructor: 1, Lineage: d, Capabilities: d}
		pin := domain.AutomationSnapshot{Holder: holder, Revision: 1, Build: d, Lineage: d, Evaluator: d, Facts: d, Capabilities: d}
		grants := map[domain.AutomationAction]domain.AutomationGrantID{}
		for _, action := range []domain.AutomationAction{domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework, domain.UpdatePRRef, domain.ClearRework} {
			g := domain.AutomationGrant{Action: action, Holder: holder, Bounds: bounds, ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour), Uses: 2, Concurrency: 1, Attempts: 2, Backoff: time.Minute}
			must(tx.RecordAutomationGrant(ctx, g))
			id, err := g.ID()
			must(err)
			pin.Grants = append(pin.Grants, id)
			grants[action] = id
		}
		must(tx.AcceptAutomationSnapshot(ctx, pin))
		progress := domain.AutomationProgress{Scope: scope, Revision: 1, Cutoff: 1, Through: 1}
		must(tx.AdvanceAutomationProgress(ctx, progress))
		event := domain.AutomationEvent{Scope: scope, PR: b.PRNumber, ID: "approval", Kind: domain.ApprovalObserved, At: now.Add(-time.Minute), Position: now.Unix() - 60, Approval: &domain.AutomationLabelEvent{ActorID: 9, Head: b.HeadSHA}}
		progress.Through = now.Unix()
		progress.Revision++
		must(tx.ObserveAutomation(ctx, event, &progress))
		o := domain.AutomationOccurrence{Event: event, Snapshot: digest(pin), Landing: &domain.LandingArtifact{Binding: &b, HeadRef: "refs/heads/" + p.forge.PullRequests()[0].HeadRef, BaseRef: "refs/heads/" + strings.TrimPrefix(b.BaseRef, "refs/heads/"), DeclaredScope: decl.DeclaredPaths, Permission: "write", Proof: d}}
		id, err := tx.BeginAutomation(ctx, o)
		must(err)
		send := func(e domain.AutomationEffect, evidence domain.Digest) {
			key, err := e.Key()
			must(err)
			proof := domain.AutomationProof{ControlRevision: 1, Designation: holder, Consent: holder, Machine: holder, Bounds: bounds, AdmittedSnapshot: o.Snapshot, InstalledBuild: d, AuthorizedEffect: digest(e), Grant: grants[e.Action], Now: now, Epoch: 1, Fence: 1, Supported: true}
			clear = proof
			clear.Grant = grants[domain.ClearRework]
			i, err := tx.StartAutomationAttempt(ctx, key, 0, proof)
			must(err)
			if _, err = tx.StartAutomationAttempt(ctx, key, 0, proof); err == nil {
				t.Fatal("duplicate dispatch")
			}
			receipt := domain.AutomationReceipt{Attempt: digest(i), Payload: i.Payload, Observed: now}
			if evidence == "" {
				receipt.Absence = &d
			} else {
				receipt.Landing = &domain.LandingReceipt{ResultHead: head, Evidence: evidence}
			}
			if e.Update != nil {
				slot, found, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
				if err != nil || !found || slot.Push != receipt.Attempt || slot.Confirmation != "" {
					t.Fatalf("unfenced push: %+v %v", slot, err)
				}
			}
			_, err = tx.ReconcileAutomation(ctx, receipt)
			must(err)
		}
		tr := domain.LandingTransition{Occurrence: id, Sequence: 1, ActorID: holder.BotID, Predecessor: b.HeadSHA, Head: head, Tip: p.baseSHA, TreeChanges: d, Verification: d, Review: d}
		if b.HeadSHA != head {
			e := domain.AutomationEffect{Action: domain.UpdatePRRef, Occurrence: id, Head: b.HeadSHA, Update: &domain.AutomationRefUpdate{Ref: o.Landing.HeadRef, NewHead: head}}
			must(tx.RecordAutomationEffect(ctx, e))
			send(e, d)
			must(tx.AppendLandingTransition(ctx, tr))
			tr.Sequence++
			tr.Predecessor = head
			e.Head, e.Update.NewHead = head, p.baseSHA
			must(tx.RecordAutomationEffect(ctx, e))
			send(e, "")
		}
		decision := domain.LandingHandBack{Occurrence: id, Head: head, Reason: "Restore the missing handle check", Evidence: d, RequiresDecision: judgment}
		must(tx.DecideHandBack(ctx, decision, tr))
		must(tx.CheckRepairBinding(ctx, o, digest(decision)))
		holds, err := tx.AutomationHolds(ctx, scope)
		must(err)
		if len(holds) != 0 {
			t.Fatal("matching binding held")
		}
		_, err = tx.AppendPullMergeFact(ctx, domain.PullMergeFact{Repo: b.Repo, RepositoryID: b.RepositoryID, PRNumber: b.PRNumber, State: domain.PullRequestOpen, BaseRef: b.BaseRef, HeadSHA: head, ObservedAt: p.now})
		must(err)
		swap := domain.LandingSwap{Decision: digest(decision), Approval: event.ID, Withdrawal: "withdraw", Rework: "rework", Writer: holder.BotID, Removed: now, Added: now}
		for _, a := range []domain.AutomationAction{domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework} {
			if err = tx.ConfirmHandBack(ctx, swap); err == nil {
				t.Fatal("partial report admitted")
			}
			e := domain.AutomationEffect{Occurrence: id, Head: head, Action: a}
			if a == domain.ReportHandBack {
				e.Report = &swap.Decision
			}
			send(e, digest(swap))
		}
		wrong := swap
		wrong.Writer++
		if tx.ConfirmHandBack(ctx, wrong) == nil {
			t.Fatal("wrong writer")
		}
		return tx.ConfirmHandBack(ctx, swap)
	}))
	return clear
}

func checkReturnedHead(t *testing.T, p *productionPublicationHarness, first domain.AttentionItem) {
	t.Helper()
	ctx := p.ctx
	if err := p.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		b, err := tx.GetReadyItemPRBinding(ctx, first.ID)
		if err != nil {
			return err
		}
		slot, _, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
		if err != nil {
			return err
		}
		o, err := tx.AutomationOccurrence(ctx, slot.Occurrence)
		if err != nil {
			return err
		}
		for _, change := range [][2]string{{"", b.HeadSHA}, {b.HeadSHA, p.baseSHA}, {p.baseSHA, ""}} {
			if change[1] != "" {
				if err := tx.PrepareRepairRelease(ctx, b.RepositoryID, b.PRNumber, change[0], change[1], 1); err != nil {
					return err
				}
			}
			if err := tx.RecordRepairRelease(ctx, b.RepositoryID, b.PRNumber, change[0], change[1], 1); err != nil {
				return err
			}
		}
		holds, err := tx.AutomationHolds(ctx, o.Event.Scope)
		if err != nil || len(holds) != 1 || holds[0].Hold.Action != domain.MergePR || holds[0].Hold.Evidence != slot.Decision {
			t.Fatalf("missing binding hold: %+v %v", holds, err)
		}
		progress, err := tx.AutomationProgress(ctx, o.Event.Scope)
		if err != nil {
			return err
		}
		progress.Through += 2
		progress.Revision++
		o.Event.ID, o.Event.Position, o.Event.At = "returned", progress.Through, time.Unix(progress.Through, 0).UTC()
		o.Event.Approval.Head, o.Landing.Binding.HeadSHA = p.baseSHA, p.baseSHA
		if err := tx.ObserveAutomation(ctx, o.Event, &progress); err != nil {
			return err
		}
		if err := tx.CheckRepairReturn(ctx, o.Event, slot.Decision, 1, o.Event.At.Add(-time.Second)); err != nil {
			return err
		}
		if _, err := tx.BeginAutomation(ctx, o); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatalf("fresh approval overrode the task binding: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInternalHandBackCycle(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"fix", "judgment", "failed checks", "no change", "tip conflict", "tip dispute", "review retry", "quiet rebase"} {
		judgment := outcome == "judgment"
		p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
		var first domain.AttentionItem
		var head string
		if outcome == "quiet rebase" {
			var tree string
			first, head, tree = p.startRebaseReentry(t)
			p.transport.ScriptRebaseProof(publish.RebaseProof{Proven: true, TreeSHA: tree})
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			p.assertQuietEnd(t)
		} else {
			first = p.publishReady(t)
			head = first.PRHeadSHA
		}
		if outcome == "fix" {
			head = p.pushToPullRequest(t, "REWORK.md", "rebase\n")
		}
		clear := seedInternalHandBack(t, p, first, head, judgment)
		pending := errors.New("roll back pending removal")
		err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
			b, err := tx.GetReadyItemPRBinding(p.ctx, first.ID)
			if err != nil {
				return err
			}
			if _, _, err = tx.EnqueueOutbox(p.ctx, "hand-back-label-removal/"+string(first.ID), "publish.hand_back_label_removal", []byte("{}")); err != nil {
				return err
			}
			if tx.ParkRepair(p.ctx, b.RepositoryID, b.PRNumber) == nil {
				t.Fatal("released with a pending removal")
			}
			return pending
		})
		if !errors.Is(err, pending) {
			t.Fatal(err)
		}
		p.restartDurableState(t)
		p.workflow = p.newEngine(t, productionCrashSeams{}, true)
		if outcome == "failed checks" {
			maintainer := externalMaintainer()
			p.listExternalReviewers(t, maintainer)
			comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "A separate concern")
			if !started {
				t.Fatal("no internal cycle")
			}
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				chain, err := tx.PublicationSuccessorChain(p.ctx, p.runID)
				if err != nil {
					return err
				}
				findings, err := tx.ListExternalFindings(p.ctx, p.runID)
				if len(chain) != 1 || !chain[0].InternalHandBack() || len(findings) != 1 || findings[0].ID != comment.ID {
					t.Fatal("lost the internal route or the separate external comment")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			p.room.fail = true
			result, err := p.reconcileLanes()
			if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
				t.Fatalf("failed verification: %+v %v", result, err)
			}
			continue
		}
		for _, want := range []bool{true, false} {
			if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
				_, started, err := engine.StartHandBackReentry(p.ctx, tx, p.runID, head, p.baseSHA, "", "", p.reentryGate)
				if err == nil && started != want {
					t.Fatalf("started=%v want %v", started, want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		p.scriptCleanReview(2, p.baseSHA, head)
		if outcome == "review retry" {
			p.reviewSource = &faultReviewSource{
				ReviewSource: p.reviewer, failPollAt: 1,
				failPollWith: errors.Join(exec.ErrNoResult, &exec.ReviewSourceFailure{
					Class: domain.ReviewFailureTransient, Err: errors.New("review interrupted"),
				}),
			}
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			p.now = p.now.Add(time.Minute)
			p.scriptCleanReview(3, p.baseSHA, head)
			result, err := p.reconcileLanes()
			if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
				t.Fatalf("review retry: %+v %v", result, err)
			}
			continue
		}
		result, err := p.reconcileLanes()
		if err != nil || result.ReadyItemsCreated != 0 || (result.BlockedItemsCreated == 1) != judgment {
			t.Fatalf("judgment %v: %+v %v", judgment, result, err)
		}
		park := func() {
			if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
				b, err := tx.GetReadyItemPRBinding(p.ctx, first.ID)
				if err != nil {
					return err
				}
				return tx.ParkRepair(p.ctx, b.RepositoryID, b.PRNumber)
			}); err != nil {
				t.Fatal(err)
			}
		}
		if judgment {
			park()
			checkReturnedHead(t, p, first)
			continue
		}
		if outcome == "no change" {
			p.remediateExternalCycleWith(t, 2, "production change\n", externalRemediationOptions{blocked: true})
			continue
		}
		const changed = "production change\nrestored the handle check\n"
		var fixed engine.ProductionReplay
		var input remediationInputForTest
		if outcome == "tip conflict" || outcome == "tip dispute" {
			_, input = p.exportExternalRepair(t, 2, changed, externalRemediationOptions{})
			p.advanceBaseBeforePublication(t, "README.md", "conflicting upstream change\n")
			r := p.startHandoffConflictRemediation(t, 3)
			if outcome == "tip dispute" {
				p.finishHandoffConflictRemediation(t, r, "conflicting upstream change\n")
				for range 3 {
					if _, err := p.reconcileLanes(); err != nil {
						t.Fatal(err)
					}
				}
				park()
				continue
			}
			p.finishHandoffConflictRemediation(t, r, "conflicting upstream change\n"+changed)
			p.reconcileUntilReady(t, 6)
			fixed = p.replay
		} else {
			fixed, input = p.remediateExternalCycle(t, 2, changed)
		}
		if !strings.Contains(input.Instruction, "hand_back") || len(input.ExternalFindings) != 0 || len(input.Findings) != 0 || fixed.HeadSHA == head || p.currentReadyItem(t).PRHeadSHA != fixed.HeadSHA {
			t.Fatal("repair did not earn readiness")
		}
		if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
			ready, due, err := tx.HandBackReadyBinding(p.ctx, p.runID)
			if err != nil || !due {
				t.Fatalf("label removal due %v %v", due, err)
			}
			slot, err := tx.BeginLabelRemoval(p.ctx, ready, "hand-back-label-removal/"+string(ready.ItemID))
			if err != nil {
				return err
			}
			if tx.ParkRepair(p.ctx, ready.RepositoryID, ready.PRNumber) == nil {
				t.Fatal("transferred in-flight removal")
			}
			if err := tx.PrepareReworkRemoval(p.ctx, ready, slot); err != nil {
				return err
			}
			scope := clear.Designation.Scope
			approval := domain.AutomationEvent{Scope: scope, PR: ready.PRNumber, ID: "temporary", Position: clear.Now.Unix() + 1, At: clear.Now.Add(time.Second), Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{ActorID: 9, Head: ready.HeadSHA}}
			if err := tx.ObserveAutomation(p.ctx, approval, nil); err != nil {
				return err
			}
			withdraw := domain.AutomationEvent{Scope: scope, PR: ready.PRNumber, ID: "withdrawn", Position: approval.Position + 1, At: approval.At.Add(time.Second), Kind: domain.WithdrawalObserved, Withdrawal: approval.Approval}
			if err := tx.ObserveAutomation(p.ctx, withdraw, nil); err != nil {
				return err
			}
			e := domain.AutomationEffect{Occurrence: slot.Occurrence, Head: ready.HeadSHA, Action: domain.ClearRework}
			key, err := e.Key()
			if err != nil {
				return err
			}
			work, err := tx.UnfinishedAutomation(p.ctx, slot.Occurrence)
			if err != nil || len(work) != 1 || work[0].Effect.Action != domain.ClearRework {
				t.Fatalf("expected only rework removal after hand-back: %+v %v", work, err)
			}
			if outcome == "tip conflict" {
				return nil
			}
			clear.Now = withdraw.At.Add(time.Second)
			clear.AuthorizedEffect, err = domain.AutomationDigest(e)
			if err != nil {
				return err
			}
			i, err := tx.StartAutomationAttempt(p.ctx, key, 0, clear)
			if err != nil {
				return err
			}
			attempt, err := domain.AutomationDigest(i)
			if err != nil {
				return err
			}
			_, err = tx.ReconcileAutomation(p.ctx, domain.AutomationReceipt{Attempt: attempt, Payload: i.Payload, Observed: clear.Now, Absence: &attempt})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.attention.GetRunTimeline(p.ctx, p.runID); err != nil {
			t.Fatal(err)
		}
		item := p.currentReadyItem(t)
		item.ItemVersion++
		item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, p.now, "The ready item was superseded.", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
			if err := tx.PutAttentionItem(p.ctx, item); err != nil {
				return err
			}
			slot, closed, err := tx.ClosedRepair(p.ctx, p.runID)
			if err != nil || !closed || slot.Removal == "" {
				t.Fatalf("closed repair not found: %v", err)
			}
			if err = tx.RetireObsoleteRemoval(p.ctx, p.runID, ""); err != nil {
				return err
			}
			work, err := tx.UnfinishedAutomation(p.ctx, slot.Occurrence)
			if err != nil || len(work) != 0 {
				t.Fatalf("retired repair blocked transfer: %+v %v", work, err)
			}
			b, err := tx.GetReadyItemPRBinding(p.ctx, item.ID)
			if err != nil {
				return err
			}
			_, held, err := tx.RepairSlot(p.ctx, b.RepositoryID, b.PRNumber)
			if held {
				t.Fatal("closed ready item kept its repair slot")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}
