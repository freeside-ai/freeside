package availability

import (
	"cmp"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe/causecount"
)

type Category string

const (
	CategoryInfrastructure Category = "infrastructure"
	CategoryStartupChecks  Category = "startup_checks"
	CategoryIntentional    Category = "intentional"
	CategoryDisabled       Category = "disabled"
	CategoryConditional    Category = "conditional"
	CategoryAdvisory       Category = "advisory"
)

type Scope string

const (
	ScopeGlobal Scope = "global"
	ScopeHost   Scope = "host"
)

type Outcome string

const (
	OutcomeAutomaticRecovery Outcome = "automatic_recovery"
	OutcomeOperatorRepair    Outcome = "operator_repair"
	OutcomeOperatorDecision  Outcome = "operator_decision"
	OutcomeRestarted         Outcome = "restarted"
	OutcomeClearedUnverified Outcome = "cleared_unverified"
	OutcomeUnresolved        Outcome = "unresolved"
	OutcomeUnknown           Outcome = "unknown"
)

type SettingsEffect string

const (
	EffectPauseRequested   SettingsEffect = "pause_requested"
	EffectPauseReleased    SettingsEffect = "pause_released"
	EffectPauseEnded       SettingsEffect = "pause_ended"
	EffectExecutionOff     SettingsEffect = "execution_disabled"
	EffectExecutionOn      SettingsEffect = "execution_enabled"
	EffectOperatorSettings SettingsEffect = "operator_settings"
	EffectDaemonSettings   SettingsEffect = "daemon_settings"
)

type Task struct {
	TaskID      domain.TaskID
	CreatedAt   time.Time
	Recorded    bool
	ReadyAt     *time.Time
	CancelledAt *time.Time
	Admissions  []Admission
}

type Admission struct {
	At         time.Time
	Unattended bool
}

type HealthItem struct {
	ItemID           domain.ItemID
	Code             string
	Category         Category
	Host             string
	EndsOnlyAtStart  bool
	ImpairsAdmission bool
	CreatedAt        time.Time
	Conclusion       *Conclusion
}

type Conclusion struct {
	Cause     domain.ConclusionCause
	At        time.Time
	Action    domain.Action
	Successor *domain.ItemID
}

type Transition struct {
	At time.Time
	On bool
}

type SettingsChange struct {
	Revision int
	Section  domain.InstanceSettingsSection
	At       time.Time
	Effect   SettingsEffect
}

type CapacityHold struct {
	RunID          domain.RunID
	Since          time.Time
	Until          *time.Time
	LostObservedAt *time.Time
}

type Hold struct {
	RunID  domain.RunID
	Reason domain.RunHoldReason
	Since  time.Time
	Until  *time.Time
}

type Input struct {
	Window           causecount.Window
	AsOf             time.Time
	HoldHistorySince time.Time
	Tasks            []Task
	Health           []HealthItem
	UnplacedItems    []domain.ItemID
	Stops            []Transition
	Drains           []Transition
	Settings         []SettingsChange
	OperatorActions  []time.Time
	CapacityHolds    []CapacityHold
	OtherHolds       []Hold
}

type Report struct {
	Window             causecount.Window `json:"window"`
	ObservedUntil      time.Time         `json:"observed_until"`
	Submissions        Submissions       `json:"submissions"`
	Interventions      Interventions     `json:"interventions"`
	Downtime           Downtime          `json:"downtime"`
	Incidents          []Incident        `json:"incidents"`
	RecoveriesByCause  []CauseRecovery   `json:"recoveries_by_cause"`
	AdvisoryFindings   []AdvisoryCount   `json:"advisory_findings"`
	Capacity           Capacity          `json:"capacity"`
	OtherHolds         []HoldWait        `json:"other_holds"`
	Coverage           Coverage          `json:"coverage"`
	UninterruptedSoFar bool              `json:"uninterrupted_as_recorded"`
}

type Submissions struct {
	Total      int             `json:"total"`
	Recorded   int             `json:"with_submission_record"`
	Unrecorded int             `json:"without_submission_record"`
	Ready      int             `json:"ready"`
	Cancelled  int             `json:"cancelled"`
	Started    int             `json:"started_not_ready"`
	Unstarted  int             `json:"never_started"`
	Tasks      []SubmittedTask `json:"tasks"`
}

type SubmittedTask struct {
	TaskID          domain.TaskID `json:"task_id"`
	CreatedAt       time.Time     `json:"created_at"`
	Recorded        bool          `json:"submission_record"`
	Progress        string        `json:"progress"`
	FirstAdmittedAt *time.Time    `json:"first_admitted_at"`
}

type Interventions struct {
	RepairActions     int            `json:"repair_actions"`
	Submissions       int            `json:"submissions"`
	Per100Submissions *float64       `json:"per_100_submissions"`
	Repairs           []RepairAction `json:"repairs"`
	NotCounted        NotCounted     `json:"not_counted"`
}

