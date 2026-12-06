package domain

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

const MaxWorkHoursDays = 92

type WorkHoursPeriod struct {
	From     time.Time
	Days     int
	Location *time.Location
}

func (p WorkHoursPeriod) Validate() error {
	if p.Days < 1 || p.Days > MaxWorkHoursDays {
		return fmt.Errorf("work hours days %d is outside 1 to %d: %w", p.Days, MaxWorkHoursDays, ErrInvalidWorkHoursPeriod)
	}
	if !WorkHoursPeriodInRange(p.From, p.Days) {
		return fmt.Errorf("work hours period from %s for %d days: %w",
			p.From.Format(time.DateOnly), p.Days, ErrInvalidWorkHoursPeriod)
	}
	if p.Location == nil {
		return fmt.Errorf("work hours time zone: %w", ErrInvalidWorkHoursPeriod)
	}
	return nil
}

func WorkHoursPeriodInRange(from time.Time, days int) bool {
	year, month, day := from.Date()
	first := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return first.Year() >= 1 && !first.AddDate(0, 0, days).After(time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC))
}

type WorkHoursRun struct {
	RunID      RunID
	TaskID     TaskID
	Milestones []RunMilestone
	Finished   bool
	Holds      []RunHoldSpan
}

type WorkHoursInput struct {
	Period           WorkHoursPeriod
	AsOf             time.Time
	ProjectID        *ProjectID
	HoldHistorySince time.Time
	SkippedRunCount  int
	Runs             []WorkHoursRun
	Items            []AttentionItem
}

type WorkHours struct {
	AsOf             time.Time       `json:"as_of"`
	TimeZone         string          `json:"time_zone"`
	ProjectID        *ProjectID      `json:"project_id"`
	HoldHistorySince time.Time       `json:"hold_history_since"`
	SkippedRunCount  int             `json:"skipped_run_count"`
	Totals           WorkHoursTotals `json:"totals"`
	Days             []WorkHoursDay  `json:"days"`
}

type WorkHoursSeconds struct {
	ElapsedSeconds      int64           `json:"elapsed_seconds"`
	AgentWorkingSeconds int64           `json:"agent_working_seconds"`
	WaitingOnYouSeconds int64           `json:"waiting_on_you_seconds"`
	HeldSeconds         int64           `json:"held_seconds"`
	HeldByReason        []WorkHoursHeld `json:"held_by_reason"`
	OtherSeconds        int64           `json:"other_seconds"`
}

type WorkHoursTotals struct {
	WorkHoursSeconds
	TaskCount int `json:"task_count"`
}

type WorkHoursDay struct {
	Date     string    `json:"date"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	WorkHoursSeconds
	Tasks []WorkHoursTask `json:"tasks"`
}

type WorkHoursHeld struct {
	Reason  RunHoldReason `json:"reason"`
	Seconds int64         `json:"seconds"`
}

type WorkHoursTask struct {
	TaskID         TaskID `json:"task_id"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
}

func WorkHoursOf(in WorkHoursInput) (WorkHours, error) {
	if err := in.Period.Validate(); err != nil {
		return WorkHours{}, err
	}
	waits := make(map[RunID][]AttentionItem)
	for _, item := range in.Items {
		if item.Subject.RunID != nil {
			waits[*item.Subject.RunID] = append(waits[*item.Subject.RunID], item)
		}
	}
	days := workHoursDays(in.Period)
	perDay := make([]classTime, len(days))
	taskTime := make([]map[TaskID]time.Duration, len(days))
	for _, run := range in.Runs {
		segments := divideRunTime(run, waits[run.RunID], in.AsOf)
		for i, day := range days {
			from, to := day.StartsAt, earlierOf(day.EndsAt, in.AsOf)
			var elapsed time.Duration
			for _, segment := range segments {
				overlap := earlierOf(segment.to, to).Sub(laterOf(segment.from, from))
				if overlap > 0 {
					perDay[i].add(segment, overlap)
					elapsed += overlap
				}
			}
			if elapsed > 0 && run.TaskID != "" {
				if taskTime[i] == nil {
					taskTime[i] = make(map[TaskID]time.Duration)
				}
				taskTime[i][run.TaskID] += elapsed
			}
		}
	}
	var total classTime
	tasks := make(map[TaskID]bool)
	for i := range days {
		total.addAll(perDay[i])
		days[i].WorkHoursSeconds = perDay[i].seconds()
		days[i].Tasks = workHoursTasks(taskTime[i])
		for task := range taskTime[i] {
			tasks[task] = true
		}
	}
	return WorkHours{
		AsOf: in.AsOf, TimeZone: in.Period.Location.String(), ProjectID: in.ProjectID,
		HoldHistorySince: in.HoldHistorySince, SkippedRunCount: in.SkippedRunCount,
		Totals: WorkHoursTotals{WorkHoursSeconds: total.seconds(), TaskCount: len(tasks)},
		Days:   days,
	}, nil
}

