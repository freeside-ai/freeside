package store

import (
	"crypto/ed25519"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
)

func automationOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func automationID(t *testing.T, v any) domain.Digest {
	t.Helper()
	d, err := domain.AutomationDigest(v)
	automationOK(t, err)
	return d
}

type automationFixture struct {
	control    domain.AutomationControl
	pin        domain.AutomationSnapshot
	occurrence domain.AutomationOccurrence
	effect     domain.AutomationEffect
	live       domain.AutomationProof
	key        domain.Digest
}

func seedAutomation(t *testing.T, tx *InternalTx, role domain.AutomationRole) automationFixture {
	t.Helper()
	return seedAutomationKey(t, tx, role, nil)
}

func seedAutomationKey(t *testing.T, tx *InternalTx, role domain.AutomationRole, keyForRecovery ed25519.PublicKey, additional ...domain.AutomationAction) automationFixture {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	d := domain.Digest(contentaddr.Sum([]byte("v1")))
	head := strings.Repeat("a", 40)
	tip := strings.Repeat("b", 40)
	s := domain.AutomationScope{Project: "project", RepositoryID: 12, Role: role}
	automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: s.Project, RepositoryID: 12, Repo: "owner/repo"}))
	initial, err := tx.AutomationControl(ctx, s)
	automationOK(t, err)
	if initial.Enabled || initial.Revision != 0 {
		t.Fatal("implicit authority")
	}
	h := domain.AutomationHolder{
		Scope: s, OwnerID: 1, Operator: "owner", Installation: "machine",
		Generation: 2, AppID: 3, BotID: 4, AppInstallationID: 5,
	}
	c := domain.AutomationControl{Designation: h, Consent: h, Revision: 1, Enabled: true}
	automationOK(t, tx.SetAutomationControl(ctx, c))
	if !errors.Is(tx.SetAutomationControl(ctx, c), ErrStaleWrite) {
		t.Fatal("replayed revision")
	}
	b := domain.AutomationBounds{
		Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d,
		Lineage: d, Capabilities: d, Constructor: 1,
	}
	g := domain.AutomationGrant{
		Holder: h, Bounds: b, ValidFrom: now, ValidUntil: now.Add(time.Hour),
		Uses: 3, Cost: 10, Concurrency: 1, Attempts: 2, Backoff: time.Minute,
	}
	event := domain.AutomationEvent{Scope: s, ID: "event", PR: 13, Position: 7, At: now}
	o := domain.AutomationOccurrence{}
	e := domain.AutomationEffect{Head: head}
	switch role {
	case domain.LandApprovedPRs:
		event.Kind = domain.ApprovalObserved
		event.Approval = &domain.AutomationLabelEvent{ActorID: 23, Head: head}
		o.Landing = &domain.LandingArtifact{
			HeadRef: "refs/heads/change", Permission: "admin", BaseRef: "refs/heads/main",
			DeclaredScope: []string{"daemon/"}, Proof: d,
		}
		e.Action = domain.MergePR
		e.Merge = &domain.AutomationMerge{BaseRef: o.Landing.BaseRef, Tip: tip}
	case domain.MergeCleanup:
		event.Kind = domain.MergeObserved
		event.Merge = &domain.PullMergeFact{
			Repo: "owner/repo", RepositoryID: 12, PRNumber: 13, State: domain.PullRequestClosed,
			Merged: true, MergeCommitSHA: tip, BaseRef: "refs/heads/main",
			HeadSHA: head, ObservedAt: now,
		}
		o.Cleanup = &domain.CleanupArtifact{HeadRepositoryID: s.RepositoryID, HeadRef: "refs/heads/feature", ClosingIssues: []int{17}, Proof: d}
		e.Action = domain.EditTracker
		e.Tracker = &domain.AutomationTrackerEdit{Number: 18, Previous: d, Replacement: automationID(t, "edit")}
	}
	g.Action = e.Action
	automationOK(t, tx.RecordAutomationGrant(ctx, g))
	id, err := g.ID()
	automationOK(t, err)
	p := domain.AutomationSnapshot{
		Holder: h, Revision: 1,
		Build: d, Lineage: d, Evaluator: d, Facts: d, Capabilities: d,
		Grants: []domain.AutomationGrantID{id},
	}
	if role == domain.LandApprovedPRs {
		report := g
		report.Action = domain.ReportHandBack
		automationOK(t, tx.RecordAutomationGrant(ctx, report))
		reportID, err := report.ID()
		automationOK(t, err)
		p.Grants = append(p.Grants, reportID)
	}
	for _, action := range additional {
		extra := g
		extra.Action = action
		automationOK(t, tx.RecordAutomationGrant(ctx, extra))
		extraID, err := extra.ID()
		automationOK(t, err)
		p.Grants = append(p.Grants, extraID)
	}
	automationOK(t, tx.AcceptAutomationSnapshot(ctx, p))
	automationOK(t, tx.EnrollGuidance(ctx, guidancetest.Policy(t, p, keyForRecovery)))
	p = admitFixture(t, tx, s, "a", "v1")
	c, err = tx.AutomationControl(ctx, s)
	automationOK(t, err)
	progress := domain.AutomationProgress{Scope: s, Revision: 1, Cutoff: 3, Through: 3}
	automationOK(t, tx.AdvanceAutomationProgress(ctx, progress))
	progress.Revision++
	progress.Through = 7
	automationOK(t, tx.ObserveAutomation(ctx, event, &progress))
	o.Event = event
	o.Snapshot = automationID(t, p)
	e.Occurrence, err = tx.BeginAutomation(ctx, o)
	automationOK(t, err)
	automationOK(t, tx.RecordAutomationEffect(ctx, e))
	key, err := e.Key()
	automationOK(t, err)
	live := domain.AutomationProof{
		ControlRevision: c.Revision, Designation: h, Consent: h, Machine: h,
		Bounds: b, InstalledBuild: d, AdmittedSnapshot: o.Snapshot,
		AuthorizedEffect: automationID(t, e), Grant: id, Now: now,
		Epoch: 1, Fence: 7, Supported: true,
	}
	return automationFixture{c, p, o, e, live, key}
}