type RepairAction struct {
	Revisions   []int                            `json:"settings_revisions"`
	Sections    []domain.InstanceSettingsSection `json:"sections"`
	ResumedItem *domain.ItemID                   `json:"resumed_item"`
	At          time.Time                        `json:"at"`
	IncidentIDs []domain.ItemID                  `json:"incident_ids"`
}

type NotCounted struct {
	HealthCardDecisions     int `json:"health_card_decisions"`
	OperatorStops           int `json:"operator_stops"`
	OperatorResumes         int `json:"operator_resumes"`
	PauseChanges            int `json:"pause_changes"`
	ExecutionChanges        int `json:"execution_changes"`
	UnlinkedSettingsChanges int `json:"unlinked_settings_changes"`
}

type Downtime struct {
	UnavailableSeconds    int64          `json:"unavailable_seconds"`
	InfrastructureSeconds int64          `json:"infrastructure_seconds_before_exclusions"`
	ConditionalSeconds    int64          `json:"conditional_blocking_seconds"`
	UnfinishedStart       int64          `json:"unfinished_start_seconds_after_exclusions"`
	Excluded              Exclusions     `json:"excluded"`
	Hosts                 []HostDowntime `json:"hosts"`
}

type Exclusions struct {
	TotalSeconds             int64 `json:"total_seconds"`
	OperatorStopSeconds      int64 `json:"operator_stop_seconds"`
	ExecutionPauseSeconds    int64 `json:"execution_pause_seconds"`
	ExecutionDisabledSeconds int64 `json:"execution_disabled_seconds"`
	UpdateDrainSeconds       int64 `json:"update_drain_seconds"`
	StartupCheckSeconds      int64 `json:"startup_check_seconds"`
	IntentionalHealthSeconds int64 `json:"intentional_health_seconds"`
}

type HostDowntime struct {
	Host      string `json:"host"`
	Seconds   int64  `json:"seconds"`
	Incidents int    `json:"incidents"`
}

type Incident struct {
	ID                 domain.ItemID   `json:"incident_id"`
	Scope              Scope           `json:"scope"`
	Host               *string         `json:"host"`
	Cause              string          `json:"cause"`
	ItemIDs            []domain.ItemID `json:"item_ids"`
	Start              time.Time       `json:"start"`
	End                *time.Time      `json:"end"`
	DurationSeconds    int64           `json:"duration_seconds"`
	InWindowSeconds    int64           `json:"in_window_seconds_after_exclusions"`
	Outcome            Outcome         `json:"outcome"`
	RepairRevisions    []int           `json:"repair_revisions"`
	WaitingTasks       int             `json:"waiting_tasks"`
	AdvancedAfterwards int             `json:"tasks_admitted_afterwards"`
}

type CauseRecovery struct {
	Scope            Scope  `json:"scope"`
	Cause            string `json:"cause"`
	Incidents        int    `json:"incidents"`
	Automatic        int    `json:"automatic_recoveries"`
	AutomaticSeconds int64  `json:"automatic_recovery_seconds"`
	AutomaticMax     int64  `json:"automatic_recovery_max_seconds"`
	OperatorRepair   int    `json:"operator_repairs"`
	OperatorDecision int    `json:"operator_decisions"`
	Unresolved       int    `json:"unresolved"`
	Unknown          int    `json:"unknown"`
}

type AdvisoryCount struct {
	Code             string `json:"code"`
	Findings         int    `json:"findings"`
	ImpairsAdmission bool   `json:"impairs_unattended_admission"`
}

type HoldWait struct {
	Reason     domain.RunHoldReason `json:"reason"`
	MayBeFault bool                 `json:"may_be_fault"`
	Runs       int                  `json:"runs"`
	Seconds    int64                `json:"wait_seconds_after_exclusions"`
}

type Capacity struct {
	AllEligibleLost     []CapacityRun `json:"all_eligible_hosts_lost"`
	UnknownScopeRuns    int           `json:"unknown_scope_waits"`
	UnknownScopeSeconds int64         `json:"unknown_scope_wait_seconds"`
}

type CapacityRun struct {
	RunID        domain.RunID `json:"run_id"`
	WaitingSince time.Time    `json:"waiting_since"`
	ObservedAt   time.Time    `json:"observed_at"`
}

type Coverage struct {
	UnobservedSeconds int64           `json:"unobserved_seconds"`
	HoldHistorySince  time.Time       `json:"hold_history_since"`
	UnplacedItems     []domain.ItemID `json:"unplaced_items"`
	Gaps              []string        `json:"gaps"`
}

const (
	progressReady     = "ready"
	progressCancelled = "cancelled"
	progressStarted   = "started_not_ready"
	progressUnstarted = "never_started"
)

