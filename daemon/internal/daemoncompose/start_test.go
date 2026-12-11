package daemoncompose

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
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
