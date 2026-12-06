package causecount

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

var (
	periodEnd = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	period    = Window{Start: periodEnd.Add(-7 * 24 * time.Hour), End: periodEnd}
)

func at(daysBeforeEnd float64) time.Time {
	return periodEnd.Add(-time.Duration(daysBeforeEnd * float64(24*time.Hour)))
}

func timePtr(t time.Time) *time.Time { return &t }

func TestComputeCountsPeriodAndPreviousPeriod(t *testing.T) {
	t.Parallel()
	occurrences := []Occurrence{
		{Source: SourceFailureCause, Value: "quota", RunID: "run-1", At: at(6)},
		{Source: SourceFailureCause, Value: "quota", RunID: "run-1", At: at(2)},
		{Source: SourceFailureCause, Value: "quota", RunID: "run-2", At: at(4)},
		{Source: SourceFailureCause, Value: "quota", RunID: "run-0", At: at(10)},
		{Source: SourceTerminal, Value: "completed", RunID: "run-1", At: period.Start},
		{Source: SourceTerminal, Value: "completed", RunID: "run-3", At: periodEnd},
		{Source: SourceTerminal, Value: "failed", RunID: "run-0", At: period.Previous().Start},
		{Source: SourceTerminal, Value: "failed", RunID: "run-0", At: at(15)},
		{Source: SourceReviewFailure, Value: "solar_flare", RunID: "run-2", At: at(1)},
		{Source: SourceAttentionConclusion, Value: "expired", At: at(3)},
	}
	got := Compute(occurrences, period)
	want := []Count{
		{
			Source: SourceFailureCause, Cause: "quota", Known: true, Occurrences: 3, Runs: 2,
			FirstSeen: timePtr(at(6)), LastSeen: timePtr(at(2)), PreviousOccurrences: 1,
		},
		{
			Source: SourceTerminal, Cause: "completed", Known: true, Occurrences: 1, Runs: 1,
			FirstSeen: timePtr(period.Start), LastSeen: timePtr(period.Start),
		},
		{Source: SourceTerminal, Cause: "failed", Known: true, PreviousOccurrences: 1},
		{
			Source: SourceReviewFailure, Cause: "solar_flare", Known: false, Occurrences: 1, Runs: 1,
			FirstSeen: timePtr(at(1)), LastSeen: timePtr(at(1)),
		},
		{
			Source: SourceAttentionConclusion, Cause: "expired", Known: true, Occurrences: 1, Runs: 0,
			FirstSeen: timePtr(at(3)), LastSeen: timePtr(at(3)),
		},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("Compute =\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	report := Report{
		Period: period, PreviousPeriod: period.Previous(), Causes: got,
		Holds: ComputeHolds(nil, period, period.Start, periodEnd), Skipped: []Skipped{},
	}
	if err := report.Validate(); err != nil {
		t.Fatalf("computed report is invalid: %v", err)
	}
}

func goldenReport() Report {
	project := domain.ProjectID("proj-1")
	return Report{
		ProjectID: &project, Period: period, PreviousPeriod: period.Previous(),
		Causes: []Count{
			{
				Source: SourceFailureCause, Cause: "quota", Known: true, Occurrences: 3, Runs: 2,
				FirstSeen: timePtr(at(6)), LastSeen: timePtr(at(2)), PreviousOccurrences: 1,
			},
			{Source: SourceTerminal, Cause: "failed", Known: true, PreviousOccurrences: 2},
			{
				Source: SourceReviewFailure, Cause: "solar_flare", Known: false, Occurrences: 1, Runs: 1,
				FirstSeen: timePtr(at(1)), LastSeen: timePtr(at(1)),
			},
		},
		Holds: Holds{
			RecordedSince: period.Start, PeriodCoverage: CoverageFull, PreviousPeriodCoverage: CoverageNone,
			Reasons: []HoldCount{
				{Reason: "machine_capacity", Known: true, Holds: intPtr(3), Runs: intPtr(2), HeldSeconds: secPtr(days(2.5))},
				{Reason: "solar_flare", Known: false, Holds: intPtr(1), Runs: intPtr(1), HeldSeconds: secPtr(3600)},
			},
		},
		Skipped: []Skipped{{
			Table: "run_milestones", Row: "42",
			Error: `recorded_at: parse RFC3339Nano timestamp: parsing time "yesterday" as "2006-01-02T15:04:05.999999999Z07:00": cannot parse "yesterday" as "2006"`,
		}},
	}
}

func TestReportGolden(t *testing.T) {
	t.Parallel()
	report := goldenReport()
	if err := report.Validate(); err != nil {
		t.Fatalf("golden fixture is invalid: %v", err)
	}
	got, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "report", append(got, '\n'))
}