var alwaysGaps = []string{
	"daemon_process_downtime_unrecorded",
	"restart_trigger_unrecorded",
	"execution_resume_without_pause_unrecorded",
	"acknowledgement_time_unrecorded",
	"closed_hold_host_detail_unrecorded",
	"cleared_host_conditions_unretained",
	"eligible_hosts_known_at_last_observation_only",
	"recovery_progress_not_bound_to_host",
	"other_operator_actions_not_read",
	"starts_on_an_earlier_admission_not_counted",
	"stale_rig_lease_reads_as_intentional",
}

func Compute(in Input) Report {
	observedUntil := earliest(in.Window.End, latest(in.AsOf, in.Window.Start))
	window := span{start: in.Window.Start, end: observedUntil}
	in.Health = healthAsOf(in.Health, observedUntil)
	c := computation{in: in, window: window, observedUntil: observedUntil}

	exclusions := c.exclusions()
	incidents := c.incidents(exclusions.all)
	repairs, unlinked := c.repairs(incidents)

	report := Report{
		Window:        in.Window,
		ObservedUntil: observedUntil,
		Submissions:   c.submissions(),
		Incidents:     make([]Incident, 0, len(incidents)),
		Coverage:      c.coverage(),
	}
	var infra, conditional []span
	for _, item := range in.Health {
		if item.Category == CategoryConditional {
			conditional = append(conditional, c.itemSpan(item))
		}
	}
	hostSpans := map[string][]span{}
	hostIncidents := map[string]int{}
	for _, inc := range incidents {
		report.Incidents = append(report.Incidents, inc.Incident)
		switch inc.Scope {
		case ScopeGlobal:
			infra = append(infra, inc.spans...)
		case ScopeHost:
			hostSpans[*inc.Host] = append(hostSpans[*inc.Host], inc.spans...)
			hostIncidents[*inc.Host]++
		}
	}
	unavailable := subtract(clipTo(infra, window), exclusions.all)
	_, unfinished := c.startCheckSpans()
	unfinishedStarts := clipTo(unfinished, window)
	report.Downtime = Downtime{
		UnavailableSeconds:    seconds(unavailable),
		InfrastructureSeconds: seconds(clipTo(infra, window)),
		ConditionalSeconds:    seconds(clipTo(conditional, window)),
		UnfinishedStart:       seconds(subtract(unfinishedStarts, exclusions.all)),
		Excluded:              exclusions.report,
		Hosts:                 make([]HostDowntime, 0, len(hostSpans)),
	}
	for host, spans := range hostSpans {
		report.Downtime.Hosts = append(report.Downtime.Hosts, HostDowntime{
			Host: host, Seconds: seconds(clipTo(spans, window)), Incidents: hostIncidents[host],
		})
	}
	slices.SortFunc(report.Downtime.Hosts, func(a, b HostDowntime) int { return cmp.Compare(a.Host, b.Host) })

	report.Interventions = c.interventions(repairs, unlinked, len(report.Submissions.Tasks))
	report.RecoveriesByCause = recoveriesByCause(report.Incidents)
	report.AdvisoryFindings = c.advisoryFindings()
	report.Capacity = c.capacity()
	report.OtherHolds = c.otherHolds(exclusions.all)
	report.UninterruptedSoFar = len(report.Incidents) == 0 && report.Downtime.ConditionalSeconds == 0 &&
		!slices.ContainsFunc(report.AdvisoryFindings, func(a AdvisoryCount) bool { return a.ImpairsAdmission }) &&
		!slices.ContainsFunc(report.OtherHolds, func(h HoldWait) bool { return h.MayBeFault }) &&
		len(subtract([]span{window}, exclusions.all)) > 0 &&
		len(report.Capacity.AllEligibleLost) == 0 && report.Capacity.UnknownScopeRuns == 0 && len(unfinishedStarts) == 0 &&
		len(report.Coverage.UnplacedItems) == 0
	return report
}

type computation struct {
	in            Input
	window        span
	observedUntil time.Time
}

func (c computation) inWindow(at time.Time) bool {
	return !at.Before(c.in.Window.Start) && at.Before(c.observedUntil)
}

func (c computation) itemSpan(item HealthItem) span {
	if item.Conclusion == nil {
		return span{start: item.CreatedAt, end: latest(c.observedUntil, item.CreatedAt)}
	}
	return span{start: item.CreatedAt, end: item.Conclusion.At}
}

