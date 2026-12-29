package store

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type AutomationAttempt struct {
	Intent  domain.AutomationIntent   `json:"intent"`
	Receipt *domain.AutomationReceipt `json:"receipt"`
}

func (s *Store) WithAutomationDispatch(ctx context.Context, check func(*ReadTx) error, start func() error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	read := s.newReadTx(tx)
	if err = check(&read); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return start()
}

func (tx *ReadTx) AutomationAttempts(ctx context.Context, key domain.Digest) ([]AutomationAttempt, error) {
	return queryAll(ctx, tx.tx, func(row scanner) (AutomationAttempt, error) {
		var a AutomationAttempt
		var intent, receipt []byte
		if err := row.Scan(&intent, &receipt); err != nil {
			return a, err
		}
		i, err := decode[domain.AutomationIntent](intent)
		if err != nil {
			return a, err
		}
		a.Intent = i
		if receipt != nil {
			r, err := decode[domain.AutomationReceipt](receipt)
			if err != nil {
				return a, err
			}
			a.Receipt = &r
		}
		return a, nil
	},
		`SELECT a.body,r.body FROM automation_attempts a LEFT JOIN automation_receipts r ON r.attempt=a.id
WHERE a.obligation=? ORDER BY a.number`,
		key)
}

type AutomationUsage struct {
	Uses     int64 `json:"uses"`
	Cost     int64 `json:"cost"`
	InFlight int64 `json:"in_flight"`
}

func (tx *ReadTx) AutomationUsage(ctx context.Context, id domain.AutomationGrantID) (AutomationUsage, error) {
	var u AutomationUsage
	err := tx.tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(a.cost),0),count(*)-count(r.id)
