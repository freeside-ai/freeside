package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type pausableProd struct {
	dbPath, stateDir, leaseRoot string
}

func newPausableProd(t *testing.T, leaseRoot string) pausableProd {
	t.Helper()
	root := t.TempDir()
	p := pausableProd{
		dbPath: filepath.Join(root, "freeside.db"), stateDir: filepath.Join(root, "app-state"), leaseRoot: leaseRoot,
	}
	if err := os.Mkdir(p.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedTemplateStore(t, p.dbPath)
	return p
}

func (p pausableProd) start(t *testing.T) *daemon {
	t.Helper()
	h, err := run(t.Context(), nil, config{
		Environment: environmentProd, DBPath: p.dbPath, ListenAddr: "127.0.0.1:0",
		Claude:        &daemoncompose.ClaudeDriverConfig{StateRoot: p.stateDir},
		ProdAuthority: &daemoncompose.ProdAuthorityGate{LeaseRoot: p.leaseRoot},
	})
	if err != nil {
		t.Fatalf("prod did not start: %v", err)
	}
	if h.Workflow != nil {
		t.Fatal("prod composed a driver")
	}
	return h
}

func openCodes(t *testing.T, h *daemon) []string {
	t.Helper()
	items, err := h.Attention.ListAttentionItems(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, snapshot := range items {
		if d := snapshot.Item.HealthDiagnostic; d != nil && snapshot.Item.Status == domain.StatusOpen {
			codes = append(codes, d.Code)
		}
	}
	return codes
}

func requireOnlyDriverlessCard(t *testing.T, h *daemon, want string, pauseCard bool) {
	t.Helper()
	codes := openCodes(t, h)
	found, pause := false, false
	for _, code := range codes {
		switch code {
		case want:
			found = true
		case "execution_pause":
			pause = true
		case "execution_not_configured", "app_authority_in_use", "rig_lease_present", "execution_paused":
			t.Errorf("open card %s beside %s", code, want)
		}
	}
	if !found || pause != pauseCard {
		t.Fatalf("cards %v: want %s, pause card open %t", codes, want, pauseCard)
	}
}

func requireRestartRequested(t *testing.T, h *daemon) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := daemonshell.Serve(ctx, cancel, h.Shell); !errors.Is(err, daemonshell.ErrRestartRequested) {
		t.Fatalf("daemon wait = %v, want a requested restart", err)
	}
}

func requireNoRestartRequested(t *testing.T, h *daemon, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	if err := h.Wait(ctx); err != nil {
		t.Fatalf("daemon wait = %v, want no restart within %s", err, d)
	}
}

func closeDaemon(t *testing.T, h *daemon) {
	t.Helper()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
}

func execution(t *testing.T, dbPath string, action executionPauseAction) (stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	if err := runExecutionCommand(t.Context(), executionPauseCommandConfig{DBPath: dbPath, Action: action},
		&out, &errOut); err != nil {
		t.Fatalf("execution %s: %v (stderr %q)", action, err, errOut.String())
	}
	return out.String(), errOut.String()
}

func TestExecutionPauseHandsTheAuthorityToADeputy(t *testing.T) {
	t.Parallel()
	lease, leaseRoot, _ := acquireTestRig(t)
	p := newPausableProd(t, leaseRoot)

	h := p.start(t)
	requireOnlyDriverlessCard(t, h, "rig_lease_present", false)
	stdout, _ := execution(t, p.dbPath, executionPauseRequest)
	if !strings.Contains(stdout, `"state":"released"`) {
		t.Fatalf("pause output %q never reported the release", stdout)
	}
	requireRestartRequested(t, h)
	closeDaemon(t, h)

	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	h = p.start(t)
	requireOnlyDriverlessCard(t, h, "execution_paused", true)
	requireLockFree(t, p.stateDir)
	mode, running, err := newProductionRigHost().ProdExecution(t.Context(), p.dbPath)
	if err != nil || !running || mode != executionDisabled {
		t.Fatalf("probe = %q, running %t, %v; want disabled, running", mode, running, err)
	}

	stdout, _ = execution(t, p.dbPath, executionPauseResume)
	var status daemoncompose.ExecutionPauseStatus
	if err := json.Unmarshal([]byte(stdout), &status); err != nil || status.Pause != nil || !status.Restarting {
		t.Fatalf("resume = %+v, %v; want no pause, restarting", status, err)
	}
	requireRestartRequested(t, h)
	closeDaemon(t, h)

	deputy, err := publish.AcquireAuthorityWriterLock(p.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deputy.Close() }()
	h = p.start(t)
	defer closeDaemon(t, h)
	requireOnlyDriverlessCard(t, h, "app_authority_in_use", false)
	if err := deputy.Close(); err != nil {
		t.Fatal(err)
	}
	requireRestartRequested(t, h)
	requireLockFree(t, p.stateDir)
}

func TestExecutionPauseResumesOffline(t *testing.T) {
	t.Parallel()
	lease, leaseRoot, _ := acquireTestRig(t)
	p := newPausableProd(t, leaseRoot)
	ctx := t.Context()
	st, err := store.OpenExisting(ctx, p.dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = daemoncompose.RequestExecutionPause(ctx, st, "cli:operator", time.Now())
	if err == nil {
		err = st.Write(ctx, func(tx *store.WriteTx) error {
			_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: domain.InstanceSectionExecutionPause, Value: json.RawMessage(`{"state":"released"}`),
				SetBy: "daemon:execution-pause",
			}, time.Now().UTC())
			return err
		})
	}
	if err := errors.Join(err, st.Close()); err != nil {
		t.Fatal(err)
	}
	for _, action := range []executionPauseAction{executionPauseRequest, executionPauseStatus} {
		if err := runExecutionCommand(ctx, executionPauseCommandConfig{DBPath: p.dbPath, Action: action},
			&bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no daemon is running") {
			t.Fatalf("offline %s = %v, want a refusal", action, err)
		}
	}
	if stdout, _ := execution(t, p.dbPath, executionPauseResume); !strings.Contains(stdout, "cleared the pause") {
		t.Fatalf("offline resume output %q", stdout)
	}
	h := p.start(t)
	defer closeDaemon(t, h)
	requireOnlyDriverlessCard(t, h, "rig_lease_present", false)
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	requireLockFree(t, p.stateDir)
	requireNoRestartRequested(t, h, 7*time.Second)
}

