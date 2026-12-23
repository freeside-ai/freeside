package daemoncompose

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

type recordingSessionCloser struct {
	calls int
	err   error
}

func (c *recordingSessionCloser) Close(context.Context) error {
	c.calls++
	return c.err
}

func TestStartupSessionCleanupTransfersOnlyAfterSuccess(t *testing.T) {
	t.Parallel()
	closeErr := errors.New("session close failed")
	failed := &recordingSessionCloser{err: closeErr}
	stopped := 0
	stop := func() { stopped++ }
	if err := closeStartupSessions(false, failed, stop); !errors.Is(err, closeErr) {
		t.Fatalf("failed-start cleanup = %v, want %v", err, closeErr)
	}
	if failed.calls != 1 {
		t.Fatalf("failed-start close calls = %d, want 1", failed.calls)
	}
	if stopped != 1 {
		t.Fatalf("failed-start signal restore calls = %d, want 1", stopped)
	}

	succeeded := &recordingSessionCloser{}
	if err := closeStartupSessions(true, succeeded, stop); err != nil {
		t.Fatalf("successful-start cleanup = %v", err)
	}
	if succeeded.calls != 0 {
		t.Fatalf("successful-start close calls = %d, want daemon ownership", succeeded.calls)
	}
	if stopped != 1 {
		t.Fatalf("successful-start signal restore calls = %d, want no additional restore", stopped)
	}

	if err := closeStartupSessions(false, nil, stop); err != nil {
		t.Fatalf("failed-start with no closer = %v", err)
	}
	if stopped != 1 {
		t.Fatalf("no-closer signal restore calls = %d, want no restore", stopped)
	}
}

type shutdownRecordingControlSocket struct {
	mu                    sync.Mutex
	routes                ControlRouteInputs
	closed                chan struct{}
	closeOnce             sync.Once
	closeCalled           bool
	shutdownClosedAtClose bool
}

func (c *shutdownRecordingControlSocket) Configure(string, func(context.Context, domain.DeviceScope) (string, domain.PairingCode, error)) {
}

func (c *shutdownRecordingControlSocket) RegisterStartRoutes(StartRouteInputs) {}

func (c *shutdownRecordingControlSocket) RegisterRoutes(in ControlRouteInputs) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.routes = in
}

func (c *shutdownRecordingControlSocket) Publish() error { return nil }

func (c *shutdownRecordingControlSocket) Serve() error {
	<-c.closed
	return http.ErrServerClosed
}

func (c *shutdownRecordingControlSocket) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closeCalled = true
		if c.routes.Shutdown != nil {
			select {
			case <-c.routes.Shutdown:
				c.shutdownClosedAtClose = true
			default:
			}
		}
		c.mu.Unlock()
		close(c.closed)
	})
	return nil
}

