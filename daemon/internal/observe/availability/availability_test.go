package availability

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/observe/causecount"
)

var (
	windowEnd = time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	window    = causecount.Window{Start: windowEnd.Add(-24 * time.Hour), End: windowEnd}
	base      = window.Start
)

func minute(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }

func at(n int) *time.Time { t := minute(n); return &t }

func infra(id, code string, from int, until *time.Time) HealthItem {
	item := HealthItem{ItemID: domain.ItemID(id), Code: code, Category: CategoryInfrastructure, CreatedAt: minute(from)}
	if until != nil {
		item.Conclusion = &Conclusion{Cause: domain.ConcludedByDaemon, At: *until}
	}
	return item
}

func decided(item HealthItem, action domain.Action, when int) HealthItem {
	item.Conclusion = &Conclusion{Cause: domain.ConcludedByDecision, At: minute(when), Action: action}
	return item
}

func task(id string, created int, admissions ...int) Task {
	t := Task{TaskID: domain.TaskID(id), CreatedAt: minute(created), Recorded: true}
	for _, a := range admissions {
		t.Admissions = append(t.Admissions, Admission{At: minute(a), Unattended: true})
	}
	return t
}

func input(tasks []Task, health []HealthItem) Input {
	return Input{Window: window, AsOf: windowEnd, HoldHistorySince: window.Start, Tasks: tasks, Health: health}
}

func TestOverlappingOutagesCountOnceAndPlannedTimeIsExcluded(t *testing.T) {
	t.Parallel()
	in := input(nil, []HealthItem{
		infra("a", "host_check_failed", 100, at(110)),
		infra("b", "composition_failed", 105, at(115)),
	})
	in.Stops = []Transition{{At: minute(106), On: true}, {At: minute(108), On: false}}
	report := Compute(in)
	if got := report.Downtime.UnavailableSeconds; got != 13*60 {
		t.Fatalf("unavailable = %ds, want 13 minutes", got)
	}
	if got := report.Downtime.InfrastructureSeconds; got != 15*60 {
		t.Fatalf("infrastructure before exclusions = %ds, want 15 minutes", got)
	}
	if got := report.Downtime.Excluded.OperatorStopSeconds; got != 2*60 {
		t.Fatalf("operator stop = %ds, want 2 minutes", got)
	}
	if len(report.Incidents) != 2 {
		t.Fatalf("incidents = %+v, want two causes kept apart", report.Incidents)
	}
}

func TestIncidentsAreClippedAtBothWindowEdges(t *testing.T) {
	t.Parallel()
	before := infra("before", "host_check_failed", -30, at(10))
	after := infra("after", "host_check_failed", 24*60-20, at(24*60+30))
	later := infra("later", "host_check_failed", 24*60+10, at(24*60+40))
	in := input(nil, []HealthItem{before, after, later})
	in.AsOf = windowEnd.Add(time.Hour)
	report := Compute(in)
	if got := report.Downtime.UnavailableSeconds; got != 30*60 {
		t.Fatalf("unavailable = %ds, want 10 minutes inside the start and 20 before the end", got)
	}
	if len(report.Incidents) != 2 {
		t.Fatalf("incidents = %+v, want the item created after the window left out", report.Incidents)
	}
	if inc := report.Incidents[1]; inc.Outcome != OutcomeUnresolved || inc.End != nil || len(inc.ItemIDs) != 1 {
		t.Fatalf("incident open at the window end = %+v, want unresolved as of the window", inc)
	}
	if got := report.Incidents[0].DurationSeconds; got != 40*60 {
		t.Fatalf("clipped incident duration = %ds, want its whole 40 minutes", got)
	}
}