func admitFixture(t *testing.T, tx *InternalTx, s domain.AutomationScope, letter, text string) domain.AutomationSnapshot {
	t.Helper()
	ctx := t.Context()
	state, err := tx.guidanceState(ctx, s)
	automationOK(t, err)
	candidate := guidancetest.Export(s.Role, letter, text)
	advice, err := state.policy.Verify(candidate, state.observation.Boundary)
	automationOK(t, err)
	automationOK(t, state.publish(ctx, tx, candidate, advice, nil, nil))
	p, err := tx.LastAutomationSnapshot(ctx, s)
	automationOK(t, err)
	return p
}

func TestAutomationApprovalAfterSettledPush(t *testing.T) {
	t.Parallel()
	for _, laterPush := range []bool{false, true} {
		checkApprovalAfterSettledPush(t, laterPush)
	}
}

func checkApprovalAfterSettledPush(t *testing.T, laterPush bool) {
	t.Helper()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomationKey(t, tx, domain.LandApprovedPRs, nil, domain.UpdatePRRef)
		next := f.occurrence
		head := f.effect.Merge.Tip
		e := domain.AutomationEffect{
			Occurrence: f.effect.Occurrence, Head: f.effect.Head, Action: domain.UpdatePRRef,
			Update: &domain.AutomationRefUpdate{Ref: next.Landing.HeadRef, NewHead: head},
		}
		automationOK(t, tx.RecordAutomationEffect(ctx, e))
		key, err := e.Key()
		automationOK(t, err)
		f.live.Grant, f.live.AuthorizedEffect = f.pin.Grants[2], automationID(t, e)
		i, err := tx.StartAutomationAttempt(ctx, key, 0, f.live)
		automationOK(t, err)
		next.Event.ID, next.Event.Position, next.Event.At = "new approval", 9, f.live.Now.Add(time.Second)
		next.Event.Approval = &domain.AutomationLabelEvent{ActorID: 23, Head: head}
		if laterPush {
			next.Event.Approval.Head = "4141414141414141414141414141414141414141"
		}
		automationOK(t, tx.ObserveAutomation(ctx, next.Event, &domain.AutomationProgress{Scope: next.Event.Scope, Revision: 3, Cutoff: 3, Through: 9}))
		if _, err = tx.BeginAutomation(ctx, next); !errors.Is(err, ErrStaleWrite) {
			t.Fatalf("uncertain push lost its reservation: %v", err)
		}
		_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{Attempt: automationID(t, i), Payload: i.Payload, Observed: f.live.Now, Landing: &domain.LandingReceipt{ResultHead: head, Evidence: f.key}})
		automationOK(t, err)
		_, err = tx.BeginAutomation(ctx, next)
		automationOK(t, err)
		work, err := tx.UnfinishedAutomation(ctx, e.Occurrence)
		if len(work) != 0 {
			t.Fatalf("superseded approval kept pending work: %+v", work)
		}
		return err
	}))
}

