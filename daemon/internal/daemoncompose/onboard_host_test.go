package daemoncompose

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestOnboardHostCloseCancelsAndJoinsRunningCommands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := NewOnboardHost(t.Context(), OnboardHostConfig{})
		cmdCtx, done, err := host.Begin(t.Context())
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}

		closed := make(chan error, 1)
		go func() {
			closed <- host.Close(context.Background())
		}()
		synctest.Wait()

		select {
		case <-cmdCtx.Done():
		default:
			t.Fatal("Close did not cancel the running onboarding command")
		}
		select {
		case err := <-closed:
			t.Fatalf("Close returned (%v) before the running command called done", err)
		default:
		}
		if _, _, err := host.Begin(t.Context()); !errors.Is(err, ErrOnboardHostClosing) {
			t.Fatalf("Begin after Close = %v, want ErrOnboardHostClosing", err)
		}

		done()
		synctest.Wait()
		if err := <-closed; err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

func TestOnboardHostRequestJanitorPassThrottlesAndIsolatesRequestCancel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stateDir, credsDir := filepath.Join(root, "state"), filepath.Join(root, "credentials")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	authority, err := publish.NewInstallationAuthorityStore(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeDocument(t.Context()); err != nil {
		t.Fatal(err)
	}
	ks, err := publish.NewKeystore(lock, credsDir)
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := publish.AppCredentials{
		Owner: "example", OwnerID: 42, Visibility: publish.AppVisibilityPublic,
		AppID: 91, Name: "Freeside Test", Slug: "freeside-test", ClientID: "Iv1.test", Key: key,
	}
	if err := ks.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeRegistration(t.Context(), app.Registration()); err != nil {
		t.Fatal(err)
	}

	var (
		listCalls   atomic.Int32
		blockPass   atomic.Bool
		passEntered = make(chan struct{}, 4)
		releasePass = make(chan struct{})
	)
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			listCalls.Add(1)
			if blockPass.Load() {
				passEntered <- struct{}{}
				<-releasePass
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
			return
		}
		http.NotFound(w, r)
	})))
	t.Cleanup(srv.Close)

	st := storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{})
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	janitor, err := publish.NewInstallationJanitor(
		ks, srv.Client(), srv.URL, authority, authority, recorder, recorder,
		time.Now, DefaultJanitorRemovalBound,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := janitor.RunScheduledPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !janitor.ActiveFor(91) {
		t.Fatal("janitor not active after initial pass")
	}

	clock := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	host := NewOnboardHost(t.Context(), OnboardHostConfig{
		Store:   st,
		Janitor: janitor,
		Now:     func() time.Time { return clock },
	})
	t.Cleanup(func() { _ = host.Close(context.Background()) })

	before := listCalls.Load()
	if err := host.RequestJanitorPass(t.Context(), 2*time.Second); err != nil {
		t.Fatalf("first RequestJanitorPass: %v", err)
	}
	if got := listCalls.Load() - before; got != 1 {
		t.Fatalf("list calls after first pass = %d, want 1", got)
	}
	clock = clock.Add(time.Second)
	if err := host.RequestJanitorPass(t.Context(), 2*time.Second); err != nil {
		t.Fatalf("throttled RequestJanitorPass: %v", err)
	}
	if got := listCalls.Load() - before; got != 1 {
		t.Fatalf("list calls during throttle window = %d, want still 1", got)
	}

	clock = clock.Add(2 * time.Second)
	blockPass.Store(true)
	reqCtx, cancelReq := context.WithCancel(t.Context())
	reqErr := make(chan error, 1)
	go func() {
		reqErr <- host.RequestJanitorPass(reqCtx, 2*time.Second)
	}()
	<-passEntered
	cancelReq()
	if err := <-reqErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled RequestJanitorPass = %v, want context.Canceled", err)
	}
	blockPass.Store(false)
	close(releasePass)
	if err := host.RequestJanitorPass(t.Context(), 2*time.Second); err != nil {
		t.Fatalf("coalesced RequestJanitorPass: %v", err)
	}
	if !janitor.ActiveFor(91) {
		t.Fatal("canceling an onboarding request withdrew the running daemon's janitor coverage")
	}
	if err := host.Close(context.Background()); err != nil {
		t.Fatalf("host.Close: %v", err)
	}
}

func TestOnboardHostBeginRefusesConcurrentCommand(t *testing.T) {
	t.Parallel()
	host := NewOnboardHost(t.Context(), OnboardHostConfig{})
	t.Cleanup(func() { _ = host.Close(context.Background()) })

	req1Ctx, cancel1 := context.WithCancel(t.Context())
	cmd1Ctx, done1, err := host.Begin(req1Ctx)
	if err != nil {
		t.Fatalf("first Begin: %v", err)
	}
	if _, _, err := host.Begin(t.Context()); !errors.Is(err, ErrOnboardBusy) {
		t.Fatalf("concurrent Begin = %v, want ErrOnboardBusy", err)
	}
	cancel1()
	<-cmd1Ctx.Done()
	if _, _, err := host.Begin(t.Context()); !errors.Is(err, ErrOnboardBusy) {
		t.Fatalf("Begin while first command unwinds = %v, want ErrOnboardBusy", err)
	}

	done1()
	_, done2, err := host.Begin(t.Context())
	if err != nil {
		t.Fatalf("Begin after first done: %v", err)
	}
	done2()
}

