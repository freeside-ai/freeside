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

	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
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

	// First on-demand pass runs immediately; a second within minInterval is throttled.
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

	// Once minInterval passes, a canceled request returns immediately without
	// canceling the daemon's janitor pass or withdrawing coverage.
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
	// Release the in-flight pass and let a second caller coalesce onto it so we
	// confirm the pass finishes cleanly and keeps janitor coverage active even
	// after the first caller canceled its request context.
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

func TestOnboardHostNewImageBuilderFailsClosedWithoutRebuild(t *testing.T) {
	t.Parallel()
	host := NewOnboardHost(t.Context(), OnboardHostConfig{})
	builder, err := host.NewImageBuilder(nil, io.Discard)
	if err != nil {
		t.Fatalf("NewImageBuilder(nil rebuild): %v", err)
	}
	if builder == nil {
		t.Fatal("NewImageBuilder(nil rebuild) returned nil; review passes require a non-nil builder")
	}
	if _, err := builder.Build(t.Context(), projectimage.Request{}); !errors.Is(err, ErrOnboardBuildNotConfigured) {
		t.Fatalf("Build without rebuild = %v, want ErrOnboardBuildNotConfigured", err)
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
	// Even after the first request is canceled (e.g. Ctrl-C), a rerun stays
	// refused until the first command finishes unwinding and calls done1.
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
		containerBin := filepath.Join(root, "bin", "container")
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
		rebuild := &engine.ProjectImageRebuild{BuildLimit: 1}
		memory := &engine.DaemonMemory{Store: st}
		running := engine.NewRunningWork()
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
			ContainerBin: containerBin,
			authority:    authority,
			keystore:     keystore,
			rawJanitor:   janitor,
			Closer:       orderedClaudeCloser,
		}

		host, sessions := composeOnboardSessions(
			t.Context(), dbPath, st, ExecutionConfigured, wiring, rebuild, memory, running, time.Now,
		)
		if host == nil {
			t.Fatal("composeOnboardSessions returned nil host for ExecutionConfigured")
		}
		if host.DBPath != dbPath || host.Store != st || host.Authority != authority || host.Keystore != keystore ||
			host.Janitor != janitor || host.Rebuild != rebuild || host.Memory != memory ||
			host.Running != running {
			t.Fatal("composeOnboardSessions wired wrong daemon resource pointer")
		}
		wantTempDir := filepath.Join(seedRoot, projectImageRebuildScratchDir)
		if host.StateDir != stateDir || host.CredentialsDir != credsDir ||
			host.ContainerPath != containerBin ||
			host.TempDir != wantTempDir {
			t.Fatalf("wired paths = (%q, %q, %q, %q), want (%q, %q, %q, %q)",
				host.StateDir, host.CredentialsDir, host.ContainerPath, host.TempDir,
				stateDir, credsDir, containerBin, wantTempDir)
		}
		if !slices.Equal(host.ServedRepos, []int64{101, 202}) {
			t.Fatalf("ServedRepos = %v, want [101 202]", host.ServedRepos)
		}
		group, ok := sessions.(sessionGroup)
		if !ok || len(group) != 2 || group[0] != host {
			t.Fatalf("sessions = %#v, want sessionGroup with host first", sessions)
		}

		// A failed start invokes closeStartupSessions with this same group:
		// host must cancel and join running onboarding before claudeWiring.Closer runs.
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

		// Without rebuild wiring, TempDir stays empty.
		noRebuildHost, _ := composeOnboardSessions(
			t.Context(), dbPath, st, ExecutionConfigured, wiring, nil, memory, running, time.Now,
		)
		if noRebuildHost.TempDir != "" || noRebuildHost.Rebuild != nil {
			t.Fatalf("without rebuild: TempDir=%q Rebuild=%v, want empty/nil", noRebuildHost.TempDir, noRebuildHost.Rebuild)
		}
		_ = noRebuildHost.Close(context.Background())

		// Non-configured execution returns no host and preserves claudeWiring.Closer.
		if h, s := composeOnboardSessions(t.Context(), dbPath, st, ExecutionPaused, wiring, rebuild, memory, running, time.Now); h != nil || s == nil {
			t.Fatalf("non-configured execution = (%v, %v), want (nil, closer)", h, s)
		}
		if h, s := composeOnboardSessions(t.Context(), dbPath, st, ExecutionConfigured, nil, rebuild, memory, running, time.Now); h != nil || s != nil {
			t.Fatalf("nil wiring = (%v, %v), want (nil, nil)", h, s)
		}
	})
}

func TestOnboardHostNewImageBuilderConstructsRealProjectImageBuilder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	stateDir := filepath.Join(root, "state")
	credsDir := filepath.Join(root, "credentials")
	seedRoot := filepath.Join(root, "seed")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Stub executables satisfy exec.LookPath in projectimage.New without ever
	// running git or container.
	gitBin := filepath.Join(binDir, "git")
	containerBin := filepath.Join(binDir, "container")
	for _, bin := range []string{gitBin, containerBin} {
		execfixture.Write(t, bin, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	}

	rebuild := &engine.ProjectImageRebuild{BuildLimit: 1}
	memory := &engine.DaemonMemory{Store: st}
	running := engine.NewRunningWork()
	wiring := &ClaudeComposition{
		served: ClaudeDriverConfig{
			StateRoot:      stateDir,
			CredentialsDir: credsDir,
			SeedRoot:       seedRoot,
		},
		ContainerBin: containerBin,
	}
	host, _ := composeOnboardSessions(
		t.Context(), dbPath, st, ExecutionConfigured, wiring, rebuild, memory, running, time.Now,
	)
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	host.GitPath = gitBin

	if host.NewBuilder != nil {
		t.Fatal("production OnboardHost must leave NewBuilder nil")
	}
	builder, err := host.NewImageBuilder(stubOnboardTokenSource{}, io.Discard)
	if err != nil {
		t.Fatalf("NewImageBuilder with real projectimage.New: %v", err)
	}
	gated, ok := builder.(gatedOnboardBuilder)
	if !ok {
		t.Fatalf("NewImageBuilder returned %T, want gatedOnboardBuilder", builder)
	}
	if _, ok := gated.builder.(*projectimage.Builder); !ok {
		t.Fatalf("gated builder wraps %T, want *projectimage.Builder", gated.builder)
	}
	info, err := os.Lstat(GitCredentialDir(credsDir))
	if err != nil {
		t.Fatalf("stat git credential dir: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("git credential dir mode = %v, want private 0700 dir", info.Mode())
	}

	missingDBHost := NewOnboardHost(t.Context(), OnboardHostConfig{
		Store:          st,
		Rebuild:        rebuild,
		Running:        running,
		Memory:         memory,
		StateDir:       stateDir,
		CredentialsDir: credsDir,
		GitPath:        gitBin,
		ContainerPath:  containerBin,
		TempDir:        filepath.Join(seedRoot, projectImageRebuildScratchDir),
	})
	t.Cleanup(func() { _ = missingDBHost.Close(context.Background()) })
	if _, err := missingDBHost.NewImageBuilder(stubOnboardTokenSource{}, io.Discard); !errors.Is(err, projectimage.ErrInvalidRequest) {
		t.Fatalf("NewImageBuilder without DBPath = %v, want projectimage.ErrInvalidRequest", err)
	}
}

type stubOnboardTokenSource struct{}

func (stubOnboardTokenSource) Token(context.Context, string) (publish.InstallationToken, error) {
	return publish.InstallationToken{}, errors.New("unused in builder construction test")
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