func TestRepeatedChecksAndReplacementCardsFormOneIncident(t *testing.T) {
	t.Parallel()
	first := infra("check-1", "host_check_failed", 10, at(20))
	first.Conclusion.Cause = domain.ConcludedBySupersession
	first.Conclusion.Successor = new(domain.ItemID("card-2"))
	replacement := infra("card-2", "settings_refused", 20, at(30))
	repeat := infra("check-3", "settings_refused", 30, at(40))
	report := Compute(input(nil, []HealthItem{first, replacement, repeat}))
	if len(report.Incidents) != 1 {
		t.Fatalf("incidents = %+v, want one", report.Incidents)
	}
	inc := report.Incidents[0]
	if inc.ID != "check-1" || inc.Cause != "host_check_failed" || len(inc.ItemIDs) != 3 || inc.DurationSeconds != 30*60 {
		t.Fatalf("incident = %+v, want check-1 spanning all three items", inc)
	}
}

func TestOneRepairAffectingSeveralTasksCountsOnce(t *testing.T) {
	t.Parallel()
	tasks := []Task{task("t1", 0, 1), task("t2", 50), task("t3", 55), task("t4", 200, 201)}
	away := HealthItem{
		ItemID: "execution-host-trouble-unreachable-studio-1", Code: "execution_host_unreachable",
		Category: CategoryAdvisory, Host: "studio", CreatedAt: minute(250),
	}
	in := input(tasks, []HealthItem{infra("outage", "host_check_failed", 60, at(90)), away})
	in.Settings = []SettingsChange{
		{Revision: 6, Section: domain.InstanceSectionCordon, At: minute(80), Effect: EffectOperatorSettings},
		{Revision: 7, Section: domain.InstanceSectionHostTools, At: minute(80), Effect: EffectOperatorSettings},
		{Revision: 8, Section: domain.InstanceSectionCordon, At: minute(300), Effect: EffectOperatorSettings},
	}
	report := Compute(in)
	got := report.Interventions
	if got.RepairActions != 1 || got.Submissions != 4 || got.Per100Submissions == nil || *got.Per100Submissions != 25 {
		t.Fatalf("interventions = %+v, want 1 repair over 4 submissions = 25 per 100", got)
	}
	if got.NotCounted.UnlinkedSettingsChanges != 1 {
		t.Fatalf("unlinked settings = %d, want the change during host trouble alone", got.NotCounted.UnlinkedSettingsChanges)
	}
	if repair := got.Repairs[0]; !slices.Equal(repair.Revisions, []int{6, 7}) {
		t.Fatalf("repair = %+v, want one action for the two revisions written together", repair)
	}
	if inc := report.Incidents[0]; inc.Outcome != OutcomeOperatorRepair || !slices.Equal(inc.RepairRevisions, []int{6, 7}) {
		t.Fatalf("incident = %+v, want an operator repair by revisions 6 and 7", inc)
	}
	if inc := report.Incidents[1]; inc.Scope != ScopeHost || len(inc.RepairRevisions) != 0 {
		t.Fatalf("host incident = %+v, want no repair linked to host trouble", inc)
	}
}

func TestAnOpenIncidentCountsTheWorkItHolds(t *testing.T) {
	t.Parallel()
	report := Compute(input([]Task{task("queued", 5), task("running", 1, 2)},
		[]HealthItem{infra("outage", "daemon_durable_stop", 10, nil)}))
	if inc := report.Incidents[0]; inc.Outcome != OutcomeUnresolved || inc.WaitingTasks != 1 || inc.AdvancedAfterwards != 0 {
		t.Fatalf("incident = %+v, want one task still waiting on it", inc)
	}
}

