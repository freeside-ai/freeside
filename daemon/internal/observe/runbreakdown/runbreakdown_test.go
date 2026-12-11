package runbreakdown

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func testMilestone(
	runID domain.RunID, kind domain.RunMilestoneKind, inv domain.InvocationID, at time.Time,
) domain.RunMilestone {
	return domain.RunMilestone{RunID: runID, Kind: kind, InvocationID: new(inv), RecordedAt: at}
}

func testAdmission(inv domain.InvocationID, kind domain.AdmissionKind, role *domain.RoleName) domain.InvocationAdmissionFacts {
	return domain.InvocationAdmissionFacts{InvocationID: inv, Kind: kind, Role: role}
}

func testHold(runID domain.RunID, reason domain.RunHoldReason, from time.Time, cleared *time.Time) domain.RunHoldSpan {
	return domain.RunHoldSpan{
		RunID: runID, Reason: reason, FirstObservedAt: from, LastObservedAt: from, ClearedAt: cleared,
	}
}

func testItem(id domain.ItemID, runID domain.RunID, created time.Time, concluded *time.Time) domain.AttentionItem {
	item := domain.AttentionItem{
		ID:        id,
		Subject:   domain.Subject{RunID: new(runID)},
		Status:    domain.StatusOpen,
		CreatedAt: new(created),
	}
	if concluded != nil {
		item.Status = domain.StatusResolved
		item.Conclusion = &domain.Conclusion{ConcludedAt: *concluded}
	}
	return item
}

func seededFixtureRuns(t0 time.Time) (time.Time, time.Time, []RunInput) {
	at := func(sec float64) time.Time {
		return t0.Add(time.Duration(sec * float64(time.Second)))
	}
	holdSince := t0.Add(-10 * time.Minute)
	asOf := at(600)

	run1ID := domain.RunID("run-complex")
	run1 := RunInput{
		ProjectID: "proj-1",
		Run: domain.WorkHoursRun{
			RunID:    run1ID,
			TaskID:   "task-1",
			Finished: false,
			Milestones: []domain.RunMilestone{
				testMilestone(run1ID, domain.MilestoneRunSubmitted, "inv-submit", at(0)),
				testMilestone(run1ID, domain.MilestoneInvocationStarted, "inv-impl", at(10.5)),
				testMilestone(run1ID, domain.MilestoneVerificationStarted, "inv-verify", at(70.5)),
				testMilestone(run1ID, domain.MilestoneExecutionExportRecorded, "inv-impl", at(80.5)),
				testMilestone(run1ID, domain.MilestoneVerificationPassed, "inv-verify", at(130.0)),
				testMilestone(run1ID, domain.MilestoneInvocationStarted, "inv-review", at(200.4)),
				testMilestone(run1ID, domain.MilestoneExecutionExportRecorded, "inv-review", at(250.9)),
				testMilestone(run1ID, domain.MilestoneInvocationStarted, "inv-unadmitted", at(260.0)),
				testMilestone(run1ID, domain.MilestoneExecutionExportRecorded, "inv-unadmitted", at(290.6)),
			},
			Holds: []domain.RunHoldSpan{
				testHold(run1ID, domain.HoldMachineCapacity, at(140), new(at(190))),
				testHold(run1ID, domain.HoldUpdateDrain, at(160), new(at(175))),
			},
		},
		Items: []domain.AttentionItem{
			testItem("item-resolved", run1ID, at(300), new(at(360))),
			testItem("item-open", run1ID, at(420), nil),
		},
		Admissions: []domain.InvocationAdmissionFacts{
			testAdmission("inv-impl", domain.AdmissionKindExecution, new(domain.RoleImplementer)),
			testAdmission("inv-review", domain.AdmissionKindReview, new(domain.RoleReviewer)),
		},
		Cost: &domain.CostSoFar{Currency: "USD", Amount: "1.25", Invocations: 2, Complete: true},
	}

	preStart := holdSince.Add(-5 * time.Minute)
	run2ID := domain.RunID("run-pre-hold-history")
	run2 := RunInput{
		ProjectID: "proj-2",
		Run: domain.WorkHoursRun{
			RunID:    run2ID,
			TaskID:   "task-2",
			Finished: true,
			Milestones: []domain.RunMilestone{
				testMilestone(run2ID, domain.MilestoneRunSubmitted, "inv-submit-2", preStart),
				testMilestone(run2ID, domain.MilestoneInvocationStarted, "inv-spec", preStart.Add(30*time.Second)),
				testMilestone(run2ID, domain.MilestoneExecutionExportRecorded, "inv-spec", preStart.Add(90*time.Second)),
				testMilestone(run2ID, domain.MilestoneWorkUnitCompleted, "inv-done", preStart.Add(150*time.Second)),
			},
		},
		Admissions: []domain.InvocationAdmissionFacts{
			testAdmission("inv-spec", domain.AdmissionKindExecution, new(domain.RoleSpecifier)),
		},
	}

	return holdSince, asOf, []RunInput{run2, run1}
}

