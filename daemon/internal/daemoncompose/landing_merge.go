package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptrace"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type landingMerge struct {
	Candidate landingCandidate
	Intent    domain.AutomationIntent
	Title     string
}

type pendingMerge struct {
	landingMerge
	attempt domain.Digest
	effect  domain.AutomationEffect
	pr      int
	holder  domain.AutomationHolder
}

func unconfirmedMerge(attempt domain.Digest) string {
	return fmt.Sprintf("Merge attempt %s has no confirmed result. The daemon sends no second request. Inspect the pull request on GitHub, and supply a signed receipt if it stays open", attempt)
}

func (p pendingMerge) reason() string {
	return fmt.Sprintf("PR #%d: %s", p.pr, unconfirmedMerge(p.attempt))
}

func (a *AutomationController) pendingMerges(ctx context.Context, tx *store.ReadTx, unknown map[domain.Digest]store.AutomationWork) ([]pendingMerge, error) {
	var out []pendingMerge
	for id, w := range unknown {
		if w.Effect.Action != domain.MergePR {
			continue
		}
		o, err := tx.AutomationOccurrence(ctx, w.Effect.Occurrence)
		if err != nil {
			return nil, err
		}
		pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
		if err != nil {
			return nil, err
		}
		p := pendingMerge{attempt: id, effect: w.Effect, pr: o.Event.PR, holder: pin.Holder}
		entry, err := tx.GetInbox(ctx, "landing/v1/merge/"+string(id))
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(entry.Payload, &p.landingMerge); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b pendingMerge) int { return strings.Compare(string(a.attempt), string(b.attempt)) })
	return out, nil
}

func (a *AutomationController) scopeMerges(ctx context.Context, tx *store.ReadTx, s domain.AutomationScope) ([]pendingMerge, error) {
	unknown, err := a.unknownAutomation(ctx, tx, s)
	if err != nil {
		return nil, err
	}
	return a.pendingMerges(ctx, tx, unknown)
}

func (l *landingRefresh) mergeRetry(ctx context.Context) error {
	return l.Store.Read(ctx, func(tx *store.ReadTx) error {
		work, err := tx.UnfinishedAutomation(ctx, l.selected.Occurrence)
		if err != nil {
			return err
		}
		for _, w := range work {
			if w.Effect.Action == domain.MergePR && w.RetryAt != nil && l.Now().Before(*w.RetryAt) {
				return publish.LandingMergeHold("The last merge attempt did not merge. Correct any refusal on GitHub. The daemon retries after " + w.RetryAt.UTC().Format(time.RFC3339))
			}
		}
		return nil
	})
}

func (l *landingRefresh) authorizeMerge(ctx context.Context, tx *store.ReadTx, live automationAdmission, e domain.AutomationEffect) (domain.AutomationProof, error) {
	project, err := StoredProjectAuthority(ctx, tx, l.watch.Scope.Project)
	if err != nil {
		return domain.AutomationProof{}, err
	}
	for _, check := range operations.AutomationPreflight(live.Designation, project.BaseRef, live.Probe) {
		if check.Operation == string(domain.MergePR) && len(check.Denied) > 0 {
			return domain.AutomationProof{}, publish.LandingMergeHold(check.Hold())
		}
	}
	return l.authorize(ctx, tx, live, e)
}

func (l *landingRefresh) mergeReady(ctx context.Context, m *publish.LandingMerger, token publish.InstallationToken) (string, error) {
	s := l.selected
	l.failure = "Make the base branch's live rules readable to the designated App. Do not widen its merge token"
	rules, err := m.Rules(ctx, l.watch, l.inventory.Target.Branch)
	if err != nil {
		return "", err
	}
	if reason := l.inventory.Grants[s.Event].MergeHold(rules, l.facts); reason != "" {
		return "", publish.LandingMergeHold(reason)
	}
	l.failure = "Make the repository merge settings readable to the designated App. Do not widen its merge token"
	if err = m.Settings(ctx, l.watch, token); err != nil {
		return "", err
	}
	l.failure = "Refresh the pull request before merging it"
	pull, err := m.Pull(ctx, l.watch, s.PR)
	if err != nil || !pull.Open || pull.Head != s.Head || pull.HeadRef != l.pull.HeadRef || pull.BaseRef != l.pull.BaseRef {
		return "", errors.Join(err, store.ErrStaleWrite)
	}
	return publish.LandingMergeTitle(pull.Title, s.PR)
}

