package domain

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func automationRef(ref string) bool {
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || !utf8.ValidString(name) || strings.HasPrefix(name, "-") || strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, ":?*[\\~^") ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

type AutomationEventKind string

const (
	ApprovalObserved   AutomationEventKind = "approval"
	WithdrawalObserved AutomationEventKind = "withdrawal"
	HeadChangeObserved AutomationEventKind = "head_change"
	MergeObserved      AutomationEventKind = "merge"
)

var AllAutomationEventKinds = []AutomationEventKind{ApprovalObserved, WithdrawalObserved, HeadChangeObserved, MergeObserved}

func (v AutomationEventKind) valid() bool {
	switch v {
	case ApprovalObserved, WithdrawalObserved, HeadChangeObserved, MergeObserved:
		return true
	default:
		return false
	}
}

type AutomationLabelEvent struct {
	ActorID int64  `json:"actor_id"`
	Head    string `json:"head"`
}

type AutomationPush struct {
	Before  string `json:"before"`
	After   string `json:"after"`
	ActorID int64  `json:"actor_id"`
}

type AutomationEvent struct {
	Scope      AutomationScope       `json:"scope"`
	ID         string                `json:"id"`
	PR         int                   `json:"pr"`
	Position   int64                 `json:"position"`
	At         time.Time             `json:"at"`
	Kind       AutomationEventKind   `json:"kind"`
	Approval   *AutomationLabelEvent `json:"approval"`
	Withdrawal *AutomationLabelEvent `json:"withdrawal"`
	Push       *AutomationPush       `json:"push"`
	Merge      *PullMergeFact        `json:"merge"`
}

func (e AutomationEvent) Validate() error {
	if e.Scope.Validate() != nil || !automationLine(e.ID) || e.PR <= 0 || e.Position <= 0 || !automationTime(e.At) || !e.Kind.valid() {
		return errors.New("invalid automation observation")
	}
	if (e.Approval != nil) != (e.Kind == ApprovalObserved) ||
		(e.Withdrawal != nil) != (e.Kind == WithdrawalObserved) || (e.Push != nil) != (e.Kind == HeadChangeObserved) ||
		(e.Merge != nil) != (e.Kind == MergeObserved) ||
		(e.Scope.Role == MergeCleanup) != (e.Kind == MergeObserved) {
		return errors.New("mismatched observation payload")
	}
	switch e.Kind {
	case ApprovalObserved, WithdrawalObserved:
		v := e.Approval
		if v == nil {
			v = e.Withdrawal
		}
		if v.ActorID <= 0 || (v.Head != "" && !pathfold.ValidSHA1Hex(v.Head)) {
			return errors.New("invalid label observation")
		}
	case HeadChangeObserved:
		if e.Push.ActorID <= 0 || !pathfold.ValidSHA1Hex(e.Push.Before) || !pathfold.ValidSHA1Hex(e.Push.After) ||
			e.Push.Before == e.Push.After {
			return errors.New("invalid push observation")
		}
	case MergeObserved:
		m := e.Merge
		if m.Validate() != nil || !automationLine(m.Repo) || !m.Merged || m.RepositoryID != e.Scope.RepositoryID || m.PRNumber != e.PR ||
			!automationRef(m.BaseRef) || !pathfold.ValidSHA1Hex(m.HeadSHA) || !pathfold.ValidSHA1Hex(m.MergeCommitSHA) {
			return errors.New("unverified merge")
		}
	}
	return nil
}

type AutomationGap struct {
	First int64 `json:"first"`
	Last  int64 `json:"last"`
}

type AutomationProgress struct {
	Scope    AutomationScope `json:"scope"`
	Revision int64           `json:"revision"`
	Cutoff   int64           `json:"cutoff"`
	Through  int64           `json:"through"`
	Gaps     []AutomationGap `json:"gaps"`
}

func (p AutomationProgress) Validate() error {
	if p.Revision < 1 || p.Cutoff < 0 || p.Through < p.Cutoff {
		return errors.New("invalid observation progress")
	}
	last := p.Cutoff
	for _, g := range p.Gaps {
		if g.First <= last || g.Last < g.First || g.Last > p.Through {
			return errors.New("invalid observation gap")
		}
		last = g.Last
	}
	return p.Scope.Validate()
}

type LandingArtifact struct {
	HeadRef       string             `json:"head_ref"`
	Permission    string             `json:"permission"`
	BaseRef       string             `json:"base_ref"`
	DeclaredScope []string           `json:"declared_scope"`
	Binding       *WorkUnitPRBinding `json:"binding"`
	OwnerOrder    []int              `json:"owner_order"`
	Proof         Digest             `json:"proof"`
}

type CleanupArtifact struct {
	HeadRepositoryID int64  `json:"head_repository_id"`
	HeadRef          string `json:"head_ref"`
	ClosingIssues    []int  `json:"closing_issues"`
	Proof            Digest `json:"proof"`
}

type AutomationOccurrence struct {
	Event    AutomationEvent  `json:"event"`
	Snapshot Digest           `json:"snapshot"`
	Landing  *LandingArtifact `json:"landing"`
	Cleanup  *CleanupArtifact `json:"cleanup"`
}

