package signet

import (
	"context"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (v *AutomationRoleStatus) loadEvidence(ctx context.Context, tx *store.ReadTx, scope domain.AutomationScope, now time.Time) error {
	p, err := tx.AutomationProgress(ctx, scope)
	if err != nil {
		return err
	}
	if p.Scope != scope {
		return domain.ErrAutomationDenied
	}
	if p.Revision > 0 {
		v.Progress = &AutomationProgressStatus{Revision: p.Revision, Cutoff: p.Cutoff, Through: p.Through, Gaps: []AutomationGap{}}
		for _, gap := range p.Gaps {
			v.ProgressFreshness = "partial"
			v.Progress.Gaps = append(v.Progress.Gaps, AutomationGap{First: gap.First, Last: gap.Last})
		}
		events, err := tx.AutomationEvents(ctx, scope)
		if err != nil {
			return err
		}
		for _, event := range events {
			if event.Scope != scope {
				return domain.ErrAutomationDenied
			}
			if event.Position <= p.Through {
				v.Progress.LastEventAt = &event.At
			}
		}
	}
	notices, err := tx.AutomationHolds(ctx, scope)
	if err != nil {
		return err
	}
	for _, n := range notices {
		h := n.Hold
		if h.Scope != scope {
			return domain.ErrAutomationDenied
		}
		v.Attention = append(v.Attention, AutomationAttention{
			PR: h.PR, Action: h.Action, HostID: automationHostID(h.Host), Evidence: h.Evidence,
			Dismissed: n.Dismissed, NextStep: "review_evidence",
		})
	}
	occurrences, err := tx.AutomationOccurrences(ctx, scope)
	if err != nil {
		return err
	}
	for _, o := range occurrences {
		if o.Event.Scope != scope {
			return domain.ErrAutomationDenied
		}
		item, err := automationHistory(ctx, tx, o, now)
		if err != nil {
			return err
		}
		v.History = append(v.History, item)
		for _, e := range item.Effects {
			switch e.State {
			case "uncertain":
				v.Activity = "uncertain"
			case "pending", "waiting":
				if v.Activity != "uncertain" {
					v.Activity = e.State
				}
			}
		}
	}
	return nil
}

func automationHistory(ctx context.Context, tx *store.ReadTx, o domain.AutomationOccurrence, now time.Time) (AutomationHistory, error) {
	var item AutomationHistory
	id, err := domain.AutomationDigest(o)
	if err != nil {
		return item, err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return item, err
	}
	if p.Holder.Scope != o.Event.Scope {
		return item, domain.ErrAutomationDenied
	}
	pin, err := automationPin(ctx, tx, p)
	if err != nil {
		return item, err
	}
	item = AutomationHistory{
		OccurrenceID: id, PR: o.Event.PR, Event: o.Event.Kind, EventAt: o.Event.At, Pin: pin,
		Verification: []AutomationVerification{}, Advice: []AutomationAdviceStatus{}, Effects: []AutomationEffectStatus{},
	}
	if o.Landing != nil {
		item.Head = o.Event.Approval.Head
		item.Evidence = o.Landing.Proof
	} else {
		item.Head = o.Event.Merge.HeadSHA
		item.MergeCommit = &o.Event.Merge.MergeCommitSHA
		item.Evidence = o.Cleanup.Proof
	}
	transitions, err := tx.LandingTransitions(ctx, id)
	if err != nil {
		return item, err
	}
	for _, t := range transitions {
		item.Verification = append(item.Verification, AutomationVerification{
			Sequence: t.Sequence, Head: t.Head, Verification: t.Verification, Review: t.Review, HandBack: t.HandBack,
			Rework: t.Rework, Tip: t.Tip,
		})
	}
	advice, err := tx.AutomationAdvice(ctx, id)
	if err != nil {
		return item, err
	}
	for _, a := range advice {
		item.Advice = append(item.Advice, AutomationAdviceStatus{Facts: a.Facts, Usage: a.Usage, WaitUntil: a.WaitUntil})
	}
	unfinished, err := tx.UnfinishedAutomation(ctx, id)
	if err != nil {
		return item, err
	}
	work := make(map[domain.Digest]store.AutomationWork)
	for _, w := range unfinished {
		key, err := w.Effect.Key()
		if err != nil {
			return item, err
		}
		work[key] = w
	}
	effects, err := tx.AutomationEffects(ctx, id)
	if err != nil {
		return item, err
	}
	for _, e := range effects {
		key, err := e.Key()
		if err != nil {
			return item, err
		}
		history, err := tx.AutomationAttempts(ctx, key)
		if err != nil {
			return item, err
		}
		status := AutomationEffectStatus{
			Obligation: key, Action: e.Action, Head: e.Head, HostID: automationHostID(e.Host), State: "pending",
			Attempts: []AutomationAttemptStatus{},
		}
		if e.Tracker != nil {
			status.TrackerNumber = &e.Tracker.Number
		}
		if e.Retarget != nil {
			status.ChildPR = &e.Retarget.Number
		}
		if e.Job != nil {
			status.CIRunID, status.CIJobID = &e.Job.RunID, &e.Job.JobID
		}
		if e.Merge != nil {
			status.Tip = &e.Merge.Tip
		}
		if e.Update != nil {
			status.NewHead = &e.Update.NewHead
		}
		for _, a := range history {
			attempt, err := automationAttempt(ctx, tx, a)
			if err != nil {
				return item, err
			}
			status.Attempts = append(status.Attempts, attempt)
		}
		if w, ok := work[key]; ok {
			switch {
			case w.Uncertain != nil:
				status.State = "uncertain"
			case w.Exhausted:
				status.State = "exhausted"
			case w.RetryAt != nil && now.Before(*w.RetryAt):
				status.State = "waiting"
				status.RetryAt = w.RetryAt
			}
		} else if len(history) > 0 && status.Attempts[len(history)-1].Outcome == "confirmed" {
			status.State = "confirmed"
		}
		item.Effects = append(item.Effects, status)
	}
	return item, nil
}

func automationAttempt(ctx context.Context, tx *store.ReadTx, a store.AutomationAttempt) (AutomationAttemptStatus, error) {
	payload, err := tx.AutomationPayload(ctx, a.Intent.Payload)
	if err != nil {
		return AutomationAttemptStatus{}, err
	}
	id, err := domain.AutomationDigest(a.Intent)
	if err != nil {
		return AutomationAttemptStatus{}, err
	}
	status := AutomationAttemptStatus{
		GrantID: a.Intent.Grant, AttemptID: id, Head: payload.Head, Started: a.Intent.Started, Outcome: "uncertain",
	}
	if payload.Merge != nil {
		status.Tip = &payload.Merge.Tip
	}
	if payload.Update != nil {
		status.NewHead = &payload.Update.NewHead
	}
	if r := a.Receipt; r != nil {
		status.Observed = &r.Observed
		switch {
		case r.Absence != nil:
			status.Outcome = "absent"
			status.Evidence = r.Absence
		case r.Landing != nil:
			status.Outcome = "confirmed"
			status.Evidence = &r.Landing.Evidence
		case r.Cleanup != nil:
			status.Outcome = "confirmed"
			status.Evidence = &r.Cleanup.Evidence
		}
	}
	return status, nil
}