func TestStartClosesControlShutdownBeforeControlClose(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	if _, err := topicstore.LoadOrCreateKey(dbPath, false); err != nil {
		t.Fatal(err)
	}
	storetest.Copy(t, dbPath)
	control := &shutdownRecordingControlSocket{closed: make(chan struct{})}
	d, err := Start(t.Context(), nil, StartOptions{
		DBPath:     dbPath,
		StateDir:   root,
		ListenAddr: "127.0.0.1:0",
		OpenControl: func(string, string) (ControlSocket, error) {
			return control, nil
		},
		StartSeams: StartSeams{Now: time.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	control.mu.Lock()
	shutdown := control.routes.Shutdown
	control.mu.Unlock()
	if shutdown == nil {
		t.Fatal("ControlRouteInputs.Shutdown is nil")
	}
	select {
	case <-shutdown:
		t.Fatal("ControlRouteInputs.Shutdown closed before daemon Close")
	default:
	}

	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	control.mu.Lock()
	closeCalled := control.closeCalled
	shutdownClosedAtClose := control.shutdownClosedAtClose
	control.mu.Unlock()
	if !closeCalled {
		t.Fatal("control socket Close was not called")
	}
	if !shutdownClosedAtClose {
		t.Fatal("ControlRouteInputs.Shutdown was still open when control socket Close ran")
	}
}

type publishedControlSocket struct {
	noopControlSocket
	published bool
}

func (c *publishedControlSocket) Publish() error {
	c.published = true
	return nil
}

func TestStartServesWhileStartChecksRun(t *testing.T) {
	t.Parallel()
	stateDir, _ := gateDirs(t)
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	instance := storedInstance()
	instance[domain.InstanceSectionExecution] = `{"enabled":true}`
	project := storedProject("acme/widgets", 42, "main")
	project[domain.ProjectSectionEnabled] = `{"enabled":true}`
	dbPath := openStoredStartDB(t, instance, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-widgets": project,
	})
	requestDrainFromAnotherBuild(t, dbPath)
	control := &publishedControlSocket{}
	var served string
	_, err = Start(t.Context(), nil, StartOptions{
		DBPath: dbPath, StateDir: filepath.Dir(dbPath), ListenAddr: "127.0.0.1:0",
		DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
		AppAuthority:    AppAuthority{Lock: lock},
		StoredExecution: &StoredExecution{Launch: RunLaunch{StateDir: filepath.Dir(dbPath)}},
		OpenControl:     func(string, string) (ControlSocket, error) { return control, nil },
		StartSeams: StartSeams{
			Now: time.Now, Build: domain.Digest("sha256:" + strings.Repeat("b", 64)),
			BeforeCompose: func(ctx context.Context, d *Daemon) error {
				served = d.Readiness().APIURL
				client := http.Client{Timeout: 30 * time.Second}
				defer client.CloseIdleConnections()
				response, err := client.Get(served + "/health")
				if err != nil {
					t.Errorf("health while the start checks run: %v", err)
				} else if _ = response.Body.Close(); response.StatusCode != http.StatusOK {
					t.Errorf("health while the start checks run: %s", response.Status)
				}
				if !control.published {
					t.Error("the control address is not published while the start checks run")
				}
				if readiness, err := d.Attention.RestartReadiness(ctx); err != nil || readiness.Drain != nil {
					t.Errorf("readiness = %+v, %v; want the drain lifted before the daemon serves", readiness, err)
				}
				return nil
			},
		},
	})
	var composition *StoredCompositionError
	if !errors.As(err, &composition) {
		t.Fatalf("Start = %v, want a StoredCompositionError from the host check", err)
	}
	if served == "" {
		t.Fatal("the start checks never ran")
	}
	listener, err := net.Listen("tcp", strings.TrimPrefix(served, "http://"))
	if err != nil {
		t.Fatalf("the failed start kept its address: %v", err)
	}
	_ = listener.Close()
}

type gateAtRoutesControlSocket struct {
	noopControlSocket
	atRoutes func()
}

func (c *gateAtRoutesControlSocket) RegisterRoutes(ControlRouteInputs) { c.atRoutes() }

func TestStartHoldsSubmissionsThroughComposition(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var serving *Daemon
	gate := func() error {
		return serving.Store.Read(t.Context(), func(tx *store.ReadTx) error {
			return serving.ProjectReadinessGate(t.Context(), tx, "project-widgets")
		})
	}
	var composing, atRoutes error
	routed := false
	d, err := Start(t.Context(), nil, StartOptions{
		DBPath: filepath.Join(root, "freeside.db"), StateDir: root, ListenAddr: "127.0.0.1:0",
		DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
		FakeDriverEnabled: true, FakeDriverDir: filepath.Join(root, "driver"),
		WrapFakeDriver: func(driver *fake.StageDriver) exec.StageDriver {
			composing = gate()
			return driver
		},
		OpenControl: func(string, string) (ControlSocket, error) {
			return &gateAtRoutesControlSocket{atRoutes: func() { routed, atRoutes = true, gate() }}, nil
		},
		StartSeams: StartSeams{Now: time.Now, BeforeCompose: func(_ context.Context, d *Daemon) error {
			serving = d
			return nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(composing, domain.ErrProjectNotReady) {
		t.Errorf("submission gate during composition = %v, want a refusal", composing)
	}
	if !routed || atRoutes != nil {
		t.Errorf("full control routes registered %v with the gate at %v, want them after the checks", routed, atRoutes)
	}
}

func TestStartRemovesALeftoverCodexSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "codex-usage", "freeside-usage-left", "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("synthetic"), 0o400); err != nil {
		t.Fatal(err)
	}
	d, err := Start(t.Context(), nil, StartOptions{
		DBPath: filepath.Join(root, "freeside.db"), StateDir: root, ListenAddr: "127.0.0.1:0",
		DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
		OpenControl: func(string, string) (ControlSocket, error) {
			return &gateAtRoutesControlSocket{atRoutes: func() {}}, nil
		},
		StartSeams: StartSeams{Now: time.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Join(root, "codex-usage")); err != nil || len(left) != 0 {
		t.Fatalf("left after the start = %v, %v, want nothing", left, err)
	}
}

func requestDrainFromAnotherBuild(t *testing.T, dbPath string) {
	t.Helper()
	st, err := store.OpenExisting(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.UpdateDrain{
		Store: st, Build: domain.Digest("sha256:" + strings.Repeat("a", 64)), Now: time.Now,
	}.Request(t.Context())
	if err := errors.Join(err, st.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestStartFromFlagsRunsJudgmentsAndHoldsTheCLIToItsPin(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, judgments JudgmentConfig) (composing bool, err error) {
		t.Helper()
		root := t.TempDir()
		stop := errors.New("composition reached")
		_, err = Start(t.Context(), nil, StartOptions{
			DBPath: filepath.Join(root, "freeside.db"), StateDir: root, ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			Claude:      &ClaudeDriverConfig{OperatingMode: domain.ModeAttendedDev, StateDir: root, Judgments: judgments},
			OpenControl: func(string, string) (ControlSocket, error) { return noopControlSocket{}, nil },
			StartSeams: StartSeams{Now: time.Now, BeforeCompose: func(context.Context, *Daemon) error {
				return stop
			}},
		})
		return errors.Is(err, stop), err
	}
	pinned, _ := judgmentFixture(t)
	if composing, err := start(t, pinned); !composing {
		t.Fatalf("a start with a matching CLI pin and no digest = %v, want it to reach composition", err)
	}
	bound, err := pinned.withDigest()
	if err != nil {
		t.Fatal(err)
	}
	if runtime, _, err := composeProductionJudgments(t.TempDir(), bound); err != nil || runtime.Driver == nil {
		t.Fatalf("judgments composed from flags = %+v, %v; want a driver", runtime, err)
	}
	unmatched := pinned
	unmatched.CLI.SHA256 = strings.Repeat("0", 64)
	if composing, err := start(t, unmatched); composing || err == nil || !strings.Contains(err.Error(), "pin changed") {
		t.Fatalf("a start with a CLI its pin doesn't match = %v, want the pin refusal before composition", err)
	}
}
