package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptrace"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func handBackAction(action domain.AutomationAction) bool {
	return action == domain.ReportHandBack || action == domain.WithdrawApproval || action == domain.MarkRework || action == domain.ClearRework
}

type handBackCall struct {
	effect    domain.AutomationEffect
	challenge automationChallenge
	live      automationAdmission
	intent    domain.AutomationIntent
}

func (a *AutomationController) handBackTarget(ctx context.Context, id domain.Digest) (publish.HandBackTarget, store.RepairSlot, error) {
	var t publish.HandBackTarget
	var slot store.RepairSlot
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		o, err := tx.AutomationOccurrence(ctx, id)
		if err != nil || o.Landing == nil {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
		p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
		if err != nil {
			return err
		}
		project, err := tx.GetProject(ctx, o.Event.Scope.Project)
		if err != nil {
			return err
		}
		slot, _, err = tx.RepairSlot(ctx, o.Event.Scope.RepositoryID, o.Event.PR)
		if err != nil || slot.Occurrence != id || slot.Parked {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
		d, err := tx.LandingDecision(ctx, slot.Decision)
		if err != nil {
			return err
		}
		t = publish.HandBackTarget{Occurrence: o, Holder: p.Holder, Decision: d, Repo: project.Repo}
		return nil
	})
	return t, slot, err
}

func (a *AutomationController) admitRepair(ctx context.Context, slot store.RepairSlot) (automationAdmission, error) {
	var zero automationAdmission
	t, current, err := a.handBackTarget(ctx, slot.Occurrence)
	if err != nil || current != slot || !a.supports(domain.ReportHandBack) {
		return zero, errors.Join(err, domain.ErrAutomationDenied)
	}
	pair, err := t.Confirm(ctx, a.reader())
	if err != nil {
		return zero, err
	}
	o := t.Occurrence
	q := automationChallenge{Scope: o.Event.Scope, Snapshot: o.Snapshot, Operation: "repair", Payload: slot.Confirmation}
	err = a.st.Read(ctx, func(tx *store.ReadTx) error {
		c, err := tx.CurrentAutomationControl(ctx, o.Event.Scope)
		if err != nil {
			return err
		}
		q.Revision = c.Revision
		confirmed, err := tx.LandingConfirmation(ctx, slot.Confirmation)
		if err != nil || confirmed.Swap != pair {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
		return nil
	})
	if err != nil {
		return zero, err
	}
	live, err := a.admit(ctx, q)
	if err != nil || live.Designation != t.Holder || !live.coversEvent(o.Event) {
		return zero, errors.Join(err, domain.ErrAutomationDenied)
	}
	return live, nil
}

func (a *AutomationController) ReportHandBack(ctx context.Context, id domain.Digest) error {
	if !a.supports(domain.ReportHandBack) {
		return domain.ErrAutomationUnsupported
	}
	t, slot, err := a.handBackTarget(ctx, id)
	if err != nil || slot.Confirmation != "" {
		return err
	}
	if err = a.Recover(ctx, t.Holder.Scope); err != nil {
		return err
	}
	err = a.reportAndSwap(ctx, t)
	if err != nil {
		hold := domain.AutomationHold{Scope: t.Holder.Scope, PR: t.Occurrence.Event.PR, Action: domain.ClearRework, Evidence: slot.Decision, NextStep: fmt.Sprintf("Reconcile the report and label history for %s before retrying. Never restore approval to recreate a swap. Reason: %s", t.Decision.Head, t.Decision.Reason)}
		saveCtx := context.WithoutCancel(ctx)
		return errors.Join(err, a.st.WriteInternal(saveCtx, func(tx *store.InternalTx) error { return tx.RaiseAutomationHold(saveCtx, hold) }))
	}
	return nil
}

func (a *AutomationController) reportAndSwap(ctx context.Context, t publish.HandBackTarget) error {
	if err := a.handBackSend(ctx, t, t.Decision.Head, "", domain.ReportHandBack); err != nil {
		return err
	}
	if err := a.handBackSend(ctx, t, t.Decision.Head, "", domain.WithdrawApproval, domain.MarkRework); err != nil {
		return err
	}
	swap, err := t.Confirm(ctx, a.reader())
	if err != nil {
		return err
	}
	return a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.ConfirmHandBack(ctx, swap); err != nil {
			return err
		}
		slot, _, err := tx.RepairSlot(ctx, t.Holder.Scope.RepositoryID, t.Occurrence.Event.PR)
		if err != nil {
			return err
		}
		return tx.CheckRepairBinding(ctx, t.Occurrence, slot.Confirmation)
	})
}