func workHoursDays(period WorkHoursPeriod) []WorkHoursDay {
	year, month, day := period.From.Date()
	days := make([]WorkHoursDay, period.Days)
	for i := range days {
		date := time.Date(year, month, day+i, 12, 0, 0, 0, time.UTC)
		days[i] = WorkHoursDay{
			Date:     date.Format(time.DateOnly),
			StartsAt: startOfDate(date, period.Location),
			EndsAt:   startOfDate(date.AddDate(0, 0, 1), period.Location),
		}
	}
	return days
}

func startOfDate(date time.Time, loc *time.Location) time.Time {
	year, month, day := date.Date()
	sameDate := func(t time.Time) bool {
		y, m, d := t.Date()
		return y == year && m == month && d == day
	}
	start := time.Date(year, month, day, 0, 0, 0, 0, loc)
	if !sameDate(start) {
		_, start = start.ZoneBounds()
		return start.UTC()
	}
	if changed, _ := start.ZoneBounds(); !changed.IsZero() {
		if before := changed.Add(-time.Nanosecond); sameDate(before) {
			_, offset := before.Zone()
			start = time.Date(year, month, day, 0, 0, 0, 0, time.FixedZone("", offset))
		}
	}
	return start.UTC()
}

func workHoursTasks(times map[TaskID]time.Duration) []WorkHoursTask {
	ids := make([]TaskID, 0, len(times))
	for id := range times {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b TaskID) int {
		return cmp.Or(cmp.Compare(times[b], times[a]), cmp.Compare(a, b))
	})
	tasks := make([]WorkHoursTask, 0, len(ids))
	for _, id := range ids {
		tasks = append(tasks, WorkHoursTask{TaskID: id, ElapsedSeconds: wholeSeconds(times[id])})
	}
	return tasks
}

type classTime struct {
	working, waiting, held, other time.Duration
	heldBy                        map[RunHoldReason]time.Duration
}

func (c *classTime) add(segment runTimeSegment, d time.Duration) {
	switch segment.class {
	case runTimeAgentWorking:
		c.working += d
	case runTimeWaitingOnYou:
		c.waiting += d
	case runTimeHeld:
		c.held += d
		if c.heldBy == nil {
			c.heldBy = make(map[RunHoldReason]time.Duration)
		}
		c.heldBy[segment.holdReason] += d
	case runTimeOther:
		c.other += d
	}
}

func (c *classTime) addAll(o classTime) {
	c.working += o.working
	c.waiting += o.waiting
	c.held += o.held
	c.other += o.other
	for reason, d := range o.heldBy {
		if c.heldBy == nil {
			c.heldBy = make(map[RunHoldReason]time.Duration)
		}
		c.heldBy[reason] += d
	}
}

