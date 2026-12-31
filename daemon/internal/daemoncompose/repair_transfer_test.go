package daemoncompose

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRepairReleaseRequiresExactRemoteAndGeneration(t *testing.T) {
	t.Parallel()
	r := repairTransfer{Repository: 42, PR: 11, Decision: delegationID(t, "decision"), Generation: 3, Head: servedTipA}
	live := automationAdmission{}
	live.shared.Current.Generation = 3
	live.Designation.Scope.RepositoryID = 42
	live.Repair = &repairObservation{Target: r, LiveHead: r.Head, Drained: true, Reconciled: true, Rework: true, Ref: "refs/land/transfer/landing/11"}
	requireDelegation(t, r.verify(live, false))
	if r.verify(live, true) == nil {
		t.Fatal("absence proved transfer")
	}
	live.RepairSlots = []engine.AutomationRelease{{Role: domain.LandApprovedPRs, Generation: 3, PR: 11, Head: r.Head, LiveHead: r.Head, To: "standalone"}}
	live.Repair.Tree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	live.Repair.Commit = servedTipB
	live.Repair.Message = "land transfer\n\nformat: 1\nrole: landing\npr: 11\nhead: " + servedTipA + "\ngeneration: 3\nto: standalone\n"
	requireDelegation(t, r.verify(live, true))
	for _, change := range []func(*repairObservation){
		func(p *repairObservation) { p.Tree = servedTipA },
		func(p *repairObservation) { p.Message += "to: standalone\n" },
		func(p *repairObservation) { p.Target.Head = servedTipB },
		func(p *repairObservation) { p.Target.Generation++ },
		func(p *repairObservation) { p.Drained = false },
		func(p *repairObservation) { p.Ref = "refs/heads/change" },
	} {
		v := *live.Repair
		change(&v)
		other := live
		other.Repair = &v
		if r.verify(other, true) == nil {
			t.Fatal("accepted mismatched transfer")
		}
	}
	r.PreviousGeneration, r.Previous = r.Generation, r.Head
	r.Generation++
	live.shared.Current.Generation++
	retry := r
	retry.PendingGeneration, retry.PreviousGeneration, retry.Previous = r.PreviousGeneration, 0, ""
	live.RepairSlots = nil
	live.Repair.Target = retry
	requireDelegation(t, retry.verify(live, false))
	absent := live
	absent.Repair = &repairObservation{Target: retry, LiveHead: r.Head, Drained: true, Reconciled: true, Rework: true, Ref: r.ref()}
	requireDelegation(t, retry.verify(absent, false))
	if retry.verify(absent, true) == nil {
		t.Fatal("unpublished retry confirmed")
	}
	absent.Repair.Target = r
	renewal := r
	renewal.Head, renewal.PendingGeneration = servedTipB, r.PreviousGeneration
	renew := live
	observed := *live.Repair
	observed.Target, observed.LiveHead, observed.VerifiedSuccessor = renewal, renewal.Head, delegationID(t, "verified")
	renew.Repair = &observed
	requireDelegation(t, renewal.verify(renew, false))
	if renewal.observedPending(observed.Message) {
		t.Fatal("older head promoted as the pending renewal")
	}
	if r.verify(absent, false) == nil {
		t.Fatal("absent confirmed release accepted")
	}
	live.Repair.Target = r
	live.RepairSlots = []engine.AutomationRelease{}
	requireDelegation(t, r.verify(live, false))
	r.Return = true
	r.Previous = r.Head
	live.Repair = &repairObservation{Target: r, LiveHead: r.Head, Drained: true, Reconciled: true, Ref: r.ref()}
	live.RepairSlots = nil
	if r.verify(live, true) == nil {
		t.Fatal("missing ref treated as relinquishment")
	}
	live.Repair.Relinquished = true
	live.Repair.LiveHead = servedTipB
	if r.verify(live, true) == nil {
		t.Fatal("returned a stale head")
	}
	live.Repair.LiveHead = r.Head
	requireDelegation(t, r.verify(live, true))
}

