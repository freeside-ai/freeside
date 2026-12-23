package daemoncompose

import (
	"bufio"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

const gateHolderEnv = "FREESIDE_TEST_GATE_HOLDER"

func TestGateHolderProcess(t *testing.T) {
	t.Parallel()
	stateDir := os.Getenv(gateHolderEnv)
	if stateDir == "" {
		t.Skip("gate holder subprocess only")
	}
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		_, _ = os.Stdout.WriteString("error: " + err.Error() + "\n")
		os.Exit(3)
	}
	_, _ = os.Stdout.WriteString("held\n")
	time.Sleep(time.Hour)
	_ = lock.Close()
}

func startGateHolder(t *testing.T, stateDir string) (kill func()) {
	t.Helper()
	cmd := osexec.Command(os.Args[0], "-test.run=^TestGateHolderProcess$") //nolint:gosec // G204: this test binary with a fixed argument
	cmd.Env = append(os.Environ(), gateHolderEnv+"="+stateDir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "held" {
		t.Fatalf("holder reported %q, %v", line, err)
	}
	return func() {
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
	}
}

func gateDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "app-state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return stateDir
}

func requireLockFree(t *testing.T, stateDir string) {
	t.Helper()
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatalf("the App authority writer lock is still held: %v", err)
	}
	_ = lock.Close()
}

func requireGate(t *testing.T, stateDir string, want ExecutionState) *publish.AuthorityWriterLock {
	t.Helper()
	state, lock, err := gateProdAppAuthority(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if state != want {
		t.Fatalf("gate = %s, want %s", state, want)
	}
	if (lock != nil) != want.Runs() {
		t.Fatalf("gate %s returned lock %v", state, lock)
	}
	if lock != nil {
		t.Cleanup(func() { _ = lock.Close() })
		if err := lock.Covers(stateDir); err != nil {
			t.Fatal(err)
		}
	}
	return lock
}

func TestGateProdAppAuthorityTakesAFreeAuthority(t *testing.T) {
	t.Parallel()
	stateDir := gateDir(t)
	requireGate(t, stateDir, ExecutionConfigured)
	if _, err := publish.AcquireAuthorityWriterLock(stateDir); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		t.Fatalf("deputy beside an executing prod: %v, want ErrAuthorityWriterLockHeld", err)
	}
}

func TestGateProdAppAuthorityDeclinesBesideADeputyUntilItDies(t *testing.T) {
	t.Parallel()
	stateDir := gateDir(t)
	kill := startGateHolder(t, stateDir)
	requireGate(t, stateDir, ExecutionAuthorityInUse)
	if _, err := publish.AcquireAuthorityWriterLock(stateDir); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		t.Fatalf("prod disturbed the deputy's lock: %v, want ErrAuthorityWriterLockHeld", err)
	}
	kill()
	lock := requireGate(t, stateDir, ExecutionConfigured)
	_ = lock.Close()
	requireLockFree(t, stateDir)
}

func TestGateProdAppAuthorityFailsOnAnUnusableDirectory(t *testing.T) {
	t.Parallel()
	if _, _, err := gateProdAppAuthority(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing state directory accepted")
	}
}

func TestProdAuthorityFreeLeavesAHeldLockAlone(t *testing.T) {
	t.Parallel()
	stateDir := gateDir(t)
	holder, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	free, err := prodAuthorityFree(stateDir)
	if err != nil || free {
		t.Fatalf("with held lock: free=%t, err=%v; want false, nil", free, err)
	}
	if _, err := publish.AcquireAuthorityWriterLock(stateDir); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		t.Fatalf("retry check disturbed holder's lock: %v, want ErrAuthorityWriterLockHeld", err)
	}
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}

	free, err = prodAuthorityFree(stateDir)
	if err != nil || !free {
		t.Fatalf("with authority free: free=%t, err=%v; want true, nil", free, err)
	}
	requireLockFree(t, stateDir)
}

func TestExecutionStatesRegistered(t *testing.T) {
	t.Parallel()
	if ExecutionState("").valid() {
		t.Fatal("zero execution state is valid")
	}
	for _, state := range AllExecutionStates {
		if !state.valid() {
			t.Fatalf("%s is not valid", state)
		}
		code, reason := executionStateDiagnostic(state, "detail")
		if state.Runs() != (code == "") || (code == "") != (reason == "") {
			t.Fatalf("%s: code %q, reason %q", state, code, reason)
		}
	}
}