func TestAutomationInterruptedIntent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	s := openTemplateStoreAt(t, path, Options{})
	var f automationFixture
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f = seedAutomation(t, tx, domain.MergeCleanup)
		return nil
	}))
	var checked *ReadTx
	automationOK(t, s.WithAutomationDispatch(ctx, func(tx *ReadTx) error {
		checked = tx
		return tx.RequireNewWorkOpen(ctx)
	}, func() error {
		if _, err := checked.ServerState(ctx); !errors.Is(err, sql.ErrTxDone) {
			t.Fatal("transport started inside transaction", err)
		}
		if stats := s.db.Stats(); stats.InUse != 1 || stats.MaxOpenConnections != 1 {
			t.Fatal("instance pause can commit before transport starts")
		}
		return nil
	}))
	abort := errors.New("abort intent")
	err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.StartAutomationAttempt(ctx, f.key, 4, f.live)
		automationOK(t, err)
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	var first domain.AutomationIntent
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		u, err := tx.AutomationUsage(ctx, f.live.Grant)
		automationOK(t, err)
		if u != (AutomationUsage{}) {
			t.Fatal("rolled back capacity spent")
		}
		bad := f.live
		bad.Bounds.Policy = f.key
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 4, bad); err == nil {
			t.Fatal("stale policy")
		}
		first, err = tx.StartAutomationAttempt(ctx, f.key, 4, f.live)
		automationOK(t, err)
		if first.Number != 1 || first.ControlRevision != f.control.Revision {
			t.Fatal(first)
		}
		second := f.effect
		second.Tracker = &domain.AutomationTrackerEdit{Number: 19, Previous: f.pin.Build, Replacement: f.key}
		automationOK(t, tx.RecordAutomationEffect(ctx, second))
		key, err := second.Key()
		automationOK(t, err)
		proof := f.live
		proof.AuthorizedEffect = automationID(t, second)
		if _, err := tx.StartAutomationAttempt(ctx, key, 1, proof); err == nil {
			t.Fatal("concurrency overspent")
		}
		p := f.pin
		p.Revision++
		v := *p.Guidance
		v.Bytes = []byte("v2")
		v.Version = "2"
		p.Guidance = &v
		if tx.AcceptAutomationSnapshot(ctx, p) == nil {
			t.Fatal("changed guidance without digest")
		}
		v.Digest = domain.Digest(contentaddr.Sum(v.Bytes))
		if !errors.Is(tx.AcceptAutomationSnapshot(ctx, p), domain.ErrAutomationDenied) {
			t.Fatal("self-consistent digest established admission")
		}
		admitFixture(t, tx, p.Holder.Scope, "b", "v2")
		return nil
	}))
	restored := openTemplateStore(t, Options{})
	restoreCheckpoint(t, s, restored)
	automationOK(t, restored.Read(ctx, func(tx *ReadTx) error {
		work, err := tx.UnfinishedAutomation(ctx, f.effect.Occurrence)
		automationOK(t, err)
		if len(work) != 2 || work[0].Uncertain == nil || *work[0].Uncertain != first {
			t.Fatal("checkpoint lost intent")
		}
		return nil
	}))
	automationOK(t, s.Close())
	s = openTemplateStoreAt(t, path, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		work, err := tx.UnfinishedAutomation(ctx, f.effect.Occurrence)
		automationOK(t, err)
		if len(work) != 2 || work[0].Uncertain == nil || *work[0].Uncertain != first || work[1].Uncertain != nil {
			t.Fatalf("lost partial results %+v", work)
		}
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 4, f.live); err == nil {
			t.Fatal("replayed unknown")
		}
		absence := domain.AutomationReceipt{
			Attempt: automationID(t, first), Payload: first.Payload, Observed: f.live.Now,
			Absence: &f.key,
		}
		adopted, err := tx.ReconcileAutomation(ctx, absence)
		automationOK(t, err)
		if !adopted {
			t.Fatal("missing absence")
		}
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 4, f.live); err == nil {
			t.Fatal("backoff skipped")
		}
		f.live.Now = f.live.Now.Add(time.Minute)
		f.live.Fence++
		stale := f.live
		stale.Fence = 1
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 1, stale); !errors.Is(err, ErrStaleWrite) {
			t.Fatalf("stale fence: %v", err)
		}
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 7, f.live); err == nil {
			t.Fatal("cost overspent")
		}
		second, err := tx.StartAutomationAttempt(ctx, f.key, 4, f.live)
		automationOK(t, err)
		if second.Number != 2 || first.Obligation != second.Obligation || first.Payload != second.Payload {
			t.Fatal(second)
		}
		absence.Attempt = automationID(t, second)
		absence.Observed = f.live.Now
		_, err = tx.ReconcileAutomation(ctx, absence)
		automationOK(t, err)
		f.live.Now = f.live.Now.Add(time.Minute)
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live); err == nil {
			t.Fatal("attempt limit skipped")
		}
		work, err = tx.UnfinishedAutomation(ctx, f.effect.Occurrence)
		automationOK(t, err)
		if !work[0].Exhausted {
			t.Fatal("lost exhaustion")
		}
		return nil
	}))
}

