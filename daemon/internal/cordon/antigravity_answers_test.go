package cordon

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const (
	homeMarker = "synthetic-home-marker"

	agyUsageAnswer = `{
  "status": "SUCCESS",
  "num_turns": 0,
  "usage": {"input_tokens": 0, "output_tokens": 0, "cached_tokens": 0, "total_tokens": 0},
  "command": {"name": "usage", "data": {"groups": [
    {"name": "Gemini Models", "buckets": [
      {"id": "gemini-weekly", "name": "Weekly", "window": "weekly",
       "remaining_fraction": 0.8855281472206116, "reset_time": "2026-12-08T14:45:33Z"},
      {"id": "gemini-5h", "name": "5 hour", "window": "5h",
       "remaining_fraction": 0.9762495160102844, "reset_time": "2026-12-02T20:15:50Z"}
    ]},
    {"name": "Claude and GPT models", "buckets": [
      {"id": "3p-weekly", "name": "Weekly", "window": "weekly",
       "remaining_fraction": 1, "reset_time": "1970-01-01T00:00:00Z"},
      {"id": "3p-5h", "name": "5 hour", "window": "5h",
       "remaining_fraction": 1, "reset_time": "1970-01-01T00:00:00Z"}
    ]}
  ]}}
}`
)

func readUsage(status int, stdout string) (runnerio.UsageCollection, error) {
	return ReadAntigravityUsage(AntigravityAnswer{ExitCode: status, Stdout: []byte(stdout)}, runnerio.UsageCollectionRequest{
		Enrollment: domain.ClientEnrollment{ID: "google/antigravity_cli", HarnessClient: domain.HarnessClientAntigravityCLI},
		Generation: 3,
	}, time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC))
}

func TestAntigravityUsageMapsGoogleBuckets(t *testing.T) {
	t.Parallel()
	got, err := readUsage(0, agyUsageAnswer)
	if err != nil {
		t.Fatal(err)
	}
	if got.Availability != domain.AvailabilitySupported || got.Plan != nil || len(got.ModelWindows) != 0 || len(got.Windows) != 2 {
		t.Fatalf("usage = %+v, want two supported windows and no plan", got)
	}
	for _, reading := range got.Windows {
		used, length, reset := 11, 7*24*time.Hour, time.Date(2026, 12, 8, 14, 45, 33, 0, time.UTC)
		if reading.Window == "gemini_five_hour" {
			used, length, reset = 2, 5*time.Hour, time.Date(2026, 12, 2, 20, 15, 50, 0, time.UTC)
		} else if reading.Window != "gemini_weekly" {
			t.Errorf("unexpected window %q", reading.Window)
		}
		if err := reading.Validate(); err != nil {
			t.Fatalf("%s: %v", reading.Window, err)
		}
		if *reading.UsedPercent != used || *reading.Length != length || !reading.ResetsAt.Equal(reset) ||
			reading.Status != domain.WindowStatusAllowed || reading.EnrollmentID != "google/antigravity_cli" || reading.Generation != 3 {
			t.Errorf("reading = %+v, want %d%% of %s resetting %s", reading, used, length, reset)
		}
	}
	if !strings.Contains(got.Detail, "3p-5h, 3p-weekly") {
		t.Errorf("detail = %q, want the dropped buckets named", got.Detail)
	}
}

