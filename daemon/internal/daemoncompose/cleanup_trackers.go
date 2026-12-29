package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/repocleanup"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errFactsHeld = errors.New("cleanup facts are missing or conflict")

func factsHeld(err error) bool {
	for _, held := range []error{errFactsHeld, publish.ErrCleanupFacts, cp.ErrHeld, cp.ErrUnsupported, domain.ErrAutomationDenied, store.ErrStaleWrite} {
		if errors.Is(err, held) {
			return true
		}
	}
	return false
}

func oneLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", ", ") }

type issueRead struct {
	issue publish.CleanupIssue
	err   error
}

func (p *cleanupPass) issue(ctx context.Context, repo string, n int) (publish.CleanupIssue, error) {
	key := strings.ToLower(repo) + "#" + strconv.Itoa(n)
	r, ok := p.issues[key]
	if !ok {
		r.issue, r.err = p.scan.Issue(ctx, repo, n)
		p.issues[key] = r
	}
	return r.issue, r.err
}

func (p *cleanupPass) repository() string { return strings.ToLower(p.o.Event.Merge.Repo) }

func (p *cleanupPass) unitKey(n int) string { return p.repository() + "#" + strconv.Itoa(n) }

func (p *cleanupPass) wait(reason string) repocleanup.Decision {
	return p.policy.Expire(repocleanup.Decision{State: repocleanup.Waiting, Reason: reason}, p.record.Since, p.a.now())
}

func (p *cleanupPass) closing(ctx context.Context, n int) (repocleanup.Decision, error) {
	if d, ok := p.verdicts[n]; ok {
		return d, nil
	}
	var d repocleanup.Decision
	i, err := p.issue(ctx, p.o.Event.Merge.Repo, n)
	switch {
	case errors.Is(err, publish.ErrCleanupFacts):
		d = p.wait(fmt.Sprintf("GitHub's facts about closing issue #%d are incomplete", n))
	case err != nil:
		return d, err
	case i.Closure == repocleanup.Unproven:
		if d, err = p.judged(ctx, n); err != nil {
			return d, err
		}
	default:
		d = p.policy.Expire(repocleanup.Closing(n, i.Closure), p.record.Since, p.a.now())
	}
	p.verdicts[n] = d
	return d, nil
}

func (p *cleanupPass) judged(ctx context.Context, n int) (repocleanup.Decision, error) {
	held := repocleanup.Decision{State: repocleanup.Held, Reason: repocleanup.Closing(n, repocleanup.Unproven).Reason}
	if p.judge == nil {
		held.Reason += ", and no advisor is configured"
		return held, nil
	}
	m := p.o.Event.Merge
	r, err := p.judge(ctx, p.id, func(ctx context.Context) (engine.JudgmentFacts, error) {
		current, err := p.scan.Issue(ctx, m.Repo, n)
		if err != nil {
			return engine.JudgmentFacts{}, err
		}
		if current.Closure != repocleanup.Unproven {
			return engine.JudgmentFacts{}, domain.ErrAutomationDenied
		}
		return engine.JudgmentFacts{
			Scope: p.o.Event.Scope, PR: p.o.Event.PR, Repository: m.Repo, BaseRef: m.BaseRef, Base: m.MergeCommitSHA, Head: m.HeadSHA, Merge: m.MergeCommitSHA,
			Policy: p.policy.text,
			Evidence: map[string]string{
				"closing_issue": fmt.Sprintf("GitHub links issue #%d as closed by this merge and shows it completed. Its last close event names neither a merged pull request in this repository nor a person with write access.", n),
			},
			Choices: map[string]string{
				string(repocleanup.SkipTracker): "Leave every tracker that lists this issue as it is, including its lines for other issues that this merge closed.",
				string(repocleanup.HoldTracker): "Hold those trackers until a person checks who completed the issue.",
			},
		}, nil
	})
	switch {
	case errors.Is(err, engine.ErrJudgmentPending):
		return p.wait(held.Reason + "; a bounded judgment is pending"), nil
	case errors.Is(err, engine.ErrJudgmentHeld), errors.Is(err, domain.ErrAutomationDenied):
		held.Reason += "; the bounded judgment needs attention"
		return held, nil
	case err != nil:
		return held, err
	case r.Answer == nil || r.Answer.Kind != "cleanup":
		return held, nil
	}
	return repocleanup.Judged(n, repocleanup.Choice(r.Answer.Name)), nil
}

func (p *cleanupPass) mergeEvidence(ctx context.Context) (repocleanup.Decision, error) {
	current, err := p.scan.Merge(ctx, *p.o.Event.Merge)
	switch {
	case errors.Is(err, publish.ErrCleanupFacts):
		return p.wait("GitHub's evidence for the merge is incomplete"), nil
	case err != nil:
		return repocleanup.Decision{}, err
	case !repocleanup.SameClosingSet(p.o.Cleanup.ClosingIssues, current.ClosingIssues):
		return repocleanup.Decision{State: repocleanup.Held, Reason: "the closing issues changed after this cleanup began"}, nil
	}
	return repocleanup.Decision{State: repocleanup.Ready}, nil
}

