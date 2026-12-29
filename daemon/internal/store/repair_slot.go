package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *InternalTx) CheckRepairBinding(ctx context.Context, o domain.AutomationOccurrence, decision domain.Digest) error {
	var local bool
	err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ready_item_pr_bindings WHERE repository_id=? AND pr_number=?)`, o.Event.Scope.RepositoryID, o.Event.PR).Scan(&local)
	if err != nil {
		return err
	}
	if !local && o.Landing.Binding == nil {
		return nil
	}
	if b := o.Landing.Binding; b != nil && local {
		decl, err := tx.GetWorkUnitDeclaration(ctx, b.UnitID)
		if err == nil && decl.ProjectID == o.Event.Scope.Project {
			item, err := tx.PublishedProductionReadyItemID(ctx, decl.RunID)
			if err == nil {
				ready, err := tx.GetReadyItemPRBinding(ctx, item)
				if err == nil && ready.RepositoryID == b.RepositoryID && ready.PRNumber == b.PRNumber && ready.Repo == b.Repo && ready.BaseRef == b.BaseRef && tx.checkHandBackHead(ctx, *b, ready.HeadSHA) == nil {
					return nil
				}
			}
		}
	}
	return tx.RaiseAutomationHold(ctx, domain.AutomationHold{Scope: o.Event.Scope, PR: o.Event.PR, Action: domain.ClearRework, Evidence: decision, NextStep: "Reconcile the missing or inconsistent published task and work-unit binding before repair."})
}

func (tx *InternalTx) RetireExternalReport(ctx context.Context, report RepairSlot, next domain.AutomationEvent) error {
	current, ok, err := tx.RepairSlot(ctx, next.Scope.RepositoryID, next.PR)
	if err != nil || !ok || current != report || current.Confirmation == "" || current.Parked || current.Consumed || current.Removal != "" || next.Approval == nil {
		return errors.Join(err, ErrStaleWrite)
	}
	o, err := tx.AutomationOccurrence(ctx, report.Occurrence)
	if err != nil || o.Landing.Binding != nil || next.Scope != o.Event.Scope || next.Position <= o.Event.Position {
		return errors.Join(err, ErrStaleWrite)
	}
	var local bool
	err = tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ready_item_pr_bindings WHERE repository_id=? AND pr_number=?)`, next.Scope.RepositoryID, next.PR).Scan(&local)
	if err != nil || local {
		return errors.Join(err, ErrStaleWrite)
	}
	c, err := tx.LandingConfirmation(ctx, current.Confirmation)
	if err != nil || !next.At.After(c.Swap.Added) || !next.At.After(c.Swap.Removed) {
		return errors.Join(err, ErrStaleWrite)
	}
	if err = tx.requireSettledRepair(ctx, current.Occurrence); err != nil {
		return err
	}
	if err = tx.requireCurrentApproval(ctx, next, true); err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE occurrence=?`, current.Occurrence)
	return err
}

func (tx *InternalTx) BeginLabelRemoval(ctx context.Context, b domain.ReadyItemPRBinding, key string) (RepairSlot, error) {
	if err := tx.checkPendingPublication(ctx, b.RepositoryID, b.PRNumber); err != nil {
		return RepairSlot{}, err
	}
	slot, _, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
	if err != nil || slot.Parked || slot.Removal != "" && slot.Removal != key || (slot.Occurrence != "" && !slot.Consumed) {
		return slot, errors.Join(err, ErrStaleWrite)
	}
	if _, err = tx.GetOutbox(ctx, key); !errors.Is(err, ErrNotFound) {
		return slot, errors.Join(err, ErrStaleWrite)
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO landing_repair_slots(repository,pr,removal) VALUES(?,?,?)
 ON CONFLICT(repository,pr) DO UPDATE SET removal=excluded.removal`, b.RepositoryID, b.PRNumber, key)
	slot.Removal = key
	return slot, err
}

func (tx *WriteTx) RecordExternalHandBackLabel(ctx context.Context, publication, label, eventID string) error {
	_, err := tx.tx.ExecContext(ctx, `INSERT INTO external_hand_back_labels(publication,label,event_id) VALUES(?,?,?)`, publication, label, eventID)
	return err
}