func (o AutomationOccurrence) Validate() error {
	e := o.Event
	if err := e.Validate(); err != nil {
		return err
	}
	if !automationDigests(o.Snapshot) {
		return errors.New("missing snapshot")
	}
	switch e.Kind {
	case ApprovalObserved:
		a := o.Landing
		if e.Approval.Head == "" || a == nil || o.Cleanup != nil || !automationDigests(a.Proof) || !automationRef(a.BaseRef) ||
			!automationRef(a.HeadRef) || a.HeadRef == a.BaseRef ||
			!slices.Contains([]string{"write", "maintain", "admin"}, a.Permission) || len(a.DeclaredScope) == 0 {
			return errors.New("missing approval evidence")
		}
		for _, p := range a.DeclaredScope {
			if !automationLine(p) {
				return errors.New("empty declared scope")
			}
		}
		if len(a.OwnerOrder) > 0 && (!uniquePositive(a.OwnerOrder) || !slices.Contains(a.OwnerOrder, e.PR)) {
			return errors.New("invalid approval override")
		}
		if b := a.Binding; b != nil && (b.Validate() != nil || !automationLine(b.Repo) || !automationLine(string(b.UnitID)) ||
			b.RepositoryID != e.Scope.RepositoryID ||
			b.PRNumber != e.PR || (b.BaseRef != a.BaseRef && "refs/heads/"+b.BaseRef != a.BaseRef) || b.HeadSHA != e.Approval.Head) {
			return errors.New("mismatched work unit")
		}
	case MergeObserved:
		a := o.Cleanup
		if a == nil || o.Landing != nil || !automationDigests(a.Proof) || !automationRef(a.HeadRef) ||
			a.HeadRepositoryID <= 0 || (a.HeadRepositoryID == e.Scope.RepositoryID && a.HeadRef == e.Merge.BaseRef) || a.ClosingIssues == nil || !uniquePositive(a.ClosingIssues) {
			return errors.New("missing cleanup evidence")
		}
	case WithdrawalObserved, HeadChangeObserved:
		return errors.New("observation cannot start an occurrence")
	}
	return nil
}

func uniquePositive(ns []int) bool {
	seen := make(map[int]bool)
	for _, n := range ns {
		if n < 1 || seen[n] {
			return false
		}
		seen[n] = true
	}
	return true
}

type LandingTransition struct {
	Occurrence   Digest  `json:"occurrence"`
	Sequence     int64   `json:"sequence"`
	Predecessor  string  `json:"predecessor"`
	ActorID      int64   `json:"actor_id"`
	Head         string  `json:"head"`
	Tip          string  `json:"tip"`
	TreeChanges  Digest  `json:"tree_changes"`
	Verification Digest  `json:"verification"`
	Review       Digest  `json:"review"`
	HandBack     *Digest `json:"hand_back"`
	Rework       bool    `json:"rework"`
}

func (t LandingTransition) Validate() error {
	if !automationDigests(t.Occurrence, t.TreeChanges, t.Verification, t.Review) || t.Sequence < 1 ||
		t.ActorID <= 0 || !pathfold.ValidSHA1Hex(t.Head) || !pathfold.ValidSHA1Hex(t.Predecessor) ||
		!pathfold.ValidSHA1Hex(t.Tip) || (t.HandBack != nil && !automationDigests(*t.HandBack)) {
		return errors.New("invalid landing transition")
	}
	return nil
}

type AutomationAdvice struct {
	CallID     InvocationID `json:"call_id"`
	Occurrence Digest       `json:"occurrence"`
	Facts      Digest       `json:"facts"`
	Proposal   string       `json:"proposal"`
	Judgment   string       `json:"judgment"`
	Usage      int64        `json:"usage"`
	WaitUntil  *time.Time   `json:"wait_until"`
}

func (a AutomationAdvice) Validate() error {
	if !automationLine(string(a.CallID)) || !utf8.ValidString(a.Proposal) || !utf8.ValidString(a.Judgment) ||
		!automationDigests(a.Occurrence, a.Facts) || a.Usage < 0 || len(a.Proposal) > 8192 ||
		len(a.Judgment) > 8192 || (a.Proposal == "" && a.Judgment == "" && a.WaitUntil == nil) ||
		(a.WaitUntil != nil && !automationTime(*a.WaitUntil)) {
		return errors.New("invalid automation advice")
	}
	return nil
}

type AutomationHold struct {
	JudgmentOnly bool             `json:"judgment_only,omitempty"`
	Scope        AutomationScope  `json:"scope"`
	PR           int              `json:"pr"`
	Host         *AutomationHost  `json:"host"`
	Action       AutomationAction `json:"action"`
	Evidence     Digest           `json:"evidence"`
	NextStep     string           `json:"next_step"`
}

func (h AutomationHold) Validate() error {
	if h.JudgmentOnly && (h.PR <= 0 || h.Host != nil || (h.Action != ReportHandBack && h.Action != EditTracker)) {
		return errors.New("invalid judgment notice")
	}
	if h.Scope.Validate() != nil || h.Action.Role() != h.Scope.Role || !automationDigests(h.Evidence) ||
		!automationLine(h.NextStep) || h.PR < 0 || (h.PR == 0 && h.Host == nil) || (h.Host != nil && (!h.Host.valid() || !h.Action.localMaintenance())) {
		return errors.New("invalid automation hold")
	}
	return nil
}