func (c computation) submissions() Submissions {
	out := Submissions{Tasks: []SubmittedTask{}}
	for _, task := range c.in.Tasks {
		if !c.inWindow(task.CreatedAt) {
			continue
		}
		entry := SubmittedTask{TaskID: task.TaskID, CreatedAt: task.CreatedAt, Recorded: task.Recorded}
		if first, admitted := task.firstAdmission(); admitted && first.At.Before(c.observedUntil) {
			entry.FirstAdmittedAt = &first.At
		}
		switch {
		case task.ReadyAt != nil && task.ReadyAt.Before(c.observedUntil):
			entry.Progress = progressReady
			out.Ready++
		case task.CancelledAt != nil && task.CancelledAt.Before(c.observedUntil):
			entry.Progress = progressCancelled
			out.Cancelled++
		case entry.FirstAdmittedAt != nil:
			entry.Progress = progressStarted
			out.Started++
		default:
			entry.Progress = progressUnstarted
			out.Unstarted++
		}
		if task.Recorded {
			out.Recorded++
		} else {
			out.Unrecorded++
		}
		out.Tasks = append(out.Tasks, entry)
	}
	slices.SortFunc(out.Tasks, func(a, b SubmittedTask) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.TaskID, b.TaskID))
	})
	out.Total = len(out.Tasks)
	return out
}

type exclusionSet struct {
	all    []span
	report Exclusions
}

func (c computation) exclusions() exclusionSet {
	stops := c.transitionSpans(c.in.Stops)
	drains := c.transitionSpans(c.in.Drains)
	var pauseMarks []Transition
	for _, change := range c.in.Settings {
		switch change.Effect {
		case EffectPauseRequested, EffectPauseReleased, EffectPauseEnded:
			pauseMarks = append(pauseMarks, Transition{At: change.At, On: change.Effect != EffectPauseEnded})
		case EffectExecutionOff, EffectExecutionOn, EffectOperatorSettings, EffectDaemonSettings:
		}
	}
	pauses := c.transitionSpans(pauseMarks)
	byCategory := map[Category][]span{}
	for _, item := range c.in.Health {
		byCategory[item.Category] = append(byCategory[item.Category], c.itemSpan(item))
	}
	startup, _ := c.startCheckSpans()
	intentional := byCategory[CategoryIntentional]
	disabled := byCategory[CategoryDisabled]
	all := slices.Concat(stops, drains, pauses, disabled, startup, intentional)
	return exclusionSet{
		all: unionOf(clipTo(all, c.window)),
		report: Exclusions{
			TotalSeconds:             seconds(clipTo(all, c.window)),
			OperatorStopSeconds:      seconds(clipTo(stops, c.window)),
			ExecutionPauseSeconds:    seconds(clipTo(pauses, c.window)),
			ExecutionDisabledSeconds: seconds(clipTo(disabled, c.window)),
			UpdateDrainSeconds:       seconds(clipTo(drains, c.window)),
			StartupCheckSeconds:      seconds(clipTo(startup, c.window)),
			IntentionalHealthSeconds: seconds(clipTo(intentional, c.window)),
		},
	}
}

func (c computation) transitionSpans(marks []Transition) []span {
	sorted := slices.Clone(marks)
	slices.SortStableFunc(sorted, func(a, b Transition) int { return a.At.Compare(b.At) })
	var out []span
	var open *time.Time
	for _, mark := range sorted {
		switch {
		case mark.On && open == nil:
			open = &mark.At
		case !mark.On && open != nil:
			out = append(out, span{start: *open, end: mark.At})
			open = nil
		}
	}
	if open != nil {
		out = append(out, span{start: *open, end: latest(c.observedUntil, *open)})
	}
	return out
}

type incident struct {
	Incident
	spans []span
	items []HealthItem
}

func (c computation) incidents(exclusions []span) []incident {
	groups := c.groupItems()
	out := make([]incident, 0, len(groups))
	for _, items := range groups {
		inc := c.buildIncident(items, exclusions)
		if inc.Start.Before(c.observedUntil) && !inc.lastEnd(c.observedUntil).Before(c.in.Window.Start) {
			out = append(out, inc)
		}
	}
	slices.SortFunc(out, func(a, b incident) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.ID, b.ID))
	})
	for i := range out {
		out[i].Outcome, out[i].WaitingTasks, out[i].AdvancedAfterwards = c.outcome(out[i], c.unaidedUntil(out[i], out))
	}
	return out
}

func (c computation) unaidedUntil(inc incident, all []incident) time.Time {
	end := inc.lastEnd(c.observedUntil)
	until := c.observedUntil
	for _, other := range all {
		if other.ID != inc.ID && other.Scope == ScopeGlobal && other.lastEnd(c.observedUntil).After(end) {
			until = earliest(until, latest(other.Start, end))
		}
	}
	for _, at := range slices.Concat(c.in.OperatorActions, c.operatorTransitions(), c.starts()) {
		if !at.Before(inc.Start) {
			until = earliest(until, at)
		}
	}
	return until
}