type trackerFacts struct{ *cleanupPass }

func splitUnit(key string) (string, int, error) {
	repo, number, _ := strings.Cut(key, "#")
	n, err := strconv.Atoi(number)
	return repo, n, err
}

func (f trackerFacts) Issue(ctx context.Context, key string) (cp.State, string, error) {
	repo, n, err := splitUnit(key)
	if err != nil {
		return "", "", errors.Join(errFactsHeld, err)
	}
	i, err := f.issue(ctx, repo, n)
	if err != nil {
		return "", "", err
	}
	switch i.Closure {
	case repocleanup.Completed:
		if err = f.landed(ctx, key, repo, i); err != nil {
			return "", "", err
		}
		return cp.Merged, i.Body, nil
	case repocleanup.StillOpen:
		return cp.Open, i.Body, nil
	case repocleanup.Dropped:
		return cp.Closed, i.Body, nil
	case repocleanup.Unproven:
	}
	return "", "", errFactsHeld
}

func (f trackerFacts) Stack(ctx context.Context, unit, base string) (cp.Stack, error) {
	var s cp.Stack
	baseRepo, n, err := splitUnit(base)
	if err != nil {
		return s, errors.Join(errFactsHeld, err)
	}
	pending := strings.EqualFold(baseRepo, f.repository()) && f.pending[n]
	parent, err := f.issue(ctx, baseRepo, n)
	if err != nil {
		return s, err
	}
	repo, n, err := splitUnit(unit)
	if err != nil {
		return s, errors.Join(errFactsHeld, err)
	}
	child, err := f.issue(ctx, repo, n)
	if err != nil {
		return s, err
	}
	if !parent.Pull {
		return s, errFactsHeld
	}
	s.HeadRef, s.DefaultRef = parent.HeadRef, f.trunk(baseRepo, parent)
	s.ChildChecked = child.ChildrenKnown && len(child.ChildBases) <= 1
	if len(child.ChildBases) == 1 {
		s.ChildTarget = child.ChildBases[0]
	}
	if len(child.ChildBases) == 0 {
		expected := s.DefaultRef
		if parent.Closure == repocleanup.StillOpen {
			expected = s.HeadRef
		}
		for _, target := range child.Mentions {
			if s.ChildTarget == "" || target != expected {
				s.ChildTarget = target
			}
		}
	}
	if parent.Closure != repocleanup.Completed {
		return s, nil
	}
	if err = f.landed(ctx, base, baseRepo, parent); err != nil {
		return s, err
	}
	if pending || !s.ChildChecked || s.ChildTarget != "" && s.ChildTarget != s.DefaultRef {
		return s, fmt.Errorf("the pull requests for %s aren't settled on %s after %s: %w", unit, s.DefaultRef, base, errFactsHeld)
	}
	return s, nil
}

func (f trackerFacts) trunk(repo string, i publish.CleanupIssue) string {
	if strings.EqualFold(repo, f.repository()) {
		return strings.TrimPrefix(f.merge.BaseRef, "refs/heads/")
	}
	return i.DefaultRef
}

func (f trackerFacts) landed(ctx context.Context, key, repo string, i publish.CleanupIssue) error {
	trunk := f.trunk(repo, i)
	if !i.Pull || i.BaseRef == trunk {
		return nil
	}
	contained, err := f.scan.Contains(ctx, repo, trunk, i.MergeCommit)
	if err == nil && !contained {
		err = fmt.Errorf("%s merged into %s and its merge commit isn't on %s: %w", key, i.BaseRef, trunk, errFactsHeld)
	}
	return err
}

func (p *cleanupPass) trackers(ctx context.Context) error {
	if p.policy.Trackers == nil || len(p.o.Cleanup.ClosingIssues) == 0 {
		return nil
	}
	open, err := p.scan.OpenTrackers(ctx, p.policy.Trackers.Label)
	if err != nil {
		return err
	}
	for _, b := range slices.Clone(p.record.Obligations) {
		if b.Action != domain.EditTracker || slices.ContainsFunc(open, func(t publish.CleanupTracker) bool { return t.Number == b.Tracker }) {
			continue
		}
		e, err := p.effectFor(b)
		if err != nil {
			return err
		}
		if !e.confirmed && !e.uncertain && !b.State.Settled() {
			b.Decision = repocleanup.Decision{State: repocleanup.Unneeded, Reason: "the tracker is no longer open"}
			p.record.Set(b)
		}
	}
	evidence := repocleanup.Decision{}
	var failures []error
	for _, t := range open {
		if !slices.ContainsFunc(p.o.Cleanup.ClosingIssues, func(n int) bool { return mentions(t.Body, n) }) {
			if _, known := p.record.Find(repocleanup.Obligation{Action: domain.EditTracker, Tracker: t.Number}); !known {
				continue
			}
		}
		if evidence.State == "" {
			if evidence, err = p.mergeEvidence(ctx); err != nil {
				return err
			}
		}
		if err := p.tracker(ctx, t, evidence); err != nil {
			failures = append(failures, fmt.Errorf("refresh tracker %d: %w", t.Number, err))
		}
	}
	return errors.Join(failures...)
}