func (c classTime) seconds() WorkHoursSeconds {
	reasons := make([]RunHoldReason, 0, len(c.heldBy))
	for reason := range c.heldBy {
		reasons = append(reasons, reason)
	}
	slices.SortFunc(reasons, func(a, b RunHoldReason) int {
		return cmp.Or(cmp.Compare(c.heldBy[b], c.heldBy[a]), cmp.Compare(a, b))
	})
	held := make([]WorkHoursHeld, 0, len(reasons))
	for _, reason := range reasons {
		held = append(held, WorkHoursHeld{Reason: reason, Seconds: wholeSeconds(c.heldBy[reason])})
	}
	return WorkHoursSeconds{
		ElapsedSeconds:      wholeSeconds(c.working + c.waiting + c.held + c.other),
		AgentWorkingSeconds: wholeSeconds(c.working),
		WaitingOnYouSeconds: wholeSeconds(c.waiting),
		HeldSeconds:         wholeSeconds(c.held),
		HeldByReason:        held,
		OtherSeconds:        wholeSeconds(c.other),
	}
}

type runTimeClass int

const (
	runTimeAgentWorking runTimeClass = iota + 1
	runTimeWaitingOnYou
	runTimeHeld
	runTimeOther
)

type runTimeSegment struct {
	from, to   time.Time
	class      runTimeClass
	holdReason RunHoldReason
}

func divideRunTime(run WorkHoursRun, items []AttentionItem, asOf time.Time) []runTimeSegment {
	if len(run.Milestones) == 0 {
		return nil
	}
	start, end := runBounds(run.Milestones, run.Finished, asOf)
	if !start.Before(end) {
		return nil
	}
	type span struct {
		from, to time.Time
		reason   RunHoldReason
		observed time.Time
	}
	cut := func(from time.Time, to *time.Time) (span, bool) {
		s := span{from: laterOf(from, start), to: end}
		if to != nil {
			s.to = earlierOf(*to, end)
		}
		return s, s.from.Before(s.to)
	}
	boundaries := []time.Time{start, end}
	collect := func(into *[]span, s span, ok bool) {
		if ok {
			*into = append(*into, s)
			boundaries = append(boundaries, s.from, s.to)
		}
	}
	var working, waiting, holds []span
	for _, interval := range RunClocksOf(run.Milestones, run.Finished, asOf).ActiveIntervals {
		s, ok := cut(interval.StartedAt, interval.EndedAt)
		collect(&working, s, ok)
	}
	for _, item := range items {
		if item.CreatedAt == nil {
			continue
		}
		var to *time.Time
		switch {
		case item.Conclusion != nil:
			to = &item.Conclusion.ConcludedAt
		case item.DecidedAt != nil:
			to = item.DecidedAt
		case item.Status != StatusOpen:
			continue
		}
		s, ok := cut(*item.CreatedAt, to)
		collect(&waiting, s, ok)
	}
	for _, hold := range run.Holds {
		s, ok := cut(hold.FirstObservedAt, hold.ClearedAt)
		s.reason, s.observed = hold.Reason, hold.FirstObservedAt
		collect(&holds, s, ok)
	}
	slices.SortFunc(boundaries, time.Time.Compare)
	boundaries = slices.CompactFunc(boundaries, time.Time.Equal)

	covers := func(s span, at time.Time) bool { return !at.Before(s.from) && at.Before(s.to) }
	classAt := func(at time.Time) (runTimeClass, RunHoldReason) {
		if slices.ContainsFunc(working, func(s span) bool { return covers(s, at) }) {
			return runTimeAgentWorking, ""
		}
		if slices.ContainsFunc(waiting, func(s span) bool { return covers(s, at) }) {
			return runTimeWaitingOnYou, ""
		}
		var latest *span
		for i := range holds {
			if covers(holds[i], at) && (latest == nil || !holds[i].observed.Before(latest.observed)) {
				latest = &holds[i]
			}
		}
		if latest != nil {
			return runTimeHeld, latest.reason
		}
		return runTimeOther, ""
	}
	var segments []runTimeSegment
	for i := 0; i+1 < len(boundaries); i++ {
		from, to := boundaries[i], boundaries[i+1]
		class, reason := classAt(from)
		if n := len(segments); n > 0 && segments[n-1].class == class && segments[n-1].holdReason == reason {
			segments[n-1].to = to
			continue
		}
		segments = append(segments, runTimeSegment{from: from, to: to, class: class, holdReason: reason})
	}
	return segments
}