func (l *landingRefresh) reserveMerge(ctx context.Context, tx *store.InternalTx, live automationAdmission, e domain.AutomationEffect, c landingCandidate, title string) (domain.AutomationIntent, error) {
	var zero domain.AutomationIntent
	proof, err := l.authorizeMerge(ctx, &tx.ReadTx, live, e)
	if err != nil {
		return zero, err
	}
	intent, id, err := l.start(ctx, tx, e, live.Effect.Cost, proof)
	if err != nil {
		return zero, err
	}
	if err = keepLanding(ctx, tx, "merge/"+string(id), landingMerge{c, intent, title}); err != nil {
		return zero, err
	}
	binding := l.chosen.Occurrence.Landing.Binding
	if binding == nil || len(l.chosen.Pushes) == 0 {
		return intent, nil
	}
	l.failure = "Verify the completion evidence for the head the daemon updated"
	credit := domain.WorkUnitLandingProof{UnitID: binding.UnitID, Occurrence: e.Occurrence, Proposed: l.chosen.Proposed, Exclusions: l.chosen.Protected, MergeAttempt: id}
	return intent, recordLandingCredit(ctx, tx, credit)
}

func recordLandingCredit(ctx context.Context, tx *store.InternalTx, credit domain.WorkUnitLandingProof) error {
	history, err := tx.LandingTransitions(ctx, credit.Occurrence)
	if err != nil {
		return err
	}
	for _, t := range history {
		id, err := domain.AutomationDigest(t)
		if err != nil {
			return err
		}
		credit.Transitions = append(credit.Transitions, id)
	}
	return tx.RecordWorkUnitLandingProof(ctx, credit)
}

func (l *landingRefresh) merge(ctx context.Context, c landingCandidate) (err error) {
	defer func() {
		var hold publish.LandingMergeHold
		if errors.As(err, &hold) {
			l.failure = string(hold)
		}
	}()
	a, s, h := l.automation, l.selected, l.pin.Holder
	l.failure = "The merge client is unavailable. Finish daemon startup and repeat preflight"
	if !a.supports(domain.MergePR) {
		return domain.ErrAutomationUnsupported
	}
	if err = l.mergeRetry(ctx); err != nil {
		return err
	}
	m := a.merger(h)
	e := domain.AutomationEffect{Occurrence: s.Occurrence, Action: domain.MergePR, Head: s.Head, Merge: &domain.AutomationMerge{BaseRef: l.pull.BaseRef, Tip: s.Tip}}
	payload, err := domain.AutomationDigest(e)
	if err != nil {
		return err
	}
	if _, busy := a.active.LoadOrStore(s.Occurrence, true); busy {
		return store.ErrStaleWrite
	}
	defer a.active.Delete(s.Occurrence)
	unauthorized := "Obtain a current signed merge decision for this head, base, and tip"
	l.failure = unauthorized
	q := automationChallenge{Scope: l.watch.Scope, Operation: "dispatch", Revision: s.ControlRevision, Payload: payload, Snapshot: l.chosen.Occurrence.Snapshot}
	live, err := a.admit(ctx, q)
	if err != nil {
		return err
	}
	if err = l.Store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := l.authorizeMerge(ctx, tx, live, e)
		return err
	}); err != nil {
		return err
	}
	l.failure = "Restore the designated App's merge token for this repository"
	token, err := a.mint(ctx, l.watch.Repo, h, e.Action)
	if err != nil || token.RegistrationID != h.AppID || token.InstallationID != h.AppInstallationID {
		return domain.ErrAutomationDenied
	}
	title, err := l.mergeReady(ctx, m, token)
	if err != nil {
		return err
	}
	l.failure = unauthorized
	var intent domain.AutomationIntent
	if err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		intent, err = l.reserveMerge(ctx, tx, live, e, c, title)
		return err
	}); err != nil {
		return err
	}
	attempt, err := domain.AutomationDigest(intent)
	if err != nil {
		return err
	}
	sent, err := l.sendMerge(ctx, m, q, e, intent, token, title)
	if err == nil {
		return nil
	}
	saveCtx := context.WithoutCancel(ctx)
	outcome := "not sent"
	switch {
	case !sent:
	case errors.Is(err, publish.ErrLandingMergeNotSent):
		l.failure = "The merge request did not reach GitHub. Check the connection. The daemon retries after its backoff"
	case errors.Is(err, publish.ErrLandingMergeRefused):
		pull, readErr := m.Pull(saveCtx, l.watch, s.PR)
		if readErr != nil || pull.Merged {
			l.failure = unconfirmedMerge(attempt)
			return errors.Join(err, readErr)
		}
		outcome = "refused"
		l.failure = "GitHub refused the merge and the pull request is still unmerged. Check its merge box and the App's access. The daemon retries after its backoff"
	default:
		l.failure = unconfirmedMerge(attempt)
		return err
	}
	absence, digestErr := domain.AutomationDigest(struct {
		Attempt domain.Digest
		Outcome string
	}{attempt, outcome})
	if digestErr != nil {
		return digestErr
	}
	return errors.Join(err, a.settle(saveCtx, intent, e, domain.AutomationReceipt{Attempt: attempt, Payload: payload, Absence: &absence, Observed: a.now().UTC()}))
}