func (a *AutomationController) handBackSend(ctx context.Context, t publish.HandBackTarget, head, rework string, actions ...domain.AutomationAction) error {
	o := t.Occurrence
	if a.mint == nil || a.reader == nil || a.reader() == nil || len(actions) == 0 {
		return domain.ErrAutomationUnsupported
	}
	if _, busy := a.active.LoadOrStore(t.Decision.Occurrence, true); busy {
		return domain.ErrAutomationDenied
	}
	defer a.active.Delete(t.Decision.Occurrence)
	calls := make([]handBackCall, len(actions))
	completed := 0
	var uncertain []domain.AutomationIntent
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		c, err := tx.CurrentAutomationControl(ctx, o.Event.Scope)
		if err != nil {
			return err
		}
		for j, action := range actions {
			e := domain.AutomationEffect{Occurrence: t.Decision.Occurrence, Head: head, Action: action}
			if action == domain.ReportHandBack {
				id, err := domain.AutomationDigest(t.Decision)
				if err != nil {
					return err
				}
				e.Report = &id
			}
			key, err := e.Key()
			if err != nil {
				return err
			}
			history, err := tx.AutomationAttempts(ctx, key)
			if err != nil {
				return err
			}
			payload, err := domain.AutomationDigest(e)
			if err != nil {
				return err
			}
			if len(history) > 0 {
				last := history[len(history)-1]
				if last.Intent.Payload != payload {
					return domain.ErrAutomationDenied
				}
				if last.Receipt == nil {
					uncertain = append(uncertain, last.Intent)
				} else if last.Receipt.Landing != nil {
					completed++
				}
			}
			calls[j] = handBackCall{effect: e, challenge: automationChallenge{Scope: o.Event.Scope, Operation: "dispatch", Revision: c.Revision, Snapshot: o.Snapshot, Payload: payload}}
		}
		return nil
	})
	if err != nil || completed == len(calls) {
		return err
	}
	if len(uncertain) > 0 {
		if actions[0] != domain.WithdrawApproval || len(uncertain)+completed != len(actions) {
			return domain.ErrAutomationDenied
		}
		pair, err := t.Confirm(ctx, a.reader())
		if err != nil {
			return err
		}
		evidence, err := domain.AutomationDigest(pair)
		if err != nil {
			return err
		}
		return a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			for _, i := range uncertain {
				if pair.Removed.Unix() < i.Started.Unix() || pair.Added.Unix() < i.Started.Unix() {
					return domain.ErrAutomationDenied
				}
				id, err := domain.AutomationDigest(i)
				if err != nil {
					return err
				}
				receipt := domain.AutomationReceipt{Attempt: id, Payload: i.Payload, Observed: a.now().UTC(), Landing: &domain.LandingReceipt{ResultHead: head, Evidence: evidence}}
				if _, err = tx.ReconcileAutomation(ctx, receipt); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if completed != 0 {
		return domain.ErrAutomationDenied
	}
	admit := func() error {
		for j := range calls {
			live, err := a.admit(ctx, calls[j].challenge)
			if err != nil {
				return err
			}
			if j > 0 && (live.Fence != calls[0].live.Fence || live.Epoch != calls[0].live.Epoch) {
				return domain.ErrAutomationDenied
			}
			calls[j].live = live
		}
		return nil
	}
	if err = admit(); err != nil {
		return err
	}
	token, err := a.mint(ctx, t.Repo, t.Holder, actions[0])
	rights, rightsErr := publish.AutomationPermissions(actions[0])
	if err != nil || rightsErr != nil || token.Permissions != rights || token.Token.Reveal() == "" || token.Repo != t.Repo || token.RepositoryID != o.Event.Scope.RepositoryID || token.RegistrationID != t.Holder.AppID || token.InstallationID != t.Holder.AppInstallationID {
		return domain.ErrAutomationDenied
	}
	err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for j := range calls {
			call := &calls[j]
			proof, repo, err := a.proof(ctx, &tx.ReadTx, call.live, o, call.effect)
			if err != nil || repo != t.Repo {
				return errors.Join(err, domain.ErrAutomationDenied)
			}
			key, err := call.effect.Key()
			if err != nil {
				return err
			}
			call.intent, err = tx.StartAutomationAttempt(ctx, key, call.live.Effect.Cost, proof)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	sent := false
	wrote := make(chan struct{}, 1)
	sendCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) {
		select {
		case wrote <- struct{}{}:
		default:
		}
	}})
	dispatch := func(send func() error) error {
		if err := admit(); err != nil {
			return err
		}
		a.mu.Lock()
		validUntil := token.ExpiresAt
		result := make(chan error, 1)
		err := a.st.WithAutomationDispatch(ctx, func(tx *store.ReadTx) error {
			if err := tx.RequireUnattendedOperationOpen(ctx); err != nil {
				return err
			}
			for _, call := range calls {
				proof, repo, err := a.proof(ctx, tx, call.live, o, call.effect)
				if err != nil || repo != t.Repo || call.live.Effect.Cost != call.intent.Cost {
					return errors.Join(err, domain.ErrAutomationDenied)
				}
				until, err := tx.CheckReservedAutomation(ctx, call.intent, proof)
				if err != nil {
					return err
				}
				for _, end := range []time.Time{until, call.live.Expires} {
					if end.Before(validUntil) {
						validUntil = end
					}
				}
			}
			return nil
		}, func() error {
			if !a.now().Before(validUntil) || ctx.Err() != nil {
				return domain.ErrAutomationDenied
			}
			for len(wrote) > 0 {
				<-wrote
			}
			sent = true
			go func() { result <- send() }()
			select {
			case <-wrote:
			case err := <-result:
				result <- err
			}
			return nil
		})
		a.mu.Unlock()
		if err != nil {
			return err
		}
		return <-result
	}
	evidence, err := t.Send(sendCtx, a.reader(), token, actions[0], head, rework, dispatch)
	if sent && err != nil {
		return err
	}
	saveCtx := context.WithoutCancel(ctx)
	saveErr := a.st.WriteInternal(saveCtx, func(tx *store.InternalTx) error {
		for _, call := range calls {
			id, e := domain.AutomationDigest(call.intent)
			if e != nil {
				return e
			}
			r := domain.AutomationReceipt{Attempt: id, Payload: call.intent.Payload, Observed: a.now().UTC()}
			if sent {
				r.Landing = &domain.LandingReceipt{ResultHead: head, Evidence: evidence}
			} else {
				r.Absence = &id
			}
			if _, e = tx.ReconcileAutomation(saveCtx, r); e != nil {
				return e
			}
		}
		return nil
	})
	return errors.Join(err, saveErr)
}

func (a *AutomationController) clearHandBack(ctx context.Context, ready domain.ReadyItemPRBinding, slot store.RepairSlot) error {
	t, current, err := a.handBackTarget(ctx, slot.Occurrence)
	if err != nil || current != slot || !slot.Consumed {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	if err = a.Recover(ctx, t.Holder.Scope); err != nil {
		return err
	}
	var c domain.LandingConfirmation
	err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		c, err = tx.LandingConfirmation(ctx, slot.Confirmation)
		if err != nil {
			return err
		}
		return tx.PrepareReworkRemoval(ctx, ready, slot)
	})
	if err != nil {
		return err
	}
	if !a.supports(domain.ClearRework) {
		return domain.ErrAutomationUnsupported
	}
	retired, err := t.ReworkRetired(ctx, a.reader(), ready.HeadSHA, c.Swap.Rework)
	if err != nil || retired {
		return err
	}
	return a.handBackSend(ctx, t, ready.HeadSHA, c.Swap.Rework, domain.ClearRework)
}
