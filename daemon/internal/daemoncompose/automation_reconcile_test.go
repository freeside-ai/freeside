package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type observationFixture struct {
	t       *testing.T
	path    string
	r       ActiveResourceReconciler
	control domain.AutomationControl
	pulls   []publish.AutomationPull
	failure error
	calls   int
}

func newObservation(t *testing.T, role domain.AutomationRole) *observationFixture {
	t.Helper()
	f := &observationFixture{t: t, path: filepath.Join(t.TempDir(), "observation.db")}
	p := imageServed("observer", "owner/repo", 42)
	scope := domain.AutomationScope{Project: p.ProjectID, RepositoryID: 42, Role: role}
	h := domain.AutomationHolder{Scope: scope, OwnerID: 7, Operator: "operator", Installation: "machine", Generation: 1, AppID: 1, BotID: 2, AppInstallationID: 3}
	f.control = domain.AutomationControl{Designation: h, Consent: h, Enabled: true, Transfer: &domain.AutomationTransfer{Cutoff: servedNow, Exclusion: storedTestDigest}}
	f.r = ActiveResourceReconciler{
		Store: storetest.Open(t, f.path, store.Options{}), Now: func() time.Time { return servedNow.Add(time.Hour) },
		Pull: func(context.Context, string, int) (publish.PullObservation, error) {
			t.Error("task watch called")
			return publish.PullObservation{}, nil
		},
		automationProjects: func() []ServedProject { return []ServedProject{p} },
		discoverAutomation: func(_ context.Context, w publish.AutomationWatch) ([]publish.AutomationPull, error) {
			f.calls++
			if w.Scope != scope || w.OwnerID != 7 || w.Cutoff != servedNow.Unix() || w.Repo != p.Repo {
				t.Errorf("wrong watch %v", w)
			}
			return f.pulls, f.failure
		},
	}
	if err := bindStartupProject(t.Context(), f.r.Store, p); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *observationFixture) update(paused bool) error {
	f.control.Paused = paused
	f.control.Revision++
	return f.r.Store.WriteInternal(f.t.Context(), func(tx *store.InternalTx) error { return tx.SetAutomationControl(f.t.Context(), f.control) })
}

func (f *observationFixture) pass(wantFailure bool) activeResourceReconcileResult {
	f.t.Helper()
	result, err := f.r.Reconcile(f.t.Context())
	if err != nil || (len(result.Failures) > 0) != wantFailure {
		f.t.Fatalf("pass: %v %v", result.Failures, err)
	}
	return result
}

