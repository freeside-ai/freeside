package main

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type notifyTestFixture struct {
	daemon   *daemon
	stateDir string
	logs     *lockedBuffer
}

func startNotifyTestFixture(t *testing.T, ntfyURL string) notifyTestFixture {
	t.Helper()
	root := t.TempDir()
	f := notifyTestFixture{stateDir: filepath.Join(root, "state"), logs: &lockedBuffer{}}
	seedTemplateStore(t, filepath.Join(root, "freeside.db"))
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral,
		DBPath:      filepath.Join(root, "freeside.db"), StateDir: f.stateDir,
		ListenAddr: "127.0.0.1:0", NtfyURL: ntfyURL,
		Logger: slog.New(slog.NewTextHandler(f.logs, nil)),
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	f.daemon = h
	return f
}

func (f notifyTestFixture) pair(t *testing.T, id domain.DeviceID, name string) {
	t.Helper()
	ctx := t.Context()
	if err := f.daemon.Store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: id, DisplayName: name,
			Status: domain.DeviceActive, PairedAt: time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC),
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatalf("put device %s: %v", id, err)
	}
}

func (f notifyTestFixture) notifyTest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runNotifyTestCommand(t.Context(), append([]string{"-state-dir", f.stateDir}, args...), &stdout, &stderr)
	if stderr.Len() != 0 {
		t.Errorf("command stderr = %q, want nothing", stderr.String())
	}
	return stdout.String(), err
}

func (f notifyTestFixture) assertNoTopic(t *testing.T, ntfyURL string, shown ...string) {
	t.Helper()
	for _, text := range append(shown, f.logs.String()) {
		for _, secret := range []string{"fs-", ntfyURL, strings.TrimPrefix(ntfyURL, "http://")} {
			if strings.Contains(text, secret) {
				t.Errorf("%q appears in:\n%s", secret, text)
			}
		}
	}
}

func TestNotifyTestReportsAFailureWithoutTheTopic(t *testing.T) {
	t.Parallel()
	t.Run("rejected", func(t *testing.T) {
		t.Parallel()
		sink := newNtfySink(t, http.StatusForbidden)
		f := startNotifyTestFixture(t, sink.URL)
		f.pair(t, "phone", "Phone")

		out, err := f.notifyTest(t)
		if out != "\"Phone\" (phone): not sent: ntfy returned status 403\n" {
			t.Errorf("output = %q", out)
		}
		if err == nil || err.Error() != "1 of 1 test notifications were not accepted" {
			t.Errorf("error = %v", err)
		}
		f.assertNoTopic(t, sink.URL, out, err.Error())
	})

	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()
		gone := httptest.NewServer(strayrequest.Ignore(http.NotFoundHandler()))
		goneURL := gone.URL
		gone.Close()
		f := startNotifyTestFixture(t, goneURL)
		f.pair(t, "phone", "Phone")

		out, err := f.notifyTest(t)
		if out != "\"Phone\" (phone): not sent: ntfy connection failed\n" {
			t.Errorf("output = %q", out)
		}
		if err == nil {
			t.Fatal("notify-test succeeded against an unreachable provider")
		}
		f.assertNoTopic(t, goneURL, out, err.Error())
	})
}

func TestNotifyTestRefusals(t *testing.T) {
	t.Parallel()
	sink := newNtfySink(t, http.StatusOK)
	f := startNotifyTestFixture(t, sink.URL)

	if out, err := f.notifyTest(t); err == nil || out != "" || err.Error() != "no active paired device" {
		t.Errorf("with no device: %q, %v", out, err)
	}
	f.pair(t, "phone", "Phone")

	for name, args := range map[string][]string{
		"no state directory":      nil,
		"daemon not running":      {"-state-dir", t.TempDir()},
		"missing state directory": {"-state-dir", filepath.Join(t.TempDir(), "missing")},
		"positional argument":     {"-state-dir", f.stateDir, "phone"},
	} {
		var stdout bytes.Buffer
		if err := runNotifyTestCommand(t.Context(), args, &stdout, &bytes.Buffer{}); err == nil || stdout.Len() != 0 {
			t.Errorf("%s: output %q, error %v; want a refusal", name, stdout.String(), err)
		}
	}

	wrongState := t.TempDir()
	address, err := os.ReadFile(filepath.Join(f.stateDir, pairingControlFileName))
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G703: a test-owned temporary directory and a fixed file name.
	if err := os.WriteFile(filepath.Join(wrongState, pairingControlFileName), address, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := runNotifyTestCommand(t.Context(), []string{"-state-dir", wrongState}, &stdout, &bytes.Buffer{}); err == nil || stdout.Len() != 0 {
		t.Errorf("wrong state directory: output %q, error %v; want a refusal", stdout.String(), err)
	}

	if topics, _ := sink.published(); len(topics) != 0 {
		t.Errorf("published %d notifications across the refusals, want 0", len(topics))
	}
}

type ntfySink struct {
	*httptest.Server
	mu        sync.Mutex
	status    int
	topics    []string
	clicks    []string
	onPublish func(click string)
}

func newNtfySink(t *testing.T, status int) *ntfySink {
	t.Helper()
	sink := &ntfySink{status: status}
	sink.Server = httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sink.onPublish != nil {
			sink.onPublish(r.Header.Get("Click"))
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		sink.topics = append(sink.topics, strings.TrimPrefix(r.URL.Path, "/"))
		sink.clicks = append(sink.clicks, r.Header.Get("Click"))
		w.WriteHeader(sink.status)
	})))
	t.Cleanup(sink.Close)
	return sink
}

func (s *ntfySink) published() (topics, clicks []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.topics...), append([]string(nil), s.clicks...)
}
