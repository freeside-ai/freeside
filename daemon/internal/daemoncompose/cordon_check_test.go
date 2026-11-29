package daemoncompose

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
)

func testCheck(workspace string, mode domain.OperatingMode) engine.CordonedCheck {
	return engine.CordonedCheck{
		Class: domain.BackendCordonedHostProcess, RunID: "check-run-0", Workspace: workspace,
		Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Argv: []string{"make", "test"}, OperatingMode: mode,
	}
}

// TestCordonCheckSeedsACopyOfTheWorkspace shows a check's worktree is the
// verifier's workspace: its files, their executable bits, and its
// directories, with a symlink to a file outside the workspace copied as a
// link whose target is never read.
func TestCordonCheckSeedsACopyOfTheWorkspace(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("outside the workspace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "scripts", "test.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: the executable bit is what's copied
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workspace, "link")); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(t.TempDir(), "worktree")
	backend := newFakeCordonLauncher()
	backend.checkFn = func(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
		return cordon.CheckResult{EndedBy: cordon.EndedByExited},
			req.Seeder.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.BaseSHA, worktree)
	}
	gate, _ := newTestCordonGate(t, backend, false)
	if _, err := gate.Check(t.Context(), testCheck(workspace, domain.ModeAttendedDev)); err != nil {
		t.Fatalf("Check: %v", err)
	}
	info, err := os.Stat(filepath.Join(worktree, "scripts", "test.sh"))
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("the copied script: %v, %v; want it executable", info, err)
	}
	link := filepath.Join(worktree, "link")
	if info, err := os.Lstat(link); err != nil || info.Mode().Type() != os.ModeSymlink {
		t.Fatalf("the copied link: %v, %v; want a symlink", info, err)
	}
	if target, err := os.Readlink(link); err != nil || target != outside {
		t.Fatalf("the copied link's target = %q, %v; want %q", target, err, outside)
	}
}

// TestCordonCheckRefusesAWorkspaceSpecialFile shows a workspace entry that
// is no file, directory, or link refuses the copy: no named pipe is opened.
func TestCordonCheckRefusesAWorkspaceSpecialFile(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(workspace, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyWorkspace(workspace, filepath.Join(t.TempDir(), "worktree")); err == nil {
		t.Fatal("copyWorkspace copied a named pipe")
	}
}

// TestCordonCheckRequiresTheProofUnattended shows a check runs under the
// class's proof when the daemon runs unattended or the verification was
// admitted unattended, and that a probe that fails refuses the check
// before the backend sees it.
func TestCordonCheckRequiresTheProofUnattended(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unattended bool
		mode       domain.OperatingMode
		proof      bool
	}{
		{"attended", false, domain.ModeAttendedDev, false},
		{"unattended now", true, domain.ModeAttendedDev, true},
		{"admitted unattended", false, domain.ModeUnattended, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := newFakeCordonLauncher()
			gate, _ := newTestCordonGate(t, backend, tc.unattended)
			// The test gate's probe fails: the class is not declared.
			_, err := gate.Check(t.Context(), testCheck(t.TempDir(), tc.mode))
			checked := backend.checked()
			if tc.proof {
				if err == nil || len(checked) != 0 {
					t.Fatalf("Check = %v with %d backend checks; want the probe's refusal and none", err, len(checked))
				}
				gate.probe = func(context.Context, domain.RunnerBackendClass) error { return nil }
				if _, err := gate.Check(t.Context(), testCheck(t.TempDir(), tc.mode)); err != nil {
					t.Fatalf("Check with a passing probe: %v", err)
				}
				checked = backend.checked()
			} else if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if len(checked) != 1 || checked[0].RequireProof != tc.proof || checked[0].MaxOutputBytes != maxCheckOutputBytes {
				t.Fatalf("backend checks = %+v; want one with RequireProof %t and the host bound", checked, tc.proof)
			}
		})
	}
}