func TestStandaloneRestorationRequiresIndependentEvidence(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	e := domain.AutomationEvent{Scope: domain.AutomationScope{RepositoryID: 42}, PR: 11, ID: "fresh", At: now, Approval: &domain.AutomationLabelEvent{ActorID: 9, Head: servedTipB}}
	live := automationAdmission{}
	if live.admitsRestoration(e) {
		t.Fatal("omitted shared accounts accepted")
	}
	live.SharedAccounts = []int64{10}
	if !live.admitsRestoration(e) {
		t.Fatal("distinct collaborator denied")
	}
	live.SharedAccounts = []int64{9}
	if live.admitsRestoration(e) {
		t.Fatal("shared account admitted without proof")
	}
	proof := restorationEvidence{Repository: 42, PR: 11, Actor: 9, Run: "fix", VerifiedHead: servedTipB, PostLabelHead: servedTipB, EventHead: servedTipB, Event: "fresh", LabelAt: now, VerifiedAt: now.Add(-time.Minute), Attribution: delegationID(t, "attribution"), Verification: delegationID(t, "checks"), OwnerDirected: true, Ordered: true}
	live.Restoration = &proof
	if !live.admitsRestoration(e) {
		t.Fatal("directed restoration refused")
	}
	live.Effect = &automationAuthorization{PR: e.PR, Head: servedTipA}
	e.Position = e.At.Unix()
	e.Scope.Role = domain.LandApprovedPRs
	if !live.coversEvent(e) {
		t.Fatal("successor effect lost its label-time evidence")
	}
	for _, change := range []func(*restorationEvidence){
		func(r *restorationEvidence) { r.OwnerDirected = false },
		func(r *restorationEvidence) { r.PostLabelHead = servedTipA },
		func(r *restorationEvidence) { r.EventHead = servedTipA },
		func(r *restorationEvidence) { r.Event = "old" },
		func(r *restorationEvidence) { r.VerifiedAt = now },
		func(r *restorationEvidence) { r.Attribution = "" },
		func(r *restorationEvidence) { r.PR++ },
		func(r *restorationEvidence) { r.Ordered = false },
	} {
		p := proof
		change(&p)
		if p.admits(e) {
			t.Fatal("accepted unproven approval")
		}
	}
}

type localTransfer struct {
	f         *delegationFixture
	runner    *gitrun.Runner
	loseReply bool
}

func (l localTransfer) git(input string, args ...string) string {
	t := l.f.t
	t.Helper()
	out, err := l.runner.Run(t.Context(), strings.NewReader(input), args...)
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return string(out)
}

type blockedTransfer struct {
	started chan struct{}
	result  chan error
}

func (b blockedTransfer) StartReplaceEmptyTree(context.Context, int64, string, string, string) <-chan error {
	close(b.started)
	return b.result
}

func (l localTransfer) StartReplaceEmptyTree(_ context.Context, repo int64, ref, expected, msg string) <-chan error {
	done := make(chan error, 1)
	done <- l.replace(repo, ref, expected, msg)
	return done
}

func (l localTransfer) replace(repo int64, ref, expected, msg string) error {
	f := l.f
	obs := *f.decision.Repair
	if repo != 42 || ref != fmt.Sprintf("refs/land/transfer/landing/%d", obs.Target.PR) {
		return domain.ErrAutomationDenied
	}
	if msg == "" {
		l.git("", "update-ref", "-d", ref, expected)
		if l.git("", "for-each-ref", ref) != "" {
			return domain.ErrAutomationDenied
		}
		obs.Commit, obs.Tree, obs.Message = "", "", ""
		f.decision.RepairSlots = []engine.AutomationRelease{}
	} else {
		tree := strings.TrimSpace(l.git("", "mktree"))
		commit := strings.TrimSpace(l.git(msg, "commit-tree", tree))
		l.git("", "update-ref", ref, commit, expected)
		obs.Commit = strings.TrimSpace(l.git("", "rev-parse", ref))
		obs.Tree = strings.TrimSpace(l.git("", "rev-parse", ref+"^{tree}"))
		_, obs.Message, _ = strings.Cut(l.git("", "cat-file", "commit", obs.Commit), "\n\n")
		f.decision.RepairSlots = []engine.AutomationRelease{{Role: domain.LandApprovedPRs, Generation: obs.Target.Generation, PR: obs.Target.PR, Head: obs.Target.Head, LiveHead: obs.Target.Head, To: "standalone"}}
	}
	f.decision.Repair = &obs
	f.publish()
	if l.loseReply {
		return context.DeadlineExceeded
	}
	return nil
}

