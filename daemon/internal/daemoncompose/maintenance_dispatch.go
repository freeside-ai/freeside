package daemoncompose

import (
	"context"
	"reflect"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (a *AutomationController) supports(action domain.AutomationAction) bool {
	if action == domain.UpdatePRRef {
		return a.mint != nil
	}
	if action == domain.MergePR {
		return a.mint != nil && a.reader != nil && a.reader() != nil && a.merger != nil && a.merger(domain.AutomationHolder{}) != nil
	}
	if handBackAction(action) {
		return a.reader != nil && a.reader() != nil
	}
	if action == domain.FastForwardLocalBase || action == domain.PruneLocalRef || action == domain.RemoveCheckout {
		return a.maintenance != nil
	}
	return a.transportFor(action) != nil
}

func (a *AutomationController) transportFor(action domain.AutomationAction) automationTransport {
	for _, t := range a.transports {
		if t.Supports(action) {
			return t
		}
	}
	return nil
}

type preparedMaintenance struct {
	task    hostTask
	binding hostBinding
	payload domain.Digest
	data    []byte
	attempt domain.Digest
	sent    bool
	outcome string
}

func (p *preparedMaintenance) matches(o domain.AutomationOccurrence, e domain.AutomationEffect) bool {
	return e.Maintenance != nil && e.Maintenance.Matches(o) && e.Maintenance.Registration == *p.binding.Registration && p.task.status.hostTarget == cleanupTarget(e.Occurrence, e.Host, e.Action) &&
		(e.Maintenance.Base == nil || e.Maintenance.Base.Target == o.Event.Merge.MergeCommitSHA)
}

type maintenanceSend struct {
	start   func(func() error) error
	proof   *cordonhost.MaintenanceProof
	attempt domain.Digest
}

func (s *maintenanceSend) Current(ctx context.Context, id domain.Digest) (cordonhost.MaintenanceProof, error) {
	if s.proof == nil || id != s.attempt {
		return cordonhost.MaintenanceProof{}, domain.ErrAutomationDenied
	}
	return *s.proof, ctx.Err()
}

func (s *maintenanceSend) StartMaintenance(send func() error) error {
	if s.start == nil {
		return domain.ErrAutomationDenied
	}
	start := s.start
	s.start = nil
	return start(send)
}

func (a *AutomationController) sendMaintenance(ctx context.Context, q automationChallenge, o domain.AutomationOccurrence, e domain.AutomationEffect, i domain.AutomationIntent, p *preparedMaintenance) (bool, error) {
	id, err := domain.AutomationDigest(i)
	if err != nil {
		return false, err
	}
	p.attempt, p.outcome = id, "unknown"
	req := domain.MaintenanceRequest{Scope: p.binding.Scope, Apply: &domain.MaintenanceApply{Effect: e, Intent: i, Attempt: id, Generation: p.task.grant.Holder.Generation}}
	auth := &maintenanceSend{attempt: id}
	auth.start = func(send func() error) error {
		if err := a.maintenance.verifyMerge(ctx, o); err != nil {
			return err
		}
		live, err := a.admit(ctx, q)
		if err != nil {
			return err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		var until time.Time
		proof := cordonhost.MaintenanceProof{Occurrence: o, Intent: i, Grant: p.task.grant, VerifiedBundle: p.data}
		return a.st.WithAutomationDispatch(ctx, func(tx *store.ReadTx) error {
			b, err := a.binding(ctx, tx, p.task)
			if err != nil || !reflect.DeepEqual(b, p.binding) || b.Grant != i.Grant {
				return domain.ErrAutomationDenied
			}
			proof.Live, _, err = a.proof(ctx, tx, live, o, e)
			if err != nil {
				return err
			}
			if live.Effect.Cost != i.Cost {
				return domain.ErrAutomationDenied
			}
			proof.Control, err = tx.CurrentAutomationControl(ctx, q.Scope)
			if err != nil {
				return err
			}
			proof.Snapshot, err = tx.AutomationSnapshot(ctx, o.Snapshot)
			if err != nil {
				return err
			}
			until, err = tx.CheckReservedAutomation(ctx, i, proof.Live)
			return err
		}, func() error {
			now := a.now()
			if ctx.Err() != nil || now.Before(i.Started) || !now.Before(until) || !now.Before(live.Expires) {
				return domain.ErrAutomationDenied
			}
			auth.proof = &proof
			defer func() { auth.proof = nil }()
			p.sent = true
			return send()
		})
	}
	m := a.maintenance
	r, err := m.named.Maintenance(ctx, m.local, req, auth)
	if err != nil {
		return p.sent, err
	}
	if !p.sent || !r.Matches(req) {
		return p.sent, domain.ErrAutomationDenied
	}
	p.outcome = string(r.Outcome.Status)
	if err = a.retain(p.task.file("result-"+string(id)), r); err != nil {
		return true, err
	}
	if !r.Outcome.Settles(e, id) {
		return true, domain.ErrAutomationDenied
	}
	receipt := domain.AutomationReceipt{Attempt: id, Payload: i.Payload, Observed: a.now().UTC(), Cleanup: &domain.CleanupReceipt{Host: e.Host.ID, Evidence: r.Outcome.Evidence, Maintenance: r.Outcome}}
	return true, a.settle(ctx, i, e, receipt)
}
