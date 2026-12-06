//go:build darwin

package cordon

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunSupervisorRefusesBadArgumentsWithUsage(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runsRoot := filepath.Join(t.TempDir(), "runs")
	cases := map[string][]string{
		"no run ID":            {runsRoot},
		"a relative root":      {"runs", "run-1"},
		"a run ID with a path": {runsRoot, "../run-1"},
		"an extra argument":    {runsRoot, "run-1", "more"},
	}
	for name, args := range cases {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(t.Context(), self, append(append([]string{}, superviseVerb...), args...)...) //nolint:gosec // G204: this test binary
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != supervisorUsage {
			t.Errorf("%s: %v, want exit status %d", name, err, supervisorUsage)
		}
		if !strings.HasPrefix(stderr.String(), "usage: ") {
			t.Errorf("%s: stderr %q, want the usage", name, stderr.String())
		}
	}
	if _, err := os.Lstat(runsRoot); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused supervisor touched the runs root: %v", err)
	}
}