func TestComposeOnboardSessionsWiresFieldsAndCloseOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		dbPath := filepath.Join(root, "freeside.db")
		stateDir := filepath.Join(root, "state")
		credsDir := filepath.Join(root, "creds")
		seedRoot := filepath.Join(root, "seed")
		st := storetest.Open(t, dbPath, store.Options{})

		var claudeClosed atomic.Bool
		claudeCloser := &recordingSessionCloser{}
		orderedClaudeCloser := sessionCloserFunc(func(ctx context.Context) error {
			claudeClosed.Store(true)
			return claudeCloser.Close(ctx)
		})
		authority := &publish.InstallationAuthorityStore{}
		keystore := &publish.Keystore{}
		janitor := &publish.InstallationJanitor{}
		wiring := &ClaudeComposition{
			served: ClaudeDriverConfig{
				StateRoot:      stateDir,
				CredentialsDir: credsDir,
				SeedRoot:       seedRoot,
				Served: []ServedProject{
					{ProjectID: "p1", Repo: "example/one", RepositoryID: 101, BaseRef: "main"},
					{ProjectID: "p2", Repo: "example/two", RepositoryID: 202, BaseRef: "main"},
				},
			},
			authority:  authority,
			keystore:   keystore,
			rawJanitor: janitor,
			Closer:     orderedClaudeCloser,
		}

		host, sessions := composeOnboardSessions(
			t.Context(), st, ExecutionConfigured, wiring, time.Now,
		)
		if host == nil {
			t.Fatal("composeOnboardSessions returned nil host for ExecutionConfigured")
		}
		if host.Store != st || host.Authority != authority || host.Keystore != keystore ||
			host.Janitor != janitor {
			t.Fatal("composeOnboardSessions wired wrong daemon resource pointer")
		}
		if host.StateDir != stateDir || host.CredentialsDir != credsDir {
			t.Fatalf("wired paths = (%q, %q), want (%q, %q)", host.StateDir, host.CredentialsDir, stateDir, credsDir)
		}
		if !slices.Equal(host.ServedRepos, []int64{101, 202}) {
			t.Fatalf("ServedRepos = %v, want [101 202]", host.ServedRepos)
		}
		host.AddServedRepository(303)
		if !host.ServesRepository(303) || !host.ServesRepository(101) {
			t.Fatal("onboarding guard dropped a repository the daemon serves or began serving")
		}
		group, ok := sessions.(sessionGroup)
		if !ok || len(group) != 3 || group[0] != SessionCloser(wiring.janitor) || group[1] != host {
			t.Fatalf("sessions = %#v, want the janitor's token revoke first, then the host", sessions)
		}

		cmdCtx, done, err := host.Begin(t.Context())
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		closeDone := make(chan error, 1)
		go func() {
			closeDone <- closeStartupSessions(false, sessions, func() {})
		}()
		synctest.Wait()
		select {
		case <-cmdCtx.Done():
		default:
			t.Fatal("closeStartupSessions did not cancel running onboarding command")
		}
		if claudeClosed.Load() {
			t.Fatal("claudeWiring.Closer ran before onboarding command returned")
		}
		done()
		synctest.Wait()
		if err := <-closeDone; err != nil {
			t.Fatalf("closeStartupSessions: %v", err)
		}
		if !claudeClosed.Load() || claudeCloser.calls != 1 {
			t.Fatalf("claudeWiring.Closer calls = %d, want 1 after host joined", claudeCloser.calls)
		}

		if h, s := composeOnboardSessions(t.Context(), st, ExecutionPaused, wiring, time.Now); h != nil || s == nil {
			t.Fatalf("non-configured execution = (%v, %v), want (nil, closer)", h, s)
		}
		if h, s := composeOnboardSessions(t.Context(), st, ExecutionConfigured, nil, time.Now); h != nil || s != nil {
			t.Fatalf("nil wiring = (%v, %v), want (nil, nil)", h, s)
		}
	})
}

type sessionCloserFunc func(context.Context) error

func (f sessionCloserFunc) Close(ctx context.Context) error { return f(ctx) }

func TestOnboardHostCommandEndsWithTheDaemonContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		parent, cancelParent := context.WithCancel(t.Context())
		host := NewOnboardHost(parent, OnboardHostConfig{})
		cmdCtx, done, err := host.Begin(t.Context())
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		cancelParent()
		synctest.Wait()
		select {
		case <-cmdCtx.Done():
		default:
			t.Fatal("ending the daemon context did not cancel the running onboarding command")
		}
		done()
		if err := host.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
