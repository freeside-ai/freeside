package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type landingUpdate struct {
	Candidate  landingCandidate
	Intent     domain.AutomationIntent
	Transition domain.LandingTransition
	Proposed   []domain.LandingTreeChange
	Exclusions []string
}

func canRetryLanding(ctx context.Context, tx *store.ReadTx, p *landingPass, b automationWork) bool {
	s := p.snap.selection
	if s.Occurrence == "" || len(b.unknown) != 0 {
		return false
	}
	work, err := tx.UnfinishedAutomation(ctx, s.Occurrence)
	if err != nil || len(work) != len(b.unfinished) {
		return false
	}
	o, err := tx.AutomationOccurrence(ctx, s.Occurrence)
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(work, func(w store.AutomationWork) bool {
		key, err := transferEffectKey(o.Event, w.Effect)
		return err != nil || w.Effect.Update == nil && w.Effect.Merge == nil || w.RetryAt == nil || w.Exhausted || !slices.Contains(b.unfinished, key)
	})
}

func (l *landingRefresh) authorize(ctx context.Context, tx *store.ReadTx, live automationAdmission, e domain.AutomationEffect) (domain.AutomationProof, error) {
	var zero domain.AutomationProof
	if err := l.current(ctx, tx, live); err != nil {
		return zero, err
	}
	x := live.Effect
	if x == nil || !slices.Equal(x.Changes.Proposed, l.chosen.Proposed) || !slices.Equal(x.Changes.Integrated, l.replay.Changes) {
		return zero, domain.ErrAutomationDenied
	}
	proof, repo, err := l.automation.proof(ctx, tx, live, l.chosen.Occurrence, e)
	if err != nil || repo != l.watch.Repo {
		return zero, errors.Join(err, domain.ErrAutomationDenied)
	}
	return proof, nil
}

func (l *landingRefresh) start(ctx context.Context, tx *store.InternalTx, e domain.AutomationEffect, cost int64, proof domain.AutomationProof) (intent domain.AutomationIntent, id domain.Digest, err error) {
	if err = tx.PinLandingPolicy(ctx, *l.chosen); err != nil {
		return intent, "", err
	}
	key, err := e.Key()
	if err != nil {
		return intent, "", err
	}
	attempts, err := tx.AutomationAttempts(ctx, key)
	if err != nil {
		return intent, "", err
	}
	if len(attempts) == 0 {
		err = tx.RecordAutomationEffect(ctx, e)
	} else {
		err = tx.ReplaceAutomationEffect(ctx, e, attempts[len(attempts)-1].Intent.Payload)
	}
	if err != nil {
		return intent, "", err
	}
	if intent, err = tx.StartAutomationAttempt(ctx, key, cost, proof); err != nil {
		return intent, "", err
	}
	id, err = domain.AutomationDigest(intent)
	return intent, id, err
}

func (l *landingRefresh) reserve(ctx context.Context, tx *store.InternalTx, live automationAdmission, e domain.AutomationEffect, c landingCandidate) (domain.AutomationIntent, error) {
	var zero domain.AutomationIntent
	proof, err := l.authorize(ctx, &tx.ReadTx, live, e)
	if err != nil {
		return zero, err
	}
	intent, id, err := l.start(ctx, tx, e, live.Effect.Cost, proof)
	if err != nil {
		return zero, err
	}
	step := domain.LandingStep{Attempt: id, Tip: l.selected.Tip, TipRecipe: l.recipe, Head: c.Head, Tree: c.Tree, Changes: l.replay.Changes}
	if err = tx.RecordLandingStep(ctx, step); err != nil {
		return zero, err
	}
	changes, err := domain.AutomationDigest(step)
	if err != nil {
		return zero, err
	}
	tr := domain.LandingTransition{Occurrence: e.Occurrence, Sequence: int64(len(l.chosen.Pushes) + 1), Predecessor: e.Head, ActorID: l.pin.Holder.BotID, Head: step.Head, Tip: step.Tip, TreeChanges: changes}
	base := domain.BaseRevision{Repo: l.watch.Repo, RepositoryID: l.watch.Scope.RepositoryID, BaseRef: l.inventory.Target.Branch, BaseSHA: step.Tip}
	if b := l.chosen.Occurrence.Landing.Binding; b != nil {
		base.BaseRef = b.BaseRef
	}
	if err = recordLandingChecks(ctx, tx, l.profile, proof.Bounds, base, l.recipe, &tr); err != nil {
		return zero, err
	}
	return intent, keepLanding(ctx, tx, "push/"+string(id), landingUpdate{c, intent, tr, l.chosen.Proposed, l.chosen.Protected})
}

