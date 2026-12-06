package causecount

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Source string

const (
	SourceFailureCause        Source = "failure_cause"
	SourceTerminal            Source = "terminal"
	SourcePublicationBlocked  Source = "publication_blocked"
	SourceReviewFailure       Source = "review_failure"
	SourceAttentionConclusion Source = "attention_conclusion"
)

var AllSources = []Source{
	SourceFailureCause, SourceTerminal, SourcePublicationBlocked,
	SourceReviewFailure, SourceAttentionConclusion,
}

func (s Source) valid() bool {
	switch s {
	case SourceFailureCause, SourceTerminal, SourcePublicationBlocked,
		SourceReviewFailure, SourceAttentionConclusion:
		return true
	default:
		return false
	}
}

func known(source Source, value string) bool {
	switch source {
	case SourceFailureCause:
		return slices.Contains(domain.AllFailureCauses, domain.FailureCause(value))
	case SourceTerminal:
		return slices.Contains(domain.AllObservedInvocationStatuses, domain.ObservedInvocationStatus(value))
	case SourcePublicationBlocked:
		return slices.Contains(domain.AllRunHoldReasons, domain.RunHoldReason(value))
	case SourceReviewFailure:
		return slices.Contains(domain.AllReviewFailureClasses, domain.ReviewFailureClass(value))
	case SourceAttentionConclusion:
		return slices.Contains(domain.AllConclusionCauses, domain.ConclusionCause(value))
	}
	return false
}

type Occurrence struct {
	Source Source
	Value  string
	RunID  domain.RunID
	At     time.Time
}

type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func (w Window) contains(at time.Time) bool {
	return !at.Before(w.Start) && at.Before(w.End)
}

func (w Window) Previous() Window {
	return Window{Start: w.Start.Add(-w.End.Sub(w.Start)), End: w.Start}
}

type Count struct {
	Source              Source     `json:"source"`
	Cause               string     `json:"cause"`
	Known               bool       `json:"known"`
	Occurrences         int        `json:"occurrences"`
	Runs                int        `json:"runs"`
	FirstSeen           *time.Time `json:"first_seen"`
	LastSeen            *time.Time `json:"last_seen"`
	PreviousOccurrences int        `json:"previous_occurrences"`
}

type Skipped struct {
	Table string `json:"table"`
	Row   string `json:"row"`
	Error string `json:"error"`
}

type Report struct {
	ProjectID      *domain.ProjectID `json:"project_id"`
	Period         Window            `json:"period"`
	PreviousPeriod Window            `json:"previous_period"`
	Causes         []Count           `json:"causes"`
	Holds          Holds             `json:"holds"`
	Skipped        []Skipped         `json:"skipped"`
}

func Compute(occurrences []Occurrence, period Window) []Count {
	previous := period.Previous()
	type key struct {
		source Source
		value  string
	}
	type tally struct {
		count Count
		runs  map[domain.RunID]bool
	}
	tallies := map[key]*tally{}
	for _, o := range occurrences {
		current := period.contains(o.At)
		if !current && !previous.contains(o.At) {
			continue
		}
		k := key{o.Source, o.Value}
		t := tallies[k]
		if t == nil {
			t = &tally{
				count: Count{Source: o.Source, Cause: o.Value, Known: known(o.Source, o.Value)},
				runs:  map[domain.RunID]bool{},
			}
			tallies[k] = t
		}
		if !current {
			t.count.PreviousOccurrences++
			continue
		}
		t.count.Occurrences++
		if o.RunID != "" {
			t.runs[o.RunID] = true
		}
		at := o.At
		if t.count.FirstSeen == nil || at.Before(*t.count.FirstSeen) {
			t.count.FirstSeen = &at
		}
		if t.count.LastSeen == nil || at.After(*t.count.LastSeen) {
			t.count.LastSeen = &at
		}
	}
	counts := make([]Count, 0, len(tallies))
	for _, t := range tallies {
		t.count.Runs = len(t.runs)
		counts = append(counts, t.count)
	}
	slices.SortFunc(counts, func(a, b Count) int {
		return cmp.Or(
			cmp.Compare(slices.Index(AllSources, a.Source), slices.Index(AllSources, b.Source)),
			cmp.Compare(a.Cause, b.Cause))
	})
	return counts
}

func (r Report) Validate() error {
	if !r.Period.Start.Before(r.Period.End) {
		return errors.New("period is empty")
	}
	previous := r.Period.Previous()
	if !r.PreviousPeriod.Start.Equal(previous.Start) || !r.PreviousPeriod.End.Equal(previous.End) {
		return errors.New("previous period does not end where the period starts")
	}
	for _, c := range r.Causes {
		if err := c.validate(r.Period); err != nil {
			return fmt.Errorf("cause %s/%q: %w", c.Source, c.Cause, err)
		}
	}
	if err := r.Holds.validate(r.Period, r.PreviousPeriod); err != nil {
		return fmt.Errorf("holds: %w", err)
	}
	return nil
}

func (c Count) validate(period Window) error {
	switch {
	case !c.Source.valid():
		return errors.New("unknown source")
	case c.Cause == "":
		return errors.New("empty cause")
	case c.Occurrences < 0 || c.PreviousOccurrences < 0 || c.Occurrences+c.PreviousOccurrences == 0:
		return errors.New("no occurrences")
	case c.Runs < 0 || c.Runs > c.Occurrences:
		return errors.New("more runs than occurrences")
	case (c.FirstSeen == nil) != (c.Occurrences == 0) || (c.LastSeen == nil) != (c.Occurrences == 0):
		return errors.New("first and last seen must be set exactly when the cause occurred in the period")
	case c.FirstSeen != nil && (!period.contains(*c.FirstSeen) || !period.contains(*c.LastSeen) ||
		c.LastSeen.Before(*c.FirstSeen)):
		return errors.New("first and last seen are out of order or outside the period")
	}
	return nil
}