func TestDisablingExecutionHidesNoOutageUntilAStartReadsIt(t *testing.T) {
	t.Parallel()
	in := input(nil, []HealthItem{infra("outage", "daemon_durable_stop", 10, at(40))})
	in.Settings = []SettingsChange{{Revision: 1, Section: domain.InstanceSectionExecution, At: minute(5), Effect: EffectExecutionOff}}
	if got := Compute(in).Downtime; got.UnavailableSeconds != 30*60 || got.Excluded.TotalSeconds != 0 {
		t.Fatalf("downtime = %+v, want the outage counted while the daemon still ran agents", got)
	}
	in.Health = append(in.Health, HealthItem{
		ItemID: "off", Code: "execution_not_configured", Category: CategoryDisabled, CreatedAt: minute(30),
	})
	if got := Compute(in).Downtime; got.UnavailableSeconds != 20*60 || got.Excluded.ExecutionDisabledSeconds != (24*60-30)*60 {
		t.Fatalf("downtime = %+v, want time excluded from the start that found execution off", got)
	}
}

func TestNoSubmissionsStillReportsDowntimeWithAnUndefinedRate(t *testing.T) {
	t.Parallel()
	report := Compute(input(nil, []HealthItem{infra("outage", "daemon_durable_stop", 0, at(45))}))
	if report.Downtime.UnavailableSeconds != 45*60 || report.Interventions.Per100Submissions != nil ||
		report.Interventions.Submissions != 0 {
		t.Fatalf("report = %+v / %+v, want 45 minutes down and no rate", report.Downtime, report.Interventions)
	}
}

func TestStoppingAndPausingAreNeverRepairs(t *testing.T) {
	t.Parallel()
	stopped := decided(infra("outage", "daemon_durable_stop", 10, nil), domain.ActionStopUnattended, 30)
	in := input([]Task{task("t1", 5)}, []HealthItem{stopped})
	in.Stops = []Transition{{At: minute(30), On: true}}
	in.Settings = []SettingsChange{
		{Revision: 1, Section: domain.InstanceSectionExecutionPause, At: minute(15), Effect: EffectPauseRequested},
		{Revision: 2, Section: domain.InstanceSectionExecutionPause, At: minute(17), Effect: EffectPauseReleased},
		{Revision: 3, Section: domain.InstanceSectionExecutionPause, At: minute(25), Effect: EffectPauseEnded},
	}
	report := Compute(in)
	if report.Interventions.RepairActions != 0 || report.Interventions.NotCounted.HealthCardDecisions != 0 || report.Interventions.NotCounted.OperatorStops != 1 ||
		report.Interventions.NotCounted.PauseChanges != 2 {
		t.Fatalf("interventions = %+v, want no repair, the stop counted once, and the pause and its end", report.Interventions)
	}
	if report.Incidents[0].Outcome != OutcomeOperatorDecision {
		t.Fatalf("outcome = %s, want an operator decision", report.Incidents[0].Outcome)
	}
	if report.Downtime.UnavailableSeconds != 10*60 || report.Downtime.Excluded.ExecutionPauseSeconds != 10*60 {
		t.Fatalf("downtime = %+v, want the pause excluded until it ends, past its release", report.Downtime)
	}
}

