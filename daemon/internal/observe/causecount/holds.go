package causecount

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type HoldSpan struct {
	Reason string
	RunID  domain.RunID
	Start  time.Time
	End    *time.Time
}

type Coverage string

const (
	CoverageFull    Coverage = "full"
	CoveragePartial Coverage = "partial"
	CoverageNone    Coverage = "none"
)

var AllCoverages = []Coverage{CoverageFull, CoveragePartial, CoverageNone}

func (c Coverage) valid() bool {
	switch c {
	case CoverageFull, CoveragePartial, CoverageNone:
		return true
	default:
		return false
	}
}

func CoverageOf(w Window, recordedSince time.Time) Coverage {
	switch {
	case !w.Start.Before(recordedSince):
		return CoverageFull
	case !w.End.After(recordedSince):
		return CoverageNone
	default:
		return CoveragePartial
	}
}

type HoldCount struct {
	Reason              string `json:"reason"`
	Known               bool   `json:"known"`
	Holds               *int   `json:"holds"`
	Runs                *int   `json:"runs"`
	HeldSeconds         *int64 `json:"held_seconds"`
	PreviousHolds       *int   `json:"previous_holds"`
	PreviousRuns        *int   `json:"previous_runs"`
	PreviousHeldSeconds *int64 `json:"previous_held_seconds"`
}

type Holds struct {
	RecordedSince          time.Time   `json:"recorded_since"`
	PeriodCoverage         Coverage    `json:"period_coverage"`
	PreviousPeriodCoverage Coverage    `json:"previous_period_coverage"`
	Reasons                []HoldCount `json:"reasons"`
}

type holdTally struct {
	holds int
	runs  map[domain.RunID]bool
	held  time.Duration
}

func (t *holdTally) figures(covered bool) (holds, runs *int, held *int64) {
	if !covered {
		return nil, nil, nil
	}
	var h, r int
	var s int64
	if t != nil {
		h, r, s = t.holds, len(t.runs), int64(t.held/time.Second)
	}
	return &h, &r, &s
}

func ComputeHolds(spans []HoldSpan, period Window, recordedSince, now time.Time) Holds {
	windows := [2]Window{period, period.Previous()}
	var covered [2]bool
	for i, w := range windows {
		covered[i] = CoverageOf(w, recordedSince) != CoverageNone
	}
	tallies := map[string]*[2]*holdTally{}
	for _, span := range spans {
		end := now
		if span.End != nil {
			end = *span.End
		}
		for i, w := range windows {
			if !covered[i] || !overlaps(span.Start, end, w) {
				continue
			}
			byWindow := tallies[span.Reason]
			if byWindow == nil {
				byWindow = &[2]*holdTally{}
				tallies[span.Reason] = byWindow
			}
			t := byWindow[i]
			if t == nil {
				t = &holdTally{runs: map[domain.RunID]bool{}}
				byWindow[i] = t
			}
			t.holds++
			if span.RunID != "" {
				t.runs[span.RunID] = true
			}
			t.held += clippedLength(span.Start, end, w)
		}
	}
	reasons := make([]HoldCount, 0, len(tallies))
	for reason, byWindow := range tallies {
		c := HoldCount{Reason: reason, Known: slices.Contains(domain.AllRunHoldReasons, domain.RunHoldReason(reason))}
		c.Holds, c.Runs, c.HeldSeconds = byWindow[0].figures(covered[0])
		c.PreviousHolds, c.PreviousRuns, c.PreviousHeldSeconds = byWindow[1].figures(covered[1])
		reasons = append(reasons, c)
	}
	slices.SortFunc(reasons, func(a, b HoldCount) int { return strings.Compare(a.Reason, b.Reason) })
	return Holds{
		RecordedSince:          recordedSince,
		PeriodCoverage:         CoverageOf(windows[0], recordedSince),
		PreviousPeriodCoverage: CoverageOf(windows[1], recordedSince),
		Reasons:                reasons,
	}
}

func overlaps(start, end time.Time, w Window) bool {
	return w.contains(start) || (start.Before(w.Start) && end.After(w.Start))
}

func clippedLength(start, end time.Time, w Window) time.Duration {
	from, to := start, end
	if from.Before(w.Start) {
		from = w.Start
	}
	if to.After(w.End) {
		to = w.End
	}
	if !to.After(from) {
		return 0
	}
	return to.Sub(from)
}

func (h Holds) validate(period, previous Window) error {
	switch {
	case h.RecordedSince.IsZero():
		return errors.New("recorded_since is not set")
	case !h.PeriodCoverage.valid() || !h.PreviousPeriodCoverage.valid():
		return errors.New("unknown coverage")
	case h.PeriodCoverage != CoverageOf(period, h.RecordedSince):
		return errors.New("period coverage does not match recorded_since")
	case h.PreviousPeriodCoverage != CoverageOf(previous, h.RecordedSince):
		return errors.New("previous period coverage does not match recorded_since")
	}
	for i, c := range h.Reasons {
		if i > 0 && h.Reasons[i-1].Reason >= c.Reason {
			return fmt.Errorf("hold reason %q: reasons are not unique and sorted", c.Reason)
		}
		if err := c.validate(h.PeriodCoverage, h.PreviousPeriodCoverage); err != nil {
			return fmt.Errorf("hold reason %q: %w", c.Reason, err)
		}
	}
	return nil
}

func (c HoldCount) validate(periodCoverage, previousCoverage Coverage) error {
	if c.Reason == "" {
		return errors.New("empty reason")
	}
	if err := validateHoldFigures(periodCoverage, c.Holds, c.Runs, c.HeldSeconds); err != nil {
		return fmt.Errorf("period: %w", err)
	}
	if err := validateHoldFigures(previousCoverage, c.PreviousHolds, c.PreviousRuns, c.PreviousHeldSeconds); err != nil {
		return fmt.Errorf("previous period: %w", err)
	}
	if deref(c.Holds)+deref(c.PreviousHolds) == 0 {
		return errors.New("no holds")
	}
	return nil
}

func validateHoldFigures(coverage Coverage, holds, runs *int, held *int64) error {
	unset := coverage == CoverageNone
	switch {
	case (holds == nil) != unset || (runs == nil) != unset || (held == nil) != unset:
		return errors.New("figures must be null exactly when coverage is none")
	case unset:
		return nil
	case *holds < 0 || *runs < 0 || *held < 0:
		return errors.New("negative figure")
	case *runs > *holds:
		return errors.New("more runs than holds")
	case *holds == 0 && (*runs != 0 || *held != 0):
		return errors.New("runs or time held with no holds")
	}
	return nil
}

func deref(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}
