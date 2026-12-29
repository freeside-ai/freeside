package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type RepairSlot struct {
	Occurrence, Push, Decision, Confirmation domain.Digest
	Removal, ReleaseHead, PendingHead        string
	Generation, PendingGeneration            int64
	Parked, Consumed                         bool
}

func (tx *ReadTx) RepairSlot(ctx context.Context, repo int64, pr int) (RepairSlot, bool, error) {
	var r RepairSlot
	err := tx.tx.QueryRowContext(ctx, `SELECT coalesce(s.occurrence,''),coalesce(s.push,''),coalesce(d.id,''),coalesce(c.id,''),
 coalesce(s.removal,''),coalesce(s.release_head,''),coalesce(s.generation,0),coalesce(s.pending_head,''),coalesce(s.pending_generation,0),s.parked,u.confirmation IS NOT NULL
 FROM landing_repair_slots s LEFT JOIN landing_hand_backs d ON d.occurrence=s.occurrence
 LEFT JOIN landing_confirmations c ON c.decision=d.id LEFT JOIN landing_consumptions u ON u.confirmation=c.id
 WHERE s.repository=? AND s.pr=?`, repo, pr).Scan(&r.Occurrence, &r.Push, &r.Decision, &r.Confirmation, &r.Removal, &r.ReleaseHead, &r.Generation, &r.PendingHead, &r.PendingGeneration, &r.Parked, &r.Consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (tx *InternalTx) reserveLanding(ctx context.Context, o domain.AutomationOccurrence, id domain.Digest, push *domain.Digest) error {
	r, ok, err := tx.RepairSlot(ctx, o.Event.Scope.RepositoryID, o.Event.PR)
	if err != nil {
		return err
	}
	if !ok {
		if err = tx.checkPendingPublication(ctx, o.Event.Scope.RepositoryID, o.Event.PR); err != nil {
			return err
		}
	}
	if ok {
		if r.Occurrence != id || r.Parked || r.Decision != "" || r.Removal != "" {
			return ErrStaleWrite
		}
		if r.Push != "" {
			prior, err := tx.confirmedPush(ctx, r.Push, o)
			if err != nil {
				return err
			}
			history, err := tx.LandingTransitions(ctx, id)
			if err != nil {
				return err
			}
			head, _ := landingState(o, history)
			if prior != head {
				return ErrStaleWrite
			}
		}
		if push == nil {
			return nil
		}
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO landing_repair_slots(repository,pr,occurrence,push) VALUES(?,?,?,?)
 ON CONFLICT(repository,pr) DO UPDATE SET push=excluded.push`, o.Event.Scope.RepositoryID, o.Event.PR, id, push)
	return err
}

func (tx *ReadTx) confirmedPush(ctx context.Context, attempt domain.Digest, o domain.AutomationOccurrence) (string, error) {
	i, err := scanAutomation[domain.AutomationIntent](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM automation_attempts WHERE id=?`, attempt))
	if err != nil {
		return "", err
	}
	e, err := tx.AutomationPayload(ctx, i.Payload)
	if err != nil {
		return "", err
	}
	r, err := scanAutomation[domain.AutomationReceipt](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM automation_receipts WHERE attempt=?`, attempt))
	if err != nil {
		return "", err
	}
	id, err := domain.AutomationDigest(o)
	if err != nil || e.Occurrence != id || e.Update == nil || e.Update.Ref != o.Landing.HeadRef || !r.Matches(i, e) || r.Landing == nil {
		return "", domain.ErrAutomationDenied
	}
	return e.Update.NewHead, nil
}

func (tx *InternalTx) retireSupersededPush(ctx context.Context, slot RepairSlot, next domain.AutomationOccurrence) error {
	if slot.Parked || slot.Removal != "" || slot.Push == "" || slot.Decision != "" {
		return ErrStaleWrite
	}
	prior, err := tx.AutomationOccurrence(ctx, slot.Occurrence)
	if err != nil || prior.Event.Scope != next.Event.Scope || prior.Event.Position >= next.Event.Position ||
		prior.Landing.HeadRef != next.Landing.HeadRef || prior.Landing.BaseRef != next.Landing.BaseRef {
		return errors.Join(err, ErrStaleWrite)
	}
	if err := tx.requireCurrentApproval(ctx, next.Event, true); err != nil {
		return err
	}
	if err := tx.requireSettledRepair(ctx, slot.Occurrence); err != nil {
		return err
	}
	head, err := tx.confirmedPush(ctx, slot.Push, prior)
	if err != nil || head != next.Event.Approval.Head && (prior.Landing.Binding != nil || next.Landing.Binding != nil) {
		return errors.Join(err, ErrStaleWrite)
	}
	_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE occurrence=? AND push=?`, slot.Occurrence, slot.Push)
	return err
}

func (tx *InternalTx) DecideHandBack(ctx context.Context, d domain.LandingHandBack, t domain.LandingTransition) error {
	if d.Validate() != nil || t.Occurrence != d.Occurrence || d.Head != t.Head || t.Head != t.Predecessor || t.Rework || t.HandBack != nil {
		return domain.ErrAutomationDenied
	}
	o, err := tx.AutomationOccurrence(ctx, d.Occurrence)
	if err != nil {
		return err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil || o.Landing == nil || t.ActorID != p.Holder.BotID {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	c, err := tx.CurrentAutomationControl(ctx, o.Event.Scope)
	if err != nil || !c.Enabled || c.Paused || !p.Matches(c) {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	if err = tx.CheckAutomationSnapshotRevocations(ctx, p); err != nil {
		return err
	}
	if err = tx.requireCurrentApproval(ctx, o.Event, true); err != nil {
		return err
	}
	if err = tx.checkAutomationBinding(ctx, o, d.Head); err != nil {
		return err
	}
	var unresolved bool
	err = tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_attempts a JOIN automation_obligations f ON f.id=a.obligation
 JOIN automation_occurrences oc ON oc.id=f.occurrence JOIN automation_events e ON e.id=oc.event
 LEFT JOIN automation_receipts r ON r.attempt=a.id WHERE e.repository=? AND e.pr=? AND e.role=? AND (r.id IS NULL OR (f.action=? AND json_extract(r.body,'$.landing') IS NOT NULL)))`, o.Event.Scope.RepositoryID, o.Event.PR, o.Event.Scope.Role, domain.MergePR).Scan(&unresolved)
	if err != nil || unresolved {
		return errors.Join(err, ErrStaleWrite)
	}
	if err = tx.reserveLanding(ctx, o, d.Occurrence, nil); err != nil {
		return err
	}
	if d.Head != o.Event.Approval.Head {
		slot, _, err := tx.RepairSlot(ctx, o.Event.Scope.RepositoryID, o.Event.PR)
		if err != nil || slot.Push == "" {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
	}
	id, err := domain.AutomationDigest(d)
	if err != nil {
		return err
	}
	t.HandBack = &id
	if err = tx.AppendLandingTransition(ctx, t); err != nil {
		return err
	}
	if err = tx.insertAutomation(ctx, `INSERT INTO landing_hand_backs(id,body,occurrence) VALUES(?1,?2,json_extract(?2,'$.occurrence'))`, d); err != nil {
		return err
	}
	for _, action := range []domain.AutomationAction{domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework} {
		e := domain.AutomationEffect{Occurrence: d.Occurrence, Head: d.Head, Action: action}
		if action == domain.ReportHandBack {
			e.Report = &id
		}
		if err = tx.RecordAutomationEffect(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func (tx *ReadTx) LandingDecision(ctx context.Context, id domain.Digest) (domain.LandingHandBack, error) {
	return scanAutomation[domain.LandingHandBack](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM landing_hand_backs WHERE id=?`, id))
}

func (tx *ReadTx) LandingConfirmation(ctx context.Context, id domain.Digest) (domain.LandingConfirmation, error) {
	return scanAutomation[domain.LandingConfirmation](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM landing_confirmations WHERE id=?`, id))
}

func (tx *ReadTx) handBackReceipts(ctx context.Context, swap domain.LandingSwap, current bool) (domain.LandingConfirmation, error) {
	c := domain.LandingConfirmation{Swap: swap}
	if err := swap.Validate(); err != nil {
		return c, err
	}
	d, err := tx.LandingDecision(ctx, swap.Decision)
	if err != nil {
		return c, err
	}
	o, err := tx.AutomationOccurrence(ctx, d.Occurrence)
	if err != nil {
		return c, err
	}
	pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return c, err
	}
	history, err := tx.LandingTransitions(ctx, d.Occurrence)
	if err != nil {
		return c, err
	}
	_, tr := landingState(o, history)
	if tr == nil || tr.Head != d.Head || *tr.HandBack != swap.Decision || tr.ActorID != pin.Holder.BotID || swap.Writer != tr.ActorID || swap.Approval != o.Event.ID || swap.Removed.Before(o.Event.At) || swap.Added.Before(o.Event.At) {
		return c, domain.ErrAutomationDenied
	}
	evidence, err := domain.AutomationDigest(swap)
	if err != nil {
		return c, err
	}
	for _, effect := range []struct {
		action  domain.AutomationAction
		receipt *domain.Digest
	}{{domain.ReportHandBack, &c.Report}, {domain.WithdrawApproval, &c.Withdrawal}, {domain.MarkRework, &c.Rework}} {
		e := domain.AutomationEffect{Action: effect.action, Head: d.Head, Occurrence: d.Occurrence}
		if e.Action == domain.ReportHandBack {
			e.Report = &swap.Decision
		}
		key, err := e.Key()
		if err != nil {
			return c, err
		}
		attempts, err := tx.AutomationAttempts(ctx, key)
		if err != nil || len(attempts) == 0 {
			return c, errors.Join(err, domain.ErrAutomationDenied)
		}
		a := attempts[len(attempts)-1]
		i, r := a.Intent, a.Receipt
		payload, err := domain.AutomationDigest(e)
		if err != nil || i.Payload != payload || r == nil || !r.Matches(i, e) || r.Landing == nil {
			return c, domain.ErrAutomationDenied
		}
		if e.Action != domain.ReportHandBack && (r.Landing.Evidence != evidence || swap.Removed.Unix() < i.Started.Unix() || swap.Added.Unix() < i.Started.Unix() || r.Observed.Before(swap.Added) || r.Observed.Before(swap.Removed)) {
			return c, domain.ErrAutomationDenied
		}
		grant, err := tx.AutomationGrant(ctx, i.Grant)
		if err != nil || !pin.Includes(grant) || grant.Holder != pin.Holder || grant.Action != e.Action {
			return c, errors.Join(err, domain.ErrAutomationDenied)
		}
		if current {
			control, err := tx.CurrentAutomationControl(ctx, o.Event.Scope)
			now := time.Now().UTC()
			if err != nil || !control.Enabled || control.Paused || !pin.Matches(control) || control.Revision < i.ControlRevision || now.Before(grant.ValidFrom) || !now.Before(grant.ValidUntil) {
				return c, errors.Join(err, domain.ErrAutomationDenied)
			}
			if _, err = tx.recheckAutomation(ctx, o, e, pin, grant, i.Grant); err != nil {
				return c, err
			}
			for _, subject := range []domain.Digest{payload, d.Occurrence, swap.Decision} {
				revoked, err := tx.AutomationRevoked(ctx, subject)
				if err != nil || revoked {
					return c, errors.Join(err, domain.ErrAutomationDenied)
				}
			}
		}
		*effect.receipt, err = domain.AutomationDigest(r)
		if err != nil {
			return c, err
		}
	}
	return c, nil
}

func (tx *InternalTx) ConfirmHandBack(ctx context.Context, swap domain.LandingSwap) error {
	c, err := tx.handBackReceipts(ctx, swap, true)
	if err != nil {
		return err
	}
	return tx.insertAutomation(ctx, `INSERT INTO landing_confirmations(id,body,decision) VALUES(?1,?2,json_extract(?2,'$.swap.decision')) ON CONFLICT(id) DO NOTHING`, c)
}

func (tx *ReadTx) checkHandBackHead(ctx context.Context, b domain.WorkUnitPRBinding, published string) error {
	if b.HeadSHA == published {
		return nil
	}
	proof, err := tx.GetWorkUnitRebaseProof(ctx, b.UnitID, b.HeadSHA)
	if err != nil || !proof.Proven || proof.RepositoryID != b.RepositoryID || proof.PRNumber != b.PRNumber || proof.ReviewedHeadSHA != published {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	return nil
}

func (tx *ReadTx) InternalHandBack(ctx context.Context, id domain.Digest, ready domain.ReadyItemPRBinding, head string, current bool) (domain.LandingHandBack, error) {
	var zero domain.LandingHandBack
	c, err := tx.LandingConfirmation(ctx, id)
	if err != nil {
		return zero, err
	}
	actual, err := tx.handBackReceipts(ctx, c.Swap, current)
	if err != nil || actual != c {
		return zero, errors.Join(err, domain.ErrAutomationDenied)
	}
	d, err := tx.LandingDecision(ctx, c.Swap.Decision)
	if err != nil {
		return zero, err
	}
	o, err := tx.AutomationOccurrence(ctx, d.Occurrence)
	if err != nil {
		return zero, err
	}
	b := o.Landing.Binding
	if b == nil || b.UnitID != domain.WorkUnitIDForRun(ready.RunID) || b.RepositoryID != ready.RepositoryID || b.PRNumber != ready.PRNumber || b.Repo != ready.Repo || b.BaseRef != ready.BaseRef || d.Head != head {
		return zero, domain.ErrAutomationDenied
	}
	if err := tx.checkHandBackHead(ctx, *b, ready.HeadSHA); err != nil {
		return zero, err
	}
	decl, err := tx.GetWorkUnitDeclaration(ctx, b.UnitID)
	if err != nil || decl.ProjectID != o.Event.Scope.Project {
		return zero, errors.Join(err, domain.ErrAutomationDenied)
	}
	if current {
		r, ok, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
		if err != nil || !ok || r.Confirmation != id || r.Parked || r.Consumed {
			return zero, errors.Join(err, domain.ErrAutomationDenied)
		}
	}
	return d, nil
}

func (tx *ReadTx) RepairReason(ctx context.Context, s domain.PublicationSuccessor, current bool) (domain.LandingHandBack, error) {
	ready, err := tx.handBackPredecessorBinding(ctx, s)
	if err != nil {
		return domain.LandingHandBack{}, err
	}
	c, err := tx.LandingConfirmation(ctx, s.HandBackConfirmation)
	if err != nil {
		return domain.LandingHandBack{}, err
	}
	if !current {
		return tx.LandingDecision(ctx, c.Swap.Decision)
	}
	r, ok, err := tx.RepairSlot(ctx, ready.RepositoryID, ready.PRNumber)
	if err != nil || !ok || !r.Consumed || r.Confirmation != s.HandBackConfirmation || r.Parked {
		return domain.LandingHandBack{}, errors.Join(err, domain.ErrAutomationDenied)
	}
	if _, err = tx.handBackReceipts(ctx, c.Swap, true); err != nil {
		return domain.LandingHandBack{}, err
	}
	return tx.LandingDecision(ctx, c.Swap.Decision)
}

func (tx *WriteTx) sealRepairRoute(ctx context.Context, s domain.PublicationSuccessor) error {
	if !s.InternalHandBack() {
		var conflict bool
		err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ready_item_pr_bindings b JOIN landing_repair_slots r
 ON b.repository_id=r.repository AND b.pr_number=r.pr
 WHERE b.run_id=? AND NOT (? AND r.parked=0 AND r.removal IS NULL AND EXISTS(
 SELECT 1 FROM landing_confirmations c JOIN landing_consumptions u ON u.confirmation=c.id
 JOIN landing_hand_backs d ON d.id=c.decision WHERE d.occurrence=r.occurrence)))`, s.RunID, s.RemediatesHandoffConflict()).Scan(&conflict)
		if err != nil || conflict {
			return errors.Join(err, ErrStaleWrite)
		}
		return nil
	}
	ready, err := tx.publishedReadyAtOrBefore(ctx, s.RunID, s.PredecessorItemID)
	if err != nil {
		return err
	}
	if _, err = tx.InternalHandBack(ctx, s.HandBackConfirmation, ready, s.Reentry.HeadSHA, true); err != nil {
		return err
	}
	if err = tx.requireCurrentHandBack(ctx, s, ready, true); err != nil {
		return err
	}
	chain, err := tx.PublicationSuccessorChain(ctx, s.RunID)
	if err != nil {
		return err
	}
	parent := domain.ProductionReadyItemID(s.RunID)
	if len(chain) > 0 {
		parent = chain[len(chain)-1].ReadyItemID()
	}
	if parent != s.PredecessorItemID {
		return ErrStaleWrite
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO landing_consumptions(confirmation,publication) VALUES(?,?)`, s.HandBackConfirmation, s.Key())
	return err
}