func (l *landingRefresh) sendMerge(ctx context.Context, m *publish.LandingMerger, q automationChallenge, e domain.AutomationEffect, intent domain.AutomationIntent, token publish.InstallationToken, title string) (bool, error) {
	a := l.automation
	l.failure = "Refresh CI, findings, approval, and the current tip before merging"
	fresh, err := l.fresh(ctx)
	if err != nil {
		return false, err
	}
	again, err := l.mergeReady(ctx, m, token)
	if err != nil {
		return false, err
	}
	l.failure = "Repeat the scan with current signed authority before merging"
	if again != title {
		return false, store.ErrStaleWrite
	}
	final, err := a.admit(ctx, q)
	if err != nil {
		return false, err
	}
	wrote := make(chan struct{}, 1)
	sendCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) {
		select {
		case wrote <- struct{}{}:
		default:
		}
	}})
	result := make(chan error, 1)
	var until time.Time
	a.mu.Lock()
	err = a.st.WithAutomationDispatch(ctx, func(tx *store.ReadTx) error {
		proof, err := l.authorizeMerge(ctx, tx, final, e)
		if err != nil {
			return err
		}
		if intent.Cost != final.Effect.Cost {
			return domain.ErrAutomationDenied
		}
		until, err = tx.CheckReservedAutomation(ctx, intent, proof)
		return err
	}, func() error {
		now := a.now()
		if ctx.Err() != nil || now.Before(intent.Started) {
			return errors.Join(ctx.Err(), domain.ErrAutomationDenied)
		}
		for _, end := range []time.Time{until, l.deadline, token.ExpiresAt, fresh.Expires, final.Expires} {
			if !now.Before(end) {
				return domain.ErrAutomationDenied
			}
		}
		go func() { result <- m.Merge(sendCtx, l.watch, token, l.selected.PR, e.Head, title) }()
		select {
		case <-wrote:
		case err := <-result:
			result <- err
		}
		return nil
	})
	a.mu.Unlock()
	if err != nil {
		return false, err
	}
	return true, <-result
}

func (p pendingMerge) landedAs(pull publish.LandingPull) bool {
	s := p.Candidate.Selection
	return pull.Merged && pull.MergedBy == p.holder.BotID && pull.Head == p.effect.Head && pull.BaseRef == p.effect.Merge.BaseRef &&
		slices.Equal(pull.Parents, []string{s.Tip, s.Head}) && pull.Tree == p.Candidate.Tree && pull.MergedAt.Unix() >= p.Intent.Started.Unix()
}

func landingMergeRecord(w publish.AutomationWatch, pr int, pull publish.LandingPull, through int64, now time.Time) domain.LandingMerge {
	return domain.LandingMerge{Pull: domain.PullMergeFact{
		Repo: w.Repo, RepositoryID: w.Scope.RepositoryID, PRNumber: pr, State: domain.PullRequestClosed, Merged: true,
		MergeCommitSHA: pull.Commit, BaseRef: strings.TrimPrefix(pull.BaseRef, "refs/heads/"), HeadSHA: pull.Head, ObservedAt: now,
	}, Parents: pull.Parents, Tree: pull.Tree, Through: through}
}