func TestAutomaticRecoveryNeedsTheWaitingWorkToAdvance(t *testing.T) {
	t.Parallel()
	advanced := Compute(input([]Task{task("queued", 5, 31)},
		[]HealthItem{infra("outage", "workspace_handoff", 10, at(30))}))
	if inc := advanced.Incidents[0]; inc.Outcome != OutcomeAutomaticRecovery || inc.WaitingTasks != 1 ||
		inc.AdvancedAfterwards != 1 {
		t.Fatalf("incident = %+v, want automatic recovery of the queued task", inc)
	}
	if r := advanced.RecoveriesByCause[0]; r.Automatic != 1 || r.AutomaticSeconds != 20*60 {
		t.Fatalf("recovery = %+v, want one automatic recovery of 20 minutes", r)
	}
	earlier := Compute(input([]Task{task("queued", 5, 31)},
		[]HealthItem{infra("outage", "workspace_handoff", -60, at(30))}))
	if r := earlier.RecoveriesByCause[0]; r.Automatic != 1 || r.AutomaticSeconds != 30*60 || r.AutomaticMax != 30*60 ||
		earlier.Incidents[0].DurationSeconds != 90*60 {
		t.Fatalf("recovery of an outage from before the window = %+v, want its 30 minutes inside", r)
	}

	silent := Compute(input([]Task{task("queued", 5)},
		[]HealthItem{infra("outage", "workspace_handoff", 10, at(30))}))
	if inc := silent.Incidents[0]; inc.Outcome != OutcomeClearedUnverified || inc.AdvancedAfterwards != 0 {
		t.Fatalf("incident = %+v, want a cleared but unverified outcome", inc)
	}

	for _, started := range []int{20, 30} {
		restart := HealthItem{
			ItemID: "start-checks", Code: "start_checks_running", Category: CategoryStartupChecks,
			CreatedAt: minute(started), Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(started + 2)},
		}
		restarted := Compute(input([]Task{task("queued", 5, 33)},
			[]HealthItem{infra("outage", "workspace_handoff", 10, at(30)), restart}))
		if inc := restarted.Incidents[0]; inc.Outcome != OutcomeRestarted {
			t.Fatalf("incident with a start at minute %d = %+v, want a restart, not an automatic recovery", started, inc)
		}
	}

	startOnly := infra("outage", "host_check_failed", 10, at(30))
	startOnly.EndsOnlyAtStart = true
	if inc := Compute(input([]Task{task("queued", 5, 31)}, []HealthItem{startOnly})).Incidents[0]; inc.Outcome != OutcomeRestarted {
		t.Fatalf("incident only a start can end = %+v, want a restart without any start-check item", inc)
	}
}

func TestACardRaisedAgainByEachStartIsOneIncident(t *testing.T) {
	t.Parallel()
	starting := func(id string, from, until int) HealthItem {
		return HealthItem{
			ItemID: domain.ItemID(id), Code: "start_checks_running", Category: CategoryStartupChecks,
			CreatedAt: minute(from), Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(until)},
		}
	}
	report := Compute(input(nil, []HealthItem{
		infra("card-1", "host_check_failed", 10, at(20)), starting("start-2", 20, 23),
		infra("card-2", "host_check_failed", 22, at(40)), starting("start-3", 40, 43),
		infra("later", "host_check_failed", 50, at(60)),
	}))
	if len(report.Incidents) != 2 {
		t.Fatalf("incidents = %+v, want the re-raised card joined and the later fault apart", report.Incidents)
	}
	if inc := report.Incidents[0]; len(inc.ItemIDs) != 2 || inc.DurationSeconds != 30*60 || inc.Outcome != OutcomeRestarted {
		t.Fatalf("incident = %+v, want both cards over 30 minutes, ended by a restart", inc)
	}
}

func TestResumingADurableStopIsOneRepair(t *testing.T) {
	t.Parallel()
	in := input([]Task{task("t1", 5, 31), task("t2", 6)}, []HealthItem{
		decided(infra("outage", "daemon_durable_stop", 10, nil), domain.ActionResumeUnattended, 30),
	})
	in.Stops = []Transition{{At: minute(30), On: false}, {At: minute(50), On: true}, {At: minute(60), On: false}}
	report := Compute(in)
	got := report.Interventions
	if got.RepairActions != 1 || got.Per100Submissions == nil || *got.Per100Submissions != 50 ||
		got.Repairs[0].ResumedItem == nil || *got.Repairs[0].ResumedItem != "outage" {
		t.Fatalf("interventions = %+v, want the resume as one repair over two submissions", got)
	}
	if got.NotCounted.HealthCardDecisions != 0 || got.NotCounted.OperatorResumes != 1 {
		t.Fatalf("not counted = %+v, want only the resume that ended the planned stop", got.NotCounted)
	}
	if inc := report.Incidents[0]; inc.Outcome != OutcomeOperatorRepair {
		t.Fatalf("incident = %+v, want an operator repair", inc)
	}
}

