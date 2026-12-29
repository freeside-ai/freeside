package engine

import (
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

type LandingInventory struct {
	Release    domain.Digest
	Holder     domain.AutomationHolder
	Target     publish.LandingTarget
	OpenPulls  domain.Digest
	Grants     map[string]LandingWitness
	OwnerOrder []LandingOrder
}

type LandingOrder struct {
	PR    int
	Event string
}

type LandingGrant struct {
	Event                                           domain.AutomationEvent
	BaseRef, HeadRef, Head, Permission, Attribution string
	RefVersion                                      int64
	Witness                                         domain.Digest
	Restoration                                     *LandingRestoration
	Proposed                                        []domain.LandingTreeChange
}

type LandingRestoration struct {
	VerifiedRefVersion int64
	Run, Verification  domain.Digest
	PR                 int
	Head, Event        string
	VerifiedAt         time.Time
	OwnerAccepted      bool
}

type LandingWitness struct {
	Grant                                                                LandingGrant
	ThroughVersion                                                       int64
	Pushes                                                               []domain.AutomationEvent
	Scope                                                                []string
	StandalonePR, PrerequisitesMerged, HistoryComplete, RequiredComplete bool
	Required                                                             []LandingCheck
	ReviewerID                                                           int64
}

type LandingCheck struct {
	Workflow, Run, Job int64
	Name               string
}

func permitsApproval(role, minimum string) bool {
	roles := []string{"write", "maintain", "admin"}
	floor := slices.Index(roles, minimum)
	return floor >= 0 && slices.Index(roles, role) >= floor
}

func (w LandingWitness) history(p publish.AutomationPull, event domain.AutomationEvent, bot int64, resume bool) bool {
	return w.confirmThrough(p, event, bot, resume, int64(len(w.Pushes)), false)
}

func (w LandingWitness) ConfirmsPush(p publish.AutomationPull, bot, sequence int64) bool {
	if sequence < 1 || sequence > int64(len(w.Pushes)) {
		return false
	}
	return w.confirmThrough(p, w.Grant.Event, bot, true, sequence, true)
}

func (w LandingWitness) confirmThrough(p publish.AutomationPull, event domain.AutomationEvent, bot int64, resume bool, through int64, recoverPush bool) bool {
	g := w.Grant
	if !w.HistoryComplete || g.RefVersion <= 0 || w.Pushes == nil || w.ThroughVersion-g.RefVersion != int64(len(w.Pushes)) || (!resume && len(w.Pushes) != 0) {
		return false
	}
	head, position := g.Head, event.Position
	for i, e := range w.Pushes {
		if e.Validate() != nil || e.Push == nil || e.Scope != event.Scope || e.PR != event.PR || e.Position != e.At.Unix() || e.Position <= position || (int64(i) < through && e.Push.ActorID != bot) || e.Push.Before != head {
			return false
		}
		head, position = e.Push.After, e.Position
	}
	for _, change := range p.History {
		if change.ID == event.ID || change.At.Before(event.At) || recoverPush && (change.Kind != domain.HeadChangeObserved || change.At.After(w.Pushes[through-1].At)) {
			continue
		}
		if change.Kind != domain.HeadChangeObserved || !slices.ContainsFunc(w.Pushes, func(e domain.AutomationEvent) bool {
			return e.ID == change.ID && change.At.Equal(e.At) && *e.Push == (domain.AutomationPush{ActorID: change.ActorID, Before: change.Before, After: change.After})
		}) {
			return false
		}
	}
	return head == p.HeadSHA
}

func (g LandingGrant) attributed(last time.Time) bool {
	if !last.IsZero() && !last.Before(g.Event.At) {
		return false
	}
	if g.Attribution == "individual" {
		return g.Restoration == nil
	}
	r := g.Restoration
	return (g.Attribution == "restoration" || g.Attribution == "shared") && r != nil && r.OwnerAccepted && r.VerifiedRefVersion == g.RefVersion &&
		contentaddr.Valid(string(r.Run)) && contentaddr.Valid(string(r.Verification)) && r.PR == g.Event.PR && r.Event == g.Event.ID && r.Head == g.Head && r.VerifiedAt.After(last) && r.VerifiedAt.Before(g.Event.At)
}

func (w LandingWitness) checks(f publish.LandingFacts) bool {
	if !w.RequiredComplete || len(w.Required) == 0 || len(f.Facts.CIRuns) == 0 {
		return false
	}
	names := map[string]bool{}
	for _, c := range w.Required {
		if c.Name == "" || names[c.Name] || c.Workflow <= 0 || c.Job <= 0 || c.Run <= 0 {
			return false
		}
		names[c.Name] = true
		var latest publish.LandingRun
		seen := map[int64]bool{}
		for _, run := range f.Runs {
			if run.Head != f.Facts.Head || run.Workflow != c.Workflow {
				continue
			}
			if run.Number <= 0 || seen[run.Number] {
				return false
			}
			seen[run.Number] = true
			if run.Number > latest.Number {
				latest = run
			}
		}
		if latest.ID != c.Run || latest.Attempt <= 0 || latest.BaseBranch != f.Facts.BaseBranch {
			return false
		}
		count := 0
		for _, job := range latest.Jobs {
			if job.Name != c.Name {
				continue
			}
			count++
			if job.ID != c.Job || job.RunID != latest.ID || job.RunAttempt != latest.Attempt || job.Status != "completed" || job.Conclusion != "success" {
				return false
			}
		}
		if count != 1 {
			return false
		}
	}
	return true
}

const githubActionsApp = 15368

func (w LandingWitness) MergeHold(rules publish.LandingRules, f publish.LandingFacts) string {
	switch {
	case rules.Queue:
		return "The base branch uses a merge queue. Remove the queue or land this pull request yourself"
	case len(rules.Checks) == 0:
		return "The base branch requires no status check. Require at least one check in its live rules"
	case !rules.Strict:
		return "The base branch accepts an out-of-date head. Require branches to be up to date before merging"
	case !w.checks(f):
		return "A required check has not passed on this head. Verify each one from its trusted workflow"
	}
	for _, check := range rules.Checks {
		if check.App != 0 && check.App != githubActionsApp || !slices.ContainsFunc(w.Required, func(c LandingCheck) bool { return c.Name == check.Name }) {
			return fmt.Sprintf("Required check %q has no trusted producer. Add its workflow to the signed evidence or correct the branch rule", check.Name)
		}
	}
	return ""
}

func (i LandingInventory) LandingHold(p publish.AutomationPull, e domain.AutomationEvent, f publish.LandingFacts, resume bool, advice landreadiness.Advice) string {
	t := i.Target
	w := i.Grants[e.ID]
	g := w.Grant
	facts := f.Facts
	switch {
	case !p.Open || p.Draft || !p.Approved || p.HeadRepositoryID != i.Holder.Scope.RepositoryID || p.BaseRef != "refs/heads/"+t.Branch || !w.StandalonePR:
		return "Open a non-draft, same-repository PR against the default branch outside a native stack"
	case !reflect.DeepEqual(g.Event, e) || e.Validate() != nil || e.Approval == nil || e.Scope != i.Holder.Scope || e.PR != p.Number || e.Position != e.At.Unix() || g.BaseRef != p.BaseRef || g.HeadRef != p.HeadRef || !pathfold.ValidSHA1Hex(g.Head) || !contentaddr.Valid(string(g.Witness)):
		return "Obtain fresh witnessed approval on these refs and head"
	case f.ActorID != e.Approval.ActorID || f.ActorID == i.Holder.BotID || !permitsApproval(g.Permission, t.Permission) || !permitsApproval(f.Permission, t.Permission):
		return "Obtain approval from a collaborator authorized at grant and now"
	case !slices.Contains(facts.Labels, "approved") || t.HandedBack(facts.Labels) || !g.attributed(f.LastHandBack):
		return "Resolve hand-back and prove fresh approval and any fixer attribution"
	case !w.history(p, e, i.Holder.BotID, resume):
		return "Reconcile complete push history or obtain fresh witnessed approval"
	case !w.PrerequisitesMerged:
		return "Verify all prerequisites have merged"
	case len(w.Scope) == 0 || importer.ValidatePathPatterns(w.Scope) != nil || !slices.IsSorted(w.Scope) || len(slices.Compact(slices.Clone(w.Scope))) != len(w.Scope):
		return "Provide one explicit trusted scope"
	case facts.Head != p.HeadSHA || facts.BaseBranch != t.Branch || facts.DefaultBranch != t.Branch || facts.Draft || facts.CrossRepository || facts.Timeline == nil || facts.OpenThreads == nil || *facts.OpenThreads != 0 || facts.CompletedReviews == nil || facts.Reviewer != t.Reviewer ||
		(t.Reviewer != "none" && (w.ReviewerID <= 0 || !slices.Contains(f.ReviewerIDs, w.ReviewerID) || !slices.Contains(facts.CompletedReviews, p.HeadSHA))):
		return "Resolve threads and obtain the configured review on the full current head"
	case !w.checks(f):
		return "Verify every required check from its trusted workflow on this head against the current base branch"
	case advice.Decision != landreadiness.Ready:
		switch advice.Reason {
		case "approved-head-unknown", "foreign-force-push", "head-not-approved":
			return advice.Reason + ". Obtain fresh witnessed approval after CI runs on the current head"
		case "":
			return "Correct invalid readiness facts and repeat the repository scan"
		}
		return advice.Reason + ". Resolve the readiness exclusion and refresh the repository evidence"
	}
	return ""
}

func LandingOrderFor(grants []domain.AutomationEvent, override []LandingOrder) ([]int, bool) {
	if override == nil {
		return nil, false
	}
	remaining := map[int]domain.AutomationEvent{}
	for _, g := range grants {
		if _, ok := remaining[g.PR]; ok {
			return nil, false
		}
		remaining[g.PR] = g
	}
	var order []int
	for _, item := range override {
		g, ok := remaining[item.PR]
		if !ok || g.ID != item.Event {
			return nil, false
		}
		delete(remaining, item.PR)
		order = append(order, item.PR)
	}
	rest := make([]domain.AutomationEvent, 0, len(remaining))
	for _, g := range remaining {
		rest = append(rest, g)
	}
	slices.SortFunc(rest, func(a, b domain.AutomationEvent) int { return a.At.Compare(b.At) })
	for n, g := range rest {
		if n > 0 && g.At.Equal(rest[n-1].At) {
			return nil, false
		}
		order = append(order, g.PR)
	}
	return order, true
}