func (r *ActiveResourceReconciler) closedHistory(ctx context.Context, w publish.AutomationWatch, snap automationSnapshot, pulls []publish.AutomationPull, pr int, pull publish.LandingPull) ([]domain.AutomationEvent, error) {
	pos := slices.IndexFunc(pulls, func(p publish.AutomationPull) bool { return p.Number == pr })
	if pos < 0 || pulls[pos].Open || pull.MergedAt.Unix() > snap.progress.Through {
		return nil, store.ErrStaleWrite
	}
	if r.automation.reader == nil || r.automation.reader() == nil {
		return nil, domain.ErrAutomationUnsupported
	}
	closed, err := r.automation.reader().ClosedLanding(ctx, w, pulls[pos])
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pullEvents(w, closed, r.Now().UTC()), func(e domain.AutomationEvent) bool { return e.At.After(pull.MergedAt) }), nil
}

func (r *ActiveResourceReconciler) confirmMerges(ctx context.Context, w publish.AutomationWatch, snap automationSnapshot, pulls []publish.AutomationPull) (string, error) {
	a := r.automation
	read := func() (pending []pendingMerge, err error) {
		err = r.Store.Read(ctx, func(tx *store.ReadTx) error {
			pending, err = a.scopeMerges(ctx, tx, w.Scope)
			return err
		})
		return pending, err
	}
	pending, err := read()
	if err != nil || len(pending) == 0 {
		return "", err
	}
	var failures []error
	for _, p := range pending {
		if _, busy := a.active.Load(p.effect.Occurrence); busy {
			return "", store.ErrStaleWrite
		}
		if err := r.confirmMerge(ctx, w, snap, pulls, p); err != nil {
			failures = append(failures, fmt.Errorf("confirm merge of PR %d: %w", p.pr, err))
		}
	}
	failures = append(failures, a.Recover(ctx, w.Scope))
	pending, err = read()
	if err != nil || len(pending) == 0 {
		return "", err
	}
	return unconfirmedMerge(pending[0].attempt), errors.Join(failures...)
}

func (r *ActiveResourceReconciler) confirmMerge(ctx context.Context, w publish.AutomationWatch, snap automationSnapshot, pulls []publish.AutomationPull, p pendingMerge) error {
	a := r.automation
	var m *publish.LandingMerger
	if a.merger != nil {
		m = a.merger(p.holder)
	}
	if m == nil {
		return domain.ErrAutomationUnsupported
	}
	pull, err := m.Pull(ctx, w, p.pr)
	if err != nil {
		return err
	}
	receipt := domain.AutomationReceipt{Attempt: p.attempt, Payload: p.Intent.Payload}
	switch {
	case p.landedAs(pull):
		events, err := r.closedHistory(ctx, w, snap, pulls, p.pr, pull)
		if err != nil {
			return err
		}
		return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			for _, event := range events {
				if err := tx.ObserveAutomation(ctx, event, nil); err != nil {
					return err
				}
			}
			receipt.Observed = a.now().UTC()
			evidence, err := tx.RecordLandingMerge(ctx, landingMergeRecord(w, p.pr, pull, snap.progress.Through, receipt.Observed))
			if err != nil {
				return err
			}
			receipt.Landing = &domain.LandingReceipt{ResultHead: pull.Head, Evidence: evidence}
			_, err = tx.ReconcileAutomation(ctx, receipt)
			return err
		})
	case pull.Merged && pull.MergedBy != 0 && pull.MergedBy != p.holder.BotID:
		evidence, err := domain.AutomationDigest(pull)
		if err != nil {
			return err
		}
		return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			receipt.Observed, receipt.Absence = a.now().UTC(), &evidence
			if _, err := tx.ReconcileAutomation(ctx, receipt); err != nil {
				return err
			}
			return tx.ConcludeLanding(ctx, p.effect.Occurrence, true)
		})
	}
	return errors.New("GitHub shows no merge that matches the saved attempt")
}

