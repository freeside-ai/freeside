package claude_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const claudeUsageEnrollment = domain.ClientEnrollmentID("enr-claude")

var (
	claudeUsageObservedAt = time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	fiveHourLength        = 5 * time.Hour
	sevenDayLength        = 7 * 24 * time.Hour
)

func claudeUsageFixture(t *testing.T, name string) exec.ClaudeUsageCapture {
	t.Helper()
	capture := claude.ExtractUsageCapture(usageFixture(t, name), claudeUsageObservedAt)
	if capture == nil {
		t.Fatalf("%s carries no usage capture", name)
	}
	return *capture
}

func claudeUsageRequest(generation int) runnerio.UsageCollectionRequest {
	return runnerio.UsageCollectionRequest{
		Enrollment: domain.ClientEnrollment{ID: claudeUsageEnrollment, HarnessClient: domain.HarnessClientClaudeCode},
		Generation: generation,
	}
}

func collectClaudeUsage(t *testing.T, capture exec.ClaudeUsageCapture) (runnerio.UsageCollection, error) {
	t.Helper()
	collector := credential.NewClaudeUsageCollector()
	if !collector.Record(claudeUsageEnrollment, 1, capture) {
		t.Fatal("Record() = false for a valid first capture")
	}
	return collector.CollectUsage(context.Background(), claudeUsageRequest(1))
}

var fableModelWindows = []domain.ModelWindow{
	{RouteModelID: "claude-fable-5", Window: exec.ClaudeFableWindow},
	{RouteModelID: "claude-fable-5-1", Window: exec.ClaudeFableWindow},
	{RouteModelID: "claude-fable-5-2", Window: exec.ClaudeFableWindow},
	{RouteModelID: "fable", Window: exec.ClaudeFableWindow},
}

func reading(window string, length time.Duration, used *int, resetsAt *time.Time, status domain.WindowStatus) domain.WindowReading {
	return domain.WindowReading{
		Window: window, EnrollmentID: claudeUsageEnrollment, Generation: 1, Status: status,
		UsedPercent: used, ResetsAt: resetsAt, Length: &length, ObservedAt: claudeUsageObservedAt,
	}
}

func TestClaudeUsageCollectorPinnedCLIWindows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		want    []domain.WindowReading
	}{
		{"claude_usage_loopback_turn.jsonl", []domain.WindowReading{
			reading("five_hour", fiveHourLength, new(4), new(time.Date(2026, 11, 4, 16, 28, 26, 0, time.UTC)),
				domain.WindowStatusAllowed),
			reading("seven_day", sevenDayLength, new(57), new(time.Unix(1793892506, 0).UTC()),
				domain.WindowStatusAllowed),
		}},
		{"claude_usage_observed_turn_seeded.jsonl", []domain.WindowReading{
			reading("seven_day", sevenDayLength, new(57), new(time.Date(2026, 11, 6, 3, 0, 0, 0, time.UTC)),
				domain.WindowStatusAllowed),
		}},
		{"claude_usage_loopback_fable_2_1_319.jsonl", []domain.WindowReading{
			reading("five_hour", fiveHourLength, new(23), new(time.Unix(1794400000, 0).UTC()),
				domain.WindowStatusAllowed),
			reading("seven_day", sevenDayLength, new(10), new(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)),
				domain.WindowStatusAllowed),
			reading(exec.ClaudeFableWindow, sevenDayLength, new(11), new(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)),
				domain.WindowStatusAllowed),
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			got, err := collectClaudeUsage(t, claudeUsageFixture(t, tc.fixture))
			if err != nil {
				t.Fatalf("CollectUsage() error = %v", err)
			}
			if got.Availability != domain.AvailabilitySupported || got.Plan != nil {
				t.Fatalf("CollectUsage() = %+v, want supported with no plan", got)
			}
			if !reflect.DeepEqual(got.ModelWindows, fableModelWindows) {
				t.Fatalf("model windows = %#v, want the Fable window's scope %#v", got.ModelWindows, fableModelWindows)
			}
			if !reflect.DeepEqual(got.Windows, tc.want) {
				t.Fatalf("windows = %#v, want %#v", got.Windows, tc.want)
			}
			for _, window := range got.Windows {
				if err := window.Validate(); err != nil {
					t.Fatalf("reading %s is invalid: %v", window.Window, err)
				}
			}
			if strings.Contains(got.Detail, "left out") || strings.Contains(got.Detail, "ignored") {
				t.Fatalf("detail = %q, want no unknown window or ignored event", got.Detail)
			}
		})
	}
}

func TestClaudeUsageCollectorDropsAnEventOnlyCapture(t *testing.T) {
	t.Parallel()
	collector := credential.NewClaudeUsageCollector()
	if !collector.Record(claudeUsageEnrollment, 1, claudeUsageFixture(t, "claude_usage_loopback_turn.jsonl")) {
		t.Fatal("Record(loopback) = false")
	}
	eventOnly := claudeUsageFixture(t, "claude_usage_observed_turn.jsonl")
	eventOnly.ObservedAt = claudeUsageObservedAt.Add(time.Hour)
	if len(eventOnly.Windows) != 0 || len(eventOnly.Events) == 0 {
		t.Fatalf("fixture capture = %+v, want events and no answer", eventOnly)
	}
	if collector.Record(claudeUsageEnrollment, 1, eventOnly) {
		t.Fatal("Record() kept a capture with no get_usage answer")
	}
	got, err := collector.CollectUsage(context.Background(), claudeUsageRequest(1))
	if err != nil {
		t.Fatalf("CollectUsage() error = %v", err)
	}
	if len(got.Windows) != 2 || got.Windows[1].Window != "seven_day" || got.Windows[1].UsedPercent == nil {
		t.Fatalf("windows = %+v, want the loopback answer's five_hour and seven_day", got.Windows)
	}
}
