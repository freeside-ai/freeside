package daemoncompose

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/repocleanup"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	cleanupPolicies = "policies"
	cleanupText     = "cleanup/text"
)

func cleanupAction(action domain.AutomationAction) bool {
	return action == domain.RetargetPR || action == domain.EditTracker || action == domain.RemoveBranch
}

type trustedPolicy struct {
	repocleanup.Policy
	digest domain.Digest
	text   string
}

func (a *AutomationController) cleanupPolicy(id domain.Digest) (trustedPolicy, error) {
	raw, err := a.readContent(cleanupPolicies, id)
	if err != nil {
		return trustedPolicy{}, err
	}
	p, err := repocleanup.Parse(raw, id)
	return trustedPolicy{p, id, string(raw)}, err
}

func (a *AutomationController) scopePolicy(s domain.AutomationScope) (trustedPolicy, error) {
	c, err := a.consent(s)
	if err != nil {
		return trustedPolicy{}, err
	}
	return a.cleanupPolicy(c.Enrollment.Bounds.Policy)
}

type cleanupForge struct {
	reader func(domain.AutomationHolder) *publish.AutomationReader
	writer func(repo string, repositoryID int64) publish.CleanupWriter
	remove func(context.Context, string, int64, publish.InstallationToken, domain.AutomationEffect, func(func() error) error) error
}

func (c *ClaudeComposition) cleanupReader(h domain.AutomationHolder) *publish.AutomationReader {
	if r, ok := c.cleanupReaders.Load(h); ok {
		return r.(*publish.AutomationReader)
	}
	tokens := publish.NewCleanupReadTokenSource(c.automationMinter, time.Now, h)
	r, _ := c.cleanupReaders.LoadOrStore(h, publish.NewAutomationReader(tokens, cleanupClient(), DefaultGitHubAPIBase))
	return r.(*publish.AutomationReader)
}

func cleanupClient() *http.Client { return &http.Client{Timeout: 30 * time.Second} }

func gitHubCleanupWriter(repo string, repositoryID int64) publish.CleanupWriter {
	return publish.NewCleanupWriter(cleanupClient(), DefaultGitHubAPIBase, repo, repositoryID)
}

func (a *AutomationController) holderScan(ctx context.Context, repo string, h domain.AutomationHolder) (publish.CleanupScan, error) {
	forge := a.cleanupForge()
	if forge == nil {
		return publish.CleanupScan{}, domain.ErrAutomationUnsupported
	}
	return forge.reader(h).Cleanup(ctx, publish.AutomationWatch{Repo: repo, Scope: h.Scope, OwnerID: h.OwnerID})
}

func (a *AutomationController) cleanupScan(ctx context.Context, o domain.AutomationOccurrence) (publish.CleanupScan, error) {
	var pin domain.AutomationSnapshot
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pin, err = tx.AutomationSnapshot(ctx, o.Snapshot)
		return err
	})
	if err != nil {
		return publish.CleanupScan{}, err
	}
	if pin.Holder.Scope != o.Event.Scope {
		return publish.CleanupScan{}, domain.ErrAutomationDenied
	}
	return a.holderScan(ctx, o.Event.Merge.Repo, pin.Holder)
}

func (a *AutomationController) cleanupForge() *cleanupForge {
	if a.cleanup == nil {
		return nil
	}
	return a.cleanup()
}

type cleanupFact struct {
	Pull    *repocleanup.Pull   `json:"pull,omitempty"`
	Branch  *repocleanup.Branch `json:"branch,omitempty"`
	Tracker domain.Digest       `json:"tracker,omitempty"`
	ready   bool
	done    bool
}

func observeCleanup(ctx context.Context, scan publish.CleanupScan, repositoryID int64, e domain.AutomationEffect) (cleanupFact, error) {
	var f cleanupFact
	switch {
	case e.Retarget != nil:
		p, err := scan.Pull(ctx, e.Retarget.Number)
		if err != nil {
			return f, err
		}
		f.Pull = &p
		f.ready = p.Open && p.HeadRepository == repositoryID && p.Head == e.Retarget.Head && p.BaseRef == e.Retarget.OldBaseRef
		f.done = p.BaseRef == e.Retarget.NewBaseRef
	case e.Tracker != nil:
		t, err := scan.Tracker(ctx, e.Tracker.Number)
		if err != nil {
			return f, err
		}
		f.Tracker = domain.Digest(contentaddr.Sum([]byte(t.Body)))
		f.ready = t.Open && f.Tracker == e.Tracker.Previous
		f.done = f.Tracker == e.Tracker.Replacement
	case e.Action == domain.RemoveBranch:
		b, err := scan.Branch(ctx, *e.Branch)
		if err != nil {
			return f, err
		}
		f.Branch = &b
		f.ready = b.Exists && !b.Default && !b.Protected && b.Tip == e.Head
		f.done = !b.Exists
	default:
		return f, domain.ErrAutomationUnsupported
	}
	return f, nil
}

func (f cleanupFact) receipt(i domain.AutomationIntent, now time.Time) (domain.AutomationReceipt, error) {
	r := domain.AutomationReceipt{Payload: i.Payload, Observed: now.UTC()}
	id, err := domain.AutomationDigest(i)
	if err != nil {
		return r, err
	}
	evidence, err := domain.AutomationDigest(struct {
		Attempt domain.Digest `json:"attempt"`
		Fact    cleanupFact   `json:"fact"`
	}{id, f})
	r.Attempt, r.Cleanup = id, &domain.CleanupReceipt{Evidence: evidence}
	return r, err
}