func TestARepairBeforeTheWindowDeniesRecoveryWithoutCounting(t *testing.T) {
	t.Parallel()
	in := input([]Task{task("queued", 1, 6)}, []HealthItem{infra("outage", "host_check_failed", -60, at(5))})
	in.Settings = []SettingsChange{{Revision: 1, Section: domain.InstanceSectionHostTools, At: minute(-1), Effect: EffectOperatorSettings}}
	report := Compute(in)
	if inc := report.Incidents[0]; inc.Outcome != OutcomeOperatorRepair || !slices.Equal(inc.RepairRevisions, []int{1}) {
		t.Fatalf("incident = %+v, want the earlier repair linked", inc)
	}
	if got := report.Interventions; got.RepairActions != 0 || got.NotCounted.UnlinkedSettingsChanges != 0 {
		t.Fatalf("interventions = %+v, want nothing counted before the window", got)
	}
}

func TestWorkThatWasNotHeldProvesNoRecovery(t *testing.T) {
	t.Parallel()
	through := Compute(input([]Task{task("running", 1, 2, 15, 31)},
		[]HealthItem{infra("outage", "workspace_handoff", 10, at(30))}))
	if inc := through.Incidents[0]; inc.Outcome != OutcomeClearedUnverified || inc.WaitingTasks != 0 {
		t.Fatalf("incident = %+v, want no credit for a task admitted during it", inc)
	}
	earlier := Compute(input([]Task{task("running", 1, 2, 31)},
		[]HealthItem{infra("outage", "workspace_handoff", 10, at(30))}))
	if inc := earlier.Incidents[0]; inc.Outcome != OutcomeClearedUnverified || inc.WaitingTasks != 0 {
		t.Fatalf("incident = %+v, want no credit for a task already running before it", inc)
	}
	attended := task("attended", 1)
	attended.Admissions = []Admission{{At: minute(31)}, {At: minute(32), Unattended: true}}
	byHand := Compute(input([]Task{attended}, []HealthItem{infra("outage", "workspace_handoff", 10, at(30))}))
	if inc := byHand.Incidents[0]; inc.Outcome != OutcomeClearedUnverified || inc.WaitingTasks != 1 {
		t.Fatalf("incident = %+v, want no credit for a task first admitted as attended", inc)
	}
	done := task("finished", 1, 2, 50)
	done.ReadyAt = at(20)
	finished := Compute(input([]Task{done}, []HealthItem{infra("outage", "workspace_handoff", 10, at(30))}))
	if inc := finished.Incidents[0]; inc.Outcome != OutcomeClearedUnverified || inc.WaitingTasks != 0 {
		t.Fatalf("incident = %+v, want no credit for a task that became ready during it", inc)
	}
	host := Compute(input([]Task{task("queued", 1, 31)}, []HealthItem{{
		ItemID: "execution-host-trouble-unreachable-studio", Code: "execution_host_unreachable",
		Category: CategoryAdvisory, Host: "studio", CreatedAt: minute(10),
		Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(30)},
	}}))
	if inc := host.Incidents[0]; inc.Outcome != OutcomeClearedUnverified {
		t.Fatalf("host incident = %+v, want no credit for work not tied to that host", inc)
	}
}