func TestComputeReconcilesWithWorkHoursOfAndExactSplitSums(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	holdSince, asOf, inputs := seededFixtureRuns(t0)

	for _, runInput := range inputs {
		got, durations := computeRun(runInput, asOf, holdSince, true)

		var splitSum time.Duration
		for _, d := range durations.workByKey {
			splitSum += d
		}
		if splitSum != durations.agentWorking {
			t.Errorf("%s: work split duration sum = %v, want agent_working %v",
				runInput.Run.RunID, splitSum, durations.agentWorking)
		}
		var heldSum time.Duration
		for _, d := range durations.heldByReason {
			heldSum += d
		}
		if heldSum != durations.held {
			t.Errorf("%s: held split duration sum = %v, want held %v",
				runInput.Run.RunID, heldSum, durations.held)
		}

		hours, err := domain.WorkHoursOf(domain.WorkHoursInput{
			Period: domain.WorkHoursPeriod{
				From:     time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC),
				Days:     1,
				Location: time.UTC,
			},
			AsOf:             asOf,
			HoldHistorySince: holdSince,
			Runs:             []domain.WorkHoursRun{runInput.Run},
			Items:            runInput.Items,
		})
		if err != nil {
			t.Fatalf("%s: WorkHoursOf: %v", runInput.Run.RunID, err)
		}
		want := hours.Totals.WorkHoursSeconds
		if got.ElapsedSeconds != want.ElapsedSeconds ||
			got.AgentWorkingSeconds != want.AgentWorkingSeconds ||
			got.WaitingOnYouSeconds != want.WaitingOnYouSeconds ||
			got.HeldSeconds != want.HeldSeconds ||
			got.OtherSeconds != want.OtherSeconds {
			t.Errorf("%s: class seconds = (%d,%d,%d,%d,%d), WorkHoursOf = (%d,%d,%d,%d,%d)",
				runInput.Run.RunID,
				got.ElapsedSeconds, got.AgentWorkingSeconds, got.WaitingOnYouSeconds, got.HeldSeconds, got.OtherSeconds,
				want.ElapsedSeconds, want.AgentWorkingSeconds, want.WaitingOnYouSeconds, want.HeldSeconds, want.OtherSeconds)
		}
		wantHeld := make(map[domain.RunHoldReason]int64, len(want.HeldByReason))
		for _, h := range want.HeldByReason {
			wantHeld[h.Reason] = h.Seconds
		}
		gotHeld := make(map[domain.RunHoldReason]int64, len(got.HeldByReason))
		for _, h := range got.HeldByReason {
			gotHeld[h.Reason] = h.Seconds
		}
		if !reflect.DeepEqual(gotHeld, wantHeld) {
			t.Errorf("%s: held_by_reason = %+v, WorkHoursOf = %+v", runInput.Run.RunID, gotHeld, wantHeld)
		}
	}

	report := Compute(Input{
		AsOf:             asOf,
		HoldHistorySince: holdSince,
		SkippedRunCount:  2,
		IncludeSegments:  false,
		Runs:             inputs,
	})
	if !report.HoldHistorySince.Equal(holdSince) || report.SkippedRunCount != 2 {
		t.Fatalf("top-level = (%v, %d), want (%v, 2)", report.HoldHistorySince, report.SkippedRunCount, holdSince)
	}
	if len(report.Runs) != 2 || report.Runs[0].RunID != "run-complex" || report.Runs[1].RunID != "run-pre-hold-history" {
		t.Fatalf("runs order = %+v", report.Runs)
	}
	if report.Runs[0].StartedBeforeHoldHistory || !report.Runs[1].StartedBeforeHoldHistory {
		t.Fatalf("started_before_hold_history = (%t, %t), want (false, true)",
			report.Runs[0].StartedBeforeHoldHistory, report.Runs[1].StartedBeforeHoldHistory)
	}
	for _, k := range AllWorkKinds {
		if !k.valid() {
			t.Errorf("work kind %q is not valid", k)
		}
	}
	if WorkKind("").valid() {
		t.Error("the zero work kind is valid")
	}
}

