package repocleanup

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type State string

const (
	Ready    State = "ready"
	Waiting  State = "waiting"
	Held     State = "held"
	Kept     State = "kept"
	Unneeded State = "unneeded"
)

var AllStates = []State{Ready, Waiting, Held, Kept, Unneeded}

func (s State) valid() bool { return slices.Contains(AllStates, s) }

func (s State) Settled() bool { return s == Kept || s == Unneeded }

type Decision struct {
	State  State  `json:"state"`
	Reason string `json:"reason"`
}

func (d Decision) Valid() bool {
	return d.State.valid() && (d.Reason != "" || d.State == Ready)
}

func (p Policy) Expire(d Decision, since, now time.Time) Decision {
	if d.State != Waiting || now.Before(p.deadline(since)) {
		return d
	}
	return Decision{Held, d.Reason + "; the policy's wait ran out"}
}

type Merge struct {
	PR                         int
	Repository, HeadRepository int64
	BaseRef, HeadRef, Head     string
}

func MergeOf(o domain.AutomationOccurrence) Merge {
	return Merge{
		PR: o.Event.PR, Repository: o.Event.Scope.RepositoryID, HeadRepository: o.Cleanup.HeadRepositoryID,
		BaseRef: o.Event.Merge.BaseRef, HeadRef: o.Cleanup.HeadRef, Head: o.Event.Merge.HeadSHA,
	}
}

func (m Merge) fork() bool { return m.Repository != m.HeadRepository }

type Pull struct {
	Number                 int
	Open                   bool
	HeadRepository         int64
	BaseRef, HeadRef, Head string
}

func (p Policy) staying(m Merge, b Branch) string {
	switch {
	case p.keeps(m.HeadRef):
		return "the policy retains this branch"
	case !b.Exists:
		return ""
	case b.Default:
		return "this is the repository's default branch"
	case b.Protected:
		return "GitHub protects this branch"
	case b.Tip != m.Head:
		return "the branch moved or was reused after the merge"
	}
	return ""
}

func (p Policy) Child(m Merge, b Branch, c Pull, open []Pull) Decision {
	reason := p.staying(m, b)
	switch {
	case m.fork():
		return Decision{Unneeded, "the merged branch belongs to a fork"}
	case !c.Open:
		return Decision{Unneeded, "the child pull request is closed"}
	case c.BaseRef != m.HeadRef:
		return Decision{Kept, "the child's base already changed to " + c.BaseRef}
	case !p.RetargetChildren:
		return Decision{Kept, "the policy leaves child pull requests alone"}
	case reason != "":
		return Decision{Kept, "the child's base stays: " + reason}
	case c.HeadRepository != m.Repository:
		return Decision{Kept, "the child comes from a fork"}
	case c.HeadRef == m.BaseRef:
		return Decision{Kept, "the child's own branch is the branch it would target"}
	case slices.ContainsFunc(open, func(o Pull) bool {
		return o.Number != c.Number && o.HeadRepository == c.HeadRepository && o.HeadRef == c.HeadRef && o.BaseRef == m.BaseRef
	}):
		return Decision{Kept, "another open pull request already takes the child's branch to " + m.BaseRef}
	}
	return Decision{State: Ready}
}

type Branch struct {
	Exists, Default, Protected bool
	Tip                        string
}

func (p Policy) Branch(m Merge, b Branch, users []int, retargeting bool) Decision {
	reason := p.staying(m, b)
	switch {
	case m.fork():
		return Decision{Unneeded, "the merged branch belongs to a fork"}
	case !p.RemoveBranch:
		return Decision{Kept, "the policy keeps merged branches"}
	case reason != "":
		return Decision{Kept, reason}
	case !b.Exists:
		return Decision{Unneeded, "the branch is already absent or was renamed"}
	case retargeting:
		return Decision{Waiting, "a child pull request still waits for its new base"}
	case len(users) > 0:
		names := make([]string, len(users))
		for i, n := range users {
			names[i] = "#" + strconv.Itoa(n)
		}
		return Decision{Kept, "open pull requests still use the branch: " + strings.Join(names, ", ")}
	}
	return Decision{State: Ready}
}

type Closure string

const (
	Completed Closure = "completed"
	StillOpen Closure = "open"
	Dropped   Closure = "dropped"
	Unproven  Closure = "unproven"
)

var AllClosures = []Closure{Completed, StillOpen, Dropped, Unproven}

func (c Closure) valid() bool { return slices.Contains(AllClosures, c) }

func Closing(issue int, c Closure) Decision {
	if !c.valid() {
		return Decision{Held, fmt.Sprintf("closing issue #%d has an unknown state", issue)}
	}
	switch c {
	case Completed:
		return Decision{State: Ready}
	case StillOpen:
		return Decision{Waiting, fmt.Sprintf("closing issue #%d is still open", issue)}
	case Dropped:
		return Decision{Waiting, fmt.Sprintf("closing issue #%d is closed but not completed", issue)}
	case Unproven:
	}
	return Decision{Waiting, fmt.Sprintf("nothing proves who completed closing issue #%d", issue)}
}

func SameClosingSet(recorded, current []int) bool {
	a, b := slices.Clone(recorded), slices.Clone(current)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

type Choice string

const (
	SkipTracker Choice = "skip"
	HoldTracker Choice = "hold"
)

var AllChoices = []Choice{SkipTracker, HoldTracker}

func (c Choice) valid() bool { return slices.Contains(AllChoices, c) }

func Judged(issue int, c Choice) Decision {
	if !c.valid() {
		return Decision{Held, fmt.Sprintf("the bounded judgment on issue #%d gave no supported choice", issue)}
	}
	if c == SkipTracker {
		return Decision{Kept, fmt.Sprintf("the bounded judgment skipped tracker work for issue #%d", issue)}
	}
	return Decision{Held, fmt.Sprintf("the bounded judgment held tracker work for issue #%d", issue)}
}
