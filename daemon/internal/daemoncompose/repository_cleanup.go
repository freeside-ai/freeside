package daemoncompose

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/repocleanup"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const cleanupRecords = "cleanup"

type cleanupJudge func(context.Context, domain.Digest, engine.ReadJudgmentFacts) (engine.JudgmentResult, error)

type cleanupEffect struct {
	payload              domain.Digest
	effect               domain.AutomationEffect
	confirmed, uncertain bool
	exhausted            bool
	retryAt              *time.Time
}

func (e cleanupEffect) waits(now time.Time) bool {
	return e.confirmed || e.uncertain || e.exhausted || e.retryAt != nil && now.Before(*e.retryAt)
}

func cleanupEffects(ctx context.Context, tx *store.ReadTx, o domain.AutomationOccurrence, id domain.Digest, transferred map[domain.Digest]bool) (map[domain.Digest]cleanupEffect, error) {
	effects, err := tx.AutomationEffects(ctx, id)
	if err != nil {
		return nil, err
	}
	work, err := tx.UnfinishedAutomation(ctx, id)
	if err != nil {
		return nil, err
	}
	out := map[domain.Digest]cleanupEffect{}
	for _, e := range effects {
		if !cleanupAction(e.Action) {
			continue
		}
		key, err := e.Key()
		if err != nil {
			return nil, err
		}
		payload, err := domain.AutomationDigest(e)
		if err != nil {
			return nil, err
		}
		out[key] = cleanupEffect{payload: payload, effect: e, confirmed: true}
	}
	for _, w := range work {
		key, err := w.Effect.Key()
		if err != nil {
			return nil, err
		}
		state, ok := out[key]
		if !ok {
			continue
		}
		moved, err := transferEffectKey(o.Event, w.Effect)
		if err != nil {
			return nil, err
		}
		state.confirmed = transferred[moved] && w.Uncertain == nil
		state.uncertain, state.exhausted, state.retryAt = w.Uncertain != nil, w.Exhausted, w.RetryAt
		out[key] = state
	}
	return out, nil
}

func obligationEffect(o domain.AutomationOccurrence, id domain.Digest, b repocleanup.Obligation) domain.AutomationEffect {
	e := domain.AutomationEffect{Occurrence: id, Head: o.Event.Merge.HeadSHA, Action: b.Action}
	switch b.Action {
	case domain.RetargetPR:
		e.Retarget = &domain.AutomationRetarget{Number: b.Child, Head: e.Head, OldBaseRef: o.Cleanup.HeadRef, NewBaseRef: o.Event.Merge.BaseRef}
	case domain.EditTracker:
		e.Tracker = &domain.AutomationTrackerEdit{Number: b.Tracker, Previous: id, Replacement: o.Snapshot}
	case domain.RemoveBranch:
		e.Branch = &b.Branch
	case domain.MergePR, domain.RetryCI, domain.UpdatePRRef, domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework, domain.ClearRework,
		domain.RemoveCheckout, domain.PruneLocalRef, domain.FastForwardLocalBase:
	}
	return e
}

type cleanupPass struct {
	a           *AutomationController
	scan        publish.CleanupScan
	policy      trustedPolicy
	judge       cleanupJudge
	id          domain.Digest
	o           domain.AutomationOccurrence
	merge       repocleanup.Merge
	record      repocleanup.Record
	effects     map[domain.Digest]cleanupEffect
	transferred map[domain.Digest]bool
	failures    []error
	issues      map[string]issueRead
	pending     map[int]bool
	verdicts    map[int]repocleanup.Decision
}

