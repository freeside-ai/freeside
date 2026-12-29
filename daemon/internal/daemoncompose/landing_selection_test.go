package daemoncompose

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type selectionReader struct {
	target publish.LandingTarget
	facts  publish.LandingFacts
	reads  int
	change func()
}

func (s *selectionReader) LandingTarget(context.Context, publish.AutomationWatch) (publish.LandingTarget, error) {
	return s.target, nil
}

func (s *selectionReader) LandingFacts(_ context.Context, _ publish.AutomationWatch, _ publish.AutomationPull, _ string, _ publish.LandingTarget) (publish.LandingFacts, error) {
	s.reads++
	if s.reads == 2 && s.change != nil {
		s.change()
	}
	return s.facts, nil
}

func prepareLandingEnrollment(t *testing.T, f *delegationFixture) domain.AutomationGrantID {
	t.Helper()
	enrollment := &f.consent.Enrollment
	enrollment.Guidance = nil
	enrollment.Evaluator = landreadiness.Evaluator()
	capabilities, err := enrollment.CapabilityDigest()
	requireDelegation(t, err)
	enrollment.Bounds.Capabilities = capabilities
	f.decision.Grants[0].Bounds = enrollment.Bounds
	id, err := f.decision.Grants[0].ID()
	requireDelegation(t, err)
	enrollment.Grants = []domain.AutomationGrantID{id}
	pin := &f.decision.Snapshot
	pin.Grants, pin.Capabilities, pin.Facts, pin.Evaluator = enrollment.Grants, capabilities, landreadiness.Schema, enrollment.Evaluator
	return id
}

