package cordon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type processTestSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *processTestSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

const processTestDeadline = 30 * time.Second

func processTestWithin(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(processTestDeadline):
		t.Fatalf("%s blocked past %s", what, processTestDeadline)
	}
}

func TestStartExecWaitReturnsWhileADescendantHoldsItsOutput(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "descendant")
	p, err := startExec(processSpec{
		argv:   []string{"/bin/sh", "-c", `/bin/sleep 600 & echo $! >"$0"; echo started`, pidFile},
		stdout: &processTestSink{},
	})
	if err != nil {
		t.Fatal(err)
	}
	group := p.pid()
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
	var code int
	processTestWithin(t, "wait", func() { code, err = p.wait() })
	if err != nil || code != 0 {
		t.Fatalf("wait = %d, %v", code, err)
	}
	body, err := os.ReadFile(pidFile) //nolint:gosec // G304: the test's own file
	if err != nil {
		t.Fatal(err)
	}
	descendant, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(descendant, 0); err != nil {
		t.Fatalf("the descendant holding the output is gone before wait returned: %v", err)
	}
	if pgid, err := syscall.Getpgid(descendant); err != nil || pgid != group || pgid == syscall.Getpgrp() {
		t.Fatalf("the descendant's group = %d, %v; want the process's own group %d", pgid, err, group)
	}
	processTestWithin(t, "closeIO", func() { p.closeIO(0) })
	if err := p.signalGroup(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

func TestSignalGroupOfAGoneGroupIsNoError(t *testing.T) {
	t.Parallel()
	p, err := startExec(processSpec{argv: []string{"/usr/bin/true"}})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := p.wait(); err != nil || code != 0 {
		t.Fatalf("wait = %d, %v", code, err)
	}
	p.closeIO(0)
	processTestWithin(t, "the kernel dropping the reaped group", func() {
		for !errors.Is(syscall.Kill(-p.pid(), 0), syscall.ESRCH) {
			time.Sleep(time.Millisecond)
		}
	})
	if err := p.signalGroup(syscall.SIGTERM); err != nil {
		t.Fatalf("signalGroup of a group that is gone = %v", err)
	}
}