func (l *landingRefresh) dispatch(ctx context.Context, c landingCandidate) error {
	a := l.automation
	s := l.selected
	e := domain.AutomationEffect{Occurrence: s.Occurrence, Action: domain.UpdatePRRef, Head: s.Head, Update: &domain.AutomationRefUpdate{Ref: l.pull.HeadRef, NewHead: c.Head}}
	payload, err := domain.AutomationDigest(e)
	if err != nil {
		return err
	}
	if _, busy := a.active.LoadOrStore(s.Occurrence, true); busy {
		return store.ErrStaleWrite
	}
	defer a.active.Delete(s.Occurrence)
	q := automationChallenge{Scope: l.watch.Scope, Operation: "dispatch", Revision: s.ControlRevision, Payload: payload, Snapshot: l.chosen.Occurrence.Snapshot}
	live, err := a.admit(ctx, q)
	if err != nil {
		return err
	}
	var intent domain.AutomationIntent
	if err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		intent, err = l.reserve(ctx, tx, live, e, c)
		return err
	}); err != nil {
		return err
	}
	sent := false
	send := func() error {
		h := l.pin.Holder
		token, err := a.mint(ctx, l.watch.Repo, h, e.Action)
		if err != nil || token.RegistrationID != h.AppID || token.InstallationID != h.AppInstallationID {
			return domain.ErrAutomationDenied
		}
		return l.landing.git.PushLanding(ctx, l.checkout, token, e, func(push func() error) error {
			fresh, err := l.fresh(ctx)
			if err != nil {
				return err
			}
			final, err := a.admit(ctx, q)
			if err != nil {
				return err
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			var until time.Time
			return a.st.WithAutomationDispatch(ctx, func(tx *store.ReadTx) error {
				proof, err := l.authorize(ctx, tx, final, e)
				if err != nil || intent.Cost != final.Effect.Cost {
					return errors.Join(err, domain.ErrAutomationDenied)
				}
				until, err = tx.CheckReservedAutomation(ctx, intent, proof)
				return err
			}, func() error {
				now := a.now()
				if ctx.Err() != nil || now.Before(intent.Started) || !now.Before(until) || !now.Before(l.deadline) || !now.Before(token.ExpiresAt) || !now.Before(fresh.Expires) || !now.Before(final.Expires) {
					return domain.ErrAutomationDenied
				}
				if err := push(); err != nil {
					return err
				}
				sent = true
				return nil
			})
		})
	}
	err = send()
	if sent {
		return err
	}
	id, digestErr := domain.AutomationDigest(intent)
	if digestErr != nil {
		return digestErr
	}
	absence, digestErr := domain.AutomationDigest(struct{ NotSent domain.Digest }{id})
	if digestErr != nil {
		return digestErr
	}
	return errors.Join(err, a.settle(context.WithoutCancel(ctx), intent, e, domain.AutomationReceipt{Attempt: id, Payload: payload, Absence: &absence, Observed: a.now().UTC()}))
}

func (r *ActiveResourceReconciler) recoverLanding(ctx context.Context, w publish.AutomationWatch, snap automationSnapshot, pulls []publish.AutomationPull) error {
	a, s := r.automation, snap.selection
	var slot store.RepairSlot
	var u landingUpdate
	var o domain.AutomationOccurrence
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		slot, _, err = tx.RepairSlot(ctx, w.Scope.RepositoryID, s.PR)
		if err != nil || slot.Occurrence != s.Occurrence || slot.Decision != "" || slot.Push == "" {
			return err
		}
		history, err := tx.LandingTransitions(ctx, s.Occurrence)
		if err != nil {
			return err
		}
		if len(history) > 0 {
			last, err := tx.PreviousLandingStep(ctx, history[len(history)-1])
			if err != nil || last.Attempt == slot.Push {
				return err
			}
		}
		o, err = tx.AutomationOccurrence(ctx, s.Occurrence)
		if err != nil {
			return err
		}
		entry, err := tx.GetInbox(ctx, "landing/v1/push/"+string(slot.Push))
		if err != nil {
			return err
		}
		return json.Unmarshal(entry.Payload, &u)
	})
	if err != nil || slot.Occurrence != s.Occurrence {
		return err
	}
	if slot.Decision != "" && slot.Confirmation == "" {
		return a.ReportHandBack(ctx, s.Occurrence)
	}
	if o.Landing == nil {
		return nil
	}
	if _, busy := a.active.Load(s.Occurrence); busy {
		return store.ErrStaleWrite
	}
	if err = a.Recover(ctx, w.Scope); err != nil {
		return err
	}
	open, err := openPullDigest(pulls)
	if err != nil {
		return err
	}
	live, err := a.admit(ctx, automationChallenge{Scope: w.Scope, Operation: "landing-observe", Revision: snap.control.Revision, Snapshot: o.Snapshot, Payload: open})
	if err != nil {
		return err
	}
	i := live.Landing
	pos := slices.IndexFunc(pulls, func(p publish.AutomationPull) bool { return p.Number == s.PR })
	if pos < 0 || i == nil || i.OpenPulls != open || i.Holder != live.Designation || live.Designation != snap.control.Designation {
		return store.ErrStaleWrite
	}
	p := pulls[pos]
	if !p.Open {
		if a.reader == nil {
			return domain.ErrAutomationUnsupported
		}
		reader := a.reader()
		if reader == nil {
			return domain.ErrAutomationUnsupported
		}
		p, err = reader.ClosedLanding(ctx, w, p)
		if err != nil {
			return err
		}
	}
	witness := i.Grants[s.Event]
	grant, err := a.witnessedGrant(live, witness.Grant)
	if err != nil || grant != s.GrantEvidence || p.HeadRef != o.Landing.HeadRef || p.BaseRef != o.Landing.BaseRef || p.HeadRepositoryID != w.Scope.RepositoryID || !witness.ConfirmsPush(p, i.Holder.BotID, u.Transition.Sequence) {
		return errors.Join(err, store.ErrStaleWrite)
	}
	return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		current, _, err := tx.RepairSlot(ctx, w.Scope.RepositoryID, s.PR)
		if err != nil || current.Push != slot.Push {
			return err
		}
		if !p.Open {
			for _, event := range pullEvents(w, p, a.now()) {
				if err := tx.ObserveAutomation(ctx, event, nil); err != nil {
					return err
				}
			}
		}
		return reconcileLandingPush(ctx, tx, u, witness.Pushes[:u.Transition.Sequence], a.now().UTC())
	})
}

