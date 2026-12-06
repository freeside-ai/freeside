package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"golang.org/x/sys/unix"
)

func supervisorStderrSaying(t *testing.T, body string) layout {
	t.Helper()
	l := layoutFor(t.TempDir(), "run-said")
	if err := os.MkdirAll(filepath.Dir(l.supervisorStderr), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.supervisorStderr, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestSupervisorErrorNamesWhyNoEndWasRecorded(t *testing.T) {
	t.Parallel()
	l := supervisorStderrSaying(t, "starting\nthe proof found a survivor\n")
	const said = "the proof found a survivor"

	done := supervisorError(l, "run-said", supervisorDone)
	if !strings.Contains(done.Error(), "claimed by recovery") || errors.Is(done, ErrRunEndUnproven) {
		t.Errorf("done: %v, want recovery's claim and no unproven end", done)
	}

	failed := supervisorError(l, "run-said", supervisorFailed)
	var blocked *BlockedError
	if !strings.HasSuffix(failed.Error(), "failed: "+said) || errors.Is(failed, ErrRunEndUnproven) || errors.As(failed, &blocked) {
		t.Errorf("failed: %v, want a plain failure ending in the stderr's last line", failed)
	}

	unproven := supervisorError(l, "run-said", supervisorUnproven)
	if !errors.Is(unproven, ErrRunEndUnproven) || errors.As(unproven, &blocked) || !strings.HasSuffix(unproven.Error(), said) {
		t.Errorf("unproven: %v, want an unproven end that blocks nothing", unproven)
	}
	if got := failedStatus(unproven); got != supervisorUnproven {
		t.Errorf("failedStatus(unproven) = %d, want %d", got, supervisorUnproven)
	}

	for i, endedBy := range AllEndedBy {
		status := supervisorBlocked + i
		err := supervisorError(l, "run-said", status)
		if !errors.As(err, &blocked) || blocked.EndedBy != endedBy || !errors.Is(err, ErrRunEndUnproven) {
			t.Errorf("status %d: %v, want blocked after an end by %s", status, err, endedBy)
		}
		if got := failedStatus(err); got != status {
			t.Errorf("failedStatus(blocked by %s) = %d, want %d", endedBy, got, status)
		}
	}

	unknown := supervisorError(l, "run-said", -1)
	if !errors.As(unknown, &blocked) || blocked.EndedBy != "" || !errors.Is(unknown, ErrRunEndUnproven) {
		t.Errorf("status -1: %v, want blocked with no end named", unknown)
	}
}

func TestLastLineReadsTheEndOfALongStderr(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	long := strings.Repeat("x", maxSaid)
	cases := []struct {
		name, body, want string
	}{
		{"trailing blank lines", "first\nlast\n\n\n", "last"},
		{"a long head", "head\n" + strings.Repeat("noise\n", maxSaid) + "the end\n", "the end"},
		{"one line longer than the bound", "early\n" + long + "tail", long[len("tail"):] + "tail"},
		{"empty", "", "the supervisor said nothing"},
		{"only blank lines", "\n\n", "the supervisor said nothing"},
	}
	for _, c := range cases {
		if got := lastLine(write(c.name, c.body)); got != c.want {
			t.Errorf("%s: lastLine = %.40q (%d bytes), want %.40q (%d bytes)", c.name, got, len(got), c.want, len(c.want))
		}
	}
	if got := lastLine(filepath.Join(dir, "missing")); got != "the supervisor's stderr is unreadable" {
		t.Errorf("missing: lastLine = %q", got)
	}
}

func supervisorExecStderr(t *testing.T) (stderr *os.File, stderrPath string) {
	t.Helper()
	stderr, err := os.CreateTemp(t.TempDir(), "supervisor.stderr")
	if err != nil {
		t.Fatal(err)
	}
	return stderr, stderr.Name()
}

func TestStartSupervisorExecLeavesTheDaemonsSessionAndEnvironment(t *testing.T) {
	t.Parallel()
	stderr, stderrPath := supervisorExecStderr(t)
	secret, heldOpen, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = heldOpen.Close() }()
	if _, err := heldOpen.WriteString("the-token"); err != nil {
		t.Fatal(err)
	}
	script := `echo "dir=$(pwd)" >&2
echo "home=${HOME-unset}" >&2
echo "stdin=$(cat)" >&2
echo "secret=$(cat <&3)" >&2`
	p, err := startSupervisorExec(supervisorSpec{argv: []string{"/bin/sh", "-c", script}, stderr: stderr, secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	pid := p.(execSupervisor).cmd.Process.Pid
	pgid, pgidErr := syscall.Getpgid(pid)
	sid, sidErr := unix.Getsid(pid)
	_ = heldOpen.Close()
	if status := p.wait(); status != 0 {
		t.Fatalf("wait = %d, want 0", status)
	}
	if pgidErr != nil || sidErr != nil || pgid != pid || sid != pid {
		t.Errorf("pid %d has group %d (%v) and session %d (%v), want its own", pid, pgid, pgidErr, sid, sidErr)
	}
	if _, err := stderr.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("stderr after start: write err = %v, want closed", err)
	}
	if _, err := secret.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Errorf("secret after start: read err = %v, want closed", err)
	}
	body, err := os.ReadFile(stderrPath) //nolint:gosec // G304: the stderr file this test created
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for line := range strings.Lines(string(body)) {
		if k, v, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "="); ok {
			said[k] = v
		}
	}
	want := map[string]string{"dir": "/", "home": "unset", "stdin": "", "secret": "the-token"}
	for k, v := range want {
		if said[k] != v {
			t.Errorf("%s = %q, want %q (stderr %q)", k, said[k], v, body)
		}
	}
}

