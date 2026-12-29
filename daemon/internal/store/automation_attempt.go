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
	if err := tx.checkGuidance(ctx, p); err != nil {
		return zero, err
	}
	if err := tx.checkAutomationRevocations(ctx, p, live.Grant); err != nil {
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
		withdrawalBlocks := e.Action == domain.MergePR || e.Action == domain.RetryCI || e.Action == domain.UpdatePRRef
		var superseded bool
		err := tx.tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM automation_events
WHERE repository=? AND role=? AND pr=?
AND position>=? AND event_id<>?
AND (json_extract(body,'$.kind')=? OR (? AND json_extract(body,'$.kind')=?)))`,
			s.RepositoryID, s.Role, o.Event.PR, o.Event.Position, o.Event.ID, domain.ApprovalObserved, withdrawalBlocks, domain.WithdrawalObserved).Scan(&superseded)
		if err != nil {
			return zero, err
		}
		if superseded {
			return zero, domain.ErrAutomationDenied
		}
	}
	var stale bool
	err = tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_attempts a
JOIN automation_obligations f ON f.id=a.obligation
JOIN automation_occurrences o ON o.id=f.occurrence
JOIN automation_events e ON e.id=o.event
WHERE e.repository=? AND e.role=? AND (a.epoch,a.fence)>(?,?))`, s.RepositoryID, s.Role, live.Epoch, live.Fence).Scan(&stale)
	if err != nil {
		return zero, err
	}
	if stale {
		return zero, ErrStaleWrite
	}
	return g, nil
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
	return tx.putImmutableInserted(ctx, `INSERT INTO automation_receipts
    (id,body,attempt)
    VALUES(?1,?2,
        json_extract(?2,'$.attempt')) ON CONFLICT(attempt) DO NOTHING`,
		[]any{id, body},
		`SELECT body FROM automation_receipts
WHERE attempt=?`, []any{r.Attempt}, body)
}

type AutomationWork struct {
	Effect    domain.AutomationEffect  `json:"effect"`
	Uncertain *domain.AutomationIntent `json:"uncertain"`
	RetryAt   *time.Time               `json:"retry_at"`
	Exhausted bool                     `json:"exhausted"`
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
		out = append(out, work)
	}
	return out, nil
}