func reconcileLandingPush(ctx context.Context, tx *store.InternalTx, u landingUpdate, pushes []domain.AutomationEvent, now time.Time) error {
	tr := u.Transition
	s := u.Candidate.Selection
	id, err := domain.AutomationDigest(u.Intent)
	if err != nil {
		return err
	}
	o, err := tx.AutomationOccurrence(ctx, tr.Occurrence)
	if err != nil {
		return err
	}
	e, err := tx.AutomationPayload(ctx, u.Intent.Payload)
	if err != nil {
		return err
	}
	history, err := tx.LandingTransitions(ctx, tr.Occurrence)
	if err != nil {
		return err
	}
	if e.Update == nil || o.Landing == nil || e.Update.Ref != o.Landing.HeadRef || e.Occurrence != s.Occurrence || tr.Occurrence != s.Occurrence || tr.Head != e.Update.NewHead || tr.Predecessor != e.Head || tr.Tip != s.Tip || tr.Sequence != int64(len(history)+1) || len(pushes) != len(history)+1 {
		return store.ErrStaleWrite
	}
	pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return err
	}
	position := o.Event.Position
	for n, event := range pushes {
		stored, err := tx.AutomationEvent(ctx, o.Event.Scope, event.ID)
		if err != nil {
			return err
		}
		next := tr
		if n < len(history) {
			next = history[n]
		}
		if !reflect.DeepEqual(event, stored) || event.PR != o.Event.PR || event.Scope != o.Event.Scope || event.Position <= position || event.Push == nil || *event.Push != (domain.AutomationPush{Before: next.Predecessor, After: next.Head, ActorID: pin.Holder.BotID}) {
			return domain.ErrAutomationDenied
		}
		position = event.Position
	}
	push := pushes[len(history)]
	if push.At.Unix() < u.Intent.Started.Unix() || push.At.After(now) {
		return domain.ErrAutomationDenied
	}
	evidence, err := domain.AutomationDigest(push)
	if err != nil {
		return err
	}
	attempts, err := tx.AutomationAttempts(ctx, u.Intent.Obligation)
	if err != nil || len(attempts) == 0 {
		return errors.Join(err, store.ErrStaleWrite)
	}
	last := attempts[len(attempts)-1]
	if last.Intent != u.Intent {
		return store.ErrStaleWrite
	}
	if last.Receipt != nil {
		if last.Receipt.Landing == nil || last.Receipt.Landing.Evidence != evidence || !last.Receipt.Matches(u.Intent, e) {
			return domain.ErrAutomationDenied
		}
	} else {
		receipt := domain.AutomationReceipt{Attempt: id, Payload: u.Intent.Payload, Observed: now, Landing: &domain.LandingReceipt{Evidence: evidence, ResultHead: tr.Head}}
		if _, err = tx.ReconcileAutomation(ctx, receipt); err != nil {
			return err
		}
	}
	return tx.AppendLandingTransition(ctx, tr)
}