func branchUsers(pulls []repocleanup.Pull, m repocleanup.Merge) []int {
	var users []int
	for _, p := range pulls {
		if p.Open && (p.BaseRef == m.HeadRef || p.HeadRepository == m.Repository && p.HeadRef == m.HeadRef) {
			users = append(users, p.Number)
		}
	}
	return users
}

type cleanupTransport struct{ a *AutomationController }

func (t cleanupTransport) Supports(action domain.AutomationAction) bool {
	return cleanupAction(action) && t.a.cleanupForge() != nil
}

func (t cleanupTransport) Check(ctx context.Context, o domain.AutomationOccurrence, e domain.AutomationEffect) error {
	scan, err := t.a.cleanupScan(ctx, o)
	if err != nil {
		return err
	}
	if e.Action == domain.RemoveBranch {
		pulls, err := scan.OpenPulls(ctx)
		if err != nil {
			return err
		}
		if len(branchUsers(pulls, repocleanup.MergeOf(o))) > 0 {
			return domain.ErrAutomationDenied
		}
	}
	f, err := observeCleanup(ctx, scan, o.Event.Scope.RepositoryID, e)
	if err != nil {
		return err
	}
	if !f.ready {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (t cleanupTransport) Start(ctx context.Context, i domain.AutomationIntent, o domain.AutomationOccurrence, e domain.AutomationEffect, token publish.InstallationToken) <-chan domain.AutomationReceipt {
	result := make(chan domain.AutomationReceipt, 1)
	underway := make(chan struct{})
	begun := sync.OnceFunc(func() { close(underway) })
	go func() {
		defer close(result)
		defer begun()
		if r, ok := t.run(ctx, i, o, e, token, begun); ok {
			result <- r
		}
	}()
	<-underway
	return result
}

func (t cleanupTransport) run(ctx context.Context, i domain.AutomationIntent, o domain.AutomationOccurrence, e domain.AutomationEffect, token publish.InstallationToken, begun func()) (domain.AutomationReceipt, bool) {
	var sent atomic.Bool
	err := t.beginWrite(ctx, o, e, token, &sent, begun)
	if !sent.Load() || errors.Is(err, publish.ErrPublicationConflict) {
		r, err := notSent(i, t.a.now())
		return r, err == nil
	}
	begun()
	scan, err := t.a.cleanupScan(ctx, o)
	if err != nil {
		return domain.AutomationReceipt{}, false
	}
	f, err := observeCleanup(ctx, scan, o.Event.Scope.RepositoryID, e)
	if err != nil || !f.done {
		return domain.AutomationReceipt{}, false
	}
	r, err := f.receipt(i, t.a.now())
	return r, err == nil
}

func (t cleanupTransport) beginWrite(ctx context.Context, o domain.AutomationOccurrence, e domain.AutomationEffect, token publish.InstallationToken, sent *atomic.Bool, begun func()) error {
	forge := t.a.cleanupForge()
	if forge == nil {
		return domain.ErrAutomationUnsupported
	}
	if e.Action == domain.RemoveBranch {
		return forge.remove(ctx, token.Repo, token.RepositoryID, token, e, func(start func() error) error {
			defer begun()
			err := start()
			if err == nil {
				sent.Store(true)
			}
			return err
		})
	}
	writer := forge.writer(o.Event.Merge.Repo, o.Event.Scope.RepositoryID)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:      func(httptrace.GotConnInfo) { sent.Store(true) },
		WroteRequest: func(httptrace.WroteRequestInfo) { begun() },
	})
	switch {
	case e.Retarget != nil:
		return writer.RetargetPull(ctx, token, e.Retarget.Number, e.Retarget.NewBaseRef)
	case e.Tracker != nil:
		text, err := t.a.readContent(cleanupText, e.Tracker.Replacement)
		if err != nil {
			return err
		}
		return writer.EditTracker(ctx, token, e.Tracker.Number, string(text))
	}
	return domain.ErrAutomationUnsupported
}

func (a *AutomationController) settleObserved(ctx context.Context, s domain.AutomationScope) error {
	pending := map[domain.Digest]store.AutomationWork{}
	occurrences := map[domain.Digest]domain.AutomationOccurrence{}
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		unknown, err := a.unknownAutomation(ctx, tx, s)
		if err != nil {
			return err
		}
		for id, w := range unknown {
			if !cleanupAction(w.Effect.Action) {
				continue
			}
			pending[id] = w
			if occurrences[w.Effect.Occurrence], err = tx.AutomationOccurrence(ctx, w.Effect.Occurrence); err != nil {
				return err
			}
		}
		return nil
	})
	for _, w := range pending {
		err = errors.Join(err, a.settleOne(ctx, occurrences[w.Effect.Occurrence], w))
	}
	return err
}

func (a *AutomationController) settleOne(ctx context.Context, o domain.AutomationOccurrence, w store.AutomationWork) error {
	if _, busy := a.active.LoadOrStore(w.Uncertain.Obligation, true); busy {
		return nil
	}
	defer a.active.Delete(w.Uncertain.Obligation)
	scan, err := a.cleanupScan(ctx, o)
	if err != nil {
		return err
	}
	f, err := observeCleanup(ctx, scan, o.Event.Scope.RepositoryID, w.Effect)
	if err != nil || !f.done {
		return err
	}
	r, err := f.receipt(*w.Uncertain, a.now())
	if err != nil {
		return err
	}
	return a.settle(ctx, *w.Uncertain, w.Effect, r)
}
