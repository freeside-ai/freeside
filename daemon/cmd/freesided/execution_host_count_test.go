package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func runExecutionHostCount(t *testing.T, args ...string) (executionHostCountResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runExecutionHostCountCommand(t.Context(), args, &stdout, io.Discard)
	var result executionHostCountResult
	if err == nil {
		if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", stdout.String(), decodeErr)
		}
	}
	return result, err
}

// TestExecutionHostCountCommandSetsAndClears: set overrides one host's
// cordoned count and applies at the next admission, a repeat changes
// nothing, and clear returns the host to the default (#2166).
func TestExecutionHostCountCommandSetsAndClears(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	host := string(domain.DaemonHostID)
	for _, wantChanged := range []bool{true, false} {
		set, err := runExecutionHostCount(t, "set", "-db", dbPath, "-host", host, "-count", "2")
		if err != nil {
			t.Fatal(err)
		}
		if set.HostID != domain.DaemonHostID || set.Override == nil || *set.Override != 2 || set.Count != 2 ||
			set.Changed != wantChanged || set.TakesEffect != nextAdmissionTakeEffect {
			t.Fatalf("set = %+v, want override 2 with changed %t at the next admission", set, wantChanged)
		}
	}
	cleared, err := runExecutionHostCount(t, "clear", "-db", dbPath, "-host", host)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Override != nil || cleared.Count != domain.DefaultCordonedCount || !cleared.Changed {
		t.Fatalf("clear = %+v, want no override and the default count", cleared)
	}
}

// TestExecutionHostCountCommandRefusesAnUnknownHostAndACountBelowOne: an
// unknown host and a count below 1 are refused, each with its reason.
func TestExecutionHostCountCommandRefusesAnUnknownHostAndACountBelowOne(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"set", "-db", dbPath, "-host", "mac-studio", "-count", "2"}, `no execution host "mac-studio"`},
		{[]string{"clear", "-db", dbPath, "-host", "mac-studio"}, `no execution host "mac-studio"`},
		{[]string{"set", "-db", dbPath, "-host", "daemon", "-count", "0"}, "at least 1"},
		{[]string{"set", "-db", dbPath, "-host", "daemon"}, "at least 1"},
		{[]string{"clear", "-db", dbPath, "-host", "daemon", "-count", "2"}, "-count"},
		{[]string{"reset", "-db", dbPath, "-host", "daemon"}, "usage"},
	} {
		if _, err := runExecutionHostCount(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: error %v, want it to contain %q", tc.args, err, tc.want)
		}
	}
}
