package daemoncompose

import (
	"context"
	"slices"
	"time"

	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/repocleanup"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const shownEndedCleanups = 20

type cleanupObligationStatus struct {
	ID        domain.Digest
	Action    domain.AutomationAction
	Child     int    `json:",omitempty"`
	Tracker   int    `json:",omitempty"`
	Branch    string `json:",omitempty"`
	State     string
	Reason    string        `json:",omitempty"`
	Attempt   domain.Digest `json:",omitempty"`
	Unblocked []string      `json:",omitempty"`
}

type repositoryCleanupStatus struct {
	PR             int
	Occurrence     domain.Digest
	State          string
	Pending        domain.Digest `json:",omitempty"`
	Since, Checked *time.Time    `json:",omitempty"`
	Obligations    []cleanupObligationStatus
}

func (e cleanupEffect) describe(s *cleanupObligationStatus, now time.Time) {
	switch {
	case e.confirmed:
		s.State, s.Reason = "confirmed", ""
	case e.uncertain:
		s.State, s.Reason = "uncertain", "reconcile the outstanding attempt"
	case repocleanup.State(s.State).Settled():
	case e.exhausted:
		s.State, s.Reason = string(repocleanup.Held), "attempt limit reached"
	case e.retryAt != nil && now.Before(*e.retryAt):
		s.State, s.Reason = string(repocleanup.Waiting), "waiting for retry backoff"
	}
}

func (a *AutomationController) repositoryBacklog(ctx context.Context, tx *store.ReadTx, backlog *automationWork, o domain.AutomationOccurrence, id domain.Digest, work []store.AutomationWork, transferred map[domain.Digest]bool) error {
	effects, err := cleanupEffects(ctx, tx, o, id, transferred)
	if err != nil {
		return err
	}
	attempts := map[domain.Digest]domain.Digest{}
	for _, w := range work {
		if w.Uncertain == nil {
			continue
		}
		if attempts[w.Uncertain.Obligation], err = domain.AutomationDigest(w.Uncertain); err != nil {
			return err
		}
	}
	record, known := a.cleanupRecord(id, o.Event.PR)
	status := repositoryCleanupStatus{PR: o.Event.PR, Occurrence: id, State: "incomplete"}
	if known {
		status.Since, status.Checked = &record.Since, &record.Checked
		if record.Complete {
			status.State = "complete"
		}
	}
	listed := map[domain.Digest]bool{}
	open := 0
	add := func(b repocleanup.Obligation, e cleanupEffect, key domain.Digest) error {
		listed[key] = true
		moved, err := transferEffectKey(o.Event, obligationEffect(o, id, b))
		if err != nil {
			return err
		}
		e.confirmed = e.confirmed || transferred[moved] && !e.uncertain
		s := cleanupObligationStatus{
			ID: moved, Action: b.Action, Child: b.Child, Tracker: b.Tracker, Branch: b.Branch,
			State: string(b.State), Reason: b.Reason, Attempt: attempts[key], Unblocked: b.Unblocked,
		}
		e.describe(&s, a.now())
		status.Obligations = append(status.Obligations, s)
		switch {
		case b.State.Settled() && !e.uncertain:
			if e.payload != "" && !e.confirmed {
				backlog.drop(key)
			}
		case !e.confirmed:
			open++
			if e.payload == "" {
				backlog.unfinished = append(backlog.unfinished, moved)
			}
		}
		return nil
	}
	for _, b := range record.Obligations {
		key, err := obligationEffect(o, id, b).Key()
		if err != nil {
			return err
		}
		if err = add(b, effects[key], key); err != nil {
			return err
		}
	}
	stored, err := tx.AutomationEffects(ctx, id)
	if err != nil {
		return err
	}
	for _, e := range stored {
		if !cleanupAction(e.Action) {
			continue
		}
		key, err := e.Key()
		if err != nil {
			return err
		}
		if listed[key] {
			continue
		}
		b := repocleanup.Obligation{Action: e.Action, Decision: repocleanup.Decision{State: repocleanup.Ready}}
		switch {
		case e.Retarget != nil:
			b.Child = e.Retarget.Number
		case e.Tracker != nil:
			b.Tracker = e.Tracker.Number
		case e.Branch != nil:
			b.Branch = *e.Branch
		}
		if err = add(b, effects[key], key); err != nil {
			return err
		}
	}
	if status.State != "complete" {
		pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
		if err != nil {
			return err
		}
		latest, err := tx.LatestAutomationControl(ctx, o.Event.Scope.RepositoryID, o.Event.Scope.Role)
		if err != nil {
			return err
		}
		if pin.Holder != latest.Designation {
			status.State = "transferred"
		} else if open == 0 {
			if status.Pending, err = a.pendingCleanup(ctx, tx, o, pin, transferred); err != nil {
				return err
			}
			if status.Pending != "" {
				backlog.unfinished = append(backlog.unfinished, status.Pending)
			}
		}
	}
	backlog.repository = append(backlog.repository, status)
	return nil
}

func (w *automationWork) drop(key domain.Digest) {
	if w.dropped == nil {
		w.dropped = map[domain.Digest]bool{}
	}
	w.dropped[key] = true
}

func (a *AutomationController) pendingCleanup(ctx context.Context, tx *store.ReadTx, o domain.AutomationOccurrence, pin domain.AutomationSnapshot, transferred map[domain.Digest]bool) (domain.Digest, error) {
	idle := len(pin.Grants) > 0
	for _, gid := range pin.Grants {
		g, err := tx.AutomationGrant(ctx, gid)
		if err != nil {
			return "", err
		}
		p, err := a.cleanupPolicy(g.Bounds.Policy)
		idle = idle && err == nil && p.Idle()
	}
	if idle {
		return "", nil
	}
	episode, err := transferEventID(o.Event)
	if err != nil {
		return "", err
	}
	key, err := domain.AutomationDigest(struct {
		Episode domain.Digest `json:"episode"`
		Kind    string        `json:"kind"`
	}{episode, "repository_cleanup"})
	if err != nil || transferred[key] {
		return "", err
	}
	return key, nil
}

func shownCleanups(all []repositoryCleanupStatus) []repositoryCleanupStatus {
	var out []repositoryCleanupStatus
	ended := 0
	for _, s := range slices.Backward(all) {
		if s.State != "incomplete" {
			ended++
			if ended > shownEndedCleanups {
				continue
			}
		}
		out = append(out, s)
	}
	slices.Reverse(out)
	return out
}

func (a *AutomationController) cleanupHolds(s domain.AutomationScope) []string {
	policy, err := a.scopePolicy(s)
	var holds []string
	if err != nil {
		holds = append(holds, "cleanup policy missing or different from the consent")
	}
	if (err != nil || policy.Trackers != nil) && cp.Supported() != nil {
		holds = append(holds, "tracker evaluator host unsupported")
	}
	return holds
}
