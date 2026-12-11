package domain

import (
	"slices"
	"time"
)

type RunClocks struct {
	StartedAt       time.Time           `json:"started_at"`
	EndedAt         *time.Time          `json:"ended_at"`
	ElapsedSeconds  int64               `json:"elapsed_seconds"`
	ActiveSeconds   int64               `json:"active_seconds"`
	ActiveIntervals []RunActiveInterval `json:"active_intervals"`
}

type RunActiveInterval struct {
	InvocationID InvocationID `json:"invocation_id"`
	StartedAt    time.Time    `json:"started_at"`
	EndedAt      *time.Time   `json:"ended_at"`
}

type activeWorkSpan struct {
	interval     RunActiveInterval
	verification bool
}

func RunClocksOf(milestones []RunMilestone, finished bool, asOf time.Time) *RunClocks {
	if len(milestones) == 0 {
		return nil
	}
	start, end, spans := activeWorkSpans(milestones, finished, asOf)
	var endedAt *time.Time
	if finished {
		at := end
		endedAt = &at
	}
	intervals := make([]RunActiveInterval, len(spans))
	for i, span := range spans {
		intervals[i] = span.interval
	}
	return &RunClocks{
		StartedAt:       start,
		EndedAt:         endedAt,
		ElapsedSeconds:  wholeSeconds(end.Sub(start)),
		ActiveSeconds:   wholeSeconds(coveredTime(intervals, start, end)),
		ActiveIntervals: intervals,
	}
}

func activeWorkSpans(milestones []RunMilestone, finished bool, asOf time.Time) (time.Time, time.Time, []activeWorkSpan) {
	start, end := runBounds(milestones, finished, asOf)
	endedAt := func() *time.Time {
		if !finished {
			return nil
		}
		at := end
		return &at
	}
	spans := make([]activeWorkSpan, 0)
	for i, m := range milestones {
		if !startsWork(m.Kind) {
			continue
		}
		interval := RunActiveInterval{InvocationID: *m.InvocationID, StartedAt: m.RecordedAt, EndedAt: endedAt()}
		if ending, ok := workEnding(milestones[i+1:], m.Kind, *m.InvocationID); ok {
			ending = laterOf(ending, m.RecordedAt)
			interval.EndedAt = &ending
		}
		spans = append(spans, activeWorkSpan{
			interval:     interval,
			verification: m.Kind == MilestoneVerificationStarted,
		})
	}
	return start, end, spans
}

func runBounds(milestones []RunMilestone, finished bool, asOf time.Time) (start, end time.Time) {
	start, newest := milestones[0].RecordedAt, milestones[0].RecordedAt
	for _, m := range milestones[1:] {
		start = earlierOf(start, m.RecordedAt)
		newest = laterOf(newest, m.RecordedAt)
	}
	if at := slices.IndexFunc(milestones, func(m RunMilestone) bool {
		return m.Kind == MilestoneRunSubmitted
	}); at >= 0 {
		start = milestones[at].RecordedAt
	}
	if finished {
		return start, newest
	}
	return start, laterOf(asOf, newest)
}

func startsWork(kind RunMilestoneKind) bool {
	return kind == MilestoneInvocationStarted || kind == MilestoneVerificationStarted
}

func workEnding(after []RunMilestone, start RunMilestoneKind, invocation InvocationID) (time.Time, bool) {
	verification := start == MilestoneVerificationStarted
	next := -1
	for i, m := range after {
		switch m.Kind {
		case MilestoneExecutionExportRecorded, MilestoneExecutionOutcomeRecorded, MilestoneTerminalRecorded:
			if !verification && *m.InvocationID == invocation {
				return m.RecordedAt, true
			}
		case MilestoneVerificationPassed, MilestoneVerificationFailed:
			if verification && *m.InvocationID == invocation {
				return m.RecordedAt, true
			}
		case MilestoneInvocationStarted, MilestoneVerificationStarted:
			if next < 0 {
				next = i
			}
		case MilestoneRunSubmitted, MilestoneInvocationAdmitted, MilestonePublicationReady,
			MilestonePublicationBlocked, MilestoneWorkUnitCompleted:
		}
	}
	if next < 0 {
		return time.Time{}, false
	}
	return after[next].RecordedAt, true
}

func coveredTime(intervals []RunActiveInterval, start, end time.Time) time.Duration {
	type span struct{ from, to time.Time }
	spans := make([]span, 0, len(intervals))
	for _, interval := range intervals {
		to := end
		if interval.EndedAt != nil {
			to = earlierOf(*interval.EndedAt, end)
		}
		from := laterOf(interval.StartedAt, start)
		if from.Before(to) {
			spans = append(spans, span{from, to})
		}
	}
	slices.SortFunc(spans, func(a, b span) int { return a.from.Compare(b.from) })
	var total time.Duration
	var reached time.Time
	for _, s := range spans {
		from := laterOf(s.from, reached)
		if from.Before(s.to) {
			total += s.to.Sub(from)
			reached = s.to
		}
	}
	return total
}

func wholeSeconds(d time.Duration) int64 {
	return int64(d / time.Second)
}

func earlierOf(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