func (c computation) operatorTransitions() []time.Time {
	var out []time.Time
	for _, transition := range slices.Concat(c.in.Stops, c.in.Drains) {
		if !transition.On {
			out = append(out, transition.At)
		}
	}
	for _, change := range c.in.Settings {
		switch change.Effect {
		case EffectPauseEnded, EffectExecutionOn, EffectOperatorSettings:
			out = append(out, change.At)
		case EffectPauseRequested, EffectPauseReleased, EffectExecutionOff, EffectDaemonSettings:
		}
	}
	return out
}

func (c computation) starts() []time.Time {
	var out []time.Time
	for _, item := range c.in.Health {
		if item.Category == CategoryStartupChecks {
			out = append(out, item.CreatedAt)
		}
	}
	return out
}

func (inc incident) lastEnd(observedUntil time.Time) time.Time {
	if inc.End == nil {
		return observedUntil
	}
	return *inc.End
}

func (c computation) groupItems() [][]HealthItem {
	var candidates []HealthItem
	for _, item := range c.in.Health {
		if item.Category == CategoryInfrastructure || (item.Category == CategoryAdvisory && item.Host != "") {
			candidates = append(candidates, item)
		}
	}
	slices.SortFunc(candidates, func(a, b HealthItem) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ItemID, b.ItemID))
	})
	parent := make([]int, len(candidates))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	join := func(a, b int) { parent[find(b)] = find(a) }
	index := map[domain.ItemID]int{}
	for i, item := range candidates {
		index[item.ItemID] = i
	}
	sameScope := func(a, b HealthItem) bool { return a.Category == b.Category && a.Host == b.Host }
	finishedStarts, unfinishedStarts := c.startCheckSpans()
	startChecks := unionOf(slices.Concat(finishedStarts, unfinishedStarts))
	for i, item := range candidates {
		if item.Conclusion != nil && item.Conclusion.Successor != nil {
			if j, ok := index[*item.Conclusion.Successor]; ok && sameScope(item, candidates[j]) {
				join(i, j)
			}
		}
		for j := i + 1; j < len(candidates); j++ {
			other := candidates[j]
			if sameScope(item, other) && item.Code == other.Code &&
				!other.CreatedAt.After(throughStartChecks(c.itemSpan(item).end, startChecks)) {
				join(i, j)
			}
		}
	}
	byRoot := map[int][]HealthItem{}
	var roots []int
	for i, item := range candidates {
		root := find(i)
		if _, seen := byRoot[root]; !seen {
			roots = append(roots, root)
		}
		byRoot[root] = append(byRoot[root], item)
	}
	out := make([][]HealthItem, 0, len(roots))
	for _, root := range roots {
		out = append(out, byRoot[root])
	}
	return out
}

func (c computation) startCheckSpans() (finished, unfinished []span) {
	began := map[time.Time]bool{}
	var refused []time.Time
	for _, item := range c.in.Health {
		if item.Category == CategoryStartupChecks {
			began[item.CreatedAt.UTC()] = true
		}
		if item.EndsOnlyAtStart {
			refused = append(refused, item.CreatedAt)
		}
	}
	for _, item := range c.in.Health {
		if item.Category != CategoryStartupChecks {
			continue
		}
		s := c.itemSpan(item)
		if item.Conclusion == nil || began[item.Conclusion.At.UTC()] ||
			slices.ContainsFunc(refused, func(at time.Time) bool { return !at.Before(s.start) && !at.After(s.end) }) {
			unfinished = append(unfinished, s)
		} else {
			finished = append(finished, s)
		}
	}
	return finished, unfinished
}

func throughStartChecks(end time.Time, startChecks []span) time.Time {
	for _, checks := range startChecks {
		if !end.Before(checks.start) && end.Before(checks.end) {
			return checks.end
		}
	}
	return end
}

func (c computation) buildIncident(items []HealthItem, exclusions []span) incident {
	first := items[0]
	inc := incident{items: items}
	inc.ID, inc.Cause, inc.Scope = first.ItemID, first.Code, ScopeGlobal
	if first.Category == CategoryAdvisory {
		inc.Scope, inc.Host = ScopeHost, &first.Host
	}
	inc.Start = first.CreatedAt
	open := false
	var end time.Time
	for _, item := range items {
		inc.ItemIDs = append(inc.ItemIDs, item.ItemID)
		s := c.itemSpan(item)
		inc.spans = append(inc.spans, s)
		if item.Conclusion == nil {
			open = true
		} else if item.Conclusion.At.After(end) {
			end = item.Conclusion.At
		}
	}
	if !open {
		inc.End = &end
	}
	inc.DurationSeconds = int64(inc.lastEnd(c.observedUntil).Sub(inc.Start) / time.Second)
	inc.InWindowSeconds = seconds(subtract(clipTo(inc.spans, c.window), exclusions))
	inc.RepairRevisions = []int{}
	return inc
}