FROM automation_attempts a LEFT JOIN automation_receipts r ON r.attempt=a.id
WHERE a.grant_id=?`, id).Scan(&u.Uses, &u.Cost, &u.InFlight)
	return u, err
}

func (tx *ReadTx) matchAutomation(ctx context.Context, e domain.AutomationEffect, live domain.AutomationProof) (domain.AutomationGrant, error) {
	var zero domain.AutomationGrant
	o, err := tx.AutomationOccurrence(ctx, e.Occurrence)
	if err != nil {
		return zero, err
	}
	s := o.Event.Scope
	c, err := tx.CurrentAutomationControl(ctx, s)
	if err != nil {
		return zero, err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return zero, err
	}
	g, err := tx.AutomationGrant(ctx, live.Grant)
	if err != nil {
		return zero, err
	}
	if err := g.Match(c, p, e, live); err != nil {
		return zero, err
	}
	if err = tx.CheckAutomationFence(ctx, s, live.Epoch, live.Fence); err != nil {
		return zero, err
	}
	return tx.recheckAutomation(ctx, o, e, p, g, live.Grant)
}

func (tx *ReadTx) recheckAutomation(ctx context.Context, o domain.AutomationOccurrence, e domain.AutomationEffect, p domain.AutomationSnapshot, g domain.AutomationGrant, grant domain.AutomationGrantID) (domain.AutomationGrant, error) {
	var zero domain.AutomationGrant
	s := o.Event.Scope
	if err := tx.checkGuidance(ctx, p); err != nil {
		return zero, err
	}
	if err := tx.checkAutomationRevocations(ctx, p, grant); err != nil {
		return zero, err
	}
	if err := tx.checkAutomationTarget(ctx, o, e); err != nil {
		return zero, err
	}
	progress, err := tx.AutomationProgress(ctx, s)
	if err != nil {
		return zero, err
	}
	if len(progress.Gaps) > 0 {
		return zero, domain.ErrAutomationDenied
	}
	holds, err := tx.AutomationHolds(ctx, s)
	if err != nil {
		return zero, err
	}
	for _, n := range holds {
		h := n.Hold
		if !h.JudgmentOnly && h.Action == e.Action && (h.PR == 0 || h.PR == o.Event.PR) && (h.Host == nil ||
			(e.Host != nil && h.Host.ID == e.Host.ID && h.Host.Checkout == e.Host.Checkout)) {
			return zero, domain.ErrAutomationDenied
		}
	}
	if o.Landing != nil {
		slot, _, err := tx.RepairSlot(ctx, s.RepositoryID, o.Event.PR)
		if err != nil {
			return zero, err
		}
		if e.Action == domain.ClearRework {
			if !slot.Consumed || slot.Removal == "" || o.Landing.Binding == nil {
				return zero, domain.ErrAutomationDenied
			}
			decl, err := tx.GetWorkUnitDeclaration(ctx, o.Landing.Binding.UnitID)
			if err != nil {
				return zero, err
			}
			ready, origin, err := tx.HandBackReady(ctx, decl.RunID)
			if err != nil || !origin.InternalHandBack() || origin.HandBackConfirmation != slot.Confirmation || ready.HeadSHA != e.Head || slot.Removal != "hand-back-label-removal/"+string(ready.ItemID) {
				return zero, errors.Join(err, domain.ErrAutomationDenied)
			}
		}
		if e.Action != domain.ClearRework {
			if err := tx.requireCurrentApproval(ctx, o.Event, requiresActiveApproval(e.Action)); err != nil {
				return zero, err
			}
		}
	}
	return g, nil
}

func requiresActiveApproval(action domain.AutomationAction) bool {
	return action == domain.MergePR || action == domain.RetryCI || action == domain.UpdatePRRef
}

func (tx *ReadTx) requireCurrentApproval(ctx context.Context, event domain.AutomationEvent, withdrawalBlocks bool) error {
	s := event.Scope
	var superseded bool
	err := tx.tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM automation_events
WHERE repository=? AND role=? AND pr=?
AND position>=? AND event_id<>?
AND (json_extract(body,'$.kind')=? OR (? AND json_extract(body,'$.kind')=?)))`,
		s.RepositoryID, s.Role, event.PR, event.Position, event.ID, domain.ApprovalObserved, withdrawalBlocks, domain.WithdrawalObserved).Scan(&superseded)
	if err != nil {
		return err
	}
	if superseded {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (tx *ReadTx) CheckAutomationFence(ctx context.Context, s domain.AutomationScope, epoch, fence int64) error {
	var stale bool
	err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_attempts a
JOIN automation_obligations f ON f.id=a.obligation
JOIN automation_occurrences o ON o.id=f.occurrence
JOIN automation_events e ON e.id=o.event
WHERE e.repository=? AND e.role=? AND (a.epoch,a.fence)>(?,?))`, s.RepositoryID, s.Role, epoch, fence).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return ErrStaleWrite
	}
	return nil
}

func (tx *ReadTx) CheckReservedAutomation(ctx context.Context, i domain.AutomationIntent, live domain.AutomationProof) (time.Time, error) {
	e, err := tx.AutomationEffect(ctx, i.Obligation)
	if err != nil {
		return time.Time{}, err
	}
	g, err := tx.matchAutomation(ctx, e, live)
	if err != nil {
		return time.Time{}, err
	}
	history, err := tx.AutomationAttempts(ctx, i.Obligation)
	if err != nil {
		return time.Time{}, err
	}
	if len(history) == 0 || history[len(history)-1].Intent != i || history[len(history)-1].Receipt != nil || i.Payload != live.AuthorizedEffect ||
		i.ControlRevision != live.ControlRevision || i.Epoch != live.Epoch || i.Fence != live.Fence || i.Grant != live.Grant || live.Now.Before(i.Started) {
		return time.Time{}, domain.ErrAutomationDenied
	}
	return g.ValidUntil, nil
}

func (tx *InternalTx) StartAutomationAttempt(ctx context.Context, key domain.Digest, cost int64, live domain.AutomationProof) (domain.AutomationIntent, error) {
	var zero domain.AutomationIntent
	e, err := tx.AutomationEffect(ctx, key)
	if err != nil {
		return zero, err
	}
	g, err := tx.matchAutomation(ctx, e, live)
	if err != nil {
		return zero, err
	}
	history, err := tx.AutomationAttempts(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(history) >= g.Attempts {
		return zero, errors.New("automation attempts exhausted")
	}
	if len(history) > 0 {
		last := history[len(history)-1]
		if last.Intent.Grant != live.Grant {
			return zero, domain.ErrAutomationDenied
		}
		if last.Receipt == nil || last.Receipt.Absence == nil {
			return zero, errors.New("automation result unknown or already adopted")
		}
		if live.Now.Before(last.Receipt.Observed.Add(g.Backoff)) {
			return zero, errors.New("automation retry waiting")
		}
	}
	u, err := tx.AutomationUsage(ctx, live.Grant)
	if err != nil {
		return zero, err
	}
	if cost < 0 || u.Uses >= g.Uses || u.InFlight >= g.Concurrency || cost > g.Cost-u.Cost {
		return zero, errors.New("automation capacity exhausted")
	}
	i := domain.AutomationIntent{
		Obligation: key, Payload: live.AuthorizedEffect, Grant: live.Grant,
		ControlRevision: live.ControlRevision,
		Epoch:           live.Epoch, Fence: live.Fence, Number: len(history) + 1,
		Cost: cost, Started: live.Now,
	}
	if err := tx.insertAutomation(ctx, `INSERT INTO automation_attempts
    (id,body,obligation,payload,grant_id,number,cost,epoch,fence)
    VALUES(?1,?2,
        json_extract(?2,'$.obligation'),
        json_extract(?2,'$.payload'),
        json_extract(?2,'$.grant'),
        json_extract(?2,'$.number'),
        json_extract(?2,'$.cost'),
        json_extract(?2,'$.epoch'),
        json_extract(?2,'$.fence'))`, i); err != nil {
		return zero, err
	}
	if e.Update != nil {
		o, err := tx.AutomationOccurrence(ctx, e.Occurrence)
		if err != nil {
			return zero, err
		}
		id, err := domain.AutomationDigest(i)
		if err != nil {
			return zero, err
		}
		if err = tx.reserveLanding(ctx, o, e.Occurrence, &id); err != nil {
			return zero, err
		}
	}
	return i, nil
}

func (tx *InternalTx) ReconcileAutomation(ctx context.Context, r domain.AutomationReceipt) (bool, error) {
	i, err := scanAutomation[domain.AutomationIntent](tx.tx.QueryRowContext(ctx,
		`SELECT id,body FROM automation_attempts
WHERE id=?`,
		r.Attempt))
	if err != nil {
		return false, err
	}
	e, err := tx.AutomationPayload(ctx, i.Payload)
	if err != nil {
		return false, err
	}
	if !r.Matches(i, e) {
		return false, domain.ErrAutomationDenied
	}
	id, err := domain.AutomationDigest(r)
	if err != nil {
		return false, err
	}
	body, err := encode(r)
	if err != nil {
		return false, err
	}
	inserted, err := tx.putImmutableInserted(ctx, `INSERT INTO automation_receipts
    (id,body,attempt)
    VALUES(?1,?2,
        json_extract(?2,'$.attempt')) ON CONFLICT(attempt) DO NOTHING`,
		[]any{id, body},
		`SELECT body FROM automation_receipts
WHERE attempt=?`, []any{r.Attempt}, body)
	if err == nil && inserted && e.Update != nil && r.Absence != nil {
		_, err = tx.tx.ExecContext(ctx, `UPDATE landing_repair_slots SET push=(
 SELECT a.id FROM automation_attempts a JOIN automation_obligations f ON f.id=a.obligation
 JOIN automation_receipts receipt ON receipt.attempt=a.id
 WHERE f.occurrence=? AND f.action=? AND json_extract(receipt.body,'$.landing.result_head')=?
 ORDER BY a.rowid DESC LIMIT 1) WHERE push=? AND parked=0`, e.Occurrence, domain.UpdatePRRef, e.Head, r.Attempt)
		if err == nil {
			_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE occurrence=? AND push IS NULL AND parked=0 AND NOT EXISTS (SELECT 1 FROM landing_hand_backs WHERE occurrence=?)`, e.Occurrence, e.Occurrence)
		}
	}
	if err == nil && inserted && e.Action == domain.MergePR && r.Landing != nil {
		_, err = tx.tx.ExecContext(ctx, `DELETE FROM landing_repair_slots WHERE occurrence=? AND parked=0`, e.Occurrence)
	}
	return inserted, err
}