// TestCordonCheckDetachKeepsTheRunAlive shows the gate's shutdown rule
// holds for a check: a shutdown that detaches never cancels the check's
// run, and a check asked for after detach reaches no backend.
func TestCordonCheckDetachKeepsTheRunAlive(t *testing.T) {
	t.Parallel()
	backend := newFakeCordonLauncher()
	started := make(chan struct{})
	canceled := make(chan bool, 1)
	backend.checkFn = func(ctx context.Context, _ cordon.CheckRequest) (cordon.CheckResult, error) {
		close(started)
		select {
		case <-ctx.Done():
			canceled <- true
			return cordon.CheckResult{EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
		case <-backend.detached:
			canceled <- false
			return cordon.CheckResult{}, cordon.ErrDetached
		}
	}
	gate, _ := newTestCordonGate(t, backend, false)
	ctx, cancel := context.WithCancel(context.Background())
	lifetime := cordonDriverLifetime(ctx, gate.Detach)
	done := make(chan error, 1)
	go func() {
		_, err := gate.Check(lifetime, testCheck(t.TempDir(), domain.ModeAttendedDev))
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, stage.ErrCordonDetached) {
		t.Fatalf("Check = %v, want detached", err)
	}
	if <-canceled {
		t.Fatal("a shutdown canceled the check's run")
	}
	if _, err := gate.Check(t.Context(), testCheck(t.TempDir(), domain.ModeAttendedDev)); !errors.Is(err, stage.ErrCordonDetached) {
		t.Fatalf("Check after detach = %v, want detached", err)
	}
	if got := len(backend.checked()); got != 1 {
		t.Fatalf("the backend saw %d checks, want only the one before detach", got)
	}
}

// TestCordonCheckEnds maps each of the cordon's check ends, and refuses
// one it doesn't name.
func TestCordonCheckEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from cordon.EndedBy
		to   stage.CordonEndedBy
	}{
		{cordon.EndedByExited, stage.CordonEndedByExited},
		{cordon.EndedByStalled, stage.CordonEndedByStalled},
		{cordon.EndedByCanceled, stage.CordonEndedByCanceled},
		{cordon.EndedByLost, stage.CordonEndedByLost},
	} {
		got, err := checkEnd(cordon.CheckResult{EndedBy: tc.from, ExitCode: 3, Output: []byte("out"), Truncated: true, Reason: "why"})
		if err != nil || got.EndedBy != tc.to || got.ExitCode != 3 || string(got.Output) != "out" || !got.Truncated || got.Reason != "why" {
			t.Fatalf("checkEnd(%s) = %+v, %v", tc.from, got, err)
		}
	}
	if _, err := checkEnd(cordon.CheckResult{EndedBy: "vanished"}); err == nil {
		t.Fatal("checkEnd accepted an end the cordon doesn't name")
	}
}

// TestCordonCheckRunsItsClass: the gate probes, settles, and checks under the
// check's own class, and refuses a class its host doesn't launch before it
// asks the backend, so no uncordoned check runs on the daemon's host.
func TestCordonCheckRunsItsClass(t *testing.T) {
	t.Parallel()
	classes := []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
		domain.BackendFreshVMReadOnlyVolumeHandoff, "",
	}
	for _, host := range []domain.ExecutionHostID{domain.DaemonHostID, "mini"} {
		for _, class := range classes {
			t.Run(string(host)+" "+string(class), func(t *testing.T) {
				t.Parallel()
				backend := newFakeCordonLauncher()
				backend.err = errors.New("the check didn't start")
				gate, _ := newTestCordonGate(t, backend, true)
				gate.host = host
				var probed, settled []domain.RunnerBackendClass
				gate.probe = func(_ context.Context, class domain.RunnerBackendClass) error {
					probed = append(probed, class)
					return nil
				}
				gate.settle = func(_ context.Context, class domain.RunnerBackendClass, _ error) error {
					settled = append(settled, class)
					return nil
				}
				used := false
				backend.checkFn = func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error) {
					used = gate.desktop.launching.Load() > 0
					return cordon.CheckResult{}, backend.err
				}
				check := testCheck(t.TempDir(), domain.ModeUnattended)
				check.Class = class
				if _, err := gate.Check(t.Context(), check); err == nil {
					t.Fatal("a check that didn't start has an end")
				}
				var want []domain.RunnerBackendClass
				if class == domain.BackendCordonedHostProcess || host != domain.DaemonHostID && class.Uncordoned() {
					want = append(want, class)
				}
				var checked []domain.RunnerBackendClass
				for _, req := range backend.checked() {
					checked = append(checked, req.Class)
				}
				if !slices.Equal(probed, want) || !slices.Equal(settled, want) || !slices.Equal(checked, want) {
					t.Fatalf("probed %v, settled %v, and checked %v; want %v of each", probed, settled, checked, want)
				}
				if used != (want != nil && class.NeedsDesktopControl()) {
					t.Fatalf("the host's desktop was held during the check: %v", used)
				}
			})
		}
	}
}
