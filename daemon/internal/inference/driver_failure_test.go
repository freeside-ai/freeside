package inference_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

func TestCallKeepsOnlyAListedDriverCause(t *testing.T) {
	const marker = "DRIVER-TEXT-MUST-NOT-BE-LOGGED"
	named := &inference.DriverFailure{Cause: inference.DriverCauseAnswerNotFound, Err: errors.New(marker)}
	for _, tc := range []struct {
		label string
		err   error
		want  inference.DriverFailureCause
	}{
		{label: "opaque error", err: errors.New(marker)},
		{label: "named cause", err: named, want: inference.DriverCauseAnswerNotFound},
		{label: "joined with a journal write error", err: errors.Join(named, errors.New(marker)), want: inference.DriverCauseAnswerNotFound},
		{label: "cause outside the list", err: &inference.DriverFailure{Cause: marker, Err: errors.New(marker)}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			dir := t.TempDir()
			site := inference.DiscussionSite(testBudget(1))
			store, err := advisory.Open(filepath.Join(dir, "advisory.json"), 20, 16<<10)
			if err != nil {
				t.Fatal(err)
			}
			client, err := inference.New(inference.Config{
				StatePath: filepath.Join(dir, "ledger.json"), Sites: []inference.Site{site}, Advisory: store,
				Logger: slog.New(slog.NewTextHandler(&logs, nil)),
				Roles: fake.Roles{Provider: "fake", Model: "test", Driver: fallbackDriver(func(context.Context) (inference.Response, error) {
					return inference.Response{}, tc.err
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.Call(t.Context(), site.ID, "project", "run", siteFields(site))
			if err != nil || !result.Fallback || result.Reason != inference.FallbackDriverFailed || result.DriverCause != tc.want {
				t.Fatalf("result = %+v, %v; want driver_failed with cause %q", result, err, tc.want)
			}
			line := logs.String()
			if strings.Contains(line, marker) {
				t.Fatalf("driver text logged: %s", line)
			}
			if got := strings.Contains(line, "driver_cause="); got != (tc.want != "") {
				t.Fatalf("driver_cause logged = %v, want %v: %s", got, tc.want != "", line)
			}
			if tc.want != "" && !strings.Contains(line, "driver_cause="+string(tc.want)) {
				t.Fatalf("log missing cause %q: %s", tc.want, line)
			}
		})
	}
}