func TestAutomationAliasCannotDispatchAfterTransfer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.MergeCleanup)
		old := f.control
		old.Paused = true
		old.Revision++
		automationOK(t, tx.SetAutomationControl(ctx, old))
		next := old.Designation
		next.Generation++
		next.Scope.Project = "alias"
		automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: next.Scope.Project, RepositoryID: next.Scope.RepositoryID, Repo: "owner/repo"}))
		automationOK(t, tx.SetAutomationControl(ctx, domain.AutomationControl{Designation: next, Consent: next, Revision: 1, Enabled: true, Transfer: &domain.AutomationTransfer{Cutoff: f.live.Now, Exclusion: automationID(t, old)}}))
		if _, err := tx.CurrentAutomationControl(ctx, old.Designation.Scope); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("superseded alias", err)
		}
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("old holder", err)
		}
		return nil
	}))
}

func TestAutomationRevocationAndPartialCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	s := openTemplateStoreAt(t, path, Options{})
	var f automationFixture
	var receipt domain.AutomationReceipt
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f = seedAutomation(t, tx, domain.MergeCleanup)
		seedAutomation(t, tx, domain.LandApprovedPRs)
		for _, host := range []domain.ExecutionHostID{"mac", "offline"} {
			e := domain.AutomationEffect{
				Occurrence: f.effect.Occurrence, Action: domain.RemoveCheckout,
				Head: f.effect.Head, Host: &domain.AutomationHost{ID: host, Account: domain.HostRunAccount{Name: new("agent")}, Checkout: "checkout"},
			}
			automationOK(t, tx.RecordAutomationEffect(ctx, e))
			automationOK(t, tx.RecordAutomationEffect(ctx, e))
		}
		i, err := tx.StartAutomationAttempt(ctx, f.key, 3, f.live)
		automationOK(t, err)
		receipt = domain.AutomationReceipt{
			Attempt: automationID(t, i), Payload: i.Payload, Observed: f.live.Now,
			Cleanup: &domain.CleanupReceipt{Evidence: f.key},
		}
		f.control.Revision++
		f.control.Paused = true
		automationOK(t, tx.SetAutomationControl(ctx, f.control))
		paused := f.live
		paused.ControlRevision = f.control.Revision
		if _, err := tx.matchAutomation(ctx, f.effect, paused); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("pause allowed work")
		}
		return tx.RevokeAutomation(ctx, domain.Digest(i.Grant), f.key, f.live.Now)
	}))
	automationOK(t, s.Close())
	s = openTemplateStoreAt(t, path, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		bad := receipt
		bad.Cleanup = &domain.CleanupReceipt{Evidence: f.key, Host: "mac"}
		if _, err := tx.ReconcileAutomation(ctx, bad); err == nil {
			t.Fatal("adopted host substitute")
		}
		for _, want := range []bool{true, false} {
			got, err := tx.ReconcileAutomation(ctx, receipt)
			automationOK(t, err)
			if got != want {
				t.Fatal("receipt not adopted exactly once")
			}
		}
		bad.Cleanup = &domain.CleanupReceipt{Evidence: f.pin.Build}
		if _, err := tx.ReconcileAutomation(ctx, bad); !errors.Is(err, ErrImmutableConflict) {
			t.Fatal(err)
		}
		work, err := tx.UnfinishedAutomation(ctx, f.effect.Occurrence)
		automationOK(t, err)
		if len(work) != 2 || work[0].Effect.Host.ID != "mac" || work[1].Effect.Host.ID != "offline" {
			t.Fatal(work)
		}
		f.control.Revision++
		f.control.Paused = false
		automationOK(t, tx.SetAutomationControl(ctx, f.control))
		f.live.ControlRevision = f.control.Revision
		if _, err := tx.matchAutomation(ctx, f.effect, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatalf("resume restored grant: %v", err)
		}
		notice := domain.AutomationHold{
			Scope: f.occurrence.Event.Scope, PR: 13, Action: f.effect.Action,
			Evidence: f.key, NextStep: "Verify the tracker on GitHub",
		}
		automationOK(t, tx.RaiseAutomationHold(ctx, notice))
		automationOK(t, tx.RaiseAutomationHold(ctx, notice))
		automationOK(t, tx.DismissAutomationNotice(ctx, automationID(t, notice)))
		holds, err := tx.AutomationHolds(ctx, notice.Scope)
		automationOK(t, err)
		if len(holds) != 1 || !holds[0].Dismissed || !reflect.DeepEqual(holds[0].Hold, notice) {
			t.Fatal(holds)
		}
		return nil
	}))
}