type AutomationWork struct {
	Effect    domain.AutomationEffect  `json:"effect"`
	Uncertain *domain.AutomationIntent `json:"uncertain"`
	RetryAt   *time.Time               `json:"retry_at"`
	Exhausted bool                     `json:"exhausted"`
}

func (tx *ReadTx) retiredLandingEffect(ctx context.Context, e domain.AutomationEffect) (bool, error) {
	if requiresActiveApproval(e.Action) {
		if concluded, _, err := tx.landingConclusion(ctx, e.Occurrence); err != nil || concluded {
			return concluded, err
		}
		o, err := tx.AutomationOccurrence(ctx, e.Occurrence)
		if err != nil {
			return false, err
		}
		if err := tx.requireCurrentApproval(ctx, o.Event, true); err != nil {
			if errors.Is(err, domain.ErrAutomationDenied) {
				return true, nil
			}
			return false, err
		}
	}
	var retired bool
	err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM landing_hand_backs h WHERE h.occurrence=? AND
 (? OR NOT EXISTS (SELECT 1 FROM landing_repair_slots s WHERE s.occurrence=h.occurrence)))`,
		e.Occurrence, e.Action != domain.ClearRework).Scan(&retired)
	return retired, err
}

func (tx *ReadTx) UnfinishedAutomation(ctx context.Context, id domain.Digest) ([]AutomationWork, error) {
	effects, err := tx.AutomationEffects(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []AutomationWork
	for _, e := range effects {
		key, err := e.Key()
		if err != nil {
			return nil, err
		}
		history, err := tx.AutomationAttempts(ctx, key)
		if err != nil {
			return nil, err
		}
		work := AutomationWork{Effect: e}
		if len(history) > 0 {
			last := history[len(history)-1]
			switch {
			case last.Receipt == nil:
				work.Uncertain = &last.Intent
			case last.Receipt.Absence == nil:
				continue
			default:
				g, err := tx.AutomationGrant(ctx, last.Intent.Grant)
				if err != nil {
					return nil, err
				}
				work.Exhausted = len(history) >= g.Attempts
				if !work.Exhausted {
					work.RetryAt = new(last.Receipt.Observed.Add(g.Backoff))
				}
			}
		}
		if work.Uncertain == nil && (requiresActiveApproval(e.Action) || e.Action == domain.ClearRework) {
			retired, err := tx.retiredLandingEffect(ctx, e)
			if err != nil {
				return nil, err
			}
			if retired {
				continue
			}
		}
		out = append(out, work)
	}
	return out, nil
}