func (f *observationFixture) records() (domain.AutomationProgress, []domain.AutomationEvent) {
	f.t.Helper()
	ctx := f.t.Context()
	scope := f.control.Designation.Scope
	var p domain.AutomationProgress
	var events []domain.AutomationEvent
	if err := f.r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		p, err = tx.AutomationProgress(ctx, scope)
		if err != nil {
			return err
		}
		events, err = tx.AutomationEvents(ctx, scope)
		if err != nil {
			return err
		}
		occurrences, err := tx.AutomationOccurrences(ctx, scope)
		if err != nil {
			return err
		}
		tasks, err := tx.ListTasks(ctx)
		if err != nil {
			return err
		}
		runs, err := tx.ListRuns(ctx)
		if len(occurrences) != 0 || len(tasks) != 0 || len(runs) != 0 {
			f.t.Error("observation admitted work")
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return p, events
}

func TestAutomationApprovalReplay(t *testing.T) {
	t.Parallel()
	f := newObservation(t, domain.LandApprovedPRs)
	f.pass(false)
	if f.calls != 0 {
		t.Fatal("disabled watch fetched")
	}
	if err := f.update(false); err != nil {
		t.Fatal(err)
	}
	f.pass(false)
	p, events := f.records()
	if p.Cutoff != servedNow.Unix() || len(events) != 0 {
		t.Fatal("empty scan lost cutoff")
	}
	grant := publish.AutomationChange{ID: "g", ActorID: 10, At: servedNow.Add(-time.Hour), Kind: domain.ApprovalObserved}
	f.pulls = []publish.AutomationPull{{Number: 9, Open: true, Approved: true, HeadSHA: servedTipA, History: []publish.AutomationChange{grant}}}
	if got := f.pass(false).candidates; len(got) != 1 || !got[0].NeedsAdoption || got[0].Grant.Approval.Head != "" {
		t.Fatalf("adoption: %v", got)
	}
	pull := &f.pulls[0]
	pull.Open = false
	if got := f.pass(false).candidates; len(got) != 0 {
		t.Fatal("closed candidate retained")
	}
	pull.Open = true
	pull.Approved = false
	withdrawal := publish.AutomationChange{ID: "w", ActorID: 11, At: servedNow.Add(time.Minute), Kind: domain.WithdrawalObserved}
	pull.History = []publish.AutomationChange{withdrawal, grant}
	if got := f.pass(false).candidates; len(got) != 0 {
		t.Fatal("withdrawn approval retained")
	}
	again := publish.AutomationChange{ID: "g2", ActorID: 12, At: servedNow.Add(2 * time.Minute), Kind: domain.ApprovalObserved}
	push := publish.AutomationChange{ID: "p", ActorID: 13, At: again.At, Kind: domain.HeadChangeObserved, Before: servedTipB, After: servedTipA}
	pull.Approved = true
	pull.History = []publish.AutomationChange{again, grant, withdrawal, again, push}
	f.failure = errors.New("page unavailable")
	if got := f.pass(true).candidates; len(got) != 0 {
		t.Fatal("partial delivery")
	}
	if err := f.r.Store.Close(); err != nil {
		t.Fatal(err)
	}
	f.r.Store = storetest.Open(t, f.path, store.Options{})
	f.r.projects = nil
	p, events = f.records()
	if len(p.Gaps) == 0 || len(events) != 4 || events[2].Position != events[3].Position {
		t.Fatalf("restart: %+v %v", p, events)
	}
	f.failure = nil
	pull.History = []publish.AutomationChange{again, grant, push}
	f.pass(true)
	if progress, _ := f.records(); len(progress.Gaps) == 0 {
		t.Fatal("missing withdrawal cleared gap")
	}
	pull.History = append(pull.History, withdrawal)
	if got := f.pass(false).candidates; len(got) != 1 || got[0].NeedsAdoption || got[0].Grant.ID != "g2" || got[0].Grant.Approval.Head != "" {
		t.Fatalf("regrant: %v", got)
	}
	p, after := f.records()
	if len(p.Gaps) != 0 || !reflect.DeepEqual(events, after) {
		t.Fatal("replay changed events")
	}
	pull.History[0].ActorID++
	if result := f.pass(true); !errors.Is(result.Failures[0], store.ErrImmutableConflict) {
		t.Fatal(result.Failures)
	}
}

func TestAutomationTransferRequiresExplicitAdoption(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	ctx := t.Context()
	event := domain.AutomationEvent{Scope: f.decision.Designation.Scope, ID: "before", PR: 13, Position: f.handover.Cutoff.Unix(), At: f.handover.Cutoff, Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{ActorID: 17, Head: servedTipA}}
	o := domain.AutomationOccurrence{Event: event, Landing: &domain.LandingArtifact{BaseRef: "refs/heads/main", HeadRef: "refs/heads/fix", Permission: "write", DeclaredScope: []string{"src/**"}, Proof: delegationID(t, event)}}
	f.run("setup")
	f.run("resume")
	requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ObserveAutomation(ctx, event, &domain.AutomationProgress{Scope: event.Scope, Revision: 1, Cutoff: event.Position - 60, Through: event.Position + 1})
	}))
	if _, err := f.a.Begin(ctx, o); !errors.Is(err, store.ErrStaleWrite) {
		t.Fatal("unadopted approval", err)
	}
}

func TestAutomationFirstTransferAdoptsOnlyReleasedWork(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	ctx := t.Context()
	event := domain.AutomationEvent{Scope: f.decision.Designation.Scope, ID: "prior", PR: 13, Position: f.handover.Cutoff.Unix() - 1, At: f.handover.Cutoff.Add(-time.Second), Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{ActorID: 17, Head: servedTipA}}
	id, err := transferEventID(event)
	requireDelegation(t, err)
	f.handover.PendingApprovals = []domain.Digest{id}
	f.handover.ReplayFrom = event.Position - 1
	f.publish()
	f.run("setup")
	f.refresh("a", "v1")
	f.run("resume")
	requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		progress, err := tx.AutomationProgress(ctx, event.Scope)
		if err != nil {
			return err
		}
		if progress.Cutoff != f.handover.ReplayFrom || progress.Through != progress.Cutoff {
			t.Fatal("missing replay boundary", progress)
		}
		progress.Through = f.now.Unix() - 1
		progress.Revision++
		return tx.ObserveAutomation(ctx, event, &progress)
	}))
	o := domain.AutomationOccurrence{Event: event, Landing: &domain.LandingArtifact{BaseRef: "refs/heads/main", HeadRef: "refs/heads/fix", Permission: "write", DeclaredScope: []string{"src/**"}, Proof: delegationID(t, event)}}
	if _, err := f.a.Begin(ctx, o); err != nil {
		t.Fatal(err)
	}
	live := automationAdmission{handover: f.handover, shared: f.handover}
	live.SharedAccounts = []int64{}
	live.handover.HandBacks = []domain.Digest{id}
	if live.coversEvent(event) {
		t.Fatal("handed-back approval still active")
	}
	live.handover.HandBacks = nil
	live.RepairSlots = []engine.AutomationRelease{{Role: event.Scope.Role, PR: event.PR, Head: servedTipA, LiveHead: servedTipA, To: "standalone", Generation: 2}}
	if live.coversEvent(event) {
		t.Fatal("competing with released repair")
	}
}

