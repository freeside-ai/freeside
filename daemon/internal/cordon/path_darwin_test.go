//go:build darwin && cgo

package cordon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func onTheManagerPath(t *testing.T, cfg *Config) string {
	t.Helper()
	cfg.Path = LaunchPath(filepath.Dir(cfg.AgentCLI), cfg.Home)
	marker := filepath.Join(cfg.Home, ".local", "decoys-ran")
	script := fmt.Appendf(nil, "#!/bin/sh\nprintf '%%s\\n' \"$0\" >> '%s'\nexit 97\n", marker)
	names := []string{"git", "sandbox-exec", "cat", "sleep", "launchctl", "xcrun", filepath.Base(cfg.AgentCLI)}
	planted := 0
	for _, dir := range cfg.Path {
		if !strings.HasPrefix(dir, cfg.Home+"/") {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			execfixture.Write(t, filepath.Join(dir, name), script, 0o700)
		}
		planted++
	}
	if planted != 3 {
		t.Fatalf("planted decoys in %d directories under the home, want 3: %q", planted, cfg.Path)
	}
	return marker
}

func requireNoDecoyRan(t *testing.T, marker string) {
	t.Helper()
	body, err := os.ReadFile(marker) //nolint:gosec // G304: the test's own marker in its fake home
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Fatalf("a decoy ran:\n%s", body)
}

func TestHostLaunchRunsNoDecoyOnTheManagerPath(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	marker := onTheManagerPath(t, &f.cfg)
	b := f.backend(t)

	got, err := b.Launch(t.Context(), hostRequest("decoy-exit", "", "exit", "0"))
	if err != nil || got.EndedBy != EndedByExited || got.ExitCode != 0 {
		t.Fatalf("Launch = %+v, %v, want exit 0 ended by exited", got, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pidsFile := filepath.Join(layoutFor(f.cfg.RunsRoot, "decoy-cancel").worktree, "pids")
	go func() {
		awaitFile(t, pidsFile)
		cancel()
	}()
	got, err = b.Launch(ctx, hostRequest("decoy-cancel", "", "spawn", "chatter"))
	if err != nil || got.EndedBy != EndedByCanceled {
		t.Fatalf("Launch = %+v, %v, want ended by canceled", got, err)
	}

	const restart = "decoy-restart"
	supervisor, agent, survivors := killDaemonMidLaunch(t, f.cfg, restart)
	recoverCtx, cancelRecover := context.WithTimeout(t.Context(), time.Minute)
	defer cancelRecover()
	type recovered struct {
		res RecoveryResult
		err error
	}
	done := make(chan recovered, 1)
	go func() {
		res, err := f.backend(t).Recover(recoverCtx, RecoverRequest{RunID: restart, Export: exportRequest(restart)})
		done <- recovered{res, err}
	}()
	writeIn(t, layoutFor(f.cfg.RunsRoot, restart).worktree, "release", "")
	if r := <-done; r.err != nil || r.res.Outcome != RecoveryExported {
		t.Fatalf("Recover = %+v, %v, want exported", r.res, r.err)
	}
	requireDead(t, append([]int{agent}, survivors...))
	awaitDead(t, supervisor)
	requireNoDecoyRan(t, marker)

	runProbeLaunch(t, b, "decoy-control", []string{probeLine("any", "run", "sandbox-exec")})
	body, err := os.ReadFile(marker) //nolint:gosec // G304: the test's own marker in its fake home
	if err != nil {
		t.Fatalf("the control's decoy never ran: %v", err)
	}
	if want := filepath.Join(f.cfg.Home, ".cargo", "bin", "sandbox-exec") + "\n"; string(body) != want {
		t.Fatalf("the control ran %q, want the first decoy, %q", body, want)
	}
}

func TestFullRunsNoDecoyOnTheManagerPath(t *testing.T) {
	t.Parallel()
	cfg := suiteFixture(t)
	marker := onTheManagerPath(t, &cfg)
	b, err := New(cfg, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b, WithConformanceRecorder(&fakeRecorder{}))
	s.outside = &fakeOutside{}
	if err := s.Full(t.Context()); err != nil {
		t.Fatalf("Full: %v", err)
	}
	if err := s.ProbeBeforeJob(t.Context()); err != nil {
		t.Fatalf("ProbeBeforeJob: %v", err)
	}
	requireNoDecoyRan(t, marker)
}