func TestComputeSummaryPercentiles(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	asOf := t0.Add(time.Hour)
	makeRun := func(id domain.RunID, offset, workSec, holdSec int, holdReason domain.RunHoldReason) RunInput {
		start := t0.Add(time.Duration(offset) * time.Minute)
		inv := domain.InvocationID("inv-" + string(id))
		var holds []domain.RunHoldSpan
		if holdSec > 0 {
			holds = []domain.RunHoldSpan{
				testHold(id, holdReason, start.Add(time.Duration(workSec)*time.Second),
					new(start.Add(time.Duration(workSec+holdSec)*time.Second))),
			}
		}
		return RunInput{
			ProjectID: "proj-1",
			Run: domain.WorkHoursRun{
				RunID:    id,
				TaskID:   "task-1",
				Finished: true,
				Milestones: []domain.RunMilestone{
					testMilestone(id, domain.MilestoneRunSubmitted, inv, start),
					testMilestone(id, domain.MilestoneInvocationStarted, inv, start),
					testMilestone(id, domain.MilestoneExecutionExportRecorded, inv, start.Add(time.Duration(workSec)*time.Second)),
					testMilestone(id, domain.MilestoneWorkUnitCompleted, inv, start.Add(time.Duration(workSec+holdSec+10)*time.Second)),
				},
				Holds: holds,
			},
			Admissions: []domain.InvocationAdmissionFacts{
				testAdmission(inv, domain.AdmissionKindExecution, new(domain.RoleImplementer)),
			},
		}
	}

	report := Compute(Input{
		AsOf:             asOf,
		HoldHistorySince: t0.Add(-time.Hour),
		IncludeSegments:  false,
		Runs: []RunInput{
			makeRun("run-1", 1, 10, 0, ""),
			makeRun("run-2", 2, 20, 0, ""),
			makeRun("run-3", 3, 30, 15, domain.HoldMachineCapacity),
			makeRun("run-4", 4, 40, 25, domain.HoldMachineCapacity),
			makeRun("run-5", 5, 100, 50, domain.HoldUpdateDrain),
		},
	})
	if report.Summary == nil {
		t.Fatal("summary = nil")
	}
	wantSummary := Summary{
		RunCount: 5,
		Elapsed:  PercentileSeconds{P50Seconds: 55, P95Seconds: 160, TotalSeconds: 340},
		ByClass: []ClassSummary{
			{Class: domain.RunTimeAgentWorking, PercentileSeconds: PercentileSeconds{P50Seconds: 30, P95Seconds: 100, TotalSeconds: 200}},
			{Class: domain.RunTimeWaitingOnYou, PercentileSeconds: PercentileSeconds{P50Seconds: 0, P95Seconds: 0, TotalSeconds: 0}},
			{Class: domain.RunTimeHeld, PercentileSeconds: PercentileSeconds{P50Seconds: 15, P95Seconds: 50, TotalSeconds: 90}},
			{Class: domain.RunTimeOther, PercentileSeconds: PercentileSeconds{P50Seconds: 10, P95Seconds: 10, TotalSeconds: 50}},
		},
		HeldByReason: []HoldReasonSummary{
			{Reason: domain.HoldMachineCapacity, PercentileSeconds: PercentileSeconds{P50Seconds: 0, P95Seconds: 25, TotalSeconds: 40}},
			{Reason: domain.HoldUpdateDrain, PercentileSeconds: PercentileSeconds{P50Seconds: 0, P95Seconds: 50, TotalSeconds: 50}},
		},
		AgentWorkingByWork: []WorkSplitSummary{
			{
				Kind: WorkKindInvocation, Role: new(domain.RoleImplementer),
				PercentileSeconds: PercentileSeconds{P50Seconds: 30, P95Seconds: 100, TotalSeconds: 200},
			},
		},
	}
	if !reflect.DeepEqual(*report.Summary, wantSummary) {
		gotJSON, _ := json.MarshalIndent(report.Summary, "", "  ")
		wantJSON, _ := json.MarshalIndent(wantSummary, "", "  ")
		t.Fatalf("summary =\n%s\nwant\n%s", gotJSON, wantJSON)
	}

	makeFractionalRun := func(id domain.RunID, offset int, work time.Duration) RunInput {
		start := t0.Add(time.Duration(offset) * time.Minute)
		inv := domain.InvocationID("inv-" + string(id))
		end := start.Add(work)
		return RunInput{
			ProjectID: "proj-1",
			Run: domain.WorkHoursRun{
				RunID:    id,
				TaskID:   "task-1",
				Finished: true,
				Milestones: []domain.RunMilestone{
					testMilestone(id, domain.MilestoneRunSubmitted, inv, start),
					testMilestone(id, domain.MilestoneInvocationStarted, inv, start),
					testMilestone(id, domain.MilestoneExecutionExportRecorded, inv, end),
					testMilestone(id, domain.MilestoneWorkUnitCompleted, inv, end),
				},
			},
			Admissions: []domain.InvocationAdmissionFacts{
				testAdmission(inv, domain.AdmissionKindExecution, new(domain.RoleImplementer)),
			},
		}
	}
	fractional := Compute(Input{
		AsOf:             asOf,
		HoldHistorySince: t0.Add(-time.Hour),
		IncludeSegments:  false,
		Runs: []RunInput{
			makeFractionalRun("run-frac-1", 10, 1500*time.Millisecond),
			makeFractionalRun("run-frac-2", 11, 1500*time.Millisecond),
		},
	})
	if fractional.Summary == nil {
		t.Fatal("fractional summary = nil")
	}
	wantFractional := Summary{
		RunCount: 2,
		Elapsed:  PercentileSeconds{P50Seconds: 1, P95Seconds: 1, TotalSeconds: 2},
		ByClass: []ClassSummary{
			{Class: domain.RunTimeAgentWorking, PercentileSeconds: PercentileSeconds{P50Seconds: 1, P95Seconds: 1, TotalSeconds: 2}},
			{Class: domain.RunTimeWaitingOnYou, PercentileSeconds: PercentileSeconds{P50Seconds: 0, P95Seconds: 0, TotalSeconds: 0}},
			{Class: domain.RunTimeHeld, PercentileSeconds: PercentileSeconds{P50Seconds: 0, P95Seconds: 0, TotalSeconds: 0}},
			{Class: domain.RunTimeOther, PercentileSeconds: PercentileSeconds{P50Seconds: 0, P95Seconds: 0, TotalSeconds: 0}},
		},
		HeldByReason: []HoldReasonSummary{},
		AgentWorkingByWork: []WorkSplitSummary{
			{
				Kind: WorkKindInvocation, Role: new(domain.RoleImplementer),
				PercentileSeconds: PercentileSeconds{P50Seconds: 1, P95Seconds: 1, TotalSeconds: 2},
			},
		},
	}
	if !reflect.DeepEqual(*fractional.Summary, wantFractional) {
		gotJSON, _ := json.MarshalIndent(fractional.Summary, "", "  ")
		wantJSON, _ := json.MarshalIndent(wantFractional, "", "  ")
		t.Fatalf("fractional summary =\n%s\nwant\n%s", gotJSON, wantJSON)
	}
}

func TestReportGolden(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	holdSince, asOf, inputs := seededFixtureRuns(t0)

	single := Compute(Input{
		AsOf:             asOf,
		HoldHistorySince: holdSince,
		IncludeSegments:  true,
		Runs:             []RunInput{inputs[1]},
	})
	singleJSON, err := json.MarshalIndent(single, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "single_run", append(singleJSON, '\n'))

	multi := Compute(Input{
		AsOf:             asOf,
		HoldHistorySince: holdSince,
		SkippedRunCount:  1,
		IncludeSegments:  false,
		Runs:             inputs,
	})
	multiJSON, err := json.MarshalIndent(multi, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "multi_run", append(multiJSON, '\n'))
}