func TestAutomationAdoptsPendingManualMerge(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	event := f.adoptManual(servedTipA, servedTipB).Event
	ctx := t.Context()
	scope := event.Scope
	live := automationAdmission{handover: f.handover, shared: f.handover}
	live.shared.Releases = nil
	if live.coversEvent(event) {
		t.Fatal("missing renewed cleanup transfer")
	}
	release := f.handover.Releases[0]
	release.Head, release.LiveHead = servedTipB, servedTipB
	live.shared.Releases = []engine.AutomationRelease{release}
	if live.coversEvent(event) {
		t.Fatal("renewal for another head")
	}
	scope.Role = domain.LandApprovedPRs
	v, err := f.a.Run(ctx, AutomationCommand{Scope: scope, Operation: "inspect"})
	requireDelegation(t, err)
	if v.Enabled || v.Revision != 0 {
		t.Fatal("manual merge started a landing queue")
	}
}

func (f *delegationFixture) adoptManual(head, merge string) domain.AutomationOccurrence {
	t := f.t
	t.Helper()
	ctx := t.Context()
	scope := f.decision.Designation.Scope
	at := f.handover.Cutoff.Add(-time.Minute)
	pull := publish.AutomationPull{Number: 19, MergedAt: &at, HeadRepositoryID: scope.RepositoryID, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", HeadSHA: head, MergeCommit: merge}
	f.handover.ReplayFrom = at.Unix() - 1
	f.handover.Installations[0].Pending = []int{pull.Number}
	f.handover.Releases = []engine.AutomationRelease{{Role: scope.Role, PR: pull.Number, Generation: 1, Head: pull.HeadSHA, LiveHead: pull.HeadSHA, Merged: true, MergeCommit: pull.MergeCommit, To: "freeside"}}
	episode, err := engine.AutomationEpisode(scope.RepositoryID, scope.Role, pull.Number, pull.MergeCommit)
	requireDelegation(t, err)
	f.handover.UnfinishedCleanup = []domain.Digest{episode}
	f.publish()
	f.run("setup")
	f.refresh("a", "v1")
	f.run("resume")
	var event domain.AutomationEvent
	requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		progress, err := tx.AutomationProgress(ctx, scope)
		if err != nil {
			return err
		}
		events := pullEvents(publish.AutomationWatch{Scope: scope, Repo: selectorRepo, Cutoff: progress.Cutoff}, pull, f.now)
		if len(events) != 1 {
			t.Fatal("missing manual merge")
		}
		event = events[0]
		progress.Revision++
		progress.Through = f.now.Unix() - 1
		return tx.ObserveAutomation(ctx, event, &progress)
	}))
	o := domain.AutomationOccurrence{Event: event, Cleanup: &domain.CleanupArtifact{HeadRepositoryID: scope.RepositoryID, HeadRef: pull.HeadRef, ClosingIssues: []int{}, Proof: delegationID(t, event)}}
	id, err := f.a.Begin(ctx, o)
	requireDelegation(t, err)
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		o, err = tx.AutomationOccurrence(ctx, id)
		return err
	}))
	return o
}