func TestLandingSelection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRoleDelegation(t, domain.LandApprovedPRs)
	h := f.decision.Designation
	id := prepareLandingEnrollment(t, f)
	pin := &f.decision.Snapshot
	f.publish()
	f.run("setup")
	f.run("resume")
	project := imageServed(h.Scope.Project, selectorRepo, 42)
	at := f.now.Add(-time.Minute)
	pull := publish.AutomationPull{Number: 9, HeadRepositoryID: 42, Open: true, Approved: true, BaseRef: "refs/heads/main", HeadRef: "refs/heads/change", HeadSHA: servedTipA, Labels: []string{"approved"}, History: []publish.AutomationChange{{ID: "one", At: at, ActorID: 12, Kind: domain.ApprovalObserved}}}
	pulls := []publish.AutomationPull{pull}
	reader := &selectionReader{target: publish.LandingTarget{Branch: "main", Tip: servedTipB, Policy: delegationID(t, "AGENTS"), Permission: "write", HandBack: "needs-rework", Reviewer: "none"}}
	reader.facts = publish.LandingFacts{ActorID: 12, Permission: "write", Facts: landreadiness.Facts{
		Head: servedTipA, BaseBranch: "main", DefaultBranch: "main", Labels: pull.Labels, ApprovalLabel: "approved", HandBackLabel: "needs-rework", Reviewer: "none", ApproverPermission: "write",
		CreatedAt: at.Add(-time.Hour).Format(time.RFC3339), Timeline: []landreadiness.Event{{Kind: "labeled", At: at.Format(time.RFC3339), Actor: "owner", Label: "approved", Commit: "-"}},
		Roles: []landreadiness.Role{{Login: "owner", Permission: "write"}}, OpenThreads: new(uint64), CompletedReviews: []string{}, CIRuns: []landreadiness.Run{{CreatedAt: at.Add(-time.Minute).Format(time.RFC3339), Head: servedTipA}},
	}, Runs: []publish.LandingRun{{ID: 4, Workflow: 3, Number: 2, Attempt: 1, Head: servedTipA, BaseBranch: "main", Jobs: []publish.CheckJob{{ID: 5, RunID: 4, RunAttempt: 1, Name: "required", Status: "completed", Conclusion: "success"}}}}}
	r := ActiveResourceReconciler{Store: f.a.st, automation: f.a, Now: f.a.now, landingReader: func(domain.AutomationHolder) landingReader { return reader }, automationProjects: func() []ServedProject { return []ServedProject{project} }, discoverAutomation: func(context.Context, publish.AutomationWatch) ([]publish.AutomationPull, error) { return pulls, nil }}
	witness := engine.LandingWitness{Grant: engine.LandingGrant{
		Event: pullEvents(publish.AutomationWatch{Scope: h.Scope}, pull, f.now)[0], BaseRef: pull.BaseRef, HeadRef: pull.HeadRef, Head: pull.HeadSHA, Permission: "write", Attribution: "individual", RefVersion: 1, Witness: delegationID(t, "witness"),
		Proposed: []domain.LandingTreeChange{{Path: "src/main.go", After: domain.LandingTreeEntry{Mode: "100644", Object: servedTipA}}},
	}, Scope: []string{"src/**"}, ThroughVersion: 1, HistoryComplete: true, Pushes: []domain.AutomationEvent{}, StandalonePR: true, PrerequisitesMerged: true, RequiredComplete: true, Required: []engine.LandingCheck{{Workflow: 3, Run: 4, Job: 5, Name: "required"}}}
	grants := map[string]engine.LandingWitness{}
	order := []engine.LandingOrder{}
	scan := func() *store.LandingSelection {
		t.Helper()
		open, err := openPullDigest(pulls)
		requireDelegation(t, err)
		f.decision.Landing = &engine.LandingInventory{Release: delegationID(t, "release"), Holder: h, Target: reader.target, OpenPulls: open, Grants: grants, OwnerOrder: order}
		f.publish()
		reader.reads = 0
		_, err = r.reconcileAutomation(ctx, project, h.Scope)
		requireDelegation(t, err)
		return f.run("inspect").Landing
	}
	for pr := 100; pr < 201; pr++ {
		pulls = append(pulls, publish.AutomationPull{Number: pr, Open: true, HeadRepositoryID: 42, BaseRef: pull.BaseRef, HeadRef: pull.HeadRef, HeadSHA: pull.HeadSHA})
	}
	if v := scan(); v.Occurrence != "" || len(v.Holds) != 100 || v.OmittedHolds != 2 || !strings.Contains(v.Holds[0], "witness") {
		t.Fatal("missing witness", v)
	}
	pulls = pulls[:1]
	grants["one"] = witness
	sign := func(g engine.LandingGrant) {
		record := witnessedApproval{Holder: h, At: g.Event.At, Grant: g}
		msg, err := json.Marshal(record)
		requireDelegation(t, err)
		f.put("evidence/"+contentaddr.Hex(string(delegationID(t, record))), approvalSignatures{ed25519.Sign(f.admin, msg), ed25519.Sign(f.machine, msg)})
	}
	if v := scan(); v.Occurrence != "" || reader.reads != 0 {
		t.Fatal("a signed later poll was sufficient", v)
	}
	sign(witness.Grant)
	reader.change = func() { reader.facts.Permission = "read" }
	if v := scan(); v.Occurrence != "" || reader.reads != 2 {
		t.Fatal("permission race", v, reader.reads)
	}
	reader.change = nil
	reader.facts.Permission = "write"
	run := &reader.facts.Facts.CIRuns[0]
	run.CreatedAt = at.Add(time.Second).Format(time.RFC3339)
	early := scan()
	run.CreatedAt = at.Add(-time.Minute).Format(time.RFC3339)
	discover := r.discoverAutomation
	r.discoverAutomation = func(ctx context.Context, watch publish.AutomationWatch) ([]publish.AutomationPull, error) {
		if reader.reads == 2 {
			reader.facts.Permission = "read"
		}
		return discover(ctx, watch)
	}
	downgrade := scan()
	r.discoverAutomation = discover
	reader.facts.Permission = "write"
	outside := witness
	outside.Scope = []string{"other/**"}
	grants["one"] = outside
	excluded := scan()
	grants["one"] = witness
	dependent := pull
	dependent.Number = 8
	dependent.History = []publish.AutomationChange{{ID: "dependent", At: at.Add(-time.Second), ActorID: 12, Kind: domain.ApprovalObserved}}
	waiting := witness
	waiting.Grant.Event = pullEvents(publish.AutomationWatch{Scope: h.Scope}, dependent, f.now)[0]
	waiting.PrerequisitesMerged = false
	grants["dependent"] = waiting
	sign(waiting.Grant)
	pulls = append(pulls, dependent)
	order = []engine.LandingOrder{{PR: 8, Event: "dependent"}}
	if v := scan(); v.Occurrence != "" {
		t.Fatal("bypassed owner order", v)
	}
	order = []engine.LandingOrder{}
	first := scan()
	pulls[1] = publish.AutomationPull{Number: 8}
	probe, err := reader.facts.Facts.Encode([]string{})
	requireDelegation(t, err)
	_, unavailable := probe.Evaluate(ctx)
	mustEvaluate := runtime.GOOS == "darwin" && os.Getenv("DAEMON_TEST_SANDBOX") == "0"
	if unavailable != nil && !mustEvaluate {
		if first.Occurrence != "" || len(first.Holds) == 0 {
			t.Fatal("unsupported evaluator", first)
		}
		return
	}
	if excluded.Occurrence != "" || len(excluded.Holds) != 1 || !strings.Contains(excluded.Holds[0], "PR #9: Remove protected or out-of-scope") {
		t.Fatal("missing scope recovery", excluded)
	}
	if early.Occurrence != "" || len(early.Holds) != 1 || !strings.Contains(early.Holds[0], "approved-head-unknown. Obtain fresh witnessed approval after CI") {
		t.Fatal("missing recovery for approval before CI", early)
	}
	if downgrade.Occurrence != "" || len(downgrade.Holds) != 1 || !strings.Contains(downgrade.Holds[0], "permission") {
		t.Fatal("permission changed during final discovery", downgrade)
	}
	if first.PR != 9 || first.Advice == "" || first.ApprovedHead != servedTipA || first.Event != "one" || first.Occurrence == "" || len(first.Holds) != 1 || !strings.Contains(first.Holds[0], "prerequisites") {
		t.Fatal("selection", first)
	}
	f.run("pause")
	f.run("resume")
	if v := f.run("inspect").Landing; v.Occurrence != first.Occurrence || v.Advice != "" || len(v.Holds) != 1 {
		t.Fatal("stale advice after a control change", v)
	}
	next := *pin
	next.Revision++
	requireDelegation(t, r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.AcceptAutomationSnapshot(ctx, next) }))
	if v := scan(); v.Occurrence != first.Occurrence || v.Advice == "" {
		t.Fatal("resume", v)
	}
	order = []engine.LandingOrder{{PR: 9, Event: "superseded"}}
	if v := scan(); v.Occurrence != first.Occurrence || v.Advice != "" || len(v.Holds) == 0 {
		t.Fatal("resumed on stale order", v)
	}
	order = []engine.LandingOrder{}
	reader.target.Tip = strings.Repeat("d", 40)
	if v := scan(); v.Occurrence != first.Occurrence || v.Tip != reader.target.Tip {
		t.Fatal("base advance", v)
	}
	pulls[0].History = append(pulls[0].History, publish.AutomationChange{ID: "remove", At: at.Add(time.Second), ActorID: 12, Kind: domain.WithdrawalObserved}, publish.AutomationChange{ID: "two", At: at.Add(2 * time.Second), ActorID: 12, Kind: domain.ApprovalObserved})
	if v := scan(); v.Occurrence != "" {
		t.Fatal("unknown regrant", v)
	}
	witness.Grant.Event = pullEvents(publish.AutomationWatch{Scope: h.Scope}, pulls[0], f.now)[2]
	grants["two"] = witness
	sign(witness.Grant)
	reader.facts.Facts.Timeline = append(reader.facts.Facts.Timeline, landreadiness.Event{Kind: "unlabeled", At: at.Add(time.Second).Format(time.RFC3339), Label: "approved", Actor: "owner", Commit: "-"}, landreadiness.Event{Kind: "labeled", At: at.Add(2 * time.Second).Format(time.RFC3339), Label: "approved", Actor: "owner", Commit: "-"})
	if v := scan(); v.Occurrence == "" || v.Occurrence == first.Occurrence || v.Event != "two" {
		t.Fatal("fresh grant", v)
	}
	child := pull
	child.Number = 10
	child.BaseRef = pull.HeadRef
	child.History = []publish.AutomationChange{{ID: "child", At: at, ActorID: 12, Kind: domain.ApprovalObserved}}
	pulls = append(pulls, child)
	if v := scan(); v.PR != 9 || v.Advice == "" || len(v.Holds) != 1 {
		t.Fatal("stacked child", v)
	}
	pulls[0] = publish.AutomationPull{Number: 9}
	pulls[2].BaseRef = pull.BaseRef
	witness.Grant.Event = pullEvents(publish.AutomationWatch{Scope: h.Scope}, pulls[2], f.now)[0]
	grants["child"] = witness
	sign(witness.Grant)
	reader.facts.Facts.Timeline = reader.facts.Facts.Timeline[:1]
	reader.facts.Runs[0].BaseBranch = "change"
	if v := scan(); v.Occurrence != "" || len(v.Holds) != 1 || !strings.Contains(v.Holds[0], "base branch") {
		t.Fatal("accepted CI on the previous target", v)
	}
	reader.facts.Runs[0].BaseBranch = "main"
	selected := scan()
	if selected.PR != 10 || selected.Advice == "" {
		t.Fatal("retargeted child", selected)
	}
	requireDelegation(t, r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		d := delegationID(t, "hand-back")
		return tx.AppendLandingTransition(ctx, domain.LandingTransition{
			Occurrence: selected.Occurrence, Sequence: 1, ActorID: 23, Head: selected.Head, Predecessor: selected.Head, Tip: selected.Tip,
			TreeChanges: d, Verification: d, Review: d, HandBack: &d,
		})
	}))
	reopened := pulls[2]
	pulls[2] = publish.AutomationPull{Number: 10}
	if v := scan(); v.Occurrence != "" {
		t.Fatal("closure", v)
	}
	pulls[2] = reopened
	if v := scan(); v.Occurrence != "" || v.Advice != "" || len(v.Holds) != 1 || !strings.Contains(v.Holds[0], "fresh approval") {
		t.Fatal("reused a released grant", v)
	}
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		raw, err := tx.AutomationEvent(ctx, h.Scope, "one")
		if err != nil {
			return err
		}
		if raw.Approval.Head != "" {
			t.Fatal("rewrote grant")
		}
		use, err := tx.AutomationUsage(ctx, id)
		if use != (store.AutomationUsage{}) || f.sent != 0 {
			t.Fatal("used delegated authority")
		}
		return err
	}))
}

