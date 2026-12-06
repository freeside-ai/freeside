//go:build darwin && cgo

package cordon

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func init() {
	RegisterTestVerb("disclaim", func(args []string) int {
		fmt.Fprintln(os.Stderr, execDisclaimed(args, os.Environ()))
		return 1
	})
	RegisterTestVerb("files", func([]string) int {
		out, err := exec.Command("/bin/sh", "-c", "ulimit -n").CombinedOutput()
		fmt.Printf("%s", out)
		if err != nil {
			return 1
		}
		return 0
	})
	RegisterTestVerb("responsible", func([]string) int {
		fmt.Printf("%d %d\n", os.Getpid(), responsiblePid(os.Getpid()))
		return 0
	})
}

func TestExecDisclaimed(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, args ...string) (child, pid, responsible int) {
		t.Helper()
		var out bytes.Buffer
		cmd := exec.Command(self, args...) //nolint:gosec // G204: this test binary
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %s", err, &out)
		}
		if _, err := fmt.Sscan(out.String(), &pid, &responsible); err != nil {
			t.Fatalf("%v: %s", err, &out)
		}
		return cmd.Process.Pid, pid, responsible
	}
	if child, _, responsible := run(t, "responsible"); responsible == child {
		t.Fatal("control: a plain child is already charged to itself")
	}
	if child, pid, responsible := run(t, "disclaim", self, "responsible"); pid != child || responsible != child {
		t.Errorf("started %d, became %d, charged to %d", child, pid, responsible)
	}
	if err := execDisclaimed([]string{t.TempDir() + "/none"}, nil); !errors.Is(err, syscall.ENOENT) ||
		!strings.Contains(err.Error(), "disclaimed") {
		t.Errorf("a program that isn't there: %v", err)
	}
}

func TestDisclaimedProgramsKeepTheirDescriptorLimit(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(argv ...string) string {
		cmd := exec.Command("/bin/sh", append([]string{"-c", `ulimit -n 300 && exec "$0" "$@"`}, argv...)...) //nolint:gosec // G204: this test binary
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v: %s", argv, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for name, got := range map[string]string{
		"Go":           run(self, "files"),
		"disclaimed":   run(self, "disclaim", "/bin/sh", "-c", "ulimit -n"),
		"the real one": run(self, "cordon", "disclaim", "/bin/sh", "-c", "ulimit -n"),
	} {
		if got != "300" {
			t.Errorf("%s started a program with a limit of %s, want 300", name, got)
		}
	}
}

func TestRunDisclaimed(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if got := RunDisclaimed(nil, &stderr); got != 2 || !strings.Contains(stderr.String(), "usage") {
		t.Errorf("no program = %d: %s", got, &stderr)
	}
	if got := RunDisclaimed([]string{t.TempDir() + "/none"}, &stderr); got != 126 || !strings.Contains(stderr.String(), "disclaimed") {
		t.Errorf("a program that isn't there = %d: %s", got, &stderr)
	}
}