func (tx *ReadTx) ExternalHandBackLabel(ctx context.Context, publication string) (string, string, error) {
	var label, eventID string
	err := tx.tx.QueryRowContext(ctx, `SELECT label,event_id FROM external_hand_back_labels WHERE publication=?`, publication).Scan(&label, &eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return label, eventID, err
}

func (tx *ReadTx) ExternalRemovalPending(ctx context.Context, runID domain.RunID) (bool, error) {
	var pending bool
	err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM landing_repair_slots s JOIN ready_item_pr_bindings b
 ON s.removal='hand-back-label-removal/'||b.item_id WHERE b.run_id=? AND s.occurrence IS NULL)`, runID).Scan(&pending)
	return pending, err
}

func (tx *ReadTx) ClosedRepair(ctx context.Context, runID domain.RunID) (RepairSlot, bool, error) {
	var zero RepairSlot
	id, err := tx.CurrentProductionReadyItemID(ctx, runID)
	if err != nil || id == domain.ProductionReadyItemID(runID) {
		return zero, false, err
	}
	item, err := tx.GetAttentionItemRecord(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return zero, false, nil
	}
	if err != nil || item.Type != domain.AttentionReadyForFinalReview || item.Status == domain.StatusOpen {
		return zero, false, err
	}
	b, err := tx.GetReadyItemPRBinding(ctx, id)
	if err != nil {
		return zero, false, err
	}
	slot, ok, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
	if err != nil || !ok || !slot.Consumed || slot.Parked {
		return zero, false, err
	}
	s, err := tx.PublicationSuccessorForReadyItem(ctx, runID, id)
	if err != nil {
		return zero, false, err
	}
	origin, err := tx.handBackOrigin(ctx, s)
	return slot, err == nil && origin.HandBackConfirmation == slot.Confirmation, err
}

func (tx *ReadTx) requireSettledRepair(ctx context.Context, occurrence domain.Digest) error {
	var pending bool
	err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_attempts a
 JOIN automation_obligations f ON f.id=a.obligation LEFT JOIN automation_receipts r ON r.attempt=a.id
 WHERE f.occurrence=? AND r.id IS NULL)`, occurrence).Scan(&pending)
	if err != nil || pending {
		return errors.Join(err, ErrStaleWrite)
	}
	return nil
}

func (tx *InternalTx) RetireObsoleteRemoval(ctx context.Context, runID domain.RunID, disabled domain.ItemID) error {
	ready, origin, err := tx.HandBackReady(ctx, runID)
	if err != nil || origin.HandsBack() && (origin.InternalHandBack() || ready.ItemID != disabled) {
		return err
	}
	if !origin.HandsBack() {
		slot, closed, err := tx.ClosedRepair(ctx, runID)
		if err != nil {
			return err
		}
		if closed {
			if err = tx.requireSettledRepair(ctx, slot.Occurrence); err != nil {
				return err
			}
			_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE occurrence=? AND parked=0`, slot.Occurrence)
			return err
		}
	}
	_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE occurrence IS NULL AND removal IN(
 SELECT 'hand-back-label-removal/'||item_id FROM ready_item_pr_bindings WHERE run_id=?)`, runID)
	return err
}

func (tx *InternalTx) FinishLabelRemoval(ctx context.Context, b domain.ReadyItemPRBinding, key string) error {
	slot, _, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
	if err != nil {
		return err
	}
	if slot.Occurrence != "" {
		if err = tx.requireSettledRepair(ctx, slot.Occurrence); err != nil {
			return err
		}
	}
	result, err := tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE repository=? AND pr=? AND removal=? AND parked=0`, b.RepositoryID, b.PRNumber, key)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(err, ErrStaleWrite)
	}
	return nil
}

func (tx *InternalTx) PrepareReworkRemoval(ctx context.Context, b domain.ReadyItemPRBinding, slot RepairSlot) error {
	ready, s, err := tx.HandBackReady(ctx, b.RunID)
	if err != nil || ready != b || !slot.Consumed || slot.Parked {
		return errors.Join(err, ErrStaleWrite)
	}
	if !s.InternalHandBack() || s.HandBackConfirmation != slot.Confirmation || b.HeadSHA == s.Reentry.HeadSHA {
		return errors.Join(err, ErrStaleWrite)
	}
	review, err := tx.LatestReviewRecord(ctx, b.RunID)
	if err != nil || review.Round <= s.ReviewRound || review.HeadSHA != b.HeadSHA {
		return errors.Join(err, ErrStaleWrite)
	}
	check, err := tx.GetHandoffCheck(ctx, b.RunID, b.PublicationInvocationID)
	if err != nil || !check.Proved() || check.HeadSHA != b.HeadSHA {
		return errors.Join(err, ErrStaleWrite)
	}
	history, err := tx.LandingTransitions(ctx, slot.Occurrence)
	if err != nil || len(history) == 0 {
		return errors.Join(err, ErrStaleWrite)
	}
	last := history[len(history)-1]
	if !last.Rework {
		reviewID, err := domain.AutomationDigest(review)
		if err != nil {
			return err
		}
		proof, err := domain.AutomationDigest(check)
		if err != nil {
			return err
		}
		tr := domain.LandingTransition{Occurrence: slot.Occurrence, Sequence: last.Sequence + 1, Predecessor: last.Head, Head: b.HeadSHA, Tip: check.TipSHA, ActorID: last.ActorID, Rework: true, Review: reviewID, Verification: proof, TreeChanges: b.PublicationIdentity}
		if err = tx.AppendLandingTransition(ctx, tr); err != nil {
			return err
		}
	}
	return tx.RecordAutomationEffect(ctx, domain.AutomationEffect{Occurrence: slot.Occurrence, Action: domain.ClearRework, Head: b.HeadSHA})
}

func (tx *ReadTx) checkPendingPublication(ctx context.Context, repo int64, pr int) error {
	runs, err := queryAll(ctx, tx.tx, func(row scanner) (domain.RunID, error) {
		var id domain.RunID
		err := row.Scan(&id)
		return id, err
	}, `SELECT DISTINCT run_id FROM ready_item_pr_bindings WHERE repository_id=? AND pr_number=?`, repo, pr)
	if err != nil {
		return err
	}
	for _, run := range runs {
		current, err := tx.CurrentPublicationSuccessor(ctx, run)
		if err != nil {
			return err
		}
		item := domain.ProductionReadyItemID(run)
		key := "production-publication/" + string(run)
		if current != nil {
			item, key = current.ReadyItemID(), current.TaskKey()
		}
		task, err := tx.GetOutbox(ctx, key)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && !task.Dispatched() {
			return ErrStaleWrite
		}
		var pending bool
		err = tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM commands WHERE item_id=? AND action=?)`, item, domain.ActionReturnToAgent).Scan(&pending)
		if err != nil || pending {
			return errors.Join(err, ErrStaleWrite)
		}
	}
	return nil
}