func TestSupervisorWaitIsMinusOneWhenASignalEndsIt(t *testing.T) {
	t.Parallel()
	stderr, _ := supervisorExecStderr(t)
	p, err := startSupervisorExec(supervisorSpec{argv: []string{"/bin/sh", "-c", "kill -KILL $$"}, stderr: stderr})
	if err != nil {
		t.Fatal(err)
	}
	if status := p.wait(); status != -1 {
		t.Fatalf("wait = %d, want -1", status)
	}
}

func TestSuperviseClosesTheTokenPipeHowEverItEnds(t *testing.T) {
	t.Parallel()
	secret, err := secretPipe([]byte("the-token"))
	if err != nil {
		t.Fatal(err)
	}
	s := superviseEnv{l: layoutFor(t.TempDir(), "run-no-request"), runID: "run-no-request", secret: secret}
	var said strings.Builder
	if status := s.supervise(t.Context(), &said); status != supervisorFailed {
		t.Fatalf("supervise = %d, want %d", status, supervisorFailed)
	}
	if _, err := secret.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the token's pipe after a failed supervise: read err = %v, want closed", err)
	}
	if !strings.HasPrefix(said.String(), "cordon supervise run-no-request: ") {
		t.Errorf("stderr = %q, want why it failed", said.String())
	}
}

func TestASupervisorFindingTheMarkerStartsNoProgram(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-canceled-early"
	synctest.Test(t, func(t *testing.T) {
		host := newFakeHost()
		var spec supervisorSpec
		unsupervised(t, cfg, host, id, func(s supervisorSpec) { spec = s })
		defer func() { _ = spec.stderr.Close() }()
		l := layoutFor(cfg.RunsRoot, id)
		if err := writeRecord(l.cancel, cancelMarker{Version: cancelVersion, RunID: id}); err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{host: host, script: agentWriting(0, writingAChange(t))}
		s := superviseEnv{
			l: l, runID: id, host: host, start: launcher.start, secret: spec.secret,
			self: hostProcess{pid: fakeSupervisorPID, start: fakeSupervisorPID, settled: true},
		}
		if status := s.supervise(t.Context(), spec.stderr); status != supervisorDone {
			t.Fatalf("supervise = %d, want %d", status, supervisorDone)
		}
		if len(launcher.specs) != 1 {
			t.Fatalf("the supervisor started %d processes, want only the canary", len(launcher.specs))
		}
		end, err := readRecordedEnd(l, id)
		if err != nil || end.EndedBy != EndedByCanceled || end.ExitCode != -1 {
			t.Fatalf("end = %+v, %v; want canceled with exit -1", end, err)
		}
	})
}
