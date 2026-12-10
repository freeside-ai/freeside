//go:build darwin

package cordon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const daemonStandInArg = "cordon-daemon-stand-in"

func daemonStandIn(cfgPath, runID string, check bool) int {
	body, err := os.ReadFile(cfgPath) //nolint:gosec // G304: the test's own configuration file
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var cfg Config
	if err := json.Unmarshal(body, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	b, err := New(cfg, moduleSeeder{})
	switch {
	case err != nil:
	case check:
		_, err = b.Check(context.Background(), hostCheck(cfg, runID, "spawn", "release"))
	default:
		_, err = b.Launch(context.Background(), hostRequest(runID, "", "spawn", "release"))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func readPids(t *testing.T, path string) []int {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // G304: the fake agent's file in the test's worktree
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, field := range strings.Fields(string(body)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func claimedSupervisor(t *testing.T, l layout, id string) int {
	t.Helper()
	claim, err := readClaim(l, id)
	if err != nil {
		t.Fatal(err)
	}
	if claim.Supervisor == nil {
		t.Fatal("the claim names no supervisor")
	}
	return claim.Supervisor.PID
}

func awaitDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for processLive(t, pid) {
		if time.Now().After(deadline) {
			t.Fatalf("%d is still alive", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startedAgent(t *testing.T, l layout) (agent int, survivors []int) {
	t.Helper()
	pidsFile := filepath.Join(l.worktree, "pids")
	awaitFile(t, pidsFile)
	if t.Failed() {
		t.FailNow()
	}
	return readPids(t, filepath.Join(l.worktree, "agent.pid"))[0], readPids(t, pidsFile)
}

func requireDead(t *testing.T, pids []int) {
	t.Helper()
	for _, pid := range pids {
		if processLive(t, pid) {
			t.Errorf("%d is still alive", pid)
		}
	}
}

func killDaemonMidLaunch(t *testing.T, cfg Config, id string) (supervisor, agent int, survivors []int) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	body, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	daemon := exec.Command(self, daemonStandInArg, cfgPath, id) //nolint:gosec // G204: this test binary; ended by SIGKILL below
	daemon.Stdout, daemon.Stderr = &said, &said
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	l := layoutFor(cfg.RunsRoot, id)
	agent, survivors = startedAgent(t, l)
	_ = daemon.Process.Kill()
	_ = daemon.Wait()
	supervisor = claimedSupervisor(t, l, id)
	for _, pid := range []int{supervisor, agent} {
		if !processLive(t, pid) {
			t.Fatalf("%d died with the daemon; it said: %s", pid, said.String())
		}
	}
	return supervisor, agent, survivors
}

func TestHostLaunchOutlivesItsDaemon(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	const id = "restart"
	l := layoutFor(f.cfg.RunsRoot, id)
	supervisor, agent, survivors := killDaemonMidLaunch(t, f.cfg, id)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type recovered struct {
		res RecoveryResult
		err error
	}
	done := make(chan recovered, 1)
	go func() {
		res, err := f.backend(t).Recover(ctx, RecoverRequest{RunID: id, Export: exportRequest(id)})
		done <- recovered{res, err}
	}()
	writeIn(t, l.worktree, "release", "")
	got := <-done
	if got.err != nil {
		t.Fatalf("Recover: %v", got.err)
	}
	if got.res.Outcome != RecoveryExported || got.res.EndedBy != EndedByExited || got.res.ExitCode != 0 {
		t.Fatalf("Recover = %+v, want exported after a clean exit", got.res)
	}
	if !slices.ContainsFunc(got.res.Export.Manifest.Entries, func(e export.Entry) bool { return e.Path == "release" }) {
		t.Fatalf("the export lacks the run's last change: %+v", got.res.Export.Manifest.Entries)
	}
	requireDead(t, append([]int{supervisor, agent}, survivors...))
}

func TestHostLaunchThatDiedWhileTheDaemonWasDownEndsLost(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	const id = "lost"
	l := layoutFor(f.cfg.RunsRoot, id)
	first := f.backend(t)
	launched := make(chan error, 1)
	go func() {
		_, err := first.Launch(t.Context(), hostRequest(id, "", "spawn", "release"))
		launched <- err
	}()
	agent, survivors := startedAgent(t, l)
	first.Detach()
	if err := <-launched; !errors.Is(err, ErrDetached) {
		t.Fatalf("Launch after Detach = %v, want ErrDetached", err)
	}
	supervisor := claimedSupervisor(t, l, id)
	names := []string{"nohup", "doubleFork", "setsid"}
	snap := func(stage string) string {
		var parts []string
		for i, pid := range survivors {
			name := fmt.Sprintf("s%d", i)
			if i < len(names) {
				name = names[i]
			}
			p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
			if err != nil {
				parts = append(parts, fmt.Sprintf("%s(%d):err=%v", name, pid, err))
				continue
			}
			comm := unix.ByteSliceToString(p.Proc.P_comm[:])
			parts = append(parts, fmt.Sprintf("%s(%d):pid=%d,stat=%d,ppid=%d,xstat=%d,comm=%q", name, pid, p.Proc.P_pid, p.Proc.P_stat, p.Eproc.Ppid, p.Proc.P_xstat, comm))
		}
		return stage + ": " + strings.Join(parts, "; ")
	}
	trace := []string{snap("before-kill")}
	for i, pid := range []int{supervisor, agent} {
		killErr := syscall.Kill(pid, syscall.SIGKILL)
		if killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			t.Fatal(killErr)
		}
		awaitDead(t, pid)
		label := "after-supervisor-kill"
		if i == 1 {
			label = "after-agent-kill"
		}
		trace = append(trace, fmt.Sprintf("%s(killErr=%v)", snap(label), killErr))
	}
	for i, pid := range survivors {
		if !processLive(t, pid) {
			errOut, _ := os.ReadFile(l.stderr)
			supErr, _ := os.ReadFile(l.supervisorStderr)
			txOut, _ := os.ReadFile(l.transcript)
			t.Fatalf("survivor[%d] %d died with the agent, so the proof has nothing to end\n%s\nstderr=%q\nsupervisorStderr=%q\ntranscript=%q", i, pid, strings.Join(trace, "\n"), string(errOut), string(supErr), string(txOut))
		}
	}

	res, err := f.backend(t).Recover(t.Context(), RecoverRequest{RunID: id, Export: exportRequest(id)})
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if res.Outcome != RecoveryLost || res.Reason != "its supervisor ended before it recorded an end" {
		t.Fatalf("Recover = %+v, want lost", res)
	}
	requireDead(t, survivors)
	for _, path := range []string{l.exportRecord, l.export} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after a lost run: %v", path, err)
		}
	}
}
