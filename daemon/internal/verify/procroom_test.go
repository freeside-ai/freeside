package verify

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func newProcRoom(t *testing.T) *ProcRoom {
	t.Helper()
	return &ProcRoom{Home: t.TempDir()}
}

func TestProcRoomExitCodes(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	pass, err := r.Run(context.Background(), t.TempDir(), []string{"true"})
	if err != nil || pass.ExitCode != 0 {
		t.Fatalf("true: result %+v, err %v", pass, err)
	}
	fail, err := r.Run(context.Background(), t.TempDir(), []string{"false"})
	if err != nil {
		t.Fatalf("false: %v", err)
	}
	if fail.ExitCode == 0 {
		t.Fatal("false reported exit 0")
	}
}

func TestProcRoomCapturesAndBoundsOutput(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	res, err := r.Run(context.Background(), t.TempDir(), []string{"echo", "hello"})
	if err != nil {
		t.Fatalf("echo: %v", err)
	}
	if !bytes.Equal(res.Output, []byte("hello\n")) || res.Truncated {
		t.Fatalf("echo result %+v, want full %q", res, "hello\n")
	}
	r.MaxOutputBytes = 4
	res, err = r.Run(context.Background(), t.TempDir(), []string{"echo", "hello world"})
	if err != nil {
		t.Fatalf("bounded echo: %v", err)
	}
	// The room keeps the end of the output, where a failing command
	// prints its diagnosis.
	if !bytes.Equal(res.Output, []byte("rld\n")) || !res.Truncated {
		t.Fatalf("bounded result %+v, want the last 4 bytes and Truncated", res)
	}
}

// TestProcRoomScrubsEnvironment is the credential-leak guarantee: a
// secret planted in the daemon's environment is invisible to the child,
// and the child's HOME is the scratch, never the real one.
func TestProcRoomScrubsEnvironment(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "planted-credential")
	t.Setenv("GITHUB_TOKEN", "planted-token")
	r := newProcRoom(t)
	res, err := r.Run(context.Background(), t.TempDir(), []string{"env"})
	if err != nil {
		t.Fatalf("env: %v", err)
	}
	out := string(res.Output)
	for _, leaked := range []string{"planted-credential", "planted-token", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN"} {
		if strings.Contains(out, leaked) {
			t.Errorf("child environment leaks %s", leaked)
		}
	}
	if !strings.Contains(out, "HOME="+r.Home) {
		t.Error("child HOME is not the scratch home")
	}
}

func TestProcRoomTimeoutIsAFailedStep(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r := newProcRoom(t)
	res, err := r.Run(ctx, t.TempDir(), []string{"sleep", "10"})
	if err != nil {
		t.Fatalf("timed-out sleep returned a room error: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatal("timed-out sleep reported exit 0")
	}
}

func TestProcRoomFailsLoud(t *testing.T) {
	t.Parallel()
	t.Run("missing binary", func(t *testing.T) {
		r := newProcRoom(t)
		if _, err := r.Run(context.Background(), t.TempDir(), []string{"freeside-no-such-binary"}); err == nil {
			t.Fatal("missing binary did not error")
		}
	})
	t.Run("unset home", func(t *testing.T) {
		r := &ProcRoom{}
		if _, err := r.Run(context.Background(), t.TempDir(), []string{"true"}); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("err = %v, want ErrInvalidOptions", err)
		}
	})
	t.Run("empty argv", func(t *testing.T) {
		r := newProcRoom(t)
		if _, err := r.Run(context.Background(), t.TempDir(), nil); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("err = %v, want ErrInvalidOptions", err)
		}
	})
	t.Run("negative cap", func(t *testing.T) {
		r := newProcRoom(t)
		r.MaxOutputBytes = -1
		if _, err := r.Run(context.Background(), t.TempDir(), []string{"true"}); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("err = %v, want ErrInvalidOptions", err)
		}
	})
}

func TestProcRoomRecordsInvocations(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	dir := t.TempDir()
	if _, err := r.Run(context.Background(), dir, []string{"true"}); err != nil {
		t.Fatalf("true: %v", err)
	}
	if _, err := r.Run(context.Background(), dir, []string{"echo", "x"}); err != nil {
		t.Fatalf("echo: %v", err)
	}
	if len(r.Invocations) != 2 {
		t.Fatalf("recorded %d invocations, want 2", len(r.Invocations))
	}
	if r.Invocations[1].Argv[0] != "echo" || r.Invocations[1].Dir != dir {
		t.Fatalf("second invocation = %+v", r.Invocations[1])
	}
}

