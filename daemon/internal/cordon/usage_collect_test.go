package cordon_test

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestACordonedWritersUsageAnswerReachesTheCollector(t *testing.T) {
	t.Parallel()
	cfg := cordon.FakeConfig(t)
	b := cordon.ScriptedBackend(t, cfg, func(stdin *bufio.Reader, stdout io.Writer) int {
		if _, err := stdin.ReadString('\n'); err != nil {
			return 1
		}
		_, _ = fmt.Fprintln(stdout, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1793934000,"rateLimitType":"seven_day"}}`)
		_, _ = fmt.Fprintln(stdout, `{"type":"result","subtype":"success","is_error":false}`)
		request, err := stdin.ReadString('\n')
		if err != nil || !strings.Contains(request, `"get_usage"`) {
			return 1
		}
		_, _ = fmt.Fprintln(stdout, `{"type":"control_response","response":{"request_id":"usage-read","subtype":"success","response":{"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":56.99999999999999,"resets_at":"2026-11-06T03:00:00.000Z"}}}}}`)
		if _, err := stdin.ReadByte(); err != io.EOF {
			return 1
		}
		return 0
	})
	req := cordon.FakeRequest("run-collect")
	req.AskUsage = true
	result, err := b.Launch(t.Context(), req)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("Launch = %+v, %v; want a clean exit", result, err)
	}
	transcript, err := os.ReadFile(result.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	observedAt := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	capture := claude.ExtractUsageCapture(transcript, observedAt)
	if capture == nil {
		t.Fatalf("no usage capture in the cordoned transcript %q", transcript)
	}
	collector := credential.NewClaudeUsageCollector()
	if !collector.Record("enr-claude", 2, *capture) {
		t.Fatal("the collector refused the cordoned capture")
	}
	request := runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: "enr-claude"}, Generation: 2}
	got, err := collector.CollectUsage(t.Context(), request)
	if err != nil {
		t.Fatalf("CollectUsage: %v", err)
	}
	reset := time.Date(2026, 11, 6, 3, 0, 0, 0, time.UTC)
	if len(got.Windows) != 1 {
		t.Fatalf("windows = %+v, want the weekly reading alone", got.Windows)
	}
	weekly := got.Windows[0]
	if weekly.Window != "seven_day" || weekly.UsedPercent == nil || *weekly.UsedPercent != 57 ||
		weekly.ResetsAt == nil || !weekly.ResetsAt.Equal(reset) || !weekly.ObservedAt.Equal(observedAt) ||
		weekly.EnrollmentID != "enr-claude" || weekly.Generation != 2 {
		t.Fatalf("weekly reading = %+v, want 57%% resetting %s observed %s under generation 2", weekly, reset, observedAt)
	}
	request.Generation = 3
	if _, err := collector.CollectUsage(t.Context(), request); err == nil {
		t.Fatal("a later generation collected the earlier generation's reading")
	}
}
