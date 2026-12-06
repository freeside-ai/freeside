package procbound

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunReturnsWhileDescendantHoldsPipe(t *testing.T) {
	var out strings.Builder
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 30 & echo done")
	cmd.Stdout = &out
	start := time.Now()
	err := Run(cmd, 200*time.Millisecond)
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Fatalf("Run blocked %v on a descendant-held pipe", elapsed)
	}
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("Run err = %v, want exec.ErrWaitDelay so callers can classify the unclosed pipe", err)
	}
	if got := strings.TrimSpace(out.String()); got != "done" {
		t.Fatalf("stdout = %q, want the output written before the delay elapsed", got)
	}
}

func TestRunReapsDescendant(t *testing.T) {
	var out strings.Builder
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 30 & echo $!")
	cmd.Stdout = &out
	if err := Run(cmd, 200*time.Millisecond); !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("Run err = %v, want exec.ErrWaitDelay", err)
	}
	requireExited(t, parsePID(t, out.String()))
}

func TestRunLeavesACleanCommandAlone(t *testing.T) {
	var out strings.Builder
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "echo done")
	cmd.Stdout = &out
	if err := Run(cmd, 200*time.Millisecond); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "done" {
		t.Fatalf("stdout = %q, want %q", got, "done")
	}
}

func TestCancelReportsAVanishedGroupAsDone(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "exit 0")
	var out strings.Builder
	cmd.Stdout = &out
	if err := Run(cmd, 200*time.Millisecond); err != nil {
		t.Fatalf("Run: %v", err)
	}

	err := cmd.Cancel()
	if errors.Is(err, syscall.ESRCH) {
		t.Fatal("Cancel returned a raw ESRCH; os/exec turns that into " +
			"\"exec: canceling Cmd: no such process\" on a command that succeeded")
	}
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Cancel err = %v, want nil or os.ErrProcessDone", err)
	}
}

func TestBindCancelKillsTheDescendantHoldingThePipe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30 & echo $!")
	Bind(cmd, 30*time.Second)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(stdout)
		read <- b
	}()
	select {
	case b := <-read:
		t.Fatalf("read returned %q before cancellation; the descendant did not hold the pipe", b)
	case <-time.After(200 * time.Millisecond):
	}

	cancel()
	var buf []byte
	select {
	case buf = <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("read stayed blocked after cancellation")
	}
	_ = cmd.Wait()
	Reap(cmd)
	requireExited(t, parsePID(t, string(buf)))
}

func parsePID(t *testing.T, out string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("parse descendant pid from %q: %v", out, err)
	}
	return pid
}

func requireExited(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("descendant %d still alive after the command completed", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBindNeverSelectsAnUnboundedWait(t *testing.T) {
	for _, waitDelay := range []time.Duration{0, -time.Second} {
		cmd := exec.CommandContext(context.Background(), "true")
		Bind(cmd, waitDelay)
		if cmd.WaitDelay != DefaultWaitDelay {
			t.Errorf("Bind(%v) WaitDelay = %v, want %v", waitDelay, cmd.WaitDelay, DefaultWaitDelay)
		}
	}
}