func TestAutomationRetainedRoleRequiresCurrentTransfer(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	f.run("setup")
	old := f.handover
	next := old.Next
	next.Scope.Role = domain.MergeCleanup
	next.Generation++
	other := old
	other.Previous = old.Current
	other.Current.Generation++
	other.Current.Cleanup = "freeside"
	other.LanderRead, other.CleanupRead, other.Next = other.Current, other.Current, next
	transfer, err := other.Transfer(f.now)
	requireDelegation(t, err)
	f.put("evidence/"+contentaddr.Hex(string(transfer.Exclusion)), other)
	d := f.decision
	d.SharedTransfer = transfer.Exclusion
	f.response.Store(&d)
	if f.run("resume").Paused {
		t.Fatal("other role on a remote installation blocked resume")
	}
	f.run("pause")
	f.publish()
	requireDelegation(t, f.a.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.SetAutomationControl(t.Context(), domain.AutomationControl{Designation: next, Consent: next, Revision: 1, Enabled: true, Paused: true, Transfer: transfer})
	}))
	if _, err = f.a.Run(t.Context(), f.command("resume")); err == nil {
		t.Fatal("retained holder resumed under stale shared generation")
	}
	f.response.Store(&d)
	if f.run("resume").Paused {
		t.Fatal("retained holder still paused")
	}
}

func TestAutomationManualMergeReplay(t *testing.T) {
	t.Parallel()
	f := newObservation(t, domain.MergeCleanup)
	if err := f.update(false); err != nil {
		t.Fatal(err)
	}
	merge := func(n int, delta time.Duration) publish.AutomationPull {
		at := servedNow.Add(delta)
		return publish.AutomationPull{Number: n, MergedAt: &at, HeadRepositoryID: 43, BaseRef: "refs/heads/main", HeadRef: "refs/heads/main", HeadSHA: servedTipA, MergeCommit: servedTipB}
	}
	f.pulls = []publish.AutomationPull{merge(1, -time.Minute), merge(2, 0), {Number: 3}, merge(4, time.Minute)}
	f.pass(false)
	p, events := f.records()
	if p.Cutoff != servedNow.Unix() || len(events) != 2 || events[0].PR != 2 || events[0].Position != p.Cutoff ||
		events[1].PR != 4 || events[1].Merge.ObservedAt != f.r.Now() || events[1].At != servedNow.Add(time.Minute) {
		t.Fatalf("late poll: %v %v", p, events)
	}
	event := events[1]
	edit := domain.AutomationEffect{Occurrence: delegationID(t, "old pin"), Action: domain.EditTracker, Head: servedTipA, Tracker: &domain.AutomationTrackerEdit{Number: 5, Previous: delegationID(t, "before"), Replacement: delegationID(t, "after")}}
	confirmed, err := transferEffectKey(event, edit)
	requireDelegation(t, err)
	event.Scope.Project = "alias"
	mergeFact := *event.Merge
	mergeFact.ObservedAt = mergeFact.ObservedAt.Add(time.Minute)
	event.Merge = &mergeFact
	edit.Occurrence = delegationID(t, "new pin")
	key, err := transferEffectKey(event, edit)
	requireDelegation(t, err)
	if key != confirmed {
		t.Fatal("another holder can replay the confirmed tracker edit")
	}
	edit.Tracker.Number++
	if key, err = transferEffectKey(event, edit); err != nil || key == confirmed {
		t.Fatal("unrelated cleanup blocked", err)
	}
	if err := f.update(true); err != nil {
		t.Fatal(err)
	}
	f.pass(false)
	if f.calls != 1 {
		t.Fatal("paused scan")
	}
	if err := f.update(false); err != nil {
		t.Fatal(err)
	}
	f.failure = errors.New("outage")
	f.pulls = nil
	f.pass(true)
	if g, _ := f.records(); len(g.Gaps) == 0 || g.Through < p.Through {
		t.Fatal("outage hidden")
	}
	f.failure = nil
	f.r.Now = func() time.Time { return servedNow.Add(2 * time.Hour) }
	f.pulls = []publish.AutomationPull{merge(2, 0), merge(4, time.Minute), merge(5, time.Second), merge(6, time.Second)}
	f.pass(false)
	p, after := f.records()
	if len(p.Gaps) != 0 || len(after) != 4 || after[1].PR != 5 || after[2].PR != 6 || !reflect.DeepEqual(events[1], after[3]) {
		t.Fatalf("late facts: %v %v", p, after)
	}
	other := f.control.Designation.Scope
	other.Project = "alias"
	w := publish.AutomationWatch{Repo: "owner/repo", Scope: other, Cutoff: p.Cutoff}
	replay, _, err := automationEvidence(w, f.pulls, automationSnapshot{}, f.r.Now())
	if err != nil || !slices.ContainsFunc(replay, func(e domain.AutomationEvent) bool { return e.ID == events[0].ID && e.Position == events[0].Position }) {
		t.Fatalf("alias: %v %v", replay, err)
	}
}