// TestProcRoomWaitDelayUnblocksHeldPipe is the refute-pass regression:
// a command that exits while a grandchild it spawned still holds the
// output pipe must not block Run past the wait delay, and must read as
// a failed step, never a passed one.
func TestProcRoomWaitDelayUnblocksHeldPipe(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	r.WaitDelay = 200 * time.Millisecond
	start := time.Now()
	res, err := r.Run(context.Background(), t.TempDir(), []string{"sh", "-c", "sleep 5 & echo done"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Run blocked %v on a grandchild-held pipe", elapsed)
	}
	if res.ExitCode == 0 {
		t.Fatal("a step with a lingering pipe-holding descendant read as passed")
	}
}

// TestProcRoomReapsDescendants is the Codex-review regression: a
// background process the command leaves behind must not outlive the
// step on the host; the room kills the whole process group before
// reporting the step complete.
func TestProcRoomReapsDescendants(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	r.WaitDelay = 200 * time.Millisecond
	res, err := r.Run(context.Background(), t.TempDir(), []string{"sh", "-c", "sleep 30 & echo $!"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(res.Output)))
	if err != nil {
		t.Fatalf("parse descendant pid from %q: %v", res.Output, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		// Signal 0 probes existence; ESRCH means the descendant is gone.
		if killErr := syscall.Kill(pid, 0); errors.Is(killErr, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("descendant %d still alive after the step completed", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestProcRoomCancelReportsAVanishedGroupAsDone guards a verdict
// misclassification: os/exec treats only os.ErrProcessDone as a benign
// Cancel result and wraps anything else as "exec: canceling Cmd: ...",
// which Wait returns when the process exited 0. So when the step's
// context is canceled just after its process is reaped, a raw ESRCH
// from the group kill turns a step that passed into a room error.
//
// Running the command to completion and killing its group first, as
// Run does, puts the callback in exactly that state deterministically,
// without having to win a race.
func TestProcRoomCancelReportsAVanishedGroupAsDone(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(context.Background(), "true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = cancelProcessGroup(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	err := cmd.Cancel()
	if errors.Is(err, syscall.ESRCH) {
		t.Fatal("Cancel returned a raw ESRCH; os/exec turns that into " +
			"\"exec: canceling Cmd: no such process\" on a step that passed")
	}
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Cancel err = %v, want nil or os.ErrProcessDone", err)
	}
}

func TestProcRoomRunEnvRefusesUnsafeEntries(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"no equals sign":      {"NOEQUALS"},
		"lowercase key":       {"lower=x"},
		"value with NUL":      {"KEY=a\x00b"},
		"value with CR":       {"KEY=a\rb"},
		"value with LF":       {"KEY=a\nb"},
		"key given twice":     {"KEY=a", "KEY=b"},
		"replaces the PATH":   {"PATH=/tmp"},
		"replaces the HOME":   {"HOME=/tmp"},
		"replaces the LC_ALL": {"LC_ALL=en_US.UTF-8"},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newProcRoom(t)
			_, err := r.RunEnv(context.Background(), t.TempDir(), []string{"true"}, extra)
			if !errors.Is(err, ErrInvalidOptions) {
				t.Fatalf("RunEnv(%q) err = %v, want ErrInvalidOptions", extra, err)
			}
			if len(r.Invocations) != 0 {
				t.Fatalf("RunEnv(%q) ran %+v, want nothing run", extra, r.Invocations)
			}
		})
	}
}

func TestProcRoomRunEnvAppendsAfterTheFixedEnvironment(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	argv := []string{"sh", "-c", `printf %s "$LC_ALL:$FREESIDE_VERIFY_BASE_SHA"`}
	res, err := r.RunEnv(context.Background(), t.TempDir(), argv, []string{"FREESIDE_VERIFY_BASE_SHA=abc"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("RunEnv: result %+v, err %v", res, err)
	}
	if string(res.Output) != "C:abc" {
		t.Fatalf("child saw %q, want %q", res.Output, "C:abc")
	}
	want := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.Home, "LC_ALL=C", "FREESIDE_VERIFY_BASE_SHA=abc"}
	if got := r.Invocations[0].Env; !slices.Equal(got, want) {
		t.Fatalf("environment = %q, want %q", got, want)
	}
}

func TestProcRoomOutputCombinesStdoutAndStderr(t *testing.T) {
	t.Parallel()
	r := newProcRoom(t)
	res, err := r.Run(context.Background(), t.TempDir(), []string{"sh", "-c", "echo out; echo err >&2"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Run: result %+v, err %v", res, err)
	}
	if string(res.Output) != "out\nerr\n" {
		t.Fatalf("output = %q, want stdout then stderr", res.Output)
	}
}