func TestLandingSelectionRefreshesBoundPrerequisites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := schedTestStore(t)
	seedCaptureRun(t, st, heldTestRun)
	at := activeResourceTestTime
	d, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged, DependsOnIssues: []int{12},
	}, heldTestRun, "project-1", at.Add(-time.Hour))
	requireDelegation(t, err)
	w := publish.AutomationWatch{Repo: "owner/repo", Scope: domain.AutomationScope{Project: d.ProjectID, RepositoryID: 424242, Role: domain.LandApprovedPRs}}
	requireDelegation(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordWorkUnitDeclaration(ctx, d); err != nil {
			return err
		}
		if err := tx.RecordWorkUnitPRBinding(ctx, domain.WorkUnitPRBinding{
			UnitID: d.ID, Repo: w.Repo, RepositoryID: w.Scope.RepositoryID, PRNumber: 450, BaseRef: "main", HeadSHA: servedTipA, RecordedAt: at,
		}); err != nil {
			return err
		}
		_, err := tx.AppendIssueStateFact(ctx, domain.IssueStateFact{Repo: w.Repo, RepositoryID: w.Scope.RepositoryID, IssueNumber: 12, State: domain.IssueClosed, ClosedByCommitSHA: servedTipB, ObservedAt: at.Add(-time.Hour)})
		return err
	}))
	r := ActiveResourceReconciler{
		Store: st, Now: func() time.Time { return at },
		observeRepositoryID: func(context.Context, string) (int64, error) { return w.Scope.RepositoryID, nil },
		issue: func(context.Context, string, int) (publish.IssueObservation, error) {
			return publish.IssueObservation{Number: 12, State: "closed", ClosedByCommitSHA: servedTipB}, nil
		},
	}
	requireDelegation(t, r.refreshLandingPrerequisites(ctx, w, 450, at))
	requireDelegation(t, st.Read(ctx, func(tx *store.ReadTx) error {
		pending, err := tx.UnmergedPrerequisites(ctx, w.Scope.RepositoryID, d.DependsOnIssues, at)
		if len(pending) > 0 {
			t.Fatal("stale external closure", pending)
		}
		return err
	}))
}

func TestSelectionRechecksLandingSteps(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"owner merge", "scope", "review", "tip", "receipt", "changed delta"} {
		t.Run(variant, func(t *testing.T) {
			ctx := t.Context()
			st := landingStore(t, filepath.Join(t.TempDir(), "selection.db"))
			f := seedLanding(t, st, nil, variant)
			err := st.Read(ctx, func(tx *store.ReadTx) error {
				g, err := tx.AutomationGrant(ctx, f.grant)
				if err != nil {
					return err
				}
				events, err := tx.AutomationEvents(ctx, f.scope)
				if err != nil {
					return err
				}
				p := store.LandingProof{Bounds: g.Bounds, Protected: f.proof.Exclusions, Allowed: []string{"daemon/**"}, Pushes: events[1:]}
				p.Request.Occurrence = f.proof.Occurrence
				p.Request.Facts.Head = f.merge.Pull.HeadSHA
				return tx.CheckLandingContinuation(ctx, p)
			})
			if (err == nil) != (variant == "owner merge") {
				t.Fatal(variant, err)
			}
		})
	}
}