func (a *AutomationController) cleanRepository(ctx context.Context, project ServedProject, control domain.AutomationControl, judge cleanupJudge) error {
	s := control.Designation.Scope
	failures := []error{a.settleObserved(ctx, s)}
	policy, err := a.scopePolicy(s)
	if err != nil {
		return errors.Join(append(failures, fmt.Errorf("cleanup policy: %w", err))...)
	}
	if control.Transfer == nil {
		return errors.Join(append(failures, domain.ErrAutomationDenied)...)
	}
	handover, err := a.transferEvidence(control.Transfer.Exclusion)
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	var events []domain.AutomationEvent
	var transferred map[domain.Digest]bool
	begun := map[domain.Digest]domain.AutomationOccurrence{}
	err = a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if events, err = tx.AutomationEvents(ctx, s); err != nil {
			return err
		}
		if _, transferred, err = automationHistory(ctx, tx, s); err != nil {
			return err
		}
		occurrences, err := tx.AutomationOccurrences(ctx, s)
		if err != nil {
			return err
		}
		for _, o := range occurrences {
			episode, err := transferEventID(o.Event)
			if err != nil {
				return err
			}
			begun[episode] = o
		}
		return nil
	})
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	slices.SortFunc(events, func(x, y domain.AutomationEvent) int {
		return cmp.Or(cmp.Compare(x.Position, y.Position), cmp.Compare(x.PR, y.PR))
	})
	scan := sync.OnceValues(func() (publish.CleanupScan, error) { return a.holderScan(ctx, project.Repo, control.Designation) })
	base := "refs/heads/" + strings.TrimPrefix(project.BaseRef, "refs/heads/")
	pending := map[int]bool{}
	var passes []*cleanupPass
	for _, e := range events {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.Merge == nil || e.Merge.BaseRef != base {
			continue
		}
		episode, err := transferEventID(e)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		pending[e.PR] = true
		o, ok := begun[episode]
		if !ok {
			if e.Position <= handover.Cutoff.Unix() && !slices.Contains(handover.UnfinishedCleanup, episode) {
				pending[e.PR] = false
				continue
			}
			if o, err = a.beginCleanup(ctx, scan, e, episode); err != nil {
				failures = append(failures, fmt.Errorf("begin cleanup of PR %d: %w", e.PR, err))
				continue
			}
		}
		p, err := a.openCleanup(ctx, scan, control, policy, judge, o, transferred)
		switch {
		case err != nil:
			failures = append(failures, fmt.Errorf("clean up after PR %d: %w", e.PR, err))
		case p == nil:
			pending[e.PR] = false
		default:
			p.pending = pending
			p.refs(ctx)
			passes = append(passes, p)
		}
	}
	for _, p := range passes {
		if err = p.finish(ctx); err != nil {
			failures = append(failures, fmt.Errorf("clean up after PR %d: %w", p.o.Event.PR, err))
		}
	}
	return errors.Join(failures...)
}

func (a *AutomationController) beginCleanup(ctx context.Context, open func() (publish.CleanupScan, error), e domain.AutomationEvent, episode domain.Digest) (domain.AutomationOccurrence, error) {
	o := domain.AutomationOccurrence{Event: e}
	scan, err := open()
	if err != nil {
		return o, err
	}
	artifact, err := scan.Merge(ctx, *e.Merge)
	if err != nil {
		if errors.Is(err, publish.ErrCleanupFacts) {
			err = errors.Join(err, a.cleanupNotice(ctx, e, episode, "Check the merged pull request, its head repository, and its closing issues on GitHub."))
		}
		return o, err
	}
	o.Cleanup = &artifact
	id, err := a.Begin(ctx, o)
	if err != nil {
		return o, err
	}
	err = a.st.Read(ctx, func(tx *store.ReadTx) error {
		o, err = tx.AutomationOccurrence(ctx, id)
		return err
	})
	return o, err
}

func (a *AutomationController) cleanupNotice(ctx context.Context, e domain.AutomationEvent, evidence domain.Digest, next string) error {
	return a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RaiseAutomationHold(ctx, domain.AutomationHold{Scope: e.Scope, PR: e.PR, Action: domain.EditTracker, JudgmentOnly: true, Evidence: evidence, NextStep: next})
	})
}

