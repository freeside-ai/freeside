package exec_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestTruncateSummaryAndFailureSummary(t *testing.T) {
	t.Parallel()
	if got := exec.TruncateFailureSummary("stage failed"); got != "stage failed" {
		t.Fatalf("under-cap = %q", got)
	}
	cause := "container ward-abc123: exit status 125: no space left on device"
	got := exec.TruncateFailureSummary("start stage: " + strings.Repeat("p", 600) + ": " + cause)
	if !strings.HasPrefix(got, "start stage: ") || !strings.HasSuffix(got, cause) || len(got) > exec.MaxSummaryBytes || !utf8.ValidString(got) {
		t.Fatalf("failure summary = %q", got)
	}
	q := "Which migration should run first? " + strings.Repeat("context ", 100)
	if head := exec.TruncateSummary(q); !strings.HasPrefix(head, "Which migration should run first? ") || !strings.HasSuffix(head, "…") || len(head) > exec.MaxSummaryBytes {
		t.Fatalf("TruncateSummary = %q", head)
	}
}