func (c computation) lastItem(inc incident) HealthItem {
	last := inc.items[0]
	for _, item := range inc.items[1:] {
		if c.itemSpan(item).end.After(c.itemSpan(last).end) {
			last = item
		}
	}
	return last
}

func healthAsOf(items []HealthItem, until time.Time) []HealthItem {
	out := make([]HealthItem, 0, len(items))
	for _, item := range items {
		if !item.CreatedAt.Before(until) {
			continue
		}
		if item.Conclusion != nil && !item.Conclusion.At.Before(until) {
			item.Conclusion = nil
		}
		out = append(out, item)
	}
	return out
}

func (c computation) restartedDuring(inc incident, end time.Time) bool {
	return c.lastItem(inc).EndsOnlyAtStart || slices.ContainsFunc(c.starts(), func(at time.Time) bool {
		return !at.Before(inc.Start) && !at.After(end)
	})
}

func (task Task) firstAdmission() (Admission, bool) {
	if len(task.Admissions) == 0 {
		return Admission{}, false
	}
	return slices.MinFunc(task.Admissions, func(a, b Admission) int { return a.At.Compare(b.At) }), true
}

func (c computation) outcome(inc incident, boundary time.Time) (Outcome, int, int) {
	end := inc.lastEnd(c.observedUntil)
	waiting, advanced := 0, 0
	for _, task := range c.in.Tasks {
		first, admitted := task.firstAdmission()
		if !c.inWindow(task.CreatedAt) || !task.CreatedAt.Before(end) ||
			(task.CancelledAt != nil && task.CancelledAt.Before(end)) ||
			(task.ReadyAt != nil && task.ReadyAt.Before(end)) || (admitted && first.At.Before(end)) {
			continue
		}
		waiting++
		if admitted && first.Unattended && first.At.Before(boundary) {
			advanced++
		}
	}
	if inc.End == nil {
		return OutcomeUnresolved, waiting, 0
	}
	conclusion := c.lastItem(inc).Conclusion
	switch conclusion.Cause {
	case domain.ConcludedByDecision:
		return OutcomeOperatorDecision, waiting, advanced
	case domain.ConcludedByExpiry, domain.ConcludedBySupersession:
		return OutcomeUnknown, waiting, advanced
	case domain.ConcludedByDaemon:
		switch {
		case c.restartedDuring(inc, end):
			return OutcomeRestarted, waiting, advanced
		case advanced > 0 && inc.Scope == ScopeGlobal:
			return OutcomeAutomaticRecovery, waiting, advanced
		default:
			return OutcomeClearedUnverified, waiting, advanced
		}
	}
	return OutcomeUnknown, waiting, advanced
}

func (c computation) repairs(incidents []incident) ([]RepairAction, int) {
	settings, unlinked := c.settingsRepairs(incidents)
	counted := []RepairAction{}
	for _, repair := range slices.Concat(settings, cardRepairs(incidents)) {
		for i := range incidents {
			inc := &incidents[i]
			if !slices.Contains(repair.IncidentIDs, inc.ID) {
				continue
			}
			inc.RepairRevisions = append(inc.RepairRevisions, repair.Revisions...)
			if inc.Outcome != OutcomeUnresolved {
				inc.Outcome = OutcomeOperatorRepair
			}
		}
		if c.inWindow(repair.At) {
			counted = append(counted, repair)
		}
	}
	slices.SortStableFunc(counted, func(a, b RepairAction) int { return a.At.Compare(b.At) })
	return counted, unlinked
}

func (c computation) settingsRepairs(incidents []incident) ([]RepairAction, int) {
	changes := slices.Clone(c.in.Settings)
	slices.SortFunc(changes, func(a, b SettingsChange) int { return cmp.Compare(a.Revision, b.Revision) })
	var actions []RepairAction
	for _, change := range changes {
		if change.Effect != EffectOperatorSettings || !change.At.Before(c.observedUntil) {
			continue
		}
		if n := len(actions); n > 0 && actions[n-1].At.Equal(change.At) {
			actions[n-1].Revisions = append(actions[n-1].Revisions, change.Revision)
			actions[n-1].Sections = append(actions[n-1].Sections, change.Section)
			continue
		}
		actions = append(actions, RepairAction{
			Revisions: []int{change.Revision}, Sections: []domain.InstanceSettingsSection{change.Section},
			At: change.At, IncidentIDs: []domain.ItemID{},
		})
	}
	var linked []RepairAction
	unlinked := 0
	for _, repair := range actions {
		for _, inc := range incidents {
			if inc.Scope == ScopeGlobal && !repair.At.Before(inc.Start) && !repair.At.After(inc.lastEnd(c.observedUntil)) {
				repair.IncidentIDs = append(repair.IncidentIDs, inc.ID)
			}
		}
		switch {
		case len(repair.IncidentIDs) > 0:
			linked = append(linked, repair)
		case c.inWindow(repair.At):
			unlinked++
		}
	}
	return linked, unlinked
}