func TestAutomationTransferAndScanBoundary(t *testing.T) {
	t.Parallel()
	f := newObservation(t, domain.LandApprovedPRs)
	if err := f.update(false); err != nil {
		t.Fatal(err)
	}
	if err := f.update(true); err != nil {
		t.Fatal(err)
	}
	f.control.Designation.Generation++
	f.control.Consent = f.control.Designation
	f.control.Transfer.Cutoff = servedNow.Add(2 * time.Hour)
	if err := f.update(true); err != nil {
		t.Fatal(err)
	}
	f.control.Transfer = nil
	if err := f.update(false); err != nil {
		t.Fatal(err)
	}
	start := servedNow.Add(3 * time.Hour)
	now := start
	f.r.Now = func() time.Time { return now }
	f.r.discoverAutomation = func(context.Context, publish.AutomationWatch) ([]publish.AutomationPull, error) {
		now = start.Add(time.Minute)
		return []publish.AutomationPull{
			{Number: 1, Open: true, Approved: true, History: []publish.AutomationChange{{ID: "prior", ActorID: 10, At: servedNow.Add(time.Hour), Kind: domain.ApprovalObserved}}},
			{Number: 2, Open: true, Approved: true, History: []publish.AutomationChange{{ID: "during", ActorID: 11, At: start.Add(time.Second), Kind: domain.ApprovalObserved}}},
		}, nil
	}
	got := f.pass(false).candidates
	p, events := f.records()
	if len(got) != 2 || !got[0].NeedsAdoption || got[1].NeedsAdoption || p.Cutoff != servedNow.Unix() || p.Through != start.Unix()-1 || len(events) != 2 || events[1].Position <= p.Through {
		t.Fatalf("transfer and scan boundaries: %v %v %v", got, p, events)
	}
}

func TestAutomationRejectsStaleReads(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"control", "removed"} {
		t.Run("guidance-"+mode, func(t *testing.T) {
			f := newObservation(t, domain.LandApprovedPRs)
			if err := f.update(false); err != nil {
				t.Fatal(err)
			}
			calls := 0
			f.r.guidanceFetch = func(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
				calls++
				if mode == "removed" {
					f.r.automationProjects = func() []ServedProject { return nil }
				} else if err := f.update(true); err != nil {
					t.Fatal(err)
				}
				return guidancetest.Fetch("a", "advice")(ctx, p, boundary, exact)
			}
			f.pass(false)
			if calls != 0 {
				t.Fatal("read unenrolled source")
			}
			ctx := t.Context()
			if err := f.r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				base := storetest.GuidanceBase(t, tx, f.control.Designation)
				if err := tx.EnrollGuidance(ctx, guidancetest.Policy(t, base, nil)); err != nil {
					return err
				}
				var err error
				f.control, err = tx.AutomationControl(ctx, base.Holder.Scope)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			result := f.pass(true)
			if calls != 1 || !errors.Is(result.Failures[0], store.ErrStaleWrite) {
				t.Fatal(result.Failures)
			}
			if p, _ := f.records(); p.Revision != 2 {
				t.Fatal("lost event coverage")
			}
		})
	}
	for _, mode := range []string{"control", "coverage", "missing cutoff", "unserved"} {
		t.Run(mode, func(t *testing.T) {
			f := newObservation(t, domain.LandApprovedPRs)
			if mode == "missing cutoff" {
				f.control.Transfer = nil
			}
			if err := f.update(false); err != nil {
				t.Fatal(err)
			}
			f.r.discoverAutomation = func(ctx context.Context, w publish.AutomationWatch) ([]publish.AutomationPull, error) {
				var err error
				switch mode {
				case "control":
					err = f.update(true)
				case "coverage":
					err = f.r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
						return tx.AdvanceAutomationProgress(ctx, domain.AutomationProgress{Scope: w.Scope, Revision: 1, Cutoff: w.Cutoff, Through: w.Cutoff})
					})
				case "unserved":
					f.r.automationProjects = func() []ServedProject { return nil }
				default:
					t.Error("fetched without cutoff")
				}
				if err != nil {
					t.Error(err)
				}
				return nil, nil
			}
			result := f.pass(true)
			if mode != "missing cutoff" && !errors.Is(result.Failures[0], store.ErrStaleWrite) {
				t.Fatal(result.Failures)
			}
			if p, _ := f.records(); p.Revision != 0 && (mode != "coverage" || p.Revision != 1) {
				t.Fatal("stale coverage committed")
			}
		})
	}
}