func exerciseRepairTransfer(t *testing.T, f *delegationFixture, id, decision domain.Digest, interrupt bool) {
	t.Helper()
	ctx := t.Context()
	runner, err := gitrun.New(gitrun.Options{Scratch: t.TempDir(), ConfigExtra: []string{"-c", "user.name=fixture", "-c", "user.email=test@example.invalid"}})
	requireDelegation(t, err)
	l := localTransfer{f: f, runner: runner, loseReply: interrupt}
	l.git("", "init", "--bare", "--quiet", "--initial-branch=main")
	r := repairTransfer{Repository: 42, PR: 11, Decision: decision, Generation: 1, Head: servedTipA}
	obs := repairObservation{Target: r, LiveHead: r.Head, Drained: true, Reconciled: true, Rework: true, Ref: r.ref()}
	run := func(want bool) {
		t.Helper()
		current := obs
		current.Target, current.LiveHead = r, r.Head
		f.decision.Repair = &current
		f.publish()
		err := f.a.TransferRepair(ctx, id, r.Head, 1, r.Return, l)
		if (err == nil) != want {
			t.Fatalf("transfer %+v: %v", r, err)
		}
		obs = *f.decision.Repair
	}
	obs.Drained = false
	run(false)
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		slot, ok, err := tx.RepairSlot(ctx, 42, 11)
		if !ok || slot.Parked || slot.PendingHead != "" {
			t.Fatal("failed admission parked the PR")
		}
		return err
	}))
	obs.Drained = true
	if !interrupt {
		current := obs
		f.decision.Repair = &current
		f.publish()
		blocked := blockedTransfer{started: make(chan struct{}), result: make(chan error, 1)}
		done := make(chan error, 1)
		go func() { done <- f.a.TransferRepair(ctx, id, r.Head, 1, false, blocked) }()
		select {
		case <-blocked.started:
		case err := <-done:
			t.Fatalf("transfer never started: %v", err)
		}
		if f.a.TransferRepair(ctx, id, r.Head, 1, false, l) == nil {
			t.Fatal("concurrent transfer admitted")
		}
		f.run("pause")
		blocked.result <- nil
		if err := <-done; err == nil {
			t.Fatal("settled under a superseded control revision")
		}
		f.run("resume")
	}
	run(!interrupt)
	if obs.Commit == "" {
		t.Fatal("lost reply before ref publication")
	}
	l.loseReply = false
	r.Previous, r.PreviousGeneration, r.Head = r.Head, 1, servedTipB
	f.decision.RepairSlots = []engine.AutomationRelease{}
	run(false)
	obs.VerifiedSuccessor = delegationID(t, "verified successor")
	l.loseReply = interrupt
	run(!interrupt)
	l.loseReply = false
	r.Return, r.Previous = true, r.Head
	obs.Rework, obs.Approved = false, interrupt
	run(false)
	obs.Relinquished = true
	run(true)
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		_, present, err := tx.RepairSlot(ctx, 42, 11)
		if present {
			t.Fatal("slot still parked after relinquishment")
		}
		e := domain.AutomationEvent{Scope: f.decision.Designation.Scope, Position: f.now.Unix() + 2, At: f.now.Add(2 * time.Second), PR: 11, Approval: &domain.AutomationLabelEvent{Head: servedTipB}}
		verified := f.now.Add(time.Second)
		requireDelegation(t, tx.CheckRepairReturn(ctx, e, decision, 1, verified))
		if tx.CheckRepairReturn(ctx, e, decision, 1, f.now.Add(-time.Minute)) == nil {
			t.Fatal("accepted verification before the hand-back")
		}
		if tx.CheckRepairReturn(ctx, e, decision, 2, verified) == nil {
			t.Fatal("wrong return generation")
		}
		e.Approval.Head = servedTipA
		if tx.CheckRepairReturn(ctx, e, decision, 1, verified) == nil {
			t.Fatal("stale restoration")
		}
		return err
	}))
}
