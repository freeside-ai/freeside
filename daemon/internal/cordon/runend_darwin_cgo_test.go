//go:build darwin && cgo

package cordon

import (
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const runendNoSuchPid = 1 << 22

func runendZombie(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		k, err := unix.SysctlKinfoProc("kern.proc.pid", cmd.Process.Pid)
		if err == nil && int(k.Proc.P_pid) == cmd.Process.Pid && k.Proc.P_stat == stateZombie {
			return cmd
		}
		if time.Now().After(deadline) {
			_ = cmd.Wait()
			t.Fatalf("process %d never became a zombie: %v", cmd.Process.Pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDarwinHostListsEveryAccountsProcessButNoZombie(t *testing.T) {
	t.Parallel()
	zombie := runendZombie(t)
	defer func() { _ = zombie.Wait() }()
	host := darwinHost{}
	procs, err := host.live()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(procs, func(p hostProcess) bool { return p.pid == 1 }) {
		t.Fatal("live() leaves out launchd, which runs as another account")
	}
	if slices.ContainsFunc(procs, func(p hostProcess) bool { return p.pid == zombie.Process.Pid }) {
		t.Fatalf("live() lists the zombie %d", zombie.Process.Pid)
	}
	if _, found, err := host.lookup(zombie.Process.Pid); err != nil || found {
		t.Fatalf("lookup(zombie) = %v, %v; want not found", found, err)
	}
}

func TestDarwinHostReadsAPidWithNoProcessAsGone(t *testing.T) {
	t.Parallel()
	host := darwinHost{}
	if member, err := host.member(runendNoSuchPid, proofTarget{tag: "/nonexistent/tag", control: "/nonexistent/control"}); err != nil || member {
		t.Errorf("member = %v, %v; want no member and no error", member, err)
	}
	if same, err := host.same(hostProcess{pid: runendNoSuchPid, start: 1, settled: true}); err != nil || same {
		t.Errorf("same = %v, %v; want gone and no error", same, err)
	}
	if _, found, err := host.lookup(runendNoSuchPid); err != nil || found {
		t.Errorf("lookup = %v, %v; want not found and no error", found, err)
	}
	if err := host.kill(runendNoSuchPid); err != nil {
		t.Errorf("kill = %v, want no error", err)
	}
	if err := host.terminate(runendNoSuchPid); err != nil {
		t.Errorf("terminate = %v, want no error", err)
	}
}

func TestDarwinHostTerminatesWithSigtermAndKillsWithSigkill(t *testing.T) {
	t.Parallel()
	host := darwinHost{}
	for _, tc := range []struct {
		send func(pid int) error
		want syscall.Signal
	}{
		{host.terminate, syscall.SIGTERM},
		{host.kill, syscall.SIGKILL},
	} {
		cmd := exec.Command("/bin/sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := tc.send(cmd.Process.Pid); err != nil {
			_ = cmd.Process.Kill()
			t.Fatal(err)
		}
		_ = cmd.Wait()
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != tc.want {
			t.Errorf("the process ended %v, want by %v", cmd.ProcessState, tc.want)
		}
	}
}