func (a *AutomationController) openCleanup(ctx context.Context, open func() (publish.CleanupScan, error), control domain.AutomationControl, policy trustedPolicy, judge cleanupJudge, o domain.AutomationOccurrence, transferred map[domain.Digest]bool) (*cleanupPass, error) {
	id, err := domain.AutomationDigest(o)
	if err != nil {
		return nil, err
	}
	record, known := a.cleanupRecord(id, o.Event.PR)
	if known && record.Complete {
		return nil, nil
	}
	p := &cleanupPass{
		a: a, policy: policy, judge: judge, id: id, o: o, merge: repocleanup.MergeOf(o), transferred: transferred,
		issues: map[string]issueRead{}, verdicts: map[int]repocleanup.Decision{},
	}
	pinned := true
	err = a.st.Read(ctx, func(tx *store.ReadTx) error {
		pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
		if err != nil {
			return err
		}
		if pinned = pin.Holder == control.Designation; !pinned {
			return nil
		}
		for _, gid := range pin.Grants {
			g, err := tx.AutomationGrant(ctx, gid)
			if err != nil {
				return err
			}
			if g.Bounds.Policy != policy.digest {
				return fmt.Errorf("policy differs from the one this cleanup began under: %w", domain.ErrAutomationDenied)
			}
		}
		p.effects, err = cleanupEffects(ctx, tx, o, id, transferred)
		return err
	})
	if err != nil || !pinned {
		return nil, err
	}
	now := a.now().UTC()
	if !known || record.Policy != policy.digest {
		record = repocleanup.Record{Occurrence: id, Policy: policy.digest, PR: o.Event.PR, Since: now, Obligations: []repocleanup.Obligation{}}
	}
	record.Checked = now
	p.record = record
	if !policy.Idle() {
		p.scan, err = open()
	}
	return p, err
}

func (p *cleanupPass) refs(ctx context.Context) {
	if p.policy.Idle() {
		p.pending[p.o.Event.PR] = false
		return
	}
	err := p.children(ctx)
	p.fail(err)
	pending, unknown := p.retargetPending()
	p.fail(unknown)
	p.pending[p.o.Event.PR] = pending || err != nil || unknown != nil
	p.fail(p.branch(ctx))
}

func (p *cleanupPass) finish(ctx context.Context) error {
	if !p.policy.Idle() {
		p.fail(p.trackers(ctx))
	}
	p.record.Complete = len(p.failures) == 0 && !slices.ContainsFunc(p.record.Obligations, func(b repocleanup.Obligation) bool {
		e, err := p.effectFor(b)
		return err != nil || !b.State.Settled() && !e.confirmed || e.uncertain
	})
	return errors.Join(append(p.failures, p.save())...)
}

func (p *cleanupPass) fail(err error) {
	if err != nil {
		p.failures = append(p.failures, err)
	}
}

func cleanupRecordFile(id domain.Digest) string {
	return filepath.Join(cleanupRecords, contentaddr.Hex(string(id))+".json")
}

func (a *AutomationController) cleanupRecord(id domain.Digest, pr int) (repocleanup.Record, bool) {
	var r repocleanup.Record
	if a.readFile(cleanupRecordFile(id), &r) != nil || !r.Valid(id, pr, a.now()) {
		return repocleanup.Record{}, false
	}
	return r, true
}

func (a *AutomationController) saveCleanup(name string, data []byte) error {
	if !filepath.IsAbs(a.root) {
		return domain.ErrAutomationUnsupported
	}
	path := filepath.Join(a.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o600)
}

func (p *cleanupPass) save() error {
	b, err := json.Marshal(p.record)
	if err != nil {
		return err
	}
	return p.a.saveCleanup(cleanupRecordFile(p.id), b)
}

func (p *cleanupPass) effectFor(b repocleanup.Obligation) (cleanupEffect, error) {
	e := obligationEffect(p.o, p.id, b)
	key, err := e.Key()
	if err != nil {
		return cleanupEffect{}, err
	}
	state, ok := p.effects[key]
	if ok {
		return state, nil
	}
	moved, err := transferEffectKey(p.o.Event, e)
	return cleanupEffect{confirmed: p.transferred[moved]}, err
}

func (p *cleanupPass) send(ctx context.Context, b repocleanup.Obligation, e domain.AutomationEffect) error {
	key, err := e.Key()
	if err != nil {
		return err
	}
	if b.Effect, err = domain.AutomationDigest(e); err != nil {
		return err
	}
	b.Reason = ""
	p.record.Set(b)
	if err = p.save(); err != nil {
		return err
	}
	prior, recorded := p.effects[key]
	err = p.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if recorded && prior.payload != b.Effect {
			return tx.ReplaceAutomationEffect(ctx, e, prior.payload)
		}
		return tx.RecordAutomationEffect(ctx, e)
	})
	if err != nil || prior.waits(p.a.now()) {
		return err
	}
	sendErr := p.a.Dispatch(ctx, key)
	err = p.a.st.Read(ctx, func(tx *store.ReadTx) error {
		p.effects, err = cleanupEffects(ctx, tx, p.o, p.id, p.transferred)
		return err
	})
	if err != nil || sendErr == nil {
		return err
	}
	if state := p.effects[key]; !state.confirmed && !state.uncertain {
		b.Reason = "the change was not sent"
		p.record.Set(b)
	}
	return sendErr
}