func TestAStartThatNeverFinishedIsNotUninterrupted(t *testing.T) {
	t.Parallel()
	start := func(id string, from, until int) HealthItem {
		return HealthItem{
			ItemID: domain.ItemID(id), Code: "start_checks_running", Category: CategoryStartupChecks,
			CreatedAt: minute(from), Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(until)},
		}
	}
	if !Compute(input(nil, []HealthItem{start("a", 10, 12)})).UninterruptedSoFar {
		t.Error("a start whose checks finished reads as an interruption")
	}
	backup := infra("backup", "backup_overdue", 5, at(620))
	disabled := HealthItem{
		ItemID: "execution-off", Code: "execution_not_configured", Category: CategoryDisabled,
		EndsOnlyAtStart: true, CreatedAt: minute(610),
	}
	for name, tc := range map[string]struct {
		health                                []HealthItem
		unavailable, startUp, unfinishedStart int64
	}{
		"replaced by the next start's checks": {
			[]HealthItem{start("a", 10, 610), start("b", 610, 612)}, 0, 2 * 60, 600 * 60,
		},
		"replaced by a start with execution off": {
			[]HealthItem{start("a", 10, 611), disabled}, 0, 0, 600 * 60,
		},
		"during another outage": {
			[]HealthItem{backup, start("a", 10, 610), start("b", 610, 612)}, 613 * 60, 2 * 60, 600 * 60,
		},
	} {
		in := input(nil, tc.health)
		in.Window.End, in.AsOf = minute(700), minute(700)
		got := Compute(in)
		if got.UninterruptedSoFar || got.Downtime.UnavailableSeconds != tc.unavailable ||
			got.Downtime.Excluded.StartupCheckSeconds != tc.startUp || got.Downtime.UnfinishedStart != tc.unfinishedStart {
			t.Errorf("%s: uninterrupted %t, downtime %+v, want the dead start reported apart", name, got.UninterruptedSoFar, got.Downtime)
		}
	}
}

func TestProgressAfterAnOperatorActsOrInsideAnotherOutageProvesNoRecovery(t *testing.T) {
	t.Parallel()
	outage := infra("outage", "workspace_handoff", 10, at(30))
	waiting := []Task{task("queued", 5, 41)}
	outcome := func(in Input) Outcome { return Compute(in).Incidents[0].Outcome }

	stopped := input(waiting, []HealthItem{outage})
	stopped.Stops = []Transition{{At: minute(12), On: true}, {At: minute(40), On: false}}
	drained := input(waiting, []HealthItem{outage})
	drained.Drains = []Transition{{At: minute(12), On: true}, {At: minute(40), On: false}}
	paused := input(waiting, []HealthItem{outage})
	paused.Settings = []SettingsChange{
		{Revision: 1, Section: domain.InstanceSectionExecutionPause, At: minute(12), Effect: EffectPauseRequested},
		{Revision: 2, Section: domain.InstanceSectionExecutionPause, At: minute(20), Effect: EffectPauseEnded},
	}
	overlapped := input(waiting, []HealthItem{outage, infra("other", "composition_failed", 20, at(40))})
	configured := input(waiting, []HealthItem{outage})
	configured.OperatorActions = []time.Time{minute(20)}
	settings := input(waiting, []HealthItem{outage})
	settings.Settings = []SettingsChange{
		{Revision: 1, Section: domain.InstanceSectionHostTools, At: minute(35), Effect: EffectOperatorSettings},
	}
	startedLater := input(waiting, []HealthItem{outage, {
		ItemID: "start-checks", Code: "start_checks_running", Category: CategoryStartupChecks,
		CreatedAt: minute(35), Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(36)},
	}})
	for name, in := range map[string]Input{
		"project, trust, or credential change during the outage": configured,
		"settings change after the outage":                       settings, "start after the outage": startedLater,
		"update drain lifted after the outage": drained,
		"stop resumed after the outage":        stopped, "pause ended during the outage": paused,
		"another outage still open": overlapped,
	} {
		if got := outcome(in); got != OutcomeClearedUnverified {
			t.Errorf("%s: outcome = %s, want cleared but unverified", name, got)
		}
	}

	resumedLater := input(waiting, []HealthItem{outage})
	resumedLater.Stops = []Transition{{At: minute(50), On: true}, {At: minute(60), On: false}}
	resumedLater.OperatorActions = []time.Time{minute(5), minute(45)}
	if got := outcome(resumedLater); got != OutcomeAutomaticRecovery {
		t.Errorf("operator acted only before the outage and after the work advanced: outcome = %s, want automatic recovery", got)
	}
}