func TestAutomationEpisodes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.LandApprovedPRs)
		o := f.occurrence
		e := o.Event
		automationOK(t, tx.ObserveAutomation(ctx, e, nil))
		late := e
		late.ID = "early"
		late.Position = 2
		late.Kind = domain.WithdrawalObserved
		late.Withdrawal = e.Approval
		late.Approval = nil
		automationOK(t, tx.ObserveAutomation(ctx, late, nil))
		p, err := tx.AutomationProgress(ctx, e.Scope)
		automationOK(t, err)
		if p.Through != 7 || p.Revision != 2 {
			t.Fatal(p)
		}
		p.Revision++
		p.Through = 9
		p.Gaps = []domain.AutomationGap{{First: 8, Last: 8}}
		o.Event.ID = "again"
		o.Event.Position = 9
		automationOK(t, tx.ObserveAutomation(ctx, o.Event, &p))
		if _, err := tx.BeginAutomation(ctx, o); err == nil {
			t.Fatal("gap ignored")
		}
		push := domain.AutomationEvent{
			Scope: e.Scope, ID: "push", PR: 14, Position: 8, At: e.At,
			Kind: domain.HeadChangeObserved, Push: &domain.AutomationPush{Before: f.effect.Head, After: f.effect.Merge.Tip, ActorID: 12},
		}
		p.Gaps = nil
		p.Revision++
		automationOK(t, tx.ObserveAutomation(ctx, push, &p))
		id, err := tx.BeginAutomation(ctx, o)
		automationOK(t, err)
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 0, f.live); err == nil {
			t.Fatal("old approval still actionable")
		}
		episodes, err := tx.AutomationOccurrences(ctx, e.Scope)
		automationOK(t, err)
		if !reflect.DeepEqual(episodes, []domain.AutomationOccurrence{f.occurrence, o}) {
			t.Fatal(episodes)
		}
		events, err := tx.AutomationEvents(ctx, e.Scope)
		automationOK(t, err)
		if !reflect.DeepEqual(events, []domain.AutomationEvent{late, e, push, o.Event}) {
			t.Fatal(events)
		}
		step := domain.LandingTransition{
			Occurrence: id, Sequence: 1, ActorID: 3, Head: f.effect.Head,
			Predecessor: f.effect.Head, Tip: f.effect.Merge.Tip, TreeChanges: f.key,
			Verification: f.key, Review: f.key, HandBack: &f.key,
		}
		automationOK(t, tx.AppendLandingTransition(ctx, step))
		report := domain.AutomationEffect{Occurrence: id, Action: domain.ReportHandBack, Head: step.Head, Report: step.HandBack}
		automationOK(t, tx.RecordAutomationEffect(ctx, report))
		withdraw := domain.AutomationEffect{Occurrence: id, Action: domain.WithdrawApproval, Head: step.Head}
		automationOK(t, tx.RecordAutomationEffect(ctx, withdraw))
		proof := f.live
		proof.Grant = f.pin.Grants[1]
		proof.AuthorizedEffect = automationID(t, report)
		key, err := report.Key()
		automationOK(t, err)
		call, err := tx.StartAutomationAttempt(ctx, key, 0, proof)
		automationOK(t, err)
		_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{
			Attempt: automationID(t, call), Payload: call.Payload, Observed: proof.Now,
			Landing: &domain.LandingReceipt{ResultHead: step.Head, Evidence: f.key},
		})
		automationOK(t, err)
		remaining, err := tx.UnfinishedAutomation(ctx, id)
		automationOK(t, err)
		if len(remaining) != 1 || remaining[0].Effect.Action != domain.WithdrawApproval {
			t.Fatalf("partial hand-back: %+v", remaining)
		}
		step.Sequence++
		step.Rework = true
		step.HandBack = nil
		step.Head = step.Tip
		step.Predecessor = step.Tip
		if tx.AppendLandingTransition(ctx, step) == nil {
			t.Fatal("accepted broken chain")
		}
		step.Predecessor = f.effect.Head
		automationOK(t, tx.AppendLandingTransition(ctx, step))
		automationOK(t, tx.RecordAutomationEffect(ctx, withdraw))
		report.Head = step.Head
		if !errors.Is(tx.RecordAutomationEffect(ctx, report), ErrStaleWrite) {
			t.Fatal("hand-back reassigned to rework head")
		}
		history, err := tx.LandingTransitions(ctx, id)
		automationOK(t, err)
		if len(history) != 2 || history[1] != step {
			t.Fatal(history)
		}
		return nil
	}))
}

