//go:build darwin

package cordonhost

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type liveHost struct {
	address, account, identity, launcherSocket, build, service string
}

func requireLiveHost(t *testing.T) liveHost {
	t.Helper()
	if os.Getenv("FREESIDE_EXECUTION_HOST_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_EXECUTION_HOST_LIVE_TEST=1 and the FREESIDE_EXECUTION_HOST_* settings to reach a real host")
	}
	env := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required", name)
		}
		return value
	}
	return liveHost{
		address: env("FREESIDE_EXECUTION_HOST_ADDRESS"), account: env("FREESIDE_EXECUTION_HOST_ACCOUNT"),
		identity:       env("FREESIDE_EXECUTION_HOST_IDENTITY"),
		launcherSocket: env("FREESIDE_EXECUTION_HOST_LAUNCHER_SOCKET"),
		build:          env("FREESIDE_EXECUTION_HOST_BUILD"), service: env("FREESIDE_EXECUTION_HOST_LAUNCHER_SERVICE"),
	}
}

func liveForward(t *testing.T, h liveHost, key string) (*Forward, string) {
	t.Helper()
	dir := shortDir(t)
	knownHosts := filepath.Join(dir, "known_hosts")
	if err := WriteKnownHosts(knownHosts, "hlive", key); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "f.sock")
	forward, err := NewForward(ForwardConfig{
		SSH: SSH, Address: h.address, Account: h.account, HostKeyAlias: "hlive", KnownHosts: knownHosts,
		Identity: h.identity, LocalSocket: socket, RemoteSocket: h.launcherSocket, Home: dir,
	}, nil, slog.New(slog.NewTextHandler(t.Output(), nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		forward.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return forward, socket
}

func TestLiveForwardReachesTheHost(t *testing.T) {
	t.Parallel()
	h := requireLiveHost(t)
	ctx := t.Context()
	key, err := ScanHostKey(ctx, SSHKeyscan, t.TempDir(), h.address)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := Fingerprint(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the host's key: %s", fingerprint)

	wrong, wrongSocket := liveForward(t, h, otherHostKey)
	time.Sleep(15 * time.Second)
	if wrong.Up() || bound(wrongSocket) {
		t.Fatal("a forward pinning another key came up")
	}

	_, socket := liveForward(t, h, key)
	eventually(t, time.Minute, "the forward's socket", func() bool { return bound(socket) })
	recorder := &collectingRecorder{}
	c := newTestClient(t, socket, h.build, &countingSeeder{}, recorder)
	hello, err := c.Hello(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the launcher's hello: %+v", hello)
	if err := c.Suite(domain.BackendCordonedHostProcess).Full(ctx); err != nil {
		t.Fatalf("the full pass over the forward: %v", err)
	}
	recorder.mu.Lock()
	records := len(recorder.records)
	recorder.mu.Unlock()
	if records == 0 {
		t.Fatal("the full pass recorded no conformance record")
	}

	runID := "live-restart-" + rand.Text()[:8]
	request := cordon.CheckRequest{
		Class: domain.BackendCordonedHostProcess, RunID: runID, Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Argv: []string{"/bin/sleep", "30"}, MaxOutputBytes: 1 << 10,
	}
	checked := make(chan error, 1)
	go func() {
		_, err := c.Check(ctx, request)
		checked <- err
	}()
	eventually(t, time.Minute, "the check's start", func() bool {
		started, err := c.Started(ctx, runID)
		return err == nil && started
	})
	host, port, err := ParseAddress(h.address)
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"-l", h.account}
	if port != "" {
		argv = append(argv, "-p", port)
	}
	argv = append(argv, "--", host, "/bin/launchctl", "kickstart", "-k", h.service)
	if out, err := exec.CommandContext(ctx, SSH, argv...).CombinedOutput(); err != nil { //nolint:gosec // G204: the owner's live settings
		t.Fatalf("restart the launcher: %v: %s", err, out)
	}
	if err := <-checked; err == nil {
		t.Log("the check ended before the restart reached it")
	} else if !errors.Is(err, cordon.ErrDetached) {
		t.Logf("the check over the restarted launcher: %v", err)
	}
	eventually(t, time.Minute, "the restarted launcher's hello", func() bool {
		_, err := c.Hello(ctx)
		return err == nil
	})
	result, err := c.RecoverCheck(ctx, cordon.CheckRecoverRequest{RunID: runID, MaxOutputBytes: 1 << 10})
	if err != nil {
		t.Fatalf("recover the check after the restart: %v", err)
	}
	if result.EndedBy != cordon.EndedByExited || result.ExitCode != 0 {
		t.Fatalf("the recovered check = %+v; want it to have run out its sleep", result)
	}
	if err := c.ReleaseFinished(ctx, []string{runID}); err != nil {
		t.Fatal(err)
	}
}