func (r *ActiveResourceReconciler) closeLanding(ctx context.Context, w publish.AutomationWatch, snap automationSnapshot, pulls []publish.AutomationPull) (denied, err error) {
	s := snap.selection
	if !slices.ContainsFunc(pulls, func(p publish.AutomationPull) bool { return p.Number == s.PR && !p.Open }) {
		return nil, nil
	}
	var blocked bool
	var update landingUpdate
	var binding *domain.WorkUnitPRBinding
	err = r.Store.Read(ctx, func(tx *store.ReadTx) error {
		work, err := tx.UnfinishedAutomation(ctx, s.Occurrence)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(work, func(w store.AutomationWork) bool { return w.Uncertain != nil }) {
			return store.ErrStaleWrite
		}
		blocked = len(work) > 0
		o, err := tx.AutomationOccurrence(ctx, s.Occurrence)
		if err != nil || o.Landing == nil || o.Landing.Binding == nil {
			return err
		}
		effects, err := tx.AutomationEffects(ctx, s.Occurrence)
		if err != nil || slices.ContainsFunc(effects, func(e domain.AutomationEffect) bool { return e.Action == domain.MergePR }) {
			return err
		}
		history, err := tx.LandingTransitions(ctx, s.Occurrence)
		if err != nil || len(history) == 0 || history[len(history)-1].HandBack != nil {
			return err
		}
		if settled, err := tx.LandingSettled(ctx, s.Occurrence, w.Scope.RepositoryID, s.PR); err != nil || settled {
			return err
		}
		step, err := tx.PreviousLandingStep(ctx, history[len(history)-1])
		if err != nil {
			return err
		}
		entry, err := tx.GetInbox(ctx, "landing/v1/push/"+string(step.Attempt))
		if err != nil {
			return err
		}
		binding = o.Landing.Binding
		return json.Unmarshal(entry.Payload, &update)
	})
	if err != nil || !blocked && binding == nil {
		return nil, err
	}
	a, holder := r.automation, snap.control.Designation
	if a.merger == nil {
		return nil, domain.ErrAutomationUnsupported
	}
	m := a.merger(holder)
	if m == nil {
		return nil, domain.ErrAutomationUnsupported
	}
	pull, err := m.Pull(ctx, w, s.PR)
	if err != nil || pull.Open {
		return nil, errors.Join(err, store.ErrStaleWrite)
	}
	unchanged := func(tx *store.InternalTx) error {
		control, err := tx.AutomationControl(ctx, w.Scope)
		if err == nil && control.Revision != snap.control.Revision {
			err = store.ErrStaleWrite
		}
		return err
	}
	if binding != nil && pull.Merged && pull.MergedBy != 0 && pull.MergedBy != holder.BotID {
		events, err := r.closedHistory(ctx, w, snap, pulls, s.PR, pull)
		if err != nil && !errors.Is(err, publish.ErrAutomationActorMissing) {
			return nil, err
		}
		denied = r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			if err := errors.Join(err, unchanged(tx)); err != nil {
				return err
			}
			for _, event := range events {
				if err := tx.ObserveAutomation(ctx, event, nil); err != nil {
					return err
				}
			}
			evidence, err := tx.RecordLandingMerge(ctx, landingMergeRecord(w, s.PR, pull, snap.progress.Through, a.now().UTC()))
			if err != nil {
				return err
			}
			return recordLandingCredit(ctx, tx, domain.WorkUnitLandingProof{UnitID: binding.UnitID, Occurrence: s.Occurrence, Proposed: update.Proposed, Exclusions: update.Exclusions, Merge: evidence})
		})
		if denied != nil && !store.LandingCreditRefused(denied) && !errors.Is(denied, publish.ErrAutomationActorMissing) {
			return nil, denied
		}
	}
	if !blocked && !pull.Merged {
		return nil, nil
	}
	return denied, r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := unchanged(tx); err != nil {
			return err
		}
		return tx.ConcludeLanding(ctx, s.Occurrence, pull.Merged)
	})
}

func (r *ActiveResourceReconciler) mergeHold(ctx context.Context, s domain.AutomationScope, selected store.LandingSelection, hold string) error {
	if hold == "" || selected.Occurrence == "" {
		return nil
	}
	selected.Holds, selected.OmittedHolds = nil, 0
	return r.landingHold(ctx, s, selected, hold)
}