func TestAutomationStoredVariants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		var actions []domain.AutomationAction
		for _, role := range domain.AllAutomationRoles {
			f := seedAutomation(t, tx, role)
			e := f.effect

			if role == domain.MergeCleanup {
				poll := f.occurrence.Event
				fact := *poll.Merge
				fact.ObservedAt = f.live.Now.Add(time.Minute)
				poll.Merge = &fact
				progress := domain.AutomationProgress{Scope: poll.Scope, Revision: 3, Cutoff: 3, Through: 9}
				automationOK(t, tx.ObserveAutomation(ctx, poll, &progress))
				saved, err := tx.AutomationEvent(ctx, poll.Scope, poll.ID)
				automationOK(t, err)
				if !reflect.DeepEqual(saved, f.occurrence.Event) {
					t.Fatal("repeat poll replaced merge evidence")
				}
				replay := f.occurrence
				replay.Event = poll
				id, err := tx.BeginAutomation(ctx, replay)
				automationOK(t, err)
				if id != e.Occurrence {
					t.Fatal("poll changed occurrence identity")
				}
				alias := poll
				alias.Scope.Project = "next"
				automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: "next", Repo: "owner/repo", RepositoryID: alias.Scope.RepositoryID}))
				automationOK(t, tx.ObserveAutomation(ctx, alias, nil))
				fact.HeadSHA = fact.MergeCommitSHA
				if !errors.Is(tx.ObserveAutomation(ctx, poll, nil), ErrImmutableConflict) {
					t.Fatal("accepted conflicting merge")
				}
				dup := f.occurrence
				dup.Event.ID = "duplicate merge"
				automationOK(t, tx.ObserveAutomation(ctx, dup.Event, nil))
				if _, err := tx.BeginAutomation(ctx, dup); err == nil {
					t.Fatal("second obligation for same merge")
				}
			}
			for _, a := range domain.AllAutomationActions {
				if a.Role() != role || a == e.Action {
					continue
				}
				x := domain.AutomationEffect{Occurrence: e.Occurrence, Head: e.Head, Action: a}
				switch a {
				case domain.RetryCI:
					x.Job = &domain.AutomationCIJob{RunID: 12, JobID: 14}
				case domain.UpdatePRRef:
					x.Update = &domain.AutomationRefUpdate{Ref: "refs/heads/change", NewHead: e.Merge.Tip}
				case domain.ReportHandBack:
					x.Report = &f.key
					automationOK(t, tx.AppendLandingTransition(ctx, domain.LandingTransition{
						Occurrence: e.Occurrence, Sequence: 1, ActorID: 9, Predecessor: e.Head,
						Head: e.Head, Tip: e.Merge.Tip, TreeChanges: f.key, Review: f.key,
						Verification: f.key, HandBack: x.Report,
					}))
				case domain.ClearRework:
					automationOK(t, tx.AppendLandingTransition(ctx, domain.LandingTransition{
						Occurrence: e.Occurrence, Sequence: 2, ActorID: 9, Predecessor: e.Head,
						Head: e.Head, Tip: e.Merge.Tip, TreeChanges: f.key, Review: f.key,
						Verification: f.key, Rework: true,
					}))
				case domain.RemoveBranch:
					x.Branch = &f.occurrence.Cleanup.HeadRef
				case domain.RetargetPR:
					x.Retarget = &domain.AutomationRetarget{Number: 88, Head: strings.Repeat("e", 40), OldBaseRef: f.occurrence.Cleanup.HeadRef, NewBaseRef: f.occurrence.Event.Merge.BaseRef}
					for _, alter := range []func(*domain.AutomationRetarget){
						func(r *domain.AutomationRetarget) { r.Number = f.occurrence.Event.PR },
						func(r *domain.AutomationRetarget) { r.OldBaseRef = "refs/heads/other" },
						func(r *domain.AutomationRetarget) { r.NewBaseRef = "refs/heads/other" },
					} {
						wrong, child := x, *x.Retarget
						alter(&child)
						wrong.Retarget = &child
						if !errors.Is(tx.RecordAutomationEffect(ctx, wrong), domain.ErrAutomationDenied) {
							t.Fatal("accepted a retarget outside the merge", child)
						}
					}
				case domain.FastForwardLocalBase:
					x = baseMaintenanceEffect(f.occurrence, e.Occurrence)
					wrong := x
					wrong.Branch = new("refs/heads/other")
					comparison := *x.Maintenance
					comparison.BaseRef = *wrong.Branch
					wrong.Maintenance = &comparison
					if !errors.Is(tx.RecordAutomationEffect(ctx, wrong), domain.ErrAutomationDenied) {
						t.Fatal("accepted unmerged base")
					}
				case domain.PruneLocalRef, domain.RemoveCheckout:
					x.Host = &domain.AutomationHost{ID: "mac", Account: domain.HostRunAccount{Name: new("agent")}, Checkout: "work"}
					if a == domain.PruneLocalRef {
						x.Branch = &f.occurrence.Cleanup.HeadRef
					}
				case domain.MarkRework, domain.WithdrawApproval, domain.MergePR, domain.EditTracker:
				}
				automationOK(t, tx.RecordAutomationEffect(ctx, x))
			}
			effects, err := tx.AutomationEffects(ctx, e.Occurrence)
			automationOK(t, err)
			for _, effect := range effects {
				actions = append(actions, effect.Action)
			}
			if role == domain.LandApprovedPRs {
				if _, err := tx.StartAutomationAttempt(ctx, f.key, 0, f.live); err == nil {
					t.Fatal("hand-back preserved approval")
				}
			}
		}
		for _, a := range domain.AllAutomationActions {
			if !slices.Contains(actions, a) {
				t.Fatal(a)
			}
		}

		return nil
	}))
}

func TestAutomationPinCannotOverrideRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.LandApprovedPRs)
		a := domain.AutomationAdvice{
			CallID:     "call-1",
			Occurrence: f.effect.Occurrence, Facts: f.key, Proposal: "inspect",
			Judgment: "uncertain", WaitUntil: &f.live.Now, Usage: 12,
		}
		automationOK(t, tx.RecordAutomationAdvice(ctx, a))
		automationOK(t, tx.RecordAutomationAdvice(ctx, a))
		second := a
		second.CallID = "call-2"
		automationOK(t, tx.RecordAutomationAdvice(ctx, second))
		advice, err := tx.AutomationAdvice(ctx, a.Occurrence)
		automationOK(t, err)
		if !reflect.DeepEqual(advice, []domain.AutomationAdvice{a, second}) {
			t.Fatal(advice)
		}
		source := automationID(t, f.pin.Guidance.Source)
		automationOK(t, tx.RevokeAutomation(ctx, source, f.key, f.live.Now))
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("revoked guidance allowed")
		}
		alias := f.control
		alias.Revision = 1
		alias.Designation.Scope.Project = "alias"
		alias.Designation.Installation = "other"
		alias.Consent = alias.Designation
		automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: "alias", Repo: "owner/repo", RepositoryID: 12}))
		if !errors.Is(tx.SetAutomationControl(ctx, alias), domain.ErrAutomationDenied) {
			t.Fatal("second project bypassed generation")
		}
		f.control.Revision++
		f.control.Paused = true
		automationOK(t, tx.SetAutomationControl(ctx, f.control))
		f.control.Revision++
		f.control.Designation.Generation++
		f.control.Consent = f.control.Designation
		if tx.SetAutomationControl(ctx, f.control) == nil {
			t.Fatal("generation change without exclusion")
		}
		f.control.Transfer = &domain.AutomationTransfer{
			Cutoff: f.live.Now, Exclusion: f.key, Outstanding: []domain.Digest{f.effect.Occurrence},
		}
		automationOK(t, tx.SetAutomationControl(ctx, f.control))
		history, err := tx.AutomationControlHistory(ctx, f.occurrence.Event.Scope)
		automationOK(t, err)
		if len(history) != 4 || history[0].Source != nil || history[1].Source == nil || !reflect.DeepEqual(history[3], f.control) {
			t.Fatal(history)
		}
		return nil
	}))
}

func TestAutomationReplacePayloadKeepsObligation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.LandApprovedPRs)
		e := f.effect
		step := domain.LandingTransition{
			Occurrence: e.Occurrence, Sequence: 1, Predecessor: e.Head, Head: e.Merge.Tip,
			Tip: e.Merge.Tip, ActorID: 19, TreeChanges: f.key, Verification: f.key, Review: f.key,
		}
		automationOK(t, tx.AppendLandingTransition(ctx, step))
		e.Head = step.Head
		automationOK(t, tx.ReplaceAutomationEffect(ctx, e, f.live.AuthorizedEffect))
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live); err == nil {
			t.Fatal("stale payload proof")
		}
		f.live.AuthorizedEffect = automationID(t, e)
		i, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live)
		automationOK(t, err)
		e.Merge = &domain.AutomationMerge{BaseRef: e.Merge.BaseRef, Tip: step.Predecessor}
		if !errors.Is(tx.ReplaceAutomationEffect(ctx, e, i.Payload), ErrImmutableConflict) {
			t.Fatal("replaced uncertain call")
		}
		absence := domain.AutomationReceipt{Attempt: automationID(t, i), Payload: i.Payload, Observed: f.live.Now, Absence: &f.key}
		_, err = tx.ReconcileAutomation(ctx, absence)
		automationOK(t, err)
		automationOK(t, tx.ReplaceAutomationEffect(ctx, e, i.Payload))
		f.live.AuthorizedEffect = automationID(t, e)
		f.live.Now = f.live.Now.Add(time.Minute)
		next, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live)
		automationOK(t, err)
		if next.Number != 2 || next.Obligation != i.Obligation || next.Payload == i.Payload {
			t.Fatal(next)
		}
		if adopted, err := tx.ReconcileAutomation(ctx, absence); err != nil || adopted {
			t.Fatalf("lost earlier receipt: %t %v", adopted, err)
		}
		return nil
	}))
}

func TestAutomationJudgmentNoticeLeavesEffectAuthorityUnchanged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.MergeCleanup)
		notice := domain.AutomationHold{
			Scope: f.occurrence.Event.Scope, PR: f.occurrence.Event.PR, Action: f.effect.Action,
			JudgmentOnly: true, Evidence: f.key, NextStep: "Review the proposed tracker.",
		}
		automationOK(t, tx.RaiseAutomationHold(ctx, notice))
		_, err := tx.matchAutomation(ctx, f.effect, f.live)
		automationOK(t, err)
		notice.JudgmentOnly = false
		automationOK(t, tx.RaiseAutomationHold(ctx, notice))
		if _, err := tx.matchAutomation(ctx, f.effect, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("ignored effect hold", err)
		}
		return nil
	}))
}

func TestAutomationDismissalKeepsHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.LandApprovedPRs)
		hold := domain.AutomationHold{Scope: f.occurrence.Event.Scope, PR: 13, Action: domain.MergePR, Evidence: f.key, NextStep: "Verify the head"}
		hold.Host = &domain.AutomationHost{ID: "mac", Account: domain.HostRunAccount{Name: new("agent")}, Checkout: "work"}
		if tx.RaiseAutomationHold(ctx, hold) == nil {
			t.Fatal("host-specific merge hold")
		}
		hold.Host = nil
		automationOK(t, tx.RaiseAutomationHold(ctx, hold))
		automationOK(t, tx.DismissAutomationNotice(ctx, automationID(t, hold)))
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 0, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("dismissal cleared hold")
		}
		return nil
	}))
}

func baseMaintenanceEffect(o domain.AutomationOccurrence, id domain.Digest) domain.AutomationEffect {
	m := o.Event.Merge
	return domain.AutomationEffect{
		Occurrence: id, Action: domain.FastForwardLocalBase, Head: m.HeadSHA, Branch: &m.BaseRef,
		Host: &domain.AutomationHost{ID: "mac", Account: domain.HostRunAccount{Name: new("agent")}, Checkout: "work"},
		Maintenance: &domain.MaintenanceComparison{
			Registration: domain.MaintenanceRegistration{Scope: domain.MaintenanceScope{Scope: o.Event.Scope, Host: "mac", Name: "agent", UID: 501, Action: domain.FastForwardLocalBase}, Checkout: "work", Root: "root", Clone: "clone", Worktree: "tree", Revision: 1},
			HeadRef:      o.Cleanup.HeadRef, BaseRef: m.BaseRef, MergeCommit: m.MergeCommitSHA,
			Base: &domain.MaintenanceBase{Old: strings.Repeat("c", 40), Target: m.MergeCommitSHA},
		},
	}
}

func TestAutomationManualForkCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.MergeCleanup)
		o := f.occurrence
		o.Event.ID = "fork-merge"
		o.Event.PR++
		o.Event.Merge.PRNumber = o.Event.PR
		o.Cleanup.HeadRepositoryID = 32
		o.Cleanup.HeadRef = o.Event.Merge.BaseRef
		automationOK(t, tx.ObserveAutomation(ctx, o.Event, nil))
		e := f.effect
		id, err := tx.BeginAutomation(ctx, o)
		automationOK(t, err)
		e.Occurrence = id
		automationOK(t, tx.RecordAutomationEffect(ctx, e))
		remove := domain.AutomationEffect{Occurrence: e.Occurrence, Action: domain.RemoveBranch, Head: e.Head, Branch: &o.Cleanup.HeadRef}
		if !errors.Is(tx.RecordAutomationEffect(ctx, remove), domain.ErrAutomationDenied) {
			t.Fatal("fork branch treated as local")
		}
		child := domain.AutomationEffect{Occurrence: id, Action: domain.RetargetPR, Head: e.Head, Retarget: &domain.AutomationRetarget{
			Number: o.Event.PR + 1, Head: strings.Repeat("e", 40), OldBaseRef: "refs/heads/feature", NewBaseRef: o.Event.Merge.BaseRef,
		}}
		if child.Validate() != nil || !errors.Is(tx.RecordAutomationEffect(ctx, child), domain.ErrAutomationDenied) {
			t.Fatal("fork merge moved a child")
		}
		base := baseMaintenanceEffect(o, id)
		base.Maintenance.HeadRef = "refs/heads/feature"
		if base.Validate() != nil || !errors.Is(tx.RecordAutomationEffect(ctx, base), domain.ErrAutomationDenied) {
			t.Fatal("fork allowed a base update")
		}
		return nil
	}))
}

func TestAutomationUnprovedApprovalSupersedesPriorGrant(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f := seedAutomation(t, tx, domain.LandApprovedPRs)
		unknown := f.occurrence
		unknown.Event.ID = "latest"
		unknown.Event.Position++
		unknown.Event.Approval = &domain.AutomationLabelEvent{ActorID: 13}
		p := domain.AutomationProgress{Scope: unknown.Event.Scope, Revision: 3, Cutoff: 3, Through: 8}
		automationOK(t, tx.ObserveAutomation(ctx, unknown.Event, &p))
		if _, err := tx.BeginAutomation(ctx, unknown); err == nil {
			t.Fatal("unproved approval started work")
		}
		unknown.Event.Approval.Head = f.occurrence.Event.Approval.Head
		if _, err := tx.BeginAutomation(ctx, unknown); !errors.Is(err, ErrImmutableConflict) {
			t.Fatal("caller supplied a head for the raw event", err)
		}
		if _, err := tx.StartAutomationAttempt(ctx, f.key, 0, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("earlier approval survived")
		}
		return nil
	}))
}
