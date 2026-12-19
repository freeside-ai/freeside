package daemonshell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type slowCloser struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *slowCloser) Close(context.Context) error {
	c.once.Do(func() { close(c.entered) })
	<-c.release
	return nil
}

func newSlowCloser() *slowCloser {
	return &slowCloser{entered: make(chan struct{}), release: make(chan struct{})}
}

func newTeardownDaemon(t *testing.T, closer SessionCloser) *Shell {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	return &Shell{
		store:         st,
		server:        &http.Server{ReadHeaderTimeout: time.Second},
		cancel:        func() {},
		sessionCloser: closer,
	}
}

func TestCloseWaitsOutTheCredentialBearingTeardown(t *testing.T) {
	t.Parallel()
	closer := newSlowCloser()
	d := newTeardownDaemon(t, closer)

	done := make(chan error, 1)
	go func() { done <- d.Close() }()
	<-closer.entered
	select {
	case err := <-done:
		t.Fatalf("Close returned (%v) while the session teardown was still running; "+
			"plan §5.2 forbids a finite grace on a credential-bearing lease", err)
	case <-time.After(2 * time.Second):
	}

	close(closer.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Close did not return after the session teardown finished")
	}
}

func TestClosePropagatesATeardownFailure(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("lease release refused")
	d := newTeardownDaemon(t, closerFunc(func(context.Context) error { return sentinel }))
	if err := d.Close(); !errors.Is(err, sentinel) {
		t.Fatalf("Close err = %v, want the closer's own error", err)
	}
}

func TestServeMarksOnlyCompletedShutdownClean(t *testing.T) {
	t.Parallel()
	fault := errors.New("serve fault")
	for _, tc := range []struct {
		name  string
		exit  error
		clean bool
	}{
		{"signal", nil, true},
		{"requested restart", ErrRestartRequested, true},
		{"http failure", fault, false},
		{"recompose", ErrStartRecovery, false},
		{"plain close", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "store.db")
			st := storetest.Open(t, path, store.Options{})
			at := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
			build := domain.Digest("sha256:" + strings.Repeat("a", 64))
			if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
				_, _, err := tx.RecordDaemonStart(t.Context(), at, build)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			s := New(Parts{
				Store: st, StartedAt: at, Now: func() time.Time { return at.Add(time.Minute) },
				Server: &http.Server{ReadHeaderTimeout: time.Second}, Cancel: func() {},
			})
			if tc.exit == nil && !tc.clean {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				want := tc.exit
				if tc.exit == nil || errors.Is(tc.exit, ErrStartRecovery) {
					cancel(tc.exit)
					want = nil
				} else {
					s.errs <- tc.exit
				}
				if err := Serve(ctx, func() { cancel(nil) }, s); !errors.Is(err, want) {
					t.Fatalf("Serve = %v, want %v", err, want)
				}
			}
			reopened := storetest.Open(t, path, store.Options{})
			if err := reopened.Read(t.Context(), func(tx *store.ReadTx) error {
				starts, err := tx.RecentDaemonStarts(t.Context())
				if err == nil && (len(starts) != 1 || starts[0].StoppedCleanly != tc.clean) {
					t.Fatalf("starts = %v, want clean %t", starts, tc.clean)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestServeReturnsARequestedRestart(t *testing.T) {
	t.Parallel()
	d := newTeardownDaemon(t, nil)
	d.errs = make(chan error, 1)
	d.RequestRestart()
	d.RequestRestart()
	if err := Serve(t.Context(), func() {}, d); !errors.Is(err, ErrRestartRequested) {
		t.Fatalf("Serve = %v, want ErrRestartRequested", err)
	}

	sentinel := errors.New("lease release refused")
	failing := newTeardownDaemon(t, closerFunc(func(context.Context) error { return sentinel }))
	failing.errs = make(chan error, 1)
	failing.RequestRestart()
	if err := Serve(t.Context(), func() {}, failing); !errors.Is(err, sentinel) || errors.Is(err, ErrRestartRequested) {
		t.Fatalf("Serve = %v, want only the teardown failure", err)
	}
}

type closerFunc func(context.Context) error

func (f closerFunc) Close(ctx context.Context) error { return f(ctx) }

const (
	wedgedTeardownEnv    = "FREESIDE_WEDGED_TEARDOWN_HELPER"
	teardownReadyMarker  = "freeside-test: signals armed"
	teardownWedgedMarker = "freeside-test: teardown wedged"
	teardownDoneMarker   = "freeside-test: teardown returned"
)

func TestASecondSignalTerminatesAWedgedTeardown(t *testing.T) {
	t.Parallel()
	if os.Getenv(wedgedTeardownEnv) == "1" {
		runWedgedTeardownHelper(t)
		return
	}

	cmd := exec.Command( //nolint:gosec // G204: the test reexecutes its own binary with a fixed -test.run filter.
		os.Args[0], "-test.run=^TestASecondSignalTerminatesAWedgedTeardown$",
	)
	cmd.Env = append(os.Environ(), wedgedTeardownEnv+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	awaitMarker(t, lines, teardownReadyMarker)
	signalHelper(t, cmd, "first")
	awaitMarker(t, lines, teardownWedgedMarker)
	signalHelper(t, cmd, "second")

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case <-waited: //nolint:errcheck // The exit status is checked below through cmd.ProcessState.
	case <-time.After(30 * time.Second):
		t.Fatal("helper survived a second SIGTERM during teardown; the signal was swallowed")
	}
	if cmd.ProcessState.Success() {
		t.Fatalf("helper exited cleanly (%v); a signalled stop must not report success", cmd.ProcessState)
	}
}

func runWedgedTeardownHelper(t *testing.T) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	d := newTeardownDaemon(t, closerFunc(func(context.Context) error {
		fmt.Println(teardownWedgedMarker)
		select {}
	}))
	fmt.Println(teardownReadyMarker)
	_ = Serve(ctx, stop, d)
	fmt.Println(teardownDoneMarker)
}

func awaitMarker(t *testing.T, lines <-chan string, marker string) {
	t.Helper()
	deadline := time.After(60 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("helper output ended before %q", marker)
			}
			if strings.Contains(line, teardownDoneMarker) {
				t.Fatalf("helper completed teardown on its own while waiting for %q", marker)
			}
			if strings.Contains(line, marker) {
				return
			}
		case <-deadline:
			t.Fatalf("helper never printed %q", marker)
		}
	}
}

func signalHelper(t *testing.T, cmd *exec.Cmd, which string) {
	t.Helper()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send %s SIGTERM: %v", which, err)
	}
}