func TestExecutionPauseRouteServesOnlyAGatedProd(t *testing.T) {
	t.Parallel()
	_, err := executionPauseInDaemon(t.Context(), nil, executionPauseCommandConfig{Action: executionPauseRequest})
	if err == nil || !strings.Contains(err.Error(), "no execution to pause") {
		t.Fatalf("pause without a driver = %v", err)
	}
	if _, err := executionPauseInDaemon(t.Context(), nil, executionPauseCommandConfig{Action: "halt"}); err == nil {
		t.Fatal("unknown action accepted")
	}
	for _, action := range allExecutionPauseActions {
		if !action.valid() {
			t.Fatalf("%s is not valid", action)
		}
	}
	if executionPauseAction("").valid() {
		t.Fatal("empty action is valid")
	}
}

func TestExecutionPauseHandsOverOnlyFromADriverlessProd(t *testing.T) {
	t.Parallel()
	released := &domain.ExecutionPauseSettings{State: domain.ExecutionPauseReleased}
	requested := &domain.ExecutionPauseSettings{State: domain.ExecutionPauseRequested}
	for _, tc := range []struct {
		status daemoncompose.ExecutionPauseStatus
		want   bool
	}{
		{daemoncompose.ExecutionPauseStatus{Pause: released}, true},
		{daemoncompose.ExecutionPauseStatus{Pause: released, Executes: true}, false},
		{daemoncompose.ExecutionPauseStatus{Pause: requested}, false},
		{daemoncompose.ExecutionPauseStatus{}, false},
	} {
		if got := executionPauseHandedOver(tc.status); got != tc.want {
			t.Errorf("handed over %+v = %t, want %t", tc.status, got, tc.want)
		}
	}
}

func requireLockFree(t *testing.T, stateDir string) {
	t.Helper()
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatalf("the App authority writer lock is held: %v", err)
	}
	_ = lock.Close()
}

func TestExecutionPauseFailedStartReleasesTheLock(t *testing.T) {
	t.Parallel()
	p := newPausableProd(t, t.TempDir())
	h, err := run(t.Context(), nil, config{
		Environment: environmentProd, DBPath: p.dbPath, ListenAddr: "127.0.0.1:0",
		Claude:        &daemoncompose.ClaudeDriverConfig{StateRoot: p.stateDir},
		ProdAuthority: &daemoncompose.ProdAuthorityGate{LeaseRoot: p.leaseRoot},
	})
	if err == nil {
		closeDaemon(t, h)
		t.Fatal("prod composed a driver from a bare state root")
	}
	requireLockFree(t, p.stateDir)
}

func TestExecutionStatusLeavesNoPauseBehind(t *testing.T) {
	t.Parallel()
	_, leaseRoot, _ := acquireTestRig(t)
	p := newPausableProd(t, leaseRoot)
	h := p.start(t)
	defer closeDaemon(t, h)
	for range 2 {
		stdout, _ := execution(t, p.dbPath, executionPauseStatus)
		var status daemoncompose.ExecutionPauseStatus
		if err := json.Unmarshal([]byte(stdout), &status); err != nil || status.Pause != nil || status.Restarting {
			t.Fatalf("status = %+v, %v; want no pause and no restart", status, err)
		}
	}
	requireNoRestartRequested(t, h, time.Second)
}

func TestExecutionPauseWaitOutlastsADaemonThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*executionPausePollInterval)
		defer cancel()
		var stderr bytes.Buffer
		requested := daemoncompose.ExecutionPauseStatus{
			Pause: &domain.ExecutionPauseSettings{State: domain.ExecutionPauseRequested},
		}
		err := awaitExecutionPauseRelease(ctx, executionPauseCommandConfig{DBPath: dbPath, Action: executionPauseRequest},
			requested, &bytes.Buffer{}, &stderr)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("wait = %v, want it to run until the deadline", err)
		}
		if n := strings.Count(stderr.String(), "waiting for it to restart"); n != 1 {
			t.Fatalf("stderr %q: want one restart notice, got %d", stderr.String(), n)
		}
	})
}
