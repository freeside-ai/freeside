package claude_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
)

func usageFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed fixture names
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestExtractUsage(t *testing.T) {
	observedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := []exec.UsageMeasurement{
		{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementBillableCost,
			Metric: "total_cost", Unit: "usd_micros", Quantity: 12346, Sequence: 1, ObservedAt: observedAt,
		},
		{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "input_tokens", Unit: "tokens", Quantity: 100, Sequence: 1, ObservedAt: observedAt,
		},
		{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "output_tokens", Unit: "tokens", Quantity: 50, Sequence: 1, ObservedAt: observedAt,
		},
		{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "cache_creation_input_tokens", Unit: "tokens", Quantity: 10, Sequence: 1, ObservedAt: observedAt,
		},
		{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "cache_read_input_tokens", Unit: "tokens", Quantity: 20, Sequence: 1, ObservedAt: observedAt,
		},
	}
	if got := claude.ExtractUsage(usageFixture(t, "usage_complete.jsonl"), observedAt); !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractUsage() = %#v, want %#v", got, want)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret result text") {
		t.Fatal("usage measurements retained a transcript text field")
	}
}

func TestExtractUsageAbsenceIsNotAnError(t *testing.T) {
	observedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"missing telemetry", usageFixture(t, "usage_missing.jsonl")},
		{"malformed line", usageFixture(t, "usage_malformed.jsonl")},
		{"missing transcript", nil},
		{"negative telemetry", []byte(`{"type":"result","usage":{"input_tokens":-1}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := claude.ExtractUsage(tc.body, observedAt); got != nil {
				t.Fatalf("ExtractUsage() = %#v, want nil", got)
			}
		})
	}
}

func TestExtractUsageSumsPartialTranscript(t *testing.T) {
	observedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("CET", 3600))
	partial := func(metric string, quantity int64) exec.UsageMeasurement {
		return exec.UsageMeasurement{
			Source: domain.UsageSourcePartialTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: metric, Unit: "tokens", Quantity: quantity, Sequence: 1, ObservedAt: observedAt.UTC(),
		}
	}
	want := []exec.UsageMeasurement{
		partial("input_tokens", 306),
		partial("cache_creation_input_tokens", 3022),
		partial("cache_read_input_tokens", 30034),
	}
	if got := claude.ExtractUsage(usageFixture(t, "usage_partial_2_1_319.jsonl"), observedAt); !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractUsage() = %#v, want %#v", got, want)
	}
}

func TestExtractUsageCapture(t *testing.T) {
	t.Parallel()
	observedAt := time.Date(2026, 11, 4, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	sevenDayReset := time.Date(2026, 11, 6, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		fixture string
		want    *exec.ClaudeUsageCapture
	}{
		{"claude_usage_observed_turn_seeded.jsonl", &exec.ClaudeUsageCapture{
			ObservedAt: observedAt.UTC(),
			Windows:    []exec.ClaudeUsageWindow{{Window: "seven_day", UsedPercent: 57, ResetsAt: &sevenDayReset}},
			Events:     []exec.ClaudeRateLimitEvent{{Window: "seven_day", Status: "allowed", ResetsAt: &sevenDayReset}},
		}},
		{"claude_usage_error.jsonl", nil},
		{"claude_usage_loopback_fable_2_1_319.jsonl", &exec.ClaudeUsageCapture{
			ObservedAt: observedAt.UTC(),
			Windows: []exec.ClaudeUsageWindow{
				{Window: "five_hour", UsedPercent: 23, ResetsAt: new(time.Date(2026, 11, 11, 12, 26, 40, 0, time.UTC))},
				{Window: "seven_day", UsedPercent: 10, ResetsAt: new(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))},
				{Window: "seven_day_overage_included", UsedPercent: 11, ResetsAt: new(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))},
			},
			Events: []exec.ClaudeRateLimitEvent{{Window: "five_hour", Status: "allowed", ResetsAt: new(time.Unix(1794400000, 0).UTC())}},
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			got := claude.ExtractUsageCapture(usageFixture(t, tc.fixture), observedAt)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ExtractUsageCapture() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestExtractUsageCaptureNilOnDoubt(t *testing.T) {
	t.Parallel()
	seeded := string(usageFixture(t, "claude_usage_observed_turn_seeded.jsonl"))
	observedAt := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, old, new string
	}{
		{"share above 100", `"utilization":56.99999999999999`, `"utilization":140`},
		{"unparsable reset", `"resets_at":"2026-11-06T03:00:00.000Z"`, `"resets_at":"next thursday"`},
		{"no result", `{"type":"result","subtype":"success","is_error":false}`, `{"type":"assistant"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := claude.ExtractUsageCapture([]byte(strings.Replace(seeded, tc.old, tc.new, 1)), observedAt); got != nil {
				t.Fatalf("ExtractUsageCapture() = %#v, want nil", got)
			}
		})
	}
}
