package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestLandingOrderRequiresCurrentUntiedGrants(t *testing.T) {
	t.Parallel()
	a := domain.AutomationEvent{PR: 17, ID: "old", At: time.Unix(10, 0)}
	b := domain.AutomationEvent{PR: 5, ID: "new", At: time.Unix(11, 0)}
	grants := []domain.AutomationEvent{b, a}
	if order, ok := LandingOrderFor(grants, []LandingOrder{}); !ok || !slices.Equal(order, []int{17, 5}) {
		t.Fatal(order)
	}
	grants[0].At = a.At
	for _, order := range [][]LandingOrder{nil, {}, {{5, "withdrawn"}}, {{5, "new"}, {5, "new"}}} {
		if _, ok := LandingOrderFor(grants, order); ok {
			t.Fatal(order)
		}
	}
	if order, ok := LandingOrderFor(grants, []LandingOrder{{5, "new"}}); !ok || !slices.Equal(order, []int{5, 17}) {
		t.Fatal(order)
	}
}

func TestLandingForgedReady(t *testing.T) {
	t.Parallel()
	at := time.Unix(100, 0).UTC()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	scope := domain.AutomationScope{RepositoryID: 42, Project: "project", Role: domain.LandApprovedPRs}
	e := domain.AutomationEvent{Scope: scope, PR: 1, ID: "grant", At: at, Position: 100, Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{ActorID: 15}}
	push := domain.AutomationEvent{Scope: scope, PR: 1, ID: "push", At: at.Add(time.Second), Position: 101, Kind: domain.HeadChangeObserved, Push: &domain.AutomationPush{ActorID: 7, Before: a, After: b}}
	back := domain.AutomationEvent{Scope: scope, PR: 1, ID: "back", At: at.Add(2 * time.Second), Position: 102, Kind: domain.HeadChangeObserved, Push: &domain.AutomationPush{ActorID: 7, Before: b, After: a}}
	proof, err := domain.AutomationDigest(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"valid", "grant permission", "current permission", "actor swap", "automation", "missing head", "ordinary push", "force push", "away and back", "lost history", "continuation", "wrong ref", "stack", "dependency", "missing scope", "review prefix", "other reviewer", "thread", "missing CI", "untrusted CI", "superseded CI", "hand-back", "cleared", "fresh individual", "shared", "restored", "wrong run head", "ref reused", "wrong event", "no risk acceptance", "stale verification"} {
		t.Run(kind, func(t *testing.T) {
			p := publish.AutomationPull{Open: true, Approved: true, Number: 1, HeadRepositoryID: 42, HeadSHA: a, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main"}
			f := publish.LandingFacts{
				ActorID: 15, Permission: "maintain", ReviewerIDs: []int64{8}, Facts: landreadiness.Facts{Labels: []string{"approved"}, Head: a, BaseBranch: "main", DefaultBranch: "main", Reviewer: "reviewer", OpenThreads: new(uint64), CompletedReviews: []string{a}, Timeline: []landreadiness.Event{{Kind: "labeled"}}, CIRuns: []landreadiness.Run{{Head: a}}},
				Runs: []publish.LandingRun{
					{Workflow: 2, ID: 3, Number: 2, Attempt: 1, Head: a, BaseBranch: "main", Jobs: []publish.CheckJob{{ID: 4, RunID: 3, RunAttempt: 1, Name: "required", Status: "completed", Conclusion: "success"}}},
					{Workflow: 2, ID: 1, Number: 1, Attempt: 1, Head: a, BaseBranch: "main", Jobs: []publish.CheckJob{{ID: 2, RunID: 1, RunAttempt: 1, Name: "required", Status: "completed", Conclusion: "success"}}},
				},
			}
			w := LandingWitness{Grant: LandingGrant{Event: e, BaseRef: p.BaseRef, HeadRef: p.HeadRef, Head: a, Attribution: "individual", Permission: "write", RefVersion: 1, Witness: proof}, ThroughVersion: 1, Pushes: []domain.AutomationEvent{}, HistoryComplete: true, Scope: []string{"src/**"}, StandalonePR: true, PrerequisitesMerged: true, ReviewerID: 8, RequiredComplete: true, Required: []LandingCheck{{Workflow: 2, Run: 3, Job: 4, Name: "required"}}}
			i := LandingInventory{Holder: domain.AutomationHolder{Scope: scope, BotID: 7}, Target: publish.LandingTarget{Branch: "main", Permission: "write", Reviewer: "reviewer", HandBack: "needs-rework"}}
			switch kind {
			case "grant permission":
				w.Grant.Permission = "read"
			case "current permission":
				f.Permission = "triage"
			case "actor swap":
				f.ActorID++
			case "automation":
				i.Holder.BotID = 15
			case "missing head":
				w.Grant.Head = ""
			case "ordinary push", "continuation":
				w.ThroughVersion = 2
				w.Pushes = []domain.AutomationEvent{push}
				p.HeadSHA, f.Facts.Head, f.Facts.CompletedReviews[0], f.Runs[0].Head = b, b, b, b
				if kind == "continuation" {
					for _, at := range []time.Time{push.At.Add(-time.Second), push.At, back.At} {
						withdrawn := p
						withdrawn.History = []publish.AutomationChange{{Kind: domain.WithdrawalObserved, ID: "withdraw", At: at, ActorID: 15}}
						if !w.ConfirmsPush(withdrawn, 7, 1) || w.history(withdrawn, e, 7, true) {
							t.Fatal("withdrawal must preserve the observed push and bar continuation", at)
						}
					}
					foreign := w
					foreign.ThroughVersion++
					later := back
					later.Push = &domain.AutomationPush{ActorID: 15, Before: b, After: a}
					foreign.Pushes = []domain.AutomationEvent{push, later}
					moved := p
					moved.HeadSHA = a
					if !foreign.ConfirmsPush(moved, 7, 1) || foreign.ConfirmsPush(moved, 7, 2) || foreign.history(moved, e, 7, true) {
						t.Fatal("attributed a later foreign push to the lander")
					}
				}
			case "force push":
				p.History = []publish.AutomationChange{{Kind: domain.HeadChangeObserved, ID: "push", At: push.At, Before: a, After: b, ActorID: 18}}
			case "away and back":
				w.ThroughVersion = 3
				w.Pushes = []domain.AutomationEvent{push, back}
			case "lost history":
				w.ThroughVersion = 5
			case "wrong ref":
				w.Grant.HeadRef = "refs/heads/other"
			case "stack":
				w.StandalonePR = false
			case "dependency":
				w.PrerequisitesMerged = false
			case "missing scope":
				w.Scope = nil
			case "review prefix":
				f.Facts.CompletedReviews[0] = a[:7]
			case "other reviewer":
				f.ReviewerIDs[0]++
			case "thread":
				*f.Facts.OpenThreads = 1
			case "missing CI":
				f.Runs = nil
			case "untrusted CI":
				f.Runs[0].Workflow++
			case "superseded CI":
				f.Runs[1].Number = 3
			case "hand-back":
				f.LastHandBack = at.Add(time.Second)
			case "cleared":
				f.LastHandBack = at
			case "fresh individual":
				f.LastHandBack = at.Add(-time.Hour)
			case "shared":
				w.Grant.Attribution = "shared"
			case "restored", "wrong run head", "ref reused", "wrong event", "no risk acceptance", "stale verification":
				f.LastHandBack = at.Add(-time.Hour)
				w.Grant.Attribution = "shared"
				r := &LandingRestoration{Run: proof, Verification: proof, PR: 1, Head: a, Event: e.ID, VerifiedAt: at.Add(-time.Minute), VerifiedRefVersion: w.Grant.RefVersion, OwnerAccepted: true}
				w.Grant.Restoration = r
				switch kind {
				case "wrong run head":
					r.Head = b
				case "wrong event":
					r.Event = "old"
				case "ref reused":
					w.Grant.RefVersion += 2
					w.ThroughVersion += 2
				case "no risk acceptance":
					r.OwnerAccepted = false
				case "stale verification":
					r.VerifiedAt = f.LastHandBack
				}
			}
			i.Grants = map[string]LandingWitness{e.ID: w}
			reason := i.LandingHold(p, e, f, kind == "continuation", landreadiness.Advice{Decision: landreadiness.Ready})
			want := kind == "valid" || kind == "fresh individual" || kind == "restored" || kind == "continuation"
			if (reason == "") != want {
				t.Fatalf("eligible=%t, hold %q", want, reason)
			}
		})
	}
}