func (tx *InternalTx) ParkRepair(ctx context.Context, repo int64, pr int) error {
	slot, ok, err := tx.RepairSlot(ctx, repo, pr)
	if err != nil || !ok || slot.Confirmation == "" || slot.Removal != "" {
		return errors.Join(err, ErrStaleWrite)
	}
	if slot.Consumed {
		o, err := tx.AutomationOccurrence(ctx, slot.Occurrence)
		if err != nil || o.Landing == nil || o.Landing.Binding == nil {
			return errors.Join(err, ErrStaleWrite)
		}
		decl, err := tx.GetWorkUnitDeclaration(ctx, o.Landing.Binding.UnitID)
		if err != nil {
			return err
		}
		s, err := tx.CurrentPublicationSuccessor(ctx, decl.RunID)
		if err != nil || s == nil {
			return errors.Join(err, ErrStaleWrite)
		}
		origin, err := tx.handBackOrigin(ctx, *s)
		if err != nil || origin.HandBackConfirmation != slot.Confirmation {
			return errors.Join(err, ErrStaleWrite)
		}
		task, err := tx.GetOutbox(ctx, s.TaskKey())
		if err != nil || !task.Dispatched() {
			return errors.Join(err, ErrStaleWrite)
		}
		items, err := tx.ListOpenAttentionItemRecordsForRun(ctx, decl.RunID)
		if err != nil || !slices.ContainsFunc(items, ReworkCycleEnding) {
			return errors.Join(err, ErrStaleWrite)
		}
	}
	if err = tx.checkPendingPublication(ctx, repo, pr); err != nil {
		return err
	}
	var busy bool
	err = tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox o JOIN ready_item_pr_bindings b
 ON o.idempotency_key='hand-back-label-removal/'||b.item_id
 WHERE b.repository_id=? AND b.pr_number=? AND o.status<>'dispatched'
 UNION ALL SELECT 1 FROM automation_attempts a JOIN automation_obligations f ON f.id=a.obligation
 JOIN automation_occurrences oc ON oc.id=f.occurrence JOIN automation_events e ON e.id=oc.event
 LEFT JOIN automation_receipts r ON r.attempt=a.id WHERE e.repository=? AND e.pr=? AND r.id IS NULL)`, repo, pr, repo, pr).Scan(&busy)
	if err != nil || busy {
		return errors.Join(err, ErrStaleWrite)
	}
	_, err = tx.tx.ExecContext(ctx, `UPDATE landing_repair_slots SET parked=1 WHERE repository=? AND pr=?`, repo, pr)
	return err
}

func (tx *ReadTx) CheckRepairReturn(ctx context.Context, e domain.AutomationEvent, decision domain.Digest, generation int64, verifiedAt time.Time) error {
	var prior, confirmation domain.Digest
	var head string
	var g int64
	err := tx.tx.QueryRowContext(ctx, `SELECT coalesce(r.decision,''),coalesce(r.head,''),coalesce(r.generation,0),c.id
 FROM landing_hand_backs d JOIN landing_confirmations c ON c.decision=d.id
 LEFT JOIN landing_repair_returns r ON r.decision=d.id
 JOIN automation_occurrences o ON o.id=d.occurrence JOIN automation_events a ON a.id=o.event
 WHERE a.repository=? AND a.pr=? AND a.position<? ORDER BY a.position DESC LIMIT 1`, e.Scope.RepositoryID, e.PR, e.Position).Scan(&prior, &head, &g, &confirmation)
	if errors.Is(err, sql.ErrNoRows) && decision == "" && generation == 0 {
		return nil
	}
	if err != nil || e.Approval == nil || (head != "" && head != e.Approval.Head) || prior != decision || g != generation || !verifiedAt.Before(e.At) {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	c, err := tx.LandingConfirmation(ctx, confirmation)
	if err != nil || !verifiedAt.After(c.Swap.Added) || !verifiedAt.After(c.Swap.Removed) {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	return nil
}

func (tx *InternalTx) PrepareRepairRelease(ctx context.Context, repo int64, pr int, previous, head string, generation int64) error {
	slot, _, err := tx.RepairSlot(ctx, repo, pr)
	if err != nil || !slot.Parked || head == "" || generation < 1 || generation < max(slot.Generation, slot.PendingGeneration) {
		return errors.Join(err, ErrStaleWrite)
	}
	if previous != slot.ReleaseHead {
		if previous == "" || previous != slot.PendingHead {
			return ErrStaleWrite
		}
		if err := tx.RecordRepairRelease(ctx, repo, pr, slot.ReleaseHead, previous, slot.PendingGeneration); err != nil {
			return err
		}
	}
	_, err = tx.tx.ExecContext(ctx, `UPDATE landing_repair_slots SET pending_head=?,pending_generation=? WHERE repository=? AND pr=?`, head, generation, repo, pr)
	return err
}

func (tx *InternalTx) RecordRepairRelease(ctx context.Context, repo int64, pr int, previous, head string, generation int64) error {
	slot, _, err := tx.RepairSlot(ctx, repo, pr)
	if err != nil || !slot.Parked || slot.ReleaseHead != previous || generation <= 0 || slot.Generation > generation {
		return errors.Join(err, ErrStaleWrite)
	}
	if head == "" {
		if previous == "" || slot.PendingHead != "" {
			return ErrStaleWrite
		}
		o, err := tx.AutomationOccurrence(ctx, slot.Occurrence)
		if err != nil {
			return err
		}
		if b := o.Landing.Binding; b != nil {
			current, err := tx.EffectiveWorkUnitPRBinding(ctx, b.UnitID)
			if err != nil {
				return err
			}
			if current.HeadSHA != previous {
				hold := domain.AutomationHold{
					Scope: o.Event.Scope, PR: pr, Action: domain.MergePR, Evidence: slot.Decision,
					NextStep: "Reconcile the standalone repair at " + previous + " with the published work unit before landing. Approval cannot change its binding.",
				}
				if err := tx.RaiseAutomationHold(ctx, hold); err != nil {
					return err
				}
			}
		}
		if _, err = tx.tx.ExecContext(ctx, `INSERT INTO landing_repair_returns(decision,head,generation) VALUES(?,?,?)`, slot.Decision, previous, generation); err != nil {
			return err
		}
		_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE repository=? AND pr=?`, repo, pr)
		return err
	}
	if slot.PendingHead != head || slot.PendingGeneration != generation {
		return ErrStaleWrite
	}
	_, err = tx.tx.ExecContext(ctx, `UPDATE landing_repair_slots SET release_head=?,generation=?,pending_head=NULL,pending_generation=NULL WHERE repository=? AND pr=?`, head, generation, repo, pr)
	return err
}