func cardRepairs(incidents []incident) []RepairAction {
	var out []RepairAction
	for _, inc := range incidents {
		for _, item := range inc.items {
			if !item.reopenedByOperator() {
				continue
			}
			out = append(out, RepairAction{
				Revisions: []int{}, Sections: []domain.InstanceSettingsSection{}, ResumedItem: &item.ItemID,
				At: item.Conclusion.At, IncidentIDs: []domain.ItemID{inc.ID},
			})
		}
	}
	return out
}

func (item HealthItem) reopenedByOperator() bool {
	return item.Category == CategoryInfrastructure && item.Conclusion != nil &&
		item.Conclusion.Cause == domain.ConcludedByDecision && item.Conclusion.Action == domain.ActionResumeUnattended
}

func (c computation) interventions(repairs []RepairAction, unlinked, submissions int) Interventions {
	out := Interventions{
		RepairActions: len(repairs), Submissions: submissions, Repairs: repairs,
		NotCounted: NotCounted{UnlinkedSettingsChanges: unlinked},
	}
	if out.Repairs == nil {
		out.Repairs = []RepairAction{}
	}
	if submissions > 0 {
		rate := float64(len(repairs)) * 100 / float64(submissions)
		out.Per100Submissions = &rate
	}
	resumedCards := map[time.Time]bool{}
	for _, item := range c.in.Health {
		if item.Conclusion == nil || item.Conclusion.Cause != domain.ConcludedByDecision || !c.inWindow(item.Conclusion.At) {
			continue
		}
		switch {
		case item.reopenedByOperator():
			resumedCards[item.Conclusion.At.UTC()] = true
		case item.Conclusion.Action == domain.ActionStopUnattended, item.Conclusion.Action == domain.ActionResumeUnattended:
		default:
			out.NotCounted.HealthCardDecisions++
		}
	}
	for _, stop := range c.in.Stops {
		if !c.inWindow(stop.At) {
			continue
		}
		switch {
		case stop.On:
			out.NotCounted.OperatorStops++
		case !resumedCards[stop.At.UTC()]:
			out.NotCounted.OperatorResumes++
		}
	}
	for _, change := range c.in.Settings {
		if !c.inWindow(change.At) {
			continue
		}
		switch change.Effect {
		case EffectPauseRequested, EffectPauseEnded:
			out.NotCounted.PauseChanges++
		case EffectExecutionOff, EffectExecutionOn:
			out.NotCounted.ExecutionChanges++
		case EffectPauseReleased, EffectOperatorSettings, EffectDaemonSettings:
		}
	}
	return out
}

func recoveriesByCause(incidents []Incident) []CauseRecovery {
	type key struct {
		scope Scope
		cause string
	}
	byKey := map[key]*CauseRecovery{}
	for _, inc := range incidents {
		k := key{inc.Scope, inc.Cause}
		r := byKey[k]
		if r == nil {
			r = &CauseRecovery{Scope: inc.Scope, Cause: inc.Cause}
			byKey[k] = r
		}
		r.Incidents++
		switch inc.Outcome {
		case OutcomeAutomaticRecovery:
			r.Automatic++
			r.AutomaticSeconds += inc.InWindowSeconds
			r.AutomaticMax = max(r.AutomaticMax, inc.InWindowSeconds)
		case OutcomeOperatorRepair:
			r.OperatorRepair++
		case OutcomeOperatorDecision:
			r.OperatorDecision++
		case OutcomeUnresolved:
			r.Unresolved++
		case OutcomeRestarted, OutcomeClearedUnverified, OutcomeUnknown:
			r.Unknown++
		}
	}
	out := make([]CauseRecovery, 0, len(byKey))
	for _, r := range byKey {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b CauseRecovery) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Cause, b.Cause))
	})
	return out
}

func (c computation) advisoryFindings() []AdvisoryCount {
	byCode := map[string][]HealthItem{}
	for _, item := range c.in.Health {
		if item.Category == CategoryAdvisory && item.Host == "" {
			byCode[item.Code] = append(byCode[item.Code], item)
		}
	}
	out := make([]AdvisoryCount, 0, len(byCode))
	for code, items := range byCode {
		spans := make([]span, 0, len(items))
		for _, item := range items {
			s := c.itemSpan(item)
			if s.empty() {
				s.end = s.start.Add(time.Nanosecond)
			}
			spans = append(spans, s)
		}
		findings := len(clipTo(unionOf(spans), c.window))
		if findings > 0 {
			out = append(out, AdvisoryCount{
				Code: code, Findings: findings,
				ImpairsAdmission: slices.ContainsFunc(items, func(item HealthItem) bool { return item.ImpairsAdmission }),
			})
		}
	}
	slices.SortFunc(out, func(a, b AdvisoryCount) int { return cmp.Compare(a.Code, b.Code) })
	return out
}