func (p *cleanupPass) children(ctx context.Context) error {
	if p.merge.Repository != p.merge.HeadRepository || !p.policy.RetargetChildren && !p.policy.RemoveBranch {
		return nil
	}
	pulls, err := p.scan.OpenPulls(ctx)
	if err != nil {
		return err
	}
	current := map[int]repocleanup.Pull{}
	children := map[int]bool{}
	for _, c := range pulls {
		current[c.Number] = c
		if c.BaseRef == p.merge.HeadRef {
			children[c.Number] = true
		}
	}
	for _, b := range p.record.Obligations {
		if b.Action == domain.RetargetPR {
			children[b.Child] = true
		}
	}
	for _, e := range p.effects {
		if e.effect.Retarget != nil {
			children[e.effect.Retarget.Number] = true
		}
	}
	if len(children) == 0 {
		return nil
	}
	live, err := p.scan.Branch(ctx, p.merge.HeadRef)
	if err != nil {
		return err
	}
	var failures []error
	for _, n := range slices.Sorted(maps.Keys(children)) {
		b, _ := p.record.Find(repocleanup.Obligation{Action: domain.RetargetPR, Child: n, Decision: repocleanup.Decision{State: repocleanup.Ready}})
		e, err := p.effectFor(b)
		if err != nil {
			return err
		}
		if e.confirmed || e.uncertain {
			p.record.Set(b)
			continue
		}
		c, ok := current[n]
		if !ok {
			if c, err = p.scan.Pull(ctx, n); err != nil {
				failures = append(failures, err)
				continue
			}
		}
		b.Decision = p.policy.Child(p.merge, live, c, pulls)
		if b.State != repocleanup.Ready {
			p.record.Set(b)
			continue
		}
		change := obligationEffect(p.o, p.id, b)
		change.Retarget.Head = c.Head
		if err = p.send(ctx, b, change); err != nil {
			failures = append(failures, fmt.Errorf("retarget PR %d: %w", n, err))
		}
	}
	return errors.Join(failures...)
}

func (p *cleanupPass) retargetPending() (bool, error) {
	for _, b := range p.record.Obligations {
		if b.Action != domain.RetargetPR || b.State.Settled() {
			continue
		}
		if e, err := p.effectFor(b); err != nil || !e.confirmed {
			return true, err
		}
	}
	return false, nil
}

func (p *cleanupPass) retargeting(live repocleanup.Branch, pulls []repocleanup.Pull) bool {
	return p.pending[p.o.Event.PR] || slices.ContainsFunc(pulls, func(c repocleanup.Pull) bool {
		return p.policy.Child(p.merge, live, c, pulls).State == repocleanup.Ready
	})
}

func (p *cleanupPass) branch(ctx context.Context) error {
	b, _ := p.record.Find(repocleanup.Obligation{Action: domain.RemoveBranch, Branch: p.merge.HeadRef, Decision: repocleanup.Decision{State: repocleanup.Ready}})
	e, err := p.effectFor(b)
	if err != nil {
		return err
	}
	if e.confirmed || e.uncertain || b.State.Settled() {
		p.record.Set(b)
		return nil
	}
	b.Decision = p.policy.Branch(p.merge, repocleanup.Branch{Exists: true, Tip: p.merge.Head}, nil, false)
	if b.State == repocleanup.Ready {
		live, err := p.scan.Branch(ctx, p.merge.HeadRef)
		if err != nil {
			return err
		}
		pulls, err := p.scan.OpenPulls(ctx)
		if err != nil {
			return err
		}
		b.Decision = p.policy.Expire(p.policy.Branch(p.merge, live, branchUsers(pulls, p.merge), p.retargeting(live, pulls)), p.record.Since, p.a.now())
	}
	if b.State != repocleanup.Ready {
		p.record.Set(b)
		return nil
	}
	return p.send(ctx, b, obligationEffect(p.o, p.id, b))
}
