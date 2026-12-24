package daemoncompose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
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
	stateDir := gateDir(t)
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

func writeTestUpdateCheckpoint(
	t *testing.T, dbPath string, newBuild domain.Digest, requireExecution bool,
) (checkpointDir, checkpointDB, checkpointSHA string) {
	t.Helper()
	checkpointDir = filepath.Join(filepath.Dir(dbPath), "update-checkpoint")
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpointDB = filepath.Join(checkpointDir, "freeside.db")
	if err := store.CopyDatabaseFile(t.Context(), dbPath, checkpointDB); err != nil {
		t.Fatal(err)
	}
	cpRoot, err := os.OpenRoot(checkpointDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cpRoot.Close() }()
	body, err := cpRoot.ReadFile("freeside.db")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	checkpointSHA = hex.EncodeToString(sum[:])
	env := fmt.Sprintf(
		"CHECKPOINT_VERSION=2\nCHECKPOINT_SHA256=%s\nNEW_DAEMON_DIGEST=%s\nNEW_DAEMON_BUILD=%s\nREQUIRE_EXECUTION=%t\nCHECKPOINT_TAKEN_AT=2026-12-24T00:00:00Z\nLOG_SIZE=0\nPREVIOUS_APP_INODE=1\nDATABASE_PATH=%s\n",
		checkpointSHA, strings.TrimPrefix(string(newBuild), "sha256:"), newBuild, requireExecution, dbPath,
	)
	if err := cpRoot.WriteFile("update.env", []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cpRoot.WriteFile("swapped", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return checkpointDir, checkpointDB, checkpointSHA
}

func TestStartHoldsUpdateDrainDuringCheckpointedStartChecks(t *testing.T) {
	t.Parallel()
	stateDir := gateDir(t)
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
	oldBuild := domain.Digest("sha256:" + strings.Repeat("a", 64))
	newBuild := domain.Digest("sha256:" + strings.Repeat("b", 64))
	requestDrainFromAnotherBuild(t, dbPath)
	writeTestUpdateCheckpoint(t, dbPath, newBuild, true)

	control := &publishedControlSocket{}
	hookRan := false
	_, err = Start(t.Context(), nil, StartOptions{
		DBPath: dbPath, StateDir: filepath.Dir(dbPath), ListenAddr: "127.0.0.1:0",
		DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
		AppAuthority:    AppAuthority{Lock: lock},
		StoredExecution: &StoredExecution{Launch: RunLaunch{StateDir: filepath.Dir(dbPath)}},
		OpenControl:     func(string, string) (ControlSocket, error) { return control, nil },
		StartSeams: StartSeams{
			Now: time.Now, Build: newBuild,
			BeforeCompose: func(ctx context.Context, d *Daemon) error {
				hookRan = true
				if control.published {
					t.Error("the control address was published before the checkpointed update lifted its drain")
				}
				client := http.Client{Timeout: 500 * time.Millisecond}
				defer client.CloseIdleConnections()
				if response, err := client.Get(d.Readiness().APIURL + "/health"); err == nil {
					_ = response.Body.Close()
					t.Errorf("HTTP answered %s before the checkpointed update lifted its drain", response.Status)
				}
				readiness, err := d.Attention.RestartReadiness(ctx)
				if err != nil {
					t.Errorf("RestartReadiness during provisional checks: %v", err)
				} else if readiness.Drain == nil {
					t.Errorf("readiness.Drain = nil, want original drain from %s", oldBuild)
				}
				var inForce *domain.UpdateDrainTransition
				if err := d.Store.Read(ctx, func(tx *store.ReadTx) error {
					var readErr error
					inForce, readErr = tx.UpdateDrainInForce(ctx)
					return readErr
				}); err != nil {
					t.Errorf("UpdateDrainInForce during provisional checks: %v", err)
				} else if inForce == nil || inForce.Build != oldBuild {
					t.Errorf("inForce = %+v, want original drain from %s", inForce, oldBuild)
				}
				return nil
			},
		},
	})
	var composition *StoredCompositionError
	if !errors.As(err, &composition) {
		t.Fatalf("Start = %v, want a StoredCompositionError from the host check", err)
	}
	if !hookRan {
		t.Fatal("BeforeCompose never ran")
	}
	log, err := store.ReadUpdateDrainLog(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("ReadUpdateDrainLog: %v", err)
	}
	if len(log) != 1 || log[0].Transition.State != domain.UpdateDrainDraining || log[0].Transition.Build != oldBuild {
		t.Fatalf("persisted drain log = %+v, want only the original draining row from %s", log, oldBuild)
	}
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

func TestStartProvisionalUpdateCommitBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	oldBuild := domain.Digest("sha256:" + strings.Repeat("a", 64))
	newBuild := domain.Digest("sha256:" + strings.Repeat("b", 64))

	setup := func(t *testing.T) (root, dbPath, checkpointDB, checkpointSHA, intentFile string, intentBytes []byte) {
		t.Helper()
		root = t.TempDir()
		dbPath = filepath.Join(root, "freeside.db")
		if _, err := topicstore.LoadOrCreateKey(dbPath, false); err != nil {
			t.Fatal(err)
		}
		storetest.Copy(t, dbPath)
		requestDrainFromAnotherBuild(t, dbPath)
		_, checkpointDB, checkpointSHA = writeTestUpdateCheckpoint(t, dbPath, newBuild, true)

		st, err := store.OpenExisting(ctx, dbPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: domain.InstanceSectionExecution,
				Value:   []byte(`{"enabled":true}`),
				SetBy:   "late-client-decision",
			}, time.Now().UTC())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		intentDir := filepath.Join(root, "claude-driver")
		if err := os.MkdirAll(intentDir, 0o700); err != nil {
			t.Fatal(err)
		}
		intentFile = filepath.Join(intentDir, "kept-writer.json")
		intentBytes = []byte(`{"invocation_id":"inv-kept","phase":"running"}`)
		if err := os.WriteFile(intentFile, intentBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		return root, dbPath, checkpointDB, checkpointSHA, intentFile, intentBytes
	}

	t.Run("failure immediately before lift preserves drain, kept intent, and late writes", func(t *testing.T) {
		t.Parallel()
		root, dbPath, checkpointDB, checkpointSHA, intentFile, intentBytes := setup(t)
		control := &publishedControlSocket{}
		crashErr := errors.New("crash immediately before lift")
		_, err := Start(ctx, nil, StartOptions{
			DBPath: dbPath, StateDir: root, ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			FakeDriverEnabled: true, FakeDriverDir: filepath.Join(root, "driver"),
			WrapFakeDriver: func(driver *fake.StageDriver) exec.StageDriver { return driver },
			OpenControl:    func(string, string) (ControlSocket, error) { return control, nil },
			StartSeams: StartSeams{
				Now: time.Now, Build: newBuild,
				BeforeLift: func(context.Context, *Daemon) error {
					if control.published {
						t.Error("control socket published before lift")
					}
					return crashErr
				},
			},
		})
		if !errors.Is(err, crashErr) || !BlocksDriverlessFallback(err) {
			t.Fatalf("Start = %v, want ProvisionalUpdateError wrapping crashErr", err)
		}
		intentRoot, err := os.OpenRoot(filepath.Dir(intentFile))
		if err != nil {
			t.Fatal(err)
		}
		gotIntent, err := intentRoot.ReadFile(filepath.Base(intentFile))
		_ = intentRoot.Close()
		if err != nil || string(gotIntent) != string(intentBytes) {
			t.Fatalf("kept writer intent changed before lift: got %q (%v), want %q", gotIntent, err, intentBytes)
		}
		log, err := store.ReadUpdateDrainLog(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(log) != 1 || log[0].Transition.State != domain.UpdateDrainDraining || log[0].Transition.Build != oldBuild {
			t.Fatalf("drain log before lift = %+v, want unlifted drain from %s", log, oldBuild)
		}
		if _, err := store.UndoUpdate(ctx, dbPath, checkpointDB, checkpointSHA); err != nil {
			t.Fatalf("UndoUpdate after pre-lift failure: %v", err)
		}
		st, err := store.OpenExisting(ctx, dbPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		var foundLate bool
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			revs, err := tx.InstanceSettingsRevisions(ctx)
			for _, rev := range revs {
				if rev.SetBy == "late-client-decision" {
					foundLate = true
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !foundLate {
			t.Fatal("late accepted decision was lost during rollback")
		}
	})

	t.Run("failure immediately after lift refuses rollback", func(t *testing.T) {
		t.Parallel()
		root, dbPath, checkpointDB, checkpointSHA, _, _ := setup(t)
		control := &publishedControlSocket{}
		crashErr := errors.New("crash immediately after lift")
		_, err := Start(ctx, nil, StartOptions{
			DBPath: dbPath, StateDir: root, ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			FakeDriverEnabled: true, FakeDriverDir: filepath.Join(root, "driver"),
			WrapFakeDriver: func(driver *fake.StageDriver) exec.StageDriver { return driver },
			OpenControl:    func(string, string) (ControlSocket, error) { return control, nil },
			StartSeams: StartSeams{
				Now: time.Now, Build: newBuild,
				AfterLift: func(context.Context, *Daemon) error {
					return crashErr
				},
			},
		})
		if !errors.Is(err, crashErr) {
			t.Fatalf("Start = %v, want crashErr", err)
		}
		log, err := store.ReadUpdateDrainLog(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(log) != 2 || log[1].Transition.State != domain.UpdateDrainLifted || log[1].Transition.Build != newBuild {
			t.Fatalf("drain log after lift = %+v, want lifted by %s", log, newBuild)
		}
		if _, err := store.UndoUpdate(ctx, dbPath, checkpointDB, checkpointSHA); !errors.Is(err, store.ErrUpdateDrainLifted) {
			t.Fatalf("UndoUpdate after post-lift crash = %v, want ErrUpdateDrainLifted", err)
		}
	})

	t.Run("successful provisional update lifts once and serves after lift", func(t *testing.T) {
		t.Parallel()
		root, dbPath, _, _, _, _ := setup(t)
		control := &publishedControlSocket{}
		beforeLiftPublished := true
		d, err := Start(ctx, nil, StartOptions{
			DBPath: dbPath, StateDir: root, ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			FakeDriverEnabled: true, FakeDriverDir: filepath.Join(root, "driver"),
			WrapFakeDriver: func(driver *fake.StageDriver) exec.StageDriver { return driver },
			OpenControl:    func(string, string) (ControlSocket, error) { return control, nil },
			StartSeams: StartSeams{
				Now: time.Now, Build: newBuild,
				BeforeLift: func(context.Context, *Daemon) error {
					beforeLiftPublished = control.published
					return nil
				},
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Close() }()
		if beforeLiftPublished {
			t.Error("control socket was published before lift")
		}
		if !control.published {
			t.Error("control socket was not published after lift")
		}
		client := http.Client{Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		resp, err := client.Get(d.Readiness().APIURL + "/health")
		if err != nil {
			t.Fatalf("GET /health after lift: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /health status = %s, want 200 OK", resp.Status)
		}
		log, err := store.ReadUpdateDrainLog(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(log) != 2 || log[1].Transition.State != domain.UpdateDrainLifted || log[1].Transition.Build != newBuild {
			t.Fatalf("drain log = %+v, want one lift by %s", log, newBuild)
		}
	})
}

func hashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	hashes := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			hashes[rel+"/"] = "dir"
			return nil
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: walking test-owned directory under t.TempDir()
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		hashes[rel] = hex.EncodeToString(sum[:])
		return nil
	}); err != nil {
		t.Fatalf("hashTree(%s): %v", root, err)
	}
	return hashes
}

func TestStartProvisionalUpdateFailureLeavesKeptWriterTreesIdentical(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	newBuild := domain.Digest("sha256:" + strings.Repeat("c", 64))
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	if _, err := topicstore.LoadOrCreateKey(dbPath, false); err != nil {
		t.Fatal(err)
	}
	storetest.Copy(t, dbPath)
	requestDrainFromAnotherBuild(t, dbPath)
	_, checkpointDB, checkpointSHA := writeTestUpdateCheckpoint(t, dbPath, newBuild, true)

	intentDir := filepath.Join(root, "claude-driver")
	runDir := filepath.Join(root, "cordon-runs", "kept-writer")
	for _, dir := range []string{
		intentDir,
		filepath.Join(runDir, "ctl"),
		filepath.Join(runDir, "run", "worktree"),
		filepath.Join(runDir, "run", "tools"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(intentDir, "kept-writer.json"):                  `{"invocation_id":"inv-kept","run_id":"kept-writer","phase":"running","prompt":"v1 prompt"}`,
		filepath.Join(runDir, "ctl", "request.json"):                  `{"version":"freeside.cordon.supervise/v5","run_id":"kept-writer","kind":"writer"}`,
		filepath.Join(runDir, "ctl", "ended.json"):                    `{"version":"freeside.cordon.end/v1","run_id":"kept-writer","ended_by":"exited","exit_code":0}`,
		filepath.Join(runDir, "ctl", "supervisor.json"):               `{"version":"freeside.cordon.claim/v1","run_id":"kept-writer"}`,
		filepath.Join(runDir, "run", "worktree", "change.txt"):        "in-flight work\n",
		filepath.Join(runDir, "run", "tools", "freeside-commit-plan"): "#!/bin/sh\nexec ./freesided commit-plan \"$@\"\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	intentsBefore := hashTree(t, intentDir)
	runsBefore := hashTree(t, filepath.Join(root, "cordon-runs"))

	control := &publishedControlSocket{}
	crashErr := errors.New("provisional failure before lift")
	_, err := Start(ctx, nil, StartOptions{
		DBPath: dbPath, StateDir: root, ListenAddr: "127.0.0.1:0",
		DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
		FakeDriverEnabled: true, FakeDriverDir: filepath.Join(root, "driver"),
		WrapFakeDriver: func(driver *fake.StageDriver) exec.StageDriver { return driver },
		OpenControl:    func(string, string) (ControlSocket, error) { return control, nil },
		StartSeams: StartSeams{
			Now: time.Now, Build: newBuild,
			BeforeLift: func(context.Context, *Daemon) error {
				return crashErr
			},
		},
	})
	if !errors.Is(err, crashErr) || !BlocksDriverlessFallback(err) {
		t.Fatalf("Start = %v, want ProvisionalUpdateError wrapping crashErr", err)
	}
	if _, err := store.UndoUpdate(ctx, dbPath, checkpointDB, checkpointSHA); err != nil {
		t.Fatalf("UndoUpdate: %v", err)
	}

	assertSameTree := func(label string, before, after map[string]string) {
		t.Helper()
		var keysBefore, keysAfter []string
		for k := range before {
			keysBefore = append(keysBefore, k)
		}
		for k := range after {
			keysAfter = append(keysAfter, k)
		}
		slices.Sort(keysBefore)
		slices.Sort(keysAfter)
		if !slices.Equal(keysBefore, keysAfter) {
			t.Fatalf("%s entries changed:\nbefore: %v\nafter:  %v", label, keysBefore, keysAfter)
		}
		for _, k := range keysBefore {
			if before[k] != after[k] {
				t.Fatalf("%s file %q changed: before %s, after %s", label, k, before[k], after[k])
			}
		}
	}
	assertSameTree("claude-driver", intentsBefore, hashTree(t, intentDir))
	assertSameTree("cordon-runs", runsBefore, hashTree(t, filepath.Join(root, "cordon-runs")))
}

func TestStartProvisionalUpdatePreservesPausedAndOperatorStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	newBuild := domain.Digest("sha256:" + strings.Repeat("b", 64))

	t.Run("non-executing paused update lifts drain and stays paused with operator stop", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dbPath := filepath.Join(root, "freeside.db")
		if _, err := topicstore.LoadOrCreateKey(dbPath, false); err != nil {
			t.Fatal(err)
		}
		storetest.Copy(t, dbPath)
		st, err := store.OpenExisting(ctx, dbPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := RequestExecutionPause(ctx, st, "operator-test", now); err != nil {
			t.Fatal(err)
		}
		if _, err := releaseExecutionPause(ctx, st, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		requestDrainFromAnotherBuild(t, dbPath)
		writeTestUpdateCheckpoint(t, dbPath, newBuild, false)

		d, err := Start(ctx, nil, StartOptions{
			DBPath: dbPath, StateDir: root, ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			OpenControl: func(string, string) (ControlSocket, error) { return noopControlSocket{}, nil },
			StartSeams:  StartSeams{Now: time.Now, Build: newBuild},
		})
		if err != nil {
			t.Fatalf("Start non-executing checkpointed update: %v", err)
		}
		defer func() { _ = d.Close() }()
		pause, err := ReadExecutionPause(ctx, d.Store)
		if err != nil {
			t.Fatal(err)
		}
		if pause == nil || pause.State != domain.ExecutionPauseReleased {
			t.Fatalf("execution pause after provisional update lift = %+v, want released pause preserved", pause)
		}
	})

	t.Run("execution-required update refuses non-executing start without lifting drain", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dbPath := filepath.Join(root, "freeside.db")
		if _, err := topicstore.LoadOrCreateKey(dbPath, false); err != nil {
			t.Fatal(err)
		}
		storetest.Copy(t, dbPath)
		requestDrainFromAnotherBuild(t, dbPath)
		writeTestUpdateCheckpoint(t, dbPath, newBuild, true)

		_, err := Start(ctx, nil, StartOptions{
			DBPath: dbPath, StateDir: root, ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			OpenControl: func(string, string) (ControlSocket, error) { return noopControlSocket{}, nil },
			StartSeams:  StartSeams{Now: time.Now, Build: newBuild},
		})
		if err == nil || !BlocksDriverlessFallback(err) {
			t.Fatalf("Start = %v, want ProvisionalUpdateError refusing non-executing start", err)
		}
		log, err := store.ReadUpdateDrainLog(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(log) != 1 || log[0].Transition.State != domain.UpdateDrainDraining {
			t.Fatalf("drain log = %+v, want unlifted drain", log)
		}
	})
}

func TestCordonAdapterProofRejectDeferredOnProvisionalUpdate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	storetest.Copy(t, dbPath)
	st, err := store.OpenExisting(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC()
	digestA := domain.Digest("sha256:" + strings.Repeat("a", 64))
	claudeID := domain.AuthIdentity{
		ID: "claude-main", Provider: domain.AuthProviderClaude, AccountBinding: "acct-claude-1",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-vol", RefreshStrategy: domain.RefreshOnDemand},
	}
	claudeEnroll := domain.ClientEnrollment{
		ID: "claude-main/claude_code", AuthIdentityID: claudeID.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: agentbaseline.DefaultClaudeRoute,
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: claudeID.AccountBinding,
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, claudeID, now.Add(-5*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, claudeEnroll, now.Add(-4*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, claudeID.ID, "adopt-claude",
			&domain.LeaseGenerationBinding{
				EnrollmentID: claudeEnroll.ID, Generation: 0,
				AuthStoreVolume: "claude-vol", StoreManifestDigest: &digestA,
			}, now.Add(-3*time.Minute), now.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: claudeEnroll.ID, AuthStoreVolume: "claude-vol",
			StoreManifestDigest: &digestA, LeaseFence: lease.Fence,
			AccountBinding: claudeID.AccountBinding, RecordedAt: now.Add(-2 * time.Minute),
		}, now.Add(-2*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	prompts := map[domain.RoleName]agentbaseline.Prompt{
		domain.RoleSpecifier:   {Name: "spec", Digest: digestA},
		domain.RoleImplementer: {Name: "impl", Digest: digestA},
		domain.RoleRemediator:  {Name: "rem", Digest: digestA},
		domain.RoleReviewer:    {Name: "rev", Digest: digestA},
	}
	writers := map[domain.RoleName]agentbaseline.Selection{
		domain.RoleSpecifier:   {Model: "claude-sonnet-4-6", Effort: domain.EffortHigh},
		domain.RoleImplementer: {Model: "claude-sonnet-4-6", Effort: domain.EffortHigh},
		domain.RoleRemediator:  {Model: "claude-sonnet-4-6", Effort: domain.EffortHigh},
	}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment:       claudeEnroll,
		ClaudeReviewEnrollment: &claudeEnroll,
		ReviewModel:            "claude-sonnet-4-6",
		ReviewEffort:           domain.EffortHigh,
		Writers:                writers,
		TermsBasisDate:         "2026-08-01",
		Prompts:                prompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := agenttree.Revision(files)
	if err != nil {
		t.Fatal(err)
	}
	parsedTree, err := agenttree.Parse(files)
	if err != nil {
		t.Fatal(err)
	}
	selection := &engine.AgentSelection{
		Tree: parsedTree, LineupRevision: rev, Launch: agentbaseline.RoleLaunch,
		EffectiveEgress: []string{"api.anthropic.com:443"},
		VendorEffectiveEgress: map[domain.AgentVendor][]string{
			domain.AgentVendorClaude: {"api.anthropic.com:443"},
		},
		AttemptBudget: 30 * time.Minute, ExpiryMargin: 5 * time.Minute,
	}
	token, err := runnerio.NewSetupToken([]byte("sk-ant-" + "oat01-fixture-setup-token"))
	if err != nil {
		t.Fatal(err)
	}

	proof := &CordonAdapterProof{
		Store: st,
		Selection: func(context.Context) (*engine.AgentSelection, error) {
			return selection, nil
		},
		ReadToken: func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
			return token, nil
		},
		StateDir: root,
		SeedRoot: filepath.Join(root, "seeds"),
		Logger:   slog.New(slog.DiscardHandler),
	}
	retry, err := proof.ProveAtStart(ctx)
	if err != nil || !retry {
		t.Fatalf("ordinary ProveAtStart = (%v, %v), want (true, nil)", retry, err)
	}

	proof.RejectDeferred = true
	retry, err = proof.ProveAtStart(ctx)
	if err == nil || retry {
		t.Fatalf("provisional RejectDeferred ProveAtStart = (%v, %v), want (false, non-nil error)", retry, err)
	}

	reviewProvider, err := ReviewProviderFor(ctx, st, parsedTree, domain.RoleReviewer)
	if err != nil {
		t.Fatalf("ReviewProviderFor: %v", err)
	}
	reviewSpec := ReviewRole(domain.RoleReviewer, reviewProvider, RoutedReviewEndpoints(reviewProvider, ""))
	reviewSpec.PromptName = "rev"
	reviewSpec.PromptDigest = digestA
	if err := checkProvisionalCordonedReview(ctx, st, parsedTree, reviewSpec, now); err == nil {
		t.Fatal("checkProvisionalCordonedReview succeeded with no standing cordoned review conformance")
	}
	reviewAgent, err := engine.CheckReviewRole(ctx, st, parsedTree, agentbaseline.RoleLaunch, reviewSpec, "", now)
	if err != nil {
		t.Fatalf("CheckReviewRole: %v", err)
	}
	reviewLaunch, err := agentbaseline.RoleLaunch(domain.RoleReviewer)
	if err != nil {
		t.Fatalf("RoleLaunch: %v", err)
	}
	stage := reviewLaunch.Stage
	failedRow, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: reviewAgent.Adapter.Digest,
		RunnerClass:   domain.BackendCordonedHostProcess,
		Launch:        &stage,
		Outcome:       domain.ConformanceFailed,
		ProvedAt:      now,
	})
	if err != nil {
		t.Fatalf("NewAdapterConformance(failed): %v", err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(ctx, failedRow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkProvisionalCordonedReview(ctx, st, parsedTree, reviewSpec, now); err == nil {
		t.Fatal("checkProvisionalCordonedReview succeeded after ConformanceFailed row")
	}
	passedRow, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: reviewAgent.Adapter.Digest,
		RunnerClass:   domain.BackendCordonedHostProcess,
		Launch:        &stage,
		Outcome:       domain.ConformancePassed,
		ProvedCapabilities: domain.LaunchCapabilitiesProvableUnder(
			domain.BackendCordonedHostProcess,
			reviewLaunch.RequiredCapabilities(),
		),
		ProvedAt: now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("NewAdapterConformance(passed): %v", err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(ctx, passedRow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkProvisionalCordonedReview(ctx, st, parsedTree, reviewSpec, now); err != nil {
		t.Fatalf("checkProvisionalCordonedReview after ConformancePassed = %v, want nil", err)
	}
}