func (c computation) capacity() Capacity {
	out := Capacity{AllEligibleLost: []CapacityRun{}}
	var unknown []span
	unknownRuns := map[domain.RunID]bool{}
	for _, hold := range c.in.CapacityHolds {
		end := c.observedUntil
		if hold.Until != nil {
			end = *hold.Until
		}
		clipped := clipTo([]span{{start: hold.Since, end: end}}, c.window)
		if len(clipped) == 0 {
			continue
		}
		unknown = append(unknown, clipped...)
		unknownRuns[hold.RunID] = true
		if hold.LostObservedAt != nil && c.inWindow(*hold.LostObservedAt) {
			out.AllEligibleLost = append(out.AllEligibleLost, CapacityRun{
				RunID: hold.RunID, WaitingSince: hold.Since, ObservedAt: *hold.LostObservedAt,
			})
		}
	}
	slices.SortFunc(out.AllEligibleLost, func(a, b CapacityRun) int {
		return cmp.Or(a.WaitingSince.Compare(b.WaitingSince), cmp.Compare(a.RunID, b.RunID))
	})
	out.UnknownScopeRuns = len(unknownRuns)
	out.UnknownScopeSeconds = seconds(unknown)
	return out
}

func (c computation) otherHolds(exclusions []span) []HoldWait {
	waits := map[domain.RunHoldReason][]span{}
	runs := map[domain.RunHoldReason]map[domain.RunID]bool{}
	for _, hold := range c.in.OtherHolds {
		end := c.observedUntil
		if hold.Until != nil {
			end = *hold.Until
		}
		waited := subtract(clipTo([]span{{start: hold.Since, end: end}}, c.window), exclusions)
		if len(waited) == 0 {
			continue
		}
		waits[hold.Reason] = append(waits[hold.Reason], waited...)
		if runs[hold.Reason] == nil {
			runs[hold.Reason] = map[domain.RunID]bool{}
		}
		runs[hold.Reason][hold.RunID] = true
	}
	out := make([]HoldWait, 0, len(waits))
	for reason, spans := range waits {
		out = append(out, HoldWait{
			Reason: reason, MayBeFault: mayBeFault(reason), Runs: len(runs[reason]), Seconds: seconds(spans),
		})
	}
	slices.SortFunc(out, func(a, b HoldWait) int { return cmp.Compare(a.Reason, b.Reason) })
	return out
}

func mayBeFault(reason domain.RunHoldReason) bool {
	switch reason {
	case domain.HoldOperationStopped, domain.HoldUpdateDrain, domain.HoldAttendedModeActive,
		domain.HoldIdentityParallelism, domain.HoldUsagePoolExhausted, domain.HoldQuotaWindowExhausted,
		domain.HoldMachineCapacity, domain.HoldScopeConflict, domain.HoldPrerequisitesUnmerged,
		domain.HoldBaseAdvanced, domain.HoldVerificationFindings, domain.HoldVerificationMemoryLimit:
		return false
	case domain.HoldBlockingSystemHealth, domain.HoldInputUnavailable, domain.HoldBackendNotConformant,
		domain.HoldAdmissionPolicyRefused, domain.HoldBackupProtectionUnready, domain.HoldRepositoryUntrusted,
		domain.HoldProviderAuthorityUnavailable, domain.HoldPublicationEnvironment, domain.HoldExternalConflict, domain.HoldRecipeRevoked,
		domain.HoldTrustBlocked, domain.HoldImageUpkeepPending, domain.HoldCordonedLaunchCap:
		return true
	}
	return true
}

func (c computation) coverage() Coverage {
	out := Coverage{
		HoldHistorySince: c.in.HoldHistorySince,
		UnplacedItems:    slices.Clone(c.in.UnplacedItems),
		Gaps:             slices.Clone(alwaysGaps),
	}
	if out.UnplacedItems == nil {
		out.UnplacedItems = []domain.ItemID{}
	}
	slices.Sort(out.UnplacedItems)
	if c.in.Window.End.After(c.observedUntil) {
		out.UnobservedSeconds = int64(c.in.Window.End.Sub(c.observedUntil) / time.Second)
		out.Gaps = append(out.Gaps, "window_ends_after_read")
	}
	if c.in.Window.Start.Before(c.in.HoldHistorySince) {
		out.Gaps = append(out.Gaps, "window_starts_before_hold_history")
	}
	if len(out.UnplacedItems) > 0 {
		out.Gaps = append(out.Gaps, "unplaced_items")
	}
	return out
}
