package verify

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
	if !bytes.Equal(res.Output, []byte("rld\n")) || !res.Truncated {
		t.Fatalf("bounded result %+v, want the last 4 bytes and Truncated", res)
	}
}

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

type manualDeadlineContext struct {
	context.Context
	expired chan struct{}
}

func (c manualDeadlineContext) Done() <-chan struct{} {
	return c.expired
}

func (c manualDeadlineContext) Err() error {
	select {
	case <-c.expired:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestProcRoomTimeoutIsAFailedStep(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "running"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	running, err := root.OpenFile("running", os.O_RDWR, 0)
	if err := errors.Join(err, root.Close()); err != nil {
		t.Fatal(err)
	}
	ctx := manualDeadlineContext{Context: context.Background(), expired: make(chan struct{})}
	go func() {
		defer func() { _ = running.Close() }()
		defer close(ctx.expired)
		if _, err := running.Read(make([]byte, 1)); err != nil {
			t.Errorf("wait for the child to run: %v", err)
		}
	}()
	r := newProcRoom(t)
	res, err := r.Run(ctx, dir, []string{"sh", "-c", "echo > running; exec sleep 60"})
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