func TestAntigravityUsageReadsAnEpochResetAsUnknown(t *testing.T) {
	t.Parallel()
	got, err := readUsage(0, `{"num_turns":0,"usage":{"total_tokens":0},"command":{"data":{"groups":[{"buckets":[
		{"id":"gemini-5h","window":"5h","remaining_fraction":0,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Windows) != 1 || got.Windows[0].ResetsAt != nil || got.Windows[0].Status != domain.WindowStatusExhausted {
		t.Fatalf("windows = %+v, want one exhausted window with no reset", got.Windows)
	}
}

func TestAntigravityUsageRefusesWhatItCannotTrust(t *testing.T) {
	t.Parallel()
	changed := func(old, with string) string { return strings.ReplaceAll(agyUsageAnswer, old, with) }
	for name, tc := range map[string]struct {
		status int
		answer string
		want   error
	}{
		"a model turn":      {0, changed(`"num_turns": 0`, `"num_turns": 1`), errAntigravityUsageSpent},
		"tokens":            {0, changed(`"total_tokens": 0`, `"total_tokens": 9812`), errAntigravityUsageSpent},
		"a null count":      {0, changed(`"total_tokens": 0`, `"total_tokens": null`), errAntigravityUsageUnread},
		"input tokens":      {0, changed(`"input_tokens": 0`, `"input_tokens": 12`), errAntigravityUsageSpent},
		"no turn count":     {0, changed(`"num_turns": 0,`, ``), errAntigravityUsageUnread},
		"garbage":           {0, "garbage " + homeMarker, errAntigravityUsageUnread},
		"a fraction over 1": {0, changed(`"remaining_fraction": 0.`, `"remaining_fraction": 1.`), errAntigravityUsageUnread},
		"a malformed reset": {0, changed(`"2026-12-02T20:15:50Z"`, `"soon"`), errAntigravityUsageUnread},
		"no Google bucket":  {0, changed(`"id": "gemini-`, `"id": "gemini-x-`), errAntigravityUsageNoWindow},
		"another exit":      {2, agyUsageAnswer, errAntigravityUsageFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := readUsage(tc.status, tc.answer)
			if !errors.Is(err, tc.want) || len(got.Windows) != 0 || strings.Contains(err.Error(), homeMarker) {
				t.Fatalf("usage = %+v, %v; want %v without the CLI's text", got, err, tc.want)
			}
		})
	}
}

func TestAntigravityModelsKeepOnlyGoogleModelsWithTheEffortTheirIDsCarry(t *testing.T) {
	t.Parallel()
	list, err := os.ReadFile("testdata/agy-models-1.5.22.txt")
	if err != nil {
		t.Fatal(err)
	}
	report, err := ReadAntigravityModels(AntigravityAnswer{Stdout: list})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"gemini-4-neon-high": {"high"}, "gemini-4-neon-xhigh": {"xhigh"}, "gemini-4-neon-medium": {"medium"}, "gemini-4-neon-low": {"low"},
		"gemini-4-carbon-medium": {"medium"}, "gemini-4-carbon-high": {"high"}, "gemini-4-carbon-low": {"low"},
		"gemini-4-hydrogen-high": {"high"}, "gemini-4-hydrogen-xhigh": {"xhigh"}, "gemini-4-hydrogen-medium": {"medium"}, "gemini-4-hydrogen-low": {"low"},
		"gemini-pro-orchestrator-neon": {}, "gemini-pro-orchestrator": {}, "gemini-pro-orchestrator-argon": {},
	}
	if report.CLIBuild != AntigravityCLIVersion || len(report.Models) != len(want) {
		t.Fatalf("report = %+v, want the pinned build and %d Google models", report, len(want))
	}
	for _, model := range report.Models {
		efforts, ok := want[model.ID]
		if !ok || !slices.Equal(model.EffortLevels, efforts) || model.EffortLevels == nil || model.ResolvedModel != nil {
			t.Errorf("model = %+v, want a Google model with efforts %v", model, efforts)
		}
	}
	if _, err := report.Catalog("google/antigravity_cli", time.Now()); err != nil {
		t.Errorf("the report forms no catalog: %v", err)
	}
}

func TestAntigravityModelsRefuseBadOutputWithoutQuotingIt(t *testing.T) {
	t.Parallel()
	const neon = "gemini-4-neon-low\tGemini 4 Neon (Low)\n"
	for name, tc := range map[string]struct {
		answer AntigravityAnswer
		want   error
	}{
		"garbage":         {AntigravityAnswer{Stdout: []byte("garbage " + homeMarker)}, runnerio.ErrModelReportMalformed},
		"another exit":    {AntigravityAnswer{ExitCode: 2, Stdout: []byte(neon)}, runnerio.ErrModelReportRefused},
		"a cut list":      {AntigravityAnswer{Stdout: []byte(neon), Truncated: true}, runnerio.ErrModelReportMalformed},
		"no name":         {AntigravityAnswer{Stdout: []byte("gemini-4\t\n")}, runnerio.ErrModelReportMalformed},
		"an option":       {AntigravityAnswer{Stdout: []byte("-gemini-4\tGemini\n")}, runnerio.ErrModelReportMalformed},
		"a spaced id":     {AntigravityAnswer{Stdout: []byte("gemini 4\tGemini\n")}, runnerio.ErrModelReportMalformed},
		"a second tab":    {AntigravityAnswer{Stdout: []byte("gemini-4\tGemini\tPro\n")}, runnerio.ErrModelReportMalformed},
		"a control":       {AntigravityAnswer{Stdout: []byte("gemini-4\tGemini\r\n")}, runnerio.ErrModelReportMalformed},
		"not UTF-8":       {AntigravityAnswer{Stdout: []byte("gemini-4\tGemini \xff\n")}, runnerio.ErrModelReportMalformed},
		"a duplicate":     {AntigravityAnswer{Stdout: []byte(neon + neon)}, runnerio.ErrModelReportMalformed},
		"no Google model": {AntigravityAnswer{Stdout: []byte("claude-opus-5-5-high\tClaude\n")}, domain.ErrNoDiscoveredModels},
		"an empty list":   {AntigravityAnswer{}, domain.ErrNoDiscoveredModels},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			report, err := ReadAntigravityModels(tc.answer)
			if !errors.Is(err, tc.want) || len(report.Models) != 0 || strings.Contains(err.Error(), homeMarker) {
				t.Fatalf("models = %+v, %v; want %v without the CLI's text", report, err, tc.want)
			}
		})
	}
}

func TestSignedOutReadsOnlyTheCLIsOwnWords(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int
		output string
		want   bool
	}{
		"signed out":          {1, "Please sign in to view available models\n", true},
		"a clean exit":        {0, "Please sign in to view available models\n", false},
		"another exit":        {2, "Please sign in to view available models\n", false},
		"a model's own words": {1, `{"event":"message","text":"Please sign in"}` + "\n", false},
		"another failure":     {1, "connection reset\n", false},
	} {
		if got := saysSignedOut(tc.status, []byte(tc.output)); got != tc.want {
			t.Errorf("%s: signed out = %t, want %t", name, got, tc.want)
		}
	}
}

func converseScripted(answerSession bool) (string, time.Duration, error) {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	go func() {
		lines := bufio.NewScanner(stdinR)
		for lines.Scan() {
			if strings.Contains(lines.Text(), `"initialize"`) {
				_, _ = fmt.Fprintln(stdoutW, `{"jsonrpc":"2.0","id":1,"result":{}}`)
			} else if answerSession {
				_, _ = fmt.Fprintln(stdoutW, `{"jsonrpc":"2.0","id":2,"result":{"_meta":{"antigravity":{"tier":{"name":"Google AI Pro"}}}}}`)
			}
		}
		_ = stdoutW.Close()
	}()
	start := time.Now()
	tier, err := converseTier(stdinW, stdoutR)
	return tier, time.Since(start), err
}

func TestTierConversationEndsWithItsAnswerOrItsBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		if tier, took, err := converseScripted(true); err != nil || tier != "Google AI Pro" || took != 0 {
			t.Errorf("answered = %q, %v after %s; want the tier at once", tier, err, took)
		}
		if _, took, err := converseScripted(false); !errors.Is(err, errAntigravityTierUnread) || took != antigravityTierBudget {
			t.Errorf("unanswered = %v after %s; want it unread after %s", err, took, antigravityTierBudget)
		}
	})
}