func mentions(text string, issue int) bool {
	want := strconv.Itoa(issue)
	for part := range strings.SplitSeq(text, "#") {
		digits := part[:len(part)-len(strings.TrimLeft(part, "0123456789"))]
		if strings.TrimLeft(digits, "0") == want {
			return true
		}
	}
	return false
}

func (p *cleanupPass) tracker(ctx context.Context, t publish.CleanupTracker, evidence repocleanup.Decision) error {
	b, known := p.record.Find(repocleanup.Obligation{Action: domain.EditTracker, Tracker: t.Number, Decision: repocleanup.Decision{State: repocleanup.Ready}})
	e, err := p.effectFor(b)
	if err != nil {
		return err
	}
	if e.waits(p.a.now()) || b.State.Settled() {
		p.record.Set(b)
		return nil
	}
	hold := func(d repocleanup.Decision) error {
		b.Decision = d
		p.record.Set(b)
		if d.State != repocleanup.Held {
			return nil
		}
		evidence, err := domain.AutomationDigest(struct {
			Occurrence domain.Digest
			Tracker    int
			Reason     string
		}{p.id, t.Number, d.Reason})
		if err != nil {
			return err
		}
		return p.a.cleanupNotice(ctx, p.o.Event, evidence, fmt.Sprintf("Check tracker #%d by hand: %s.", t.Number, d.Reason))
	}
	repo := p.repository()
	units, err := cp.Listed(ctx, repo, t.Body)
	if err != nil {
		if !factsHeld(err) {
			return err
		}
		return hold(p.wait("the tracker's unit list can't be read: " + oneLine(err)))
	}
	var listed []int
	for _, n := range p.o.Cleanup.ClosingIssues {
		if slices.ContainsFunc(units, func(u cp.Unit) bool { return u.Key == p.unitKey(n) }) {
			listed = append(listed, n)
		}
	}
	if len(listed) == 0 {
		if known {
			b.Decision = repocleanup.Decision{State: repocleanup.Unneeded, Reason: "the tracker no longer lists the merged unit"}
			p.record.Set(b)
		}
		return nil
	}
	if evidence.State != repocleanup.Ready {
		return hold(evidence)
	}
	worst := repocleanup.Decision{State: repocleanup.Ready}
	rank := []repocleanup.State{repocleanup.Ready, repocleanup.Waiting, repocleanup.Kept, repocleanup.Held}
	for _, n := range listed {
		d, err := p.closing(ctx, n)
		if err != nil {
			return err
		}
		if slices.Index(rank, d.State) > slices.Index(rank, worst.State) {
			worst = d
		}
	}
	if worst.State != repocleanup.Ready {
		return hold(worst)
	}
	return p.refresh(ctx, t, b, e, hold)
}

func (p *cleanupPass) refresh(ctx context.Context, t publish.CleanupTracker, b repocleanup.Obligation, e cleanupEffect, hold func(repocleanup.Decision) error) error {
	in, err := cp.Gather(ctx, p.repository(), t.Number, t.Body, trackerFacts{p})
	if err == nil && !in.MatchesMerge(p.o.Event.PR, p.o.Cleanup.ClosingIssues) {
		err = fmt.Errorf("the tracker's facts don't match the merge: %w", errFactsHeld)
	}
	var id domain.Digest
	if err == nil {
		id, err = in.Digest()
	}
	if err == nil && e.payload != "" && b.Input == id && b.Effect == e.payload {
		return p.send(ctx, b, e.effect)
	}
	var a cp.Advice
	if err == nil {
		a, err = p.a.st.ProjectCleanup(ctx, p.id, in, "")
	}
	if err != nil {
		if !factsHeld(err) {
			return err
		}
		return hold(p.wait("the tracker's inputs can't be settled: " + oneLine(err)))
	}
	b.Input = id
	b.Decision = repocleanup.Decision{State: repocleanup.Ready}
	if a.Closed || !a.Changed {
		b.Decision = repocleanup.Decision{State: repocleanup.Unneeded, Reason: "the tracker already shows this merge"}
		p.record.Set(b)
		return nil
	}
	text := []byte(a.Text)
	next := domain.Digest(contentaddr.Sum(text))
	if err = p.a.saveCleanup(cleanupText+"/"+contentaddr.Hex(string(next)), text); err != nil {
		return err
	}
	b.Unblocked = in.Unblocked(a)
	change := obligationEffect(p.o, p.id, b)
	change.Tracker.Previous, change.Tracker.Replacement = domain.Digest(contentaddr.Sum([]byte(t.Body))), next
	return p.send(ctx, b, change)
}