func TestHostLossStaysApartFromGlobalAndAllEligibleLoss(t *testing.T) {
	t.Parallel()
	host := HealthItem{
		ItemID: "execution-host-trouble-unreachable-studio", Code: "execution_host_unreachable",
		Category: CategoryAdvisory, Host: "studio", CreatedAt: minute(10),
		Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(40)},
	}
	advisory := HealthItem{ItemID: "note", Code: "image_upkeep_host_fault", Category: CategoryAdvisory, CreatedAt: minute(5)}
	in := input(nil, []HealthItem{host, advisory})
	in.CapacityHolds = []CapacityHold{
		{RunID: "lost", Since: minute(20), LostObservedAt: at(50)},
		{RunID: "closed", Since: minute(10), Until: at(25)},
		{RunID: "lost-later", Since: minute(30), LostObservedAt: at(24*60 + 5)},
	}
	paused := in
	paused.Settings = []SettingsChange{
		{Revision: 1, Section: domain.InstanceSectionExecutionPause, At: minute(5), Effect: EffectPauseRequested},
		{Revision: 2, Section: domain.InstanceSectionExecutionPause, At: minute(25), Effect: EffectPauseEnded},
	}
	if got := Compute(paused); got.Incidents[0].InWindowSeconds != 15*60 || got.Downtime.Hosts[0].Seconds != 30*60 {
		t.Fatalf("host trouble during a pause = %+v / %+v, want 15 minutes after it and 30 in all", got.Incidents[0], got.Downtime.Hosts)
	}
	report := Compute(in)
	if report.Downtime.UnavailableSeconds != 0 {
		t.Fatalf("global unavailable = %ds, want host trouble kept out", report.Downtime.UnavailableSeconds)
	}
	if hosts := report.Downtime.Hosts; len(hosts) != 1 || hosts[0].Host != "studio" || hosts[0].Seconds != 30*60 {
		t.Fatalf("hosts = %+v, want studio down 30 minutes", hosts)
	}
	if inc := report.Incidents[0]; inc.Scope != ScopeHost || inc.Host == nil || *inc.Host != "studio" {
		t.Fatalf("incident = %+v, want a host-scoped incident", inc)
	}
	if c := report.Capacity; len(c.AllEligibleLost) != 1 || c.AllEligibleLost[0].RunID != "lost" ||
		!c.AllEligibleLost[0].ObservedAt.Equal(minute(50)) || c.UnknownScopeRuns != 3 ||
		c.UnknownScopeSeconds != (24*60-10)*60 {
		t.Fatalf("capacity = %+v, want one loss observed in the window and every wait of unknown scope", c)
	}
	if got := report.AdvisoryFindings; len(got) != 1 || got[0].Findings != 1 {
		t.Fatalf("advisory = %+v, want the non-host finding counted once", got)
	}
}

func TestStalledAndUnrecordedSubmissionsAreCounted(t *testing.T) {
	t.Parallel()
	ready := task("ready", 1, 2)
	ready.ReadyAt = at(3)
	unrecorded := task("unrecorded", 4)
	unrecorded.Recorded = false
	report := Compute(input([]Task{ready, task("stalled", 2), task("working", 3, 6), unrecorded, task("old", -5)}, nil))
	s := report.Submissions
	if s.Total != 4 || s.Ready != 1 || s.Started != 1 || s.Unstarted != 2 || s.Unrecorded != 1 || s.Recorded != 3 {
		t.Fatalf("submissions = %+v", s)
	}
	if !report.UninterruptedSoFar {
		t.Fatalf("report without incidents = %+v, want uninterrupted as recorded", report)
	}
}

