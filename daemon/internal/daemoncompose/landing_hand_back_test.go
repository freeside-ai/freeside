package daemoncompose

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type handBackReadToken struct{}

func (handBackReadToken) Token(context.Context, string) (publish.InstallationToken, error) {
	return publish.InstallationToken{Token: "fixture-read"}, nil
}

func TestDelegatedHandBackReportsOnceWithoutTask(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"interrupted transfer", "standalone transfer", "human repair", "revoked build"} {
		t.Run(outcome, func(t *testing.T) { exerciseReportOnly(t, outcome) })
	}
}

func exerciseReportOnly(t *testing.T, outcome string) {
	t.Helper()
	ctx := t.Context()
	f := newDelegation(t)
	var reports, swaps atomic.Int32
	var renewed atomic.Bool
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const repo = `{"id":42,"full_name":"owner/repo","owner":{"id":7}}`
		at, head := "2026-11-28T12:00:00Z", servedTipA
		if renewed.Load() {
			at, head = "2026-11-28T12:00:02Z", servedTipB
		}
		switch r.URL.Path {
		case "/repos/owner/repo":
			_, _ = fmt.Fprint(w, repo)
		case "/repos/owner/repo/pulls/11":
			label := "approved"
			if swaps.Load() > 0 && !renewed.Load() {
				label = "needs-rework"
			}
			_, _ = fmt.Fprintf(w, `{"number":11,"node_id":"PR","state":"open","draft":false,"merged":false,"updated_at":"%s","labels":[{"name":"bug"},{"name":"%s"}],"head":{"sha":"%s","ref":"change","repo":%s},"base":{"ref":"main","repo":%s}}`, at, label, head, repo, repo)
		case "/repos/owner/repo/labels/approved", "/repos/owner/repo/labels/needs-rework":
			name := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/labels/")
			_ = json.NewEncoder(w).Encode(map[string]string{"name": name, "node_id": name + "-id"})
		case "/repos/owner/repo/collaborators/owner/permission":
			_, _ = fmt.Fprint(w, `{"permission":"write","user":{"id":12,"login":"owner"}}`)
		case "/graphql":
			var q struct {
				Query     string
				Variables map[string]any
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				return
			}
			switch {
			case strings.Contains(q.Query, "addComment"):
				reports.Add(1)
				body, _ := q.Variables["body"].(string)
				if !strings.Contains(body, servedTipA) || !strings.Contains(body, "ambiguous rename") {
					t.Error("missing reason or head")
				}
				_, _ = fmt.Fprintf(w, `{"data":{"addComment":{"subject":{"id":"PR"},"commentEdge":{"node":{"id":"report","body":%q,"author":{"databaseId":4}}}}}}`, body)
			case strings.Contains(q.Query, "removeLabelsFromLabelable"):
				if strings.Count(q.Query, "... on PullRequest{id}") != 2 || !strings.Contains(q.Query, "addLabelsToLabelable") || q.Variables["approval"] != "approved-id" || q.Variables["rework"] != "needs-rework-id" || reports.Load() != 1 {
					t.Error("unpaired hand-back")
				}
				swaps.Add(1)
				http.Error(w, "reply lost", http.StatusBadGateway)
			case strings.Contains(q.Query, "timelineItems"):
				event := func(id, typ, label string, actor int) string {
					return fmt.Sprintf(`{"id":"%s","__typename":"%s","createdAt":"%s","actor":{"databaseId":%d,"login":"owner"},"labelable":{"id":"PR"},"label":{"name":"%s"}}`, id, typ, at, actor, label)
				}
				nodes := []string{event("approval-11", "LabeledEvent", "approved", 12)}
				if swaps.Load() > 0 {
					nodes = append(nodes, event("withdraw", "UnlabeledEvent", "approved", 4), event("rework", "LabeledEvent", "needs-rework", 4))
				}
				if renewed.Load() {
					for i := range nodes {
						nodes[i] = strings.ReplaceAll(nodes[i], at, "2026-11-28T12:00:00Z")
					}
					nodes = append(nodes, event("fresh", "LabeledEvent", "approved", 12), event("retired", "UnlabeledEvent", "needs-rework", 12), event("other", "LabeledEvent", "bug", 4))
				}
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"databaseId":42,"pullRequest":{"id":"PR","headRefOid":"%s","baseRefName":"main","headRefName":"change","state":"OPEN","updatedAt":"%s","timelineItems":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}}`, head, at, len(nodes), strings.Join(nodes, ","))
			default:
				t.Error("unexpected mutation")
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})))
	defer server.Close()
	reader := publish.NewAutomationReader(handBackReadToken{}, server.Client(), server.URL)
	f.a.reader = func() *publish.AutomationReader { return reader }
	f.decision.Probe.Permissions["pull_requests"] = "write"
	for _, action := range []domain.AutomationAction{domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework} {
		g := f.decision.Grants[0]
		g.Action = action
		id, err := g.ID()
		requireDelegation(t, err)
		f.decision.Grants = append(f.decision.Grants, g)
		f.decision.Snapshot.Grants = append(f.decision.Snapshot.Grants, id)
	}
	f.consent.Enrollment.Grants = f.decision.Snapshot.Grants
	f.publish()
	f.run("setup")
	f.refresh("a", "v1")
	f.run("resume")
	o := f.observe(11)
	id, err := f.a.Begin(ctx, o)
	requireDelegation(t, err)
	d := domain.LandingHandBack{Occurrence: id, Head: servedTipA, Evidence: delegationID(t, "evidence"), Reason: "ambiguous rename", RequiresDecision: true}
	effects := map[domain.Digest]automationAuthorization{}
	requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		tr := domain.LandingTransition{Occurrence: id, ActorID: 4, Head: d.Head, Predecessor: d.Head, Sequence: 1, Tip: servedTipB, TreeChanges: d.Evidence, Review: d.Evidence, Verification: d.Evidence}
		if err := tx.DecideHandBack(ctx, d, tr); err != nil {
			return err
		}
		actions, err := tx.AutomationEffects(ctx, id)
		if err != nil {
			return err
		}
		for i, e := range actions {
			changes := []domain.LandingTreeChange{{Path: "src/main.go", After: domain.LandingTreeEntry{Mode: "100644", Object: servedTipA}}}
			payload := delegationID(t, e)
			effects[payload] = automationAuthorization{Payload: payload, Grant: f.decision.Snapshot.Grants[i+1], PR: 11, Head: e.Head, Base: o.Landing.BaseRef, Changes: engine.AutomationChanges{Complete: true, Proposed: changes, Integrated: changes}}
		}
		return nil
	}))
	f.effects.Store(&effects)
	if f.a.ReportHandBack(ctx, id) == nil {
		t.Fatal("lost reply accepted without recovery")
	}
	checkNotices := func(want int) {
		t.Helper()
		requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
			notices, err := tx.AutomationHolds(ctx, o.Event.Scope)
			if err == nil && len(notices) != want {
				t.Fatalf("notices %v, want %d", notices, want)
			}
			return err
		}))
	}
	checkNotices(1)
	f.run("pause")
	restart := installedAutomation(f.a.st, StartOptions{StateDir: t.TempDir(), Now: f.a.now, ReadinessEnvironment: "prod", StoredExecution: &StoredExecution{Launch: RunLaunch{OperatingMode: domain.ModeUnattended}}})
	restart.root, restart.reader, restart.mint, restart.runningBuild = f.a.root, f.a.reader, f.mint, f.a.runningBuild
	requireDelegation(t, restart.recoverAtStart(ctx))
	f.a = restart
	if f.a.ReportHandBack(ctx, id) == nil {
		t.Fatal("confirmation granted during pause")
	}
	checkNotices(1)
	f.run("resume")
	requireDelegation(t, f.a.ReportHandBack(ctx, id))
	checkNotices(0)
	requireDelegation(t, f.a.ReportHandBack(ctx, id))
	if reports.Load() != 1 || swaps.Load() != 1 {
		t.Fatalf("reports %d swaps %d", reports.Load(), swaps.Load())
	}
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		slot, _, err := tx.RepairSlot(ctx, 42, 11)
		if slot.Confirmation == "" || slot.Consumed {
			t.Error("unbound PR did not remain report-only")
		}
		return err
	}))
	if outcome == "revoked build" {
		requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RevokeAutomation(ctx, f.decision.Snapshot.Build, delegationID(t, "revoked"), f.now)
		}))
		target := repairTransfer{Repository: 42, PR: 11, Decision: delegationID(t, d), Generation: 1, Head: servedTipA}
		f.decision.Repair = &repairObservation{Target: target, LiveHead: target.Head, Drained: true, Reconciled: true, Rework: true, Ref: target.ref()}
		f.publish()
		remote := blockedTransfer{started: make(chan struct{}), result: make(chan error)}
		close(remote.result)
		if f.a.TransferRepair(ctx, id, target.Head, 1, false, remote) == nil {
			t.Fatal("revoked build admitted")
		}
		select {
		case <-remote.started:
			t.Fatal("revoked build wrote a transfer ref")
		default:
		}
		return
	}
	if outcome == "human repair" {
		o.Event.ID, o.Event.At, o.Event.Position = "fresh", f.now.Add(2*time.Second), f.now.Unix()+2
		o.Event.Approval.Head = servedTipB
		requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			progress, err := tx.AutomationProgress(ctx, o.Event.Scope)
			if err != nil {
				return err
			}
			progress.Revision++
			progress.Through = o.Event.Position
			return tx.ObserveAutomation(ctx, o.Event, &progress)
		}))
		if _, err := f.a.Begin(ctx, o); err == nil {
			t.Fatal("unretired report admitted")
		}
		renewed.Store(true)
		f.decision.SharedAccounts = []int64{12}
		evidence := restorationEvidence{
			Repository: 42, PR: 11, Actor: 12, Run: "repair", VerifiedHead: servedTipB, EventHead: servedTipB, PostLabelHead: servedTipB,
			Event: o.Event.ID, LabelAt: o.Event.At, VerifiedAt: f.now.Add(-time.Minute), OwnerDirected: true, Ordered: true, Attribution: delegationID(t, "authority"), Verification: delegationID(t, "checks"),
		}
		f.decision.Restoration = &evidence
		f.publish()
		if _, err := f.a.Begin(ctx, o); err == nil {
			t.Fatal("stale shared-account verification admitted")
		}
		fresh := evidence
		fresh.VerifiedAt = f.now.Add(time.Second)
		f.decision.Restoration = &fresh
		f.publish()
		next, err := f.a.Begin(ctx, o)
		requireDelegation(t, err)
		if next == id {
			t.Fatal("reused the old approval")
		}
		return
	}
	exerciseRepairTransfer(t, f, id, delegationID(t, d), outcome == "interrupted transfer")
	other := f.observe(12)
	requireDelegation(t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		pin, err := tx.LastAutomationSnapshot(ctx, other.Event.Scope)
		if err != nil {
			return err
		}
		other.Snapshot = delegationID(t, pin)
		old, err := tx.BeginAutomation(ctx, other)
		if err != nil {
			return err
		}
		other.Event.ID = "replacement-approval"
		other.Event.Position++
		other.Event.At = other.Event.At.Add(time.Second)
		progress, err := tx.AutomationProgress(ctx, other.Event.Scope)
		if err != nil {
			return err
		}
		progress.Through, progress.Revision = other.Event.Position, progress.Revision+1
		if err := tx.ObserveAutomation(ctx, other.Event, &progress); err != nil {
			return err
		}
		d.Occurrence = old
		tr := domain.LandingTransition{Occurrence: old, ActorID: 4, Head: d.Head, Predecessor: d.Head, Sequence: 1, Tip: servedTipB, TreeChanges: d.Evidence, Review: d.Evidence, Verification: d.Evidence}
		if tx.DecideHandBack(ctx, d, tr) == nil {
			t.Fatal("superseded decision reserved the PR")
		}
		_, err = tx.BeginAutomation(ctx, other)
		return err
	}))
}