func TestRefusedWorkIsNotUninterrupted(t *testing.T) {
	t.Parallel()
	held := func(reason domain.RunHoldReason) Input {
		in := input([]Task{task("queued", 5)}, nil)
		in.OtherHolds = []Hold{{RunID: "r1", Reason: reason, Since: minute(10), Until: at(40)}}
		return in
	}
	refused := Compute(held(domain.HoldBlockingSystemHealth))
	if h := refused.OtherHolds; refused.UninterruptedSoFar || len(h) != 1 || !h[0].MayBeFault || h[0].Runs != 1 ||
		h[0].Seconds != 30*60 {
		t.Fatalf("held by a project that isn't ready = %+v / %t, want 30 minutes that deny uninterrupted", h, refused.UninterruptedSoFar)
	}
	paused := held(domain.HoldBlockingSystemHealth)
	paused.Settings = []SettingsChange{
		{Revision: 1, Section: domain.InstanceSectionExecutionPause, At: minute(5), Effect: EffectPauseRequested},
		{Revision: 2, Section: domain.InstanceSectionExecutionPause, At: minute(45), Effect: EffectPauseEnded},
	}
	if got := Compute(paused); !got.UninterruptedSoFar || len(got.OtherHolds) != 0 {
		t.Errorf("held only by a pause = %+v / %t, want planned time left out", got.OtherHolds, got.UninterruptedSoFar)
	}
	if got := Compute(held(domain.HoldExternalConflict)); got.UninterruptedSoFar || !got.OtherHolds[0].MayBeFault {
		t.Errorf("held by a refused publication = %+v / %t, want it to deny uninterrupted", got.OtherHolds, got.UninterruptedSoFar)
	}
	if got := Compute(held(domain.HoldUsagePoolExhausted)); !got.UninterruptedSoFar || len(got.OtherHolds) != 1 {
		t.Errorf("held by a usage limit = %+v / %t, want it shown and no fault", got.OtherHolds, got.UninterruptedSoFar)
	}
	notReady := input(nil, []HealthItem{{
		ItemID: "project", Code: "project_not_ready", Category: CategoryAdvisory, ImpairsAdmission: true, CreatedAt: minute(10),
	}})
	if Compute(notReady).UninterruptedSoFar {
		t.Error("a project that isn't ready reads as uninterrupted")
	}
	stopped := input(nil, nil)
	stopped.Stops = []Transition{{At: minute(-5), On: true}}
	if Compute(stopped).UninterruptedSoFar {
		t.Error("a window stopped from end to end reads as uninterrupted")
	}
}

func TestReportGolden(t *testing.T) {
	t.Parallel()
	ready := task("t-ready", 20, 21)
	ready.ReadyAt = at(200)
	host := HealthItem{
		ItemID: "execution-host-trouble-unreachable-studio", Code: "execution_host_unreachable",
		Category: CategoryAdvisory, Host: "studio", CreatedAt: minute(300),
		Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(330)},
	}
	pause := HealthItem{
		ItemID: "paused", Code: "execution_paused", Category: CategoryIntentional, CreatedAt: minute(400),
		Conclusion: &Conclusion{Cause: domain.ConcludedByDaemon, At: minute(420)},
	}
	in := input(
		[]Task{ready, task("t-stalled", 30), task("t-after", 130, 131)},
		[]HealthItem{
			infra("outage", "host_check_failed", 60, at(120)),
			decided(infra("stopped", "daemon_durable_stop", 500, nil), domain.ActionResumeUnattended, 520),
			infra("open", "daemon_durable_stop", 24*60-30, nil),
			host, pause,
		},
	)
	in.UnplacedItems = []domain.ItemID{"bad-row"}
	in.OtherHolds = []Hold{{RunID: "r1", Reason: domain.HoldBackendNotConformant, Since: minute(800), Until: at(815)}}
	in.Drains = []Transition{{At: minute(700), On: true}, {At: minute(710), On: false}}
	in.Settings = []SettingsChange{{Revision: 3, Section: domain.InstanceSectionHostTools, At: minute(90), Effect: EffectOperatorSettings}}
	got, err := json.MarshalIndent(Compute(in), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "report", append(got, '\n'))
}
