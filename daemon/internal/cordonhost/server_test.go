package cordonhost

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// shortDir is a directory short enough to hold a Unix socket, which
// t.TempDir's paths can outgrow. The cleanup removes only the directory
// MkdirTemp created.
func shortDir(t *testing.T) string {
	t.Helper()
	created, err := os.MkdirTemp("", "ch")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	dir, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// cordonedConfiguration is the hello's list of a launcher that launches only
// the cordoned class.
func cordonedConfiguration() []configurationBody {
	return []configurationBody{{RunnerClass: domain.BackendCordonedHostProcess, Digest: digestOf("config")}}
}

// fakeServed stands in for a backend and its suite.
type fakeServed struct {
	// class is the cordoned one when empty.
	class        domain.RunnerBackendClass
	digest       domain.Digest
	launch       func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	check        func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error)
	recover      func(context.Context, cordon.RecoverRequest) (cordon.RecoveryResult, error)
	recoverCheck func(context.Context, cordon.CheckRecoverRequest) (cordon.CheckResult, error)
	export       func(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	full         func(context.Context) error
	hold         func(context.Context, string) (*cordon.DeviceHold, error)
	leftovers    func(context.Context) (cordon.Leftovers, error)
	message      func(ctx context.Context, runID string, ordinal int64, commandID, text string) error
	read         func(context.Context, string, int64, int) ([]byte, error)
	// facts, when set, replace a host's that holds no approval.
	facts func() (cordon.HostFacts, error)

	mu       sync.Mutex
	launches int
	detached bool
}

func (f *fakeServed) Class() domain.RunnerBackendClass {
	return cmp.Or(f.class, domain.BackendCordonedHostProcess)
}

func (f *fakeServed) Launch(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
	f.mu.Lock()
	f.launches++
	f.mu.Unlock()
	return f.launch(ctx, req)
}

func (f *fakeServed) Check(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
	return f.check(ctx, req)
}

func (f *fakeServed) RecoverCheck(ctx context.Context, req cordon.CheckRecoverRequest) (cordon.CheckResult, error) {
	return f.recoverCheck(ctx, req)
}

func (f *fakeServed) Started(context.Context, string) (bool, error) { return true, nil }
func (f *fakeServed) DeviceHold(ctx context.Context, runID string) (*cordon.DeviceHold, error) {
	return f.hold(ctx, runID)
}

func (f *fakeServed) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	return f.read(ctx, runID, offset, maxBytes)
}

func (f *fakeServed) Leftovers(ctx context.Context) (cordon.Leftovers, error) {
	return f.leftovers(ctx)
}
func (f *fakeServed) RequestCancellation(context.Context, string) error { return nil }
func (f *fakeServed) SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error {
	return f.message(ctx, runID, ordinal, commandID, text)
}

func (f *fakeServed) Recover(ctx context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
	return f.recover(ctx, req)
}

func (f *fakeServed) Export(ctx context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
	return f.export(ctx, req)
}

func (f *fakeServed) ReleaseFinished(context.Context, []string) error { return nil }
func (f *fakeServed) Detach() {
	f.mu.Lock()
	f.detached = true
	f.mu.Unlock()
}

func (f *fakeServed) HostFacts() (cordon.HostFacts, error) {
	if f.facts != nil {
		return f.facts()
	}
	return cordon.HostFacts{DesktopSession: true}, nil
}
func (f *fakeServed) ConfigurationDigest() domain.Digest   { return f.digest }
func (f *fakeServed) Full(ctx context.Context) error       { return f.full(ctx) }
func (f *fakeServed) ProbeBeforeJob(context.Context) error { return nil }

type countingSeeder struct {
	mu    sync.Mutex
	calls int
}

func (s *countingSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "README"), []byte("the base\n"), 0o600)
}

type collectingRecorder struct {
	mu      sync.Mutex
	records []domain.BackendConformance
	err     error
}

func (r *collectingRecorder) RecordBackendConformance(_ context.Context, record domain.BackendConformance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.records = append(r.records, record)
	return nil
}

type testLauncher struct {
	server *Server
	socket string
	seeds  string
	log    *syncBuffer
	mu     sync.Mutex
	seen   []kind
	// pressure is the level the launcher reads, or pressureErr its failure.
	pressure    cordon.MemoryPressure
	pressureErr error
}

func (s *testLauncher) setPressure(level cordon.MemoryPressure, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pressure, s.pressureErr = level, err
}

func (s *testLauncher) readPressure() (cordon.MemoryPressure, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pressure, s.pressureErr
}

func (s *testLauncher) kinds() []kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func serve(t *testing.T, build string, fakes ...*fakeServed) *testLauncher {
	t.Helper()
	var backends []served
	for _, f := range fakes {
		backends = append(backends, f)
	}
	dir := shortDir(t)
	s := &testLauncher{
		socket: filepath.Join(dir, "l.sock"), seeds: filepath.Join(dir, "seeds"), log: &syncBuffer{},
		pressure: cordon.MemoryPressureNormal,
	}
	server, err := newServer(build, backends, Account{Name: "run", UID: 501}, s.seeds, slog.New(slog.NewTextHandler(s.log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	server.awake.prevent = func() (func() error, error) { return func() error { return nil }, nil }
	server.readPressure = s.readPressure
	server.onFrame = func(k kind) {
		s.mu.Lock()
		s.seen = append(s.seen, k)
		s.mu.Unlock()
	}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(server.Close)
	s.server = server
	return s
}

func newTestClient(t *testing.T, socket, build string, seeder cordon.Seeder, rec cordon.ConformanceRecorder) *Client {
	t.Helper()
	c, err := NewClient(ClientConfig{Socket: socket, Build: build, Seeder: seeder, Recorder: rec, ScratchRoot: t.TempDir(), ExportRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Detach)
	return c
}

// fixtureToken is a setup token's shape, split so no tracked line matches
// the credential rules (scripts/check-credential-literals.sh).
const fixtureToken = "sk-ant-" + "oat01-cordonhost-fixture-0123456789abcdefghijklmnopqrstuvwxyz"

func launchRequest(t *testing.T, runID string) cordon.LaunchRequest {
	t.Helper()
	token, err := ward.NewSetupToken([]byte(fixtureToken))
	if err != nil {
		t.Fatal(err)
	}
	return cordon.LaunchRequest{
		Class: domain.BackendCordonedHostProcess, RunID: runID, Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Prompt: []byte("the prompt"), Args: []string{"-p"}, Token: token,
	}
}

func checkRequest(runID string) cordon.CheckRequest {
	return cordon.CheckRequest{
		Class: domain.BackendCordonedHostProcess, RunID: runID, Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Argv: []string{"make", "test"}, MaxOutputBytes: 1 << 10,
	}
}

func digestOf(s string) domain.Digest { return domain.Digest(contentaddr.Sum([]byte(s))) }

// TestHelloEndsWithItsContext: a launcher that accepts and never answers
// holds the hello only until the caller's context ends.
func TestHelloEndsWithItsContext(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(shortDir(t), "silent.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	read := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			read <- err
			return
		}
		defer func() { _ = conn.Close() }()
		_, err = readFrame(conn, true)
		read <- err
		// Silent: wait for the client to close its end.
		_, _ = readFrame(conn, false)
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := newTestClient(t, socket, "build-a", &countingSeeder{}, &collectingRecorder{})
	hello := make(chan error, 1)
	go func() {
		_, err := c.Hello(ctx)
		hello <- err
	}()
	if err := <-read; err != nil {
		t.Fatalf("the launcher's read of the hello: %v", err)
	}
	cancel()
	if err := <-hello; !errors.Is(err, context.Canceled) {
		t.Fatalf("Hello against a silent launcher = %v; want context.Canceled", err)
	}
}

// TestHelloCarriesTheMemoryPressureLevel: each hello carries the level the
// launcher reads then, whatever it is, and none when the read fails, which
// leaves the host's facts as they are.
func TestHelloCarriesTheMemoryPressureLevel(t *testing.T) {
	t.Parallel()
	s := serve(t, "build", &fakeServed{digest: digestOf("config")})
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	hello := func() Hello {
		t.Helper()
		h, err := c.Hello(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if h.Facts == nil {
			t.Fatal("the hello carries no host facts")
		}
		return h
	}
	for _, level := range []cordon.MemoryPressure{0, 1, 2, 4} {
		s.setPressure(level, nil)
		if got := hello().MemoryPressure; got == nil || *got != level {
			t.Fatalf("level = %v, want %d", got, level)
		}
	}
	s.setPressure(cordon.MemoryPressureNormal, errors.New("no such sysctl"))
	if got := hello().MemoryPressure; got != nil {
		t.Fatalf("level after a failed read = %d, want none", *got)
	}
	if !strings.Contains(s.log.String(), "no such sysctl") {
		t.Fatal("the launcher didn't log the failed read")
	}
}

// TestBuildsRefuseEachOtherAtTheHello shows a client and a launcher of
// different builds each refuse the other before a launch frame, and so the
// token, crosses, and before the client seeds anything.
func TestBuildsRefuseEachOtherAtTheHello(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	s := serve(t, "build-b", backend)
	seeder := &countingSeeder{}
	c := newTestClient(t, s.socket, "build-a", seeder, &collectingRecorder{})
	_, err := c.Launch(t.Context(), launchRequest(t, "run-1"))
	wantMismatch(t, err, "build-b")
	if got := s.kinds(); !slices.Equal(got, []kind{kindHello}) {
		t.Fatalf("the launcher read %v, want the hello alone", got)
	}
	if backend.launches != 0 || seeder.calls != 0 {
		t.Fatalf("launched %d and seeded %d times", backend.launches, seeder.calls)
	}

	// The launcher answers with its build and nothing else of its own.
	conn, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := writeFrame(conn, frame{Kind: kindHello, Hello: &helloBody{Build: "build-a"}}); err != nil {
		t.Fatal(err)
	}
	f, err := readFrame(conn, false)
	if err != nil || f.Kind != kindHello || !reflect.DeepEqual(f.Hello, &helloBody{Build: "build-b"}) {
		t.Fatalf("the launcher answered %+v, %v; want a hello with its build alone", f, err)
	}
	if _, err := readFrame(conn, false); !errors.Is(err, io.EOF) {
		t.Fatalf("after its hello the launcher sent %v, want the connection closed", err)
	}

	// Launchers the client refuses itself: it sends nothing after the hellos.
	full := helloBody{Build: "build-b", Configurations: cordonedConfiguration(), Account: &Account{Name: "run", UID: 501}}
	long := full
	long.Build = strings.Repeat("b", maxText+1)
	for _, tc := range []struct {
		name   string
		answer frame
		build  string
	}{
		{"a full hello of another build", frame{Kind: kindHello, Hello: &full}, "build-b"},
		{"a build past the text bound", frame{Kind: kindHello, Hello: &long}, strings.Repeat("b", maxText)},
		{"a hello with no build", frame{Kind: kindHello, Hello: &helloBody{}}, ""},
		{"an older launcher's refusal", frame{Kind: kindReply, Reply: &replyBody{
			Error: encodeError(fmt.Errorf("%w: the launcher is build-b", ErrBuildMismatch)),
		}}, ""},
	} {
		socket, next := answeringLauncher(t, tc.answer)
		c = newTestClient(t, socket, "build-a", seeder, &collectingRecorder{})
		_, err := c.Launch(t.Context(), launchRequest(t, "run-1"))
		if tc.answer.Kind == kindReply {
			if !errors.Is(err, ErrBuildMismatch) || errors.As(err, new(*BuildMismatchError)) {
				t.Fatalf("%s: Launch = %v, want a mismatch that names no build", tc.name, err)
			}
		} else {
			wantMismatch(t, err, tc.build)
		}
		if err := <-next; err == nil {
			t.Fatalf("%s: the client sent a frame after refusing the launcher's hello", tc.name)
		}
	}
	if seeder.calls != 0 {
		t.Fatalf("seeded %d times", seeder.calls)
	}
}

// wantMismatch fails unless err names launcher as the other build.
func wantMismatch(t *testing.T, err error, launcher string) {
	t.Helper()
	var mismatch *BuildMismatchError
	if !errors.As(err, &mismatch) || !errors.Is(err, ErrBuildMismatch) ||
		mismatch.Launcher != launcher || mismatch.Client != "build-a" {
		t.Fatalf("error = %v, want a mismatch that names %q", err, launcher)
	}
}

// answeringLauncher answers one client's hello with answer and reports how its read
// of a second frame ended.
func answeringLauncher(t *testing.T, answer frame) (string, <-chan error) {
	t.Helper()
	socket := filepath.Join(shortDir(t), "raw.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	next := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			next <- err
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := readFrame(conn, true); err != nil {
			next <- err
			return
		}
		_ = writeFrame(conn, answer)
		_, err = readFrame(conn, false)
		next <- err
	}()
	return socket, next
}

// TestServedLaunchSeedsFromTheConnection shows the launch the backend gets
// seeds from what the client streamed, carries the token, and returns a
// failed end's transcript to the client; the staged seed is gone after,
// and the launcher's log holds no token.
func TestServedLaunchSeedsFromTheConnection(t *testing.T) {
	t.Parallel()
	runs := t.TempDir()
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
		if string(req.Token.Reveal()) != fixtureToken {
			return cordon.LaunchResult{}, errors.New("the token did not arrive")
		}
		worktree := filepath.Join(runs, req.RunID)
		if err := req.Seeder.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.BaseSHA, worktree); err != nil {
			return cordon.LaunchResult{}, err
		}
		if got, err := os.ReadFile(filepath.Join(worktree, "README")); err != nil || string(got) != "the base\n" { //nolint:gosec // G304: the test's own worktree
			return cordon.LaunchResult{}, fmt.Errorf("the seed: %q, %w", got, err)
		}
		transcript := filepath.Join(runs, "transcript")
		if err := os.WriteFile(transcript, []byte("it failed\n"), 0o600); err != nil {
			return cordon.LaunchResult{}, err
		}
		return cordon.LaunchResult{
			ExitCode: 3, EndedBy: cordon.EndedByExited, TranscriptPath: transcript,
			StderrPath: filepath.Join(runs, "absent"),
		}, nil
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	res, err := c.Launch(t.Context(), launchRequest(t, "run-1"))
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if res.EndedBy != cordon.EndedByExited || res.ExitCode != 3 {
		t.Fatalf("result %+v", res)
	}
	if got, err := os.ReadFile(res.TranscriptPath); err != nil || string(got) != "it failed\n" {
		t.Fatalf("transcript %q, %v", got, err)
	}
	if _, err := os.Lstat(res.StderrPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an absent stderr arrived: %v", err)
	}
	if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
		t.Fatalf("the seed root keeps %v, %v", entries, err)
	}
	if strings.Contains(s.log.String(), fixtureToken) {
		t.Fatal("the launcher's log holds the token")
	}
	// Releasing the run removes the client's copy.
	if err := c.ReleaseFinished(t.Context(), []string{"run-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(res.TranscriptPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the released run's transcript stayed: %v", err)
	}
}

// TestServedLaunchCarriesItsClass shows the launcher hands a launch to the
// backend of the class the client launched, the cordoned one for a frame
// that omits it; that a class it serves no backend for is refused with
// nothing launched; and that the client sends no launch without a class.
func TestServedLaunchCarriesItsClass(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got []domain.RunnerBackendClass
	serving := func(class domain.RunnerBackendClass) *fakeServed {
		fake := &fakeServed{class: class, digest: digestOf(string(class))}
		fake.launch = func(_ context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
			mu.Lock()
			defer mu.Unlock()
			if req.Class != class {
				t.Errorf("the %s backend was handed a launch of class %s", class, req.Class)
			}
			got = append(got, req.Class)
			return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
		}
		return fake
	}
	s := serve(t, "build", serving(domain.BackendCordonedHostProcess), serving(domain.BackendUncordonedSimulatorHostProcess))
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	if _, err := c.Launch(t.Context(), launchRequest(t, "run-cordoned")); err != nil {
		t.Fatalf("cordoned Launch: %v", err)
	}
	simulator := launchRequest(t, "run-simulator")
	simulator.Class = domain.BackendUncordonedSimulatorHostProcess
	if _, err := c.Launch(t.Context(), simulator); err != nil {
		t.Fatalf("Simulator Launch: %v", err)
	}
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess, "",
	} {
		refused := launchRequest(t, "run-refused")
		refused.Class = class
		if _, err := c.Launch(t.Context(), refused); err == nil {
			t.Fatalf("Launch of class %q succeeded on a launcher serving no backend for it", class)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []domain.RunnerBackendClass{domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess}
	if !slices.Equal(got, want) {
		t.Fatalf("the backends launched %v, want %v", got, want)
	}
}

// TestServedCheckCarriesItsClass is TestServedLaunchCarriesItsClass for a
// check: a class nothing serves is refused by the launcher, and a class that
// doesn't run under the cordon before the client sends anything.
func TestServedCheckCarriesItsClass(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got []domain.RunnerBackendClass
	serving := func(class domain.RunnerBackendClass) *fakeServed {
		fake := &fakeServed{class: class, digest: digestOf(string(class))}
		fake.check = func(_ context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
			mu.Lock()
			defer mu.Unlock()
			if req.Class != class {
				t.Errorf("the %s backend was handed a check of class %s", class, req.Class)
			}
			got = append(got, req.Class)
			return cordon.CheckResult{EndedBy: cordon.EndedByExited}, nil
		}
		return fake
	}
	s := serve(t, "build", serving(domain.BackendCordonedHostProcess), serving(domain.BackendUncordonedSimulatorHostProcess))
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	for _, row := range []struct {
		class domain.RunnerBackendClass
		ok    bool
	}{
		{domain.BackendCordonedHostProcess, true},
		{domain.BackendUncordonedSimulatorHostProcess, true},
		{domain.BackendUncordonedDesktopHostProcess, false},
		{"", false},
	} {
		req := checkRequest("check-" + string(row.class))
		req.Class = row.class
		if _, err := c.Check(t.Context(), req); (err == nil) != row.ok {
			t.Fatalf("Check of class %q = %v, want it run: %v", row.class, err, row.ok)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []domain.RunnerBackendClass{domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess}
	if !slices.Equal(got, want) {
		t.Fatalf("the backends checked %v, want %v", got, want)
	}
	// A cordoned check's frame names no class.
	body, err := json.Marshal(checkBody{RunnerClass: wireClass(domain.BackendCordonedHostProcess)})
	if err != nil || strings.Contains(string(body), "runner_class") {
		t.Fatalf("a cordoned check's frame = %s, %v", body, err)
	}
}

// fifoSeeder seeds a tree holding a named pipe, which no seed carries.
type fifoSeeder struct{}

func (fifoSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("the base\n"), 0o600); err != nil {
		return err
	}
	return syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600)
}

// TestALaunchWhoseSeedFailsToSendEnds shows a seed the client can't finish
// sending ends the launch at once, with no launch on the launcher and no
// seed left staged, instead of each side waiting on the other.
func TestALaunchWhoseSeedFailsToSendEnds(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		return cordon.LaunchResult{}, errors.New("a launch whose seed never arrived started")
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", fifoSeeder{}, &collectingRecorder{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Launch(t.Context(), launchRequest(t, "run-1"))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, cordon.ErrDetached) || !strings.Contains(err.Error(), "seed") {
			t.Fatalf("Launch = %v, want the seed's refusal", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Launch still waits after its seed failed to send")
	}
	if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
		t.Fatalf("the seed root keeps %v, %v", entries, err)
	}
}

// TestALaunchEndsOnlyOnItsCancellation shows a client that detaches leaves
// its launch running on the launcher, and one whose context ends cancels
// it.
func TestALaunchEndsOnlyOnItsCancellation(t *testing.T) {
	t.Parallel()
	started := make(chan *connection, 1)
	release := make(chan struct{})
	backend := &fakeServed{digest: digestOf("config")}
	canceledEarly := make(chan bool, 1)
	backend.launch = func(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
		conn, _ := ctx.Value(connKey{}).(*connection)
		started <- conn
		if req.RunID == "run-canceled" {
			<-ctx.Done()
			return cordon.LaunchResult{EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
		}
		select {
		case <-release:
			canceledEarly <- ctx.Err() != nil
			return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
		case <-ctx.Done():
			return cordon.LaunchResult{EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
		}
	}
	s := serve(t, "build", backend)

	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Launch(t.Context(), launchRequest(t, "run-detached"))
		done <- err
	}()
	conn := <-started
	c.Detach()
	if err := <-done; !errors.Is(err, cordon.ErrDetached) {
		t.Fatalf("a detached Launch = %v, want ErrDetached", err)
	}
	<-conn.gone
	close(release)
	if <-canceledEarly {
		t.Fatal("a client that detached canceled its launch")
	}

	c = newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		res, err := c.Launch(ctx, launchRequest(t, "run-canceled"))
		if err == nil && res.EndedBy != cordon.EndedByCanceled {
			err = fmt.Errorf("ended %s", res.EndedBy)
		}
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a canceled Launch: %v", err)
	}
}

// TestRecordsCrossToTheClientsRecorder shows each record the launcher's
// suite writes reaches the client's recorder, and one the client refuses,
// bound to another digest or failing in its recorder, fails the host's
// record step.
func TestRecordsCrossToTheClientsRecorder(t *testing.T) {
	t.Parallel()
	digest := digestOf("config")
	var boundTo domain.Digest
	backend := &fakeServed{digest: digest}
	backend.full = func(ctx context.Context) error {
		for _, outcome := range []domain.ConformanceOutcome{domain.ConformanceSuperseded, domain.ConformancePassed} {
			in := domain.BackendConformanceInput{
				Backend: domain.BackendCordonedHostProcess, Outcome: outcome, ConfigurationDigest: boundTo, ProvedAt: time.Now(),
			}
			if outcome == domain.ConformancePassed {
				in.Capabilities = domain.CordonedCapabilities()
			}
			record, err := domain.NewBackendConformance(in)
			if err != nil {
				return err
			}
			if err := ConnectionRecorder().RecordBackendConformance(ctx, record); err != nil {
				return fmt.Errorf("%w: %w", cordon.ErrConformanceRecord, err)
			}
		}
		return nil
	}
	s := serve(t, "build", backend)

	boundTo = digest
	rec := &collectingRecorder{}
	if err := newTestClient(t, s.socket, "build", &countingSeeder{}, rec).Suite(domain.BackendCordonedHostProcess).Full(t.Context()); err != nil {
		t.Fatalf("Full: %v", err)
	}
	if len(rec.records) != 2 || rec.records[1].Outcome != domain.ConformancePassed || rec.records[1].ConfigurationDigest != digest {
		t.Fatalf("recorded %+v", rec.records)
	}

	boundTo = digestOf("another")
	rec = &collectingRecorder{}
	if err := newTestClient(t, s.socket, "build", &countingSeeder{}, rec).Suite(domain.BackendCordonedHostProcess).Full(t.Context()); !errors.Is(err, cordon.ErrConformanceRecord) {
		t.Fatalf("Full with another digest's record = %v, want ErrConformanceRecord", err)
	}
	if len(rec.records) != 0 {
		t.Fatalf("recorded another digest's record: %+v", rec.records)
	}

	boundTo = digest
	rec = &collectingRecorder{err: errors.New("the store is gone")}
	err := newTestClient(t, s.socket, "build", &countingSeeder{}, rec).Suite(domain.BackendCordonedHostProcess).Full(t.Context())
	if !errors.Is(err, cordon.ErrConformanceRecord) || !strings.Contains(err.Error(), "the store is gone") {
		t.Fatalf("Full with a failing recorder = %v", err)
	}
}

// TestAPassNamesItsLauncherAndWhetherItEnded: every hello of one launcher
// process carries one name and another process's carries another, and a pass
// its launcher left unanswered is told from one it answered with a failure.
func TestAPassNamesItsLauncherAndWhetherItEnded(t *testing.T) {
	t.Parallel()
	failed := &cordon.ConformanceFailure{Check: "read", Reason: "the probe read it"}
	backend := &fakeServed{digest: digestOf("config")}
	backend.full = func(context.Context) error { return failed }
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	if err := c.Suite(domain.BackendCordonedHostProcess).Full(t.Context()); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("an answered pass = %v, want its failure", err)
	}
	other := newTestClient(t, serve(t, "build", &fakeServed{digest: digestOf("config")}).socket, "build", &countingSeeder{}, &collectingRecorder{})
	var names []string
	for _, client := range []*Client{c, c, other} {
		hello, err := client.Hello(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hello.Launcher)
	}
	if names[0] == "" || names[0] != names[1] || names[0] == names[2] {
		t.Fatalf("launchers named themselves %q", names)
	}
	s.server.Close()
	if err := c.Suite(domain.BackendCordonedHostProcess).Full(t.Context()); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("a pass of a launcher that is gone = %v, want ErrNoAnswer", err)
	}
}

// TestAPassProvesOnlyItsClass: a pass runs the suite of the class it names
// and its record is kept for that class alone, so the launcher's cordoned
// pass never proves the Simulator class nor the reverse, and a class the
// launcher doesn't hold is refused.
func TestAPassProvesOnlyItsClass(t *testing.T) {
	t.Parallel()
	simulator := domain.BackendUncordonedSimulatorHostProcess
	// Each fake's suite records a pass of records, under its own digest.
	fake := func(class, records domain.RunnerBackendClass, digest domain.Digest) *fakeServed {
		f := &fakeServed{class: class, digest: digest}
		f.full = func(ctx context.Context) error {
			in := domain.BackendConformanceInput{
				Backend: records, Outcome: domain.ConformancePassed, ConfigurationDigest: digest,
				Capabilities: domain.CordonedCapabilities(), ProvedAt: time.Now(),
			}
			if records.Uncordoned() {
				in.Capabilities = domain.UncordonedCapabilities(records)
			}
			record, err := domain.NewBackendConformance(in)
			if err != nil {
				return err
			}
			if err := ConnectionRecorder().RecordBackendConformance(ctx, record); err != nil {
				return fmt.Errorf("%w: %w", cordon.ErrConformanceRecord, err)
			}
			return nil
		}
		return f
	}
	cordoned := domain.BackendCordonedHostProcess
	honest := serve(t, "build", fake(cordoned, cordoned, digestOf("cordoned")), fake(simulator, simulator, digestOf("simulator")))
	rec := &collectingRecorder{}
	c := newTestClient(t, honest.socket, "build", &countingSeeder{}, rec)
	hello, err := c.Hello(t.Context())
	if err != nil || hello.ConfigurationDigest(cordoned) != digestOf("cordoned") ||
		hello.ConfigurationDigest(simulator) != digestOf("simulator") {
		t.Fatalf("the hello is %+v (%v), want a digest for each class", hello, err)
	}
	for _, class := range []domain.RunnerBackendClass{cordoned, simulator} {
		if err := c.Suite(class).Full(t.Context()); err != nil {
			t.Fatalf("%s: %v", class, err)
		}
	}
	if len(rec.records) != 2 || rec.records[0].Backend != cordoned || rec.records[1].Backend != simulator {
		t.Fatalf("recorded %+v, want a pass of each class", rec.records)
	}

	desktop := domain.BackendUncordonedDesktopHostProcess
	if err := c.Suite(desktop).Full(t.Context()); err == nil {
		t.Fatal("the launcher ran the suite of a class it doesn't hold")
	}
	launch := launchRequest(t, "run-desktop")
	launch.Class = desktop
	if _, err := c.Launch(t.Context(), launch); err == nil {
		t.Fatal("the launcher launched a class it doesn't hold")
	}

	crossed := serve(t, "build", fake(cordoned, simulator, digestOf("simulator")), fake(simulator, cordoned, digestOf("cordoned")))
	rec = &collectingRecorder{}
	c = newTestClient(t, crossed.socket, "build", &countingSeeder{}, rec)
	for _, class := range []domain.RunnerBackendClass{cordoned, simulator} {
		if err := c.Suite(class).Full(t.Context()); !errors.Is(err, cordon.ErrConformanceRecord) {
			t.Fatalf("%s: another class's record = %v, want ErrConformanceRecord", class, err)
		}
	}
	if len(rec.records) != 0 {
		t.Fatalf("kept another class's record: %+v", rec.records)
	}
}

// TestRecorderGivesUpOnASilentClient shows a record a client never
// answers fails after recordTimeout, so it can't hold the suite's guard.
func TestRecorderGivesUpOnASilentClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server, client := net.Pipe()
		defer func() { _ = client.Close() }()
		defer func() { _ = server.Close() }()
		go func() {
			for {
				if _, err := readFrame(client, false); err != nil {
					return
				}
			}
		}()
		c := &connection{conn: server, acks: make(chan recordedBody, 1), gone: make(chan struct{})}
		record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformanceFailed,
			ConfigurationDigest: digestOf("config"), ProvedAt: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(t.Context(), connKey{}, c)
		if err := ConnectionRecorder().RecordBackendConformance(ctx, record); err == nil || !strings.Contains(err.Error(), "in time") {
			t.Fatalf("a silent client's record = %v", err)
		}
	})
}

// TestRecoverCarriesAFailedEndOrAnExport shows a recovered failure returns
// its transcript, a recovered clean exit returns its export as a receipt
// the client authenticates on its own, and a refused export crosses as the
// backend's error with no receipt left.
func TestRecoverCarriesAFailedEndOrAnExport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr")
	if err := os.WriteFile(stderr, []byte("stalled\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exp := exportFixture(t, map[string]string{"README": "the change\n"})
	backend := &fakeServed{digest: digestOf("config")}
	backend.recover = func(_ context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
		switch req.RunID {
		case "run-clean":
			return cordon.RecoveryResult{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, Export: exp}, nil
		case "run-scanned":
			return cordon.RecoveryResult{}, &cordon.ScanRefusalError{Reason: "rule x matched item y"}
		case "run-canceled":
			return cordon.RecoveryResult{}, fmt.Errorf("%w: %w: run-canceled", cordon.ErrCanceled, cordon.ErrNotExportable)
		}
		return cordon.RecoveryResult{
			Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByStalled, ExitCode: -1,
			TranscriptPath: filepath.Join(dir, "absent"), StderrPath: stderr,
		}, nil
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	recoverRun := func(runID string) (cordon.RecoveryResult, error) {
		return c.Recover(t.Context(), cordon.RecoverRequest{RunID: runID, Export: cordon.ExportRequest{RunID: runID}})
	}
	res, err := recoverRun("run-1")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if res.Outcome != cordon.RecoveryFailed || res.EndedBy != cordon.EndedByStalled || res.Export.Dir != "" {
		t.Fatalf("recovered %+v", res)
	}
	if got, err := os.ReadFile(res.StderrPath); err != nil || string(got) != "stalled\n" {
		t.Fatalf("stderr %q, %v", got, err)
	}
	res, err = recoverRun("run-clean")
	if err != nil {
		t.Fatalf("a clean recovery: %v", err)
	}
	want := filepath.Join(c.cfg.ExportRoot, "run-clean", "export")
	if res.Outcome != cordon.RecoveryExported || res.EndedBy != cordon.EndedByExited || res.Export.Dir != want ||
		res.Export.BaseSHA != exp.BaseSHA || !reflect.DeepEqual(res.Export.Manifest, exp.Manifest) {
		t.Fatalf("a clean recovery = %+v", res)
	}
	assertSameTree(t, exp.Dir, res.Export.Dir)
	if err := c.AuthenticateReleasedExport(t.Context(), "run-clean", res.Export.Dir); err != nil {
		t.Fatalf("AuthenticateReleasedExport: %v", err)
	}
	var scan *cordon.ScanRefusalError
	if _, err := recoverRun("run-scanned"); !errors.As(err, &scan) {
		t.Fatalf("a recovery whose export the scan refused = %v, want a scan refusal", err)
	}
	// A run canceled between its end record's read and its export ended
	// canceled; it is not an export the launcher refused.
	if _, err := recoverRun("run-canceled"); !errors.Is(err, cordon.ErrCanceled) {
		t.Fatalf("a recovery canceled before its export = %v, want ErrCanceled", err)
	}
	for _, runID := range []string{"run-1", "run-scanned", "run-canceled"} {
		if _, err := os.Stat(filepath.Join(c.cfg.ExportRoot, runID, "export")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left an export: %v", runID, err)
		}
	}
}

// TestServedExportReturnsTheExportOrTheBackendsRefusal shows Export returns
// a clean run's export, answers a run already exported through Recover, and
// carries a run with no end record back as ErrNoEndRecord with nothing kept.
func TestServedExportReturnsTheExportOrTheBackendsRefusal(t *testing.T) {
	t.Parallel()
	exp := exportFixture(t, map[string]string{"main.go": "package main\n"})
	backend := &fakeServed{digest: digestOf("config")}
	backend.export = func(_ context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
		switch req.RunID {
		case "run-clean":
			return exp, nil
		case "run-again":
			return cordon.ExportResult{}, fmt.Errorf("%w: run-again", cordon.ErrAlreadyExported)
		}
		return cordon.ExportResult{}, fmt.Errorf("%w: %s", cordon.ErrNoEndRecord, req.RunID)
	}
	backend.recover = func(_ context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
		if req.RunID != "run-again" {
			return cordon.RecoveryResult{}, fmt.Errorf("recovered %s", req.RunID)
		}
		return cordon.RecoveryResult{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, Export: exp}, nil
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	for _, runID := range []string{"run-clean", "run-again"} {
		res, err := c.Export(t.Context(), cordon.ExportRequest{RunID: runID})
		if err != nil {
			t.Fatalf("%s: %v", runID, err)
		}
		if res.Dir != filepath.Join(c.cfg.ExportRoot, runID, "export") || res.BaseSHA != exp.BaseSHA {
			t.Fatalf("%s exported %+v", runID, res)
		}
		assertSameTree(t, exp.Dir, res.Dir)
	}
	if _, err := c.Export(t.Context(), cordon.ExportRequest{RunID: "run-running"}); !errors.Is(err, cordon.ErrNoEndRecord) {
		t.Fatalf("an export with no end record = %v, want ErrNoEndRecord", err)
	}
	if _, err := os.Stat(filepath.Join(c.cfg.ExportRoot, "run-running")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused export left a receipt directory: %v", err)
	}
}

// TestNewServerRemovesOnlyStaleSeeds shows a restarted launcher removes the
// seeds an earlier one staged, which only it names, and nothing else.
func TestNewServerRemovesOnlyStaleSeeds(t *testing.T) {
	t.Parallel()
	seeds := t.TempDir()
	for _, name := range []string{"run-stale", ".keep"} {
		if err := os.Mkdir(filepath.Join(seeds, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := newServer("build", []served{&fakeServed{}}, Account{Name: "run"}, seeds, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(seeds)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".keep" {
		t.Fatalf("the seed root holds %v", entries)
	}
}

func TestAwakeHolderHoldsWhileAnyWorkRuns(t *testing.T) {
	t.Parallel()
	var taken, released int
	a := &awakeHolder{logger: slog.New(slog.DiscardHandler), prevent: func() (func() error, error) {
		taken++
		return func() error { released++; return nil }, nil
	}}
	first := a.hold()
	second := a.hold()
	first()
	first()
	if taken != 1 || released != 0 {
		t.Fatalf("taken %d, released %d with one hold left", taken, released)
	}
	second()
	if released != 1 {
		t.Fatalf("released %d once nothing held it", released)
	}
	a.hold()()
	if taken != 2 || released != 2 {
		t.Fatalf("taken %d, released %d after a second round", taken, released)
	}
}

// TestServedMessageReachesTheBackend shows a client's message reaches the
// launcher's backend unchanged and returns once it is taken, and a refusal
// returns as the backend's sentinel (TestRefusalsCrossAsTheBackendsErrors
// covers each one). The text stays out of the launcher's log and the
// client's error.
func TestServedMessageReachesTheBackend(t *testing.T) {
	t.Parallel()
	const text = "keep going, but leave the tests alone"
	type sent struct {
		runID     string
		ordinal   int64
		commandID string
		text      string
	}
	var mu sync.Mutex
	var got []sent
	refuse := false
	backend := &fakeServed{digest: digestOf("config"), message: func(_ context.Context, runID string, ordinal int64, commandID, text string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, sent{runID, ordinal, commandID, text})
		if refuse {
			return fmt.Errorf("%w: %s", cordon.ErrNotTaken, runID)
		}
		return nil
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	if err := c.SendMessage(t.Context(), "run-1", 2, "cmd-2", text); err != nil {
		t.Fatalf("SendMessage = %v", err)
	}
	mu.Lock()
	refuse = true
	mu.Unlock()
	err := c.SendMessage(t.Context(), "run-1", 3, "cmd-3", text)
	if !errors.Is(err, cordon.ErrNotTaken) {
		t.Fatalf("a refused SendMessage = %v, want cordon.ErrNotTaken", err)
	}
	if strings.Contains(err.Error(), text) {
		t.Fatalf("the refusal names the text: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []sent{{"run-1", 2, "cmd-2", text}, {"run-1", 3, "cmd-3", text}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the backend got %+v, want %+v", got, want)
	}
	if strings.Contains(s.log.String(), text) {
		t.Fatal("the launcher logged a message's text")
	}
}

// TestALeftMessageEndsOnTheLauncher shows a client that leaves before the
// reply returns an error that settles nothing, so the daemon keeps the
// message to offer again, and the launcher's backend sees its context end,
// which leaves a waiting message waiting.
func TestALeftMessageEndsOnTheLauncher(t *testing.T) {
	t.Parallel()
	waiting, ended := make(chan struct{}), make(chan struct{})
	backend := &fakeServed{digest: digestOf("config"), message: func(ctx context.Context, _ string, _ int64, _, _ string) error {
		close(waiting)
		<-ctx.Done()
		close(ended)
		return ctx.Err()
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-waiting
		cancel()
	}()
	err := c.SendMessage(ctx, "run-1", 1, "cmd-1", "steer here")
	if err == nil {
		t.Fatal("SendMessage returned nil for a client that left")
	}
	for _, refusal := range messageRefusals {
		if errors.Is(err, refusal) {
			t.Fatalf("SendMessage = %v, which settles the message", err)
		}
	}
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the launcher's backend never saw the client leave")
	}
}

// TestClientRefusesAMalformedMessageWithoutDialing shows the client refuses
// what the backend would refuse for its shape before it connects, with an
// error the daemon leaves recorded, and the launcher refuses a command ID
// over the daemon's bound that a client let past.
func TestClientRefusesAMalformedMessageWithoutDialing(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config"), message: func(context.Context, string, int64, string, string) error {
		t.Error("a malformed message reached the backend")
		return nil
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	longID := strings.Repeat("c", domain.MaxOperatorMessageCommandIDBytes+1)
	for name, m := range map[string]messageBody{
		"run id":           {RunID: "../run-1", Ordinal: 1, CommandID: "cmd-1", Text: "steer here"},
		"zero ordinal":     {RunID: "run-1", Ordinal: 0, CommandID: "cmd-1", Text: "steer here"},
		"empty command id": {RunID: "run-1", Ordinal: 1, CommandID: "", Text: "steer here"},
		"long command id":  {RunID: "run-1", Ordinal: 1, CommandID: longID, Text: "steer here"},
		"empty text":       {RunID: "run-1", Ordinal: 1, CommandID: "cmd-1", Text: ""},
		"long text":        {RunID: "run-1", Ordinal: 1, CommandID: "cmd-1", Text: strings.Repeat("steer here", cordon.MaxMessageBytes/10+1)},
		"invalid utf-8":    {RunID: "run-1", Ordinal: 1, CommandID: "cmd-1", Text: "keep \xff going"},
	} {
		err := c.SendMessage(t.Context(), m.RunID, m.Ordinal, m.CommandID, m.Text)
		if err == nil {
			t.Errorf("%s: SendMessage was accepted", name)
			continue
		}
		for _, refusal := range messageRefusals {
			if errors.Is(err, refusal) {
				t.Errorf("%s: SendMessage = %v, which settles the message", name, err)
			}
		}
		if m.Text != "" && strings.Contains(err.Error(), m.Text) {
			t.Errorf("%s: the refusal names the text", name)
		}
	}
	if got := s.kinds(); len(got) != 0 {
		t.Fatalf("the client sent %v for a malformed message", got)
	}

	conn, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []frame{
		{Kind: kindHello, Hello: &helloBody{Build: "build"}},
		{Kind: kindMessage, Message: &messageBody{RunID: "run-1", Ordinal: 1, CommandID: longID, Text: "t"}},
	} {
		if err := writeFrame(conn, f); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readFrame(conn, true); err != nil {
		t.Fatal(err)
	}
	reply, err := readFrame(conn, false)
	if err != nil || reply.Reply == nil || reply.Reply.Error == nil || reply.Reply.Error.Code != codeInternal {
		t.Fatalf("the launcher's reply = %+v, %v, want an internal refusal", reply.Reply, err)
	}
}

// TestServedCheckSeedsFromTheConnection shows the check the backend gets
// carries the request's argv and bound and seeds from what the client
// streamed, its end and output return to the client, and the staged seed
// is gone after.
func TestServedCheckSeedsFromTheConnection(t *testing.T) {
	t.Parallel()
	runs := t.TempDir()
	backend := &fakeServed{digest: digestOf("config")}
	backend.check = func(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
		if !slices.Equal(req.Argv, []string{"make", "test"}) || req.MaxOutputBytes != 1<<10 || req.Seeder == nil {
			return cordon.CheckResult{}, fmt.Errorf("the request arrived as %+v", req)
		}
		worktree := filepath.Join(runs, req.RunID)
		if err := req.Seeder.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.BaseSHA, worktree); err != nil {
			return cordon.CheckResult{}, err
		}
		if got, err := os.ReadFile(filepath.Join(worktree, "README")); err != nil || string(got) != "the base\n" { //nolint:gosec // G304: the test's own worktree
			return cordon.CheckResult{}, fmt.Errorf("the seed: %q, %w", got, err)
		}
		return cordon.CheckResult{ExitCode: 2, EndedBy: cordon.EndedByExited, Output: []byte("FAIL x\n"), Truncated: true}, nil
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	got, err := c.Check(t.Context(), checkRequest("check-1"))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if got.EndedBy != cordon.EndedByExited || got.ExitCode != 2 || string(got.Output) != "FAIL x\n" || !got.Truncated {
		t.Fatalf("Check = %+v", got)
	}
	if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
		t.Fatalf("the seed root keeps %v, %v", entries, err)
	}
}

// treeSeeder seeds a tree holding one file, standing in for the daemon's
// copy of a verification workspace.
type treeSeeder struct{ body string }

func (s treeSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "README"), []byte(s.body), 0o600)
}

// TestClientCheckSeedsFromTheRequestsSeeder shows a check that carries a
// seeder streams that seeder's tree, not one the client's own seeder
// fetched: a self-check's commit is not on the forge yet (#3627).
func TestClientCheckSeedsFromTheRequestsSeeder(t *testing.T) {
	t.Parallel()
	runs := t.TempDir()
	backend := &fakeServed{digest: digestOf("config")}
	backend.check = func(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
		worktree := filepath.Join(runs, req.RunID)
		if err := req.Seeder.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.BaseSHA, worktree); err != nil {
			return cordon.CheckResult{}, err
		}
		got, err := os.ReadFile(filepath.Join(worktree, "README")) //nolint:gosec // G304: the test's own worktree
		if err != nil {
			return cordon.CheckResult{}, err
		}
		return cordon.CheckResult{EndedBy: cordon.EndedByExited, Output: got}, nil
	}
	s := serve(t, "build", backend)
	own := &countingSeeder{}
	c := newTestClient(t, s.socket, "build", own, &collectingRecorder{})
	req := checkRequest("check-seeded")
	req.Seeder = treeSeeder{body: "the candidate\n"}
	got, err := c.Check(t.Context(), req)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if string(got.Output) != "the candidate\n" || own.calls != 0 {
		t.Fatalf("Check seeded %q with %d calls to the client's seeder, want the request's tree and none", got.Output, own.calls)
	}
}

// TestACheckOutputBoundAReplyCantCarryIsRefused shows a check whose output
// bound is past MaxCheckOutputBytes is refused by the client before it
// connects, and by the launcher before it reads the seed or checks.
func TestACheckOutputBoundAReplyCantCarryIsRefused(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.check = func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error) {
		return cordon.CheckResult{}, errors.New("a check past the bound ran")
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	req := checkRequest("check-big")
	req.MaxOutputBytes = MaxCheckOutputBytes + 1
	if _, err := c.Check(t.Context(), req); err == nil || !strings.Contains(err.Error(), "output bound") {
		t.Fatalf("Check = %v, want the bound's refusal", err)
	}
	if _, err := c.RecoverCheck(t.Context(), cordon.CheckRecoverRequest{RunID: "check-big", MaxOutputBytes: 0}); err == nil {
		t.Fatal("RecoverCheck with no output bound was accepted")
	}
	if got := s.kinds(); len(got) != 0 {
		t.Fatalf("the client sent %v past a refused bound", got)
	}

	conn, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// A launcher that reads the seed instead of refusing waits for bytes
	// this client never sends; the deadline fails the test instead.
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []frame{
		{Kind: kindHello, Hello: &helloBody{Build: "build"}},
		{Kind: kindCheck, Check: &checkBody{RunID: "check-big", MaxOutputBytes: MaxCheckOutputBytes + 1}},
	} {
		if err := writeFrame(conn, f); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readFrame(conn, true); err != nil {
		t.Fatal(err)
	}
	reply, err := readFrame(conn, false)
	if err != nil || reply.Reply == nil || reply.Reply.Error == nil || !strings.Contains(reply.Reply.Error.Message, "output bound") {
		t.Fatalf("the launcher's reply = %+v, %v, want the bound's refusal", reply.Reply, err)
	}
	if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
		t.Fatalf("the seed root keeps %v, %v", entries, err)
	}
}

// TestACheckEndsOnlyOnItsCancellation shows a client that detaches leaves
// its check running on the launcher, as a launch's does, and one whose
// context ends cancels it.
func TestACheckEndsOnlyOnItsCancellation(t *testing.T) {
	t.Parallel()
	started := make(chan *connection, 1)
	release := make(chan struct{})
	canceledEarly := make(chan bool, 1)
	backend := &fakeServed{digest: digestOf("config")}
	backend.check = func(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
		conn, _ := ctx.Value(connKey{}).(*connection)
		started <- conn
		if req.RunID == "check-canceled" {
			<-ctx.Done()
			return cordon.CheckResult{EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
		}
		<-release
		canceledEarly <- ctx.Err() != nil
		return cordon.CheckResult{EndedBy: cordon.EndedByExited}, nil
	}
	s := serve(t, "build", backend)

	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Check(t.Context(), checkRequest("check-detached"))
		done <- err
	}()
	conn := <-started
	c.Detach()
	if err := <-done; !errors.Is(err, cordon.ErrDetached) {
		t.Fatalf("a detached Check = %v, want ErrDetached", err)
	}
	<-conn.gone
	close(release)
	if <-canceledEarly {
		t.Fatal("a client that detached canceled its check")
	}

	c = newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		res, err := c.Check(ctx, checkRequest("check-canceled"))
		if err == nil && res.EndedBy != cordon.EndedByCanceled {
			err = fmt.Errorf("ended %s", res.EndedBy)
		}
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a canceled Check: %v", err)
	}
}

// TestRecoverCheckCarriesItsEndAndRefusals shows a recovered check's lost
// end returns with its reason and output, and a run the launcher has no
// directory for comes back as cordon.ErrNoRun.
func TestRecoverCheckCarriesItsEndAndRefusals(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.recoverCheck = func(_ context.Context, req cordon.CheckRecoverRequest) (cordon.CheckResult, error) {
		if req.RunID == "check-missing" {
			return cordon.CheckResult{}, fmt.Errorf("%w: %s", cordon.ErrNoRun, req.RunID)
		}
		return cordon.CheckResult{EndedBy: cordon.EndedByLost, ExitCode: -1, Output: []byte("partial\n"), Reason: "the supervisor died"}, nil
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	got, err := c.RecoverCheck(t.Context(), cordon.CheckRecoverRequest{RunID: "check-1", MaxOutputBytes: 1 << 10})
	if err != nil {
		t.Fatalf("RecoverCheck: %v", err)
	}
	if got.EndedBy != cordon.EndedByLost || got.ExitCode != -1 || string(got.Output) != "partial\n" || got.Reason != "the supervisor died" {
		t.Fatalf("RecoverCheck = %+v", got)
	}
	_, err = c.RecoverCheck(t.Context(), cordon.CheckRecoverRequest{RunID: "check-missing", MaxOutputBytes: 1 << 10})
	if !errors.Is(err, cordon.ErrNoRun) {
		t.Fatalf("RecoverCheck of a missing run = %v, want ErrNoRun", err)
	}
}

// TestAReceivedCheckIsNeverReadAsNoRun: a check whose client left before its
// run directory existed may still start, so recovering it proves no end until
// the launcher is done with it.
func TestAReceivedCheckIsNeverReadAsNoRun(t *testing.T) {
	t.Parallel()
	began, release := make(chan struct{}), make(chan struct{})
	backend := &fakeServed{digest: digestOf("config")}
	backend.check = func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error) {
		close(began)
		<-release
		return cordon.CheckResult{}, errors.New("its probe failed")
	}
	backend.recoverCheck = func(context.Context, cordon.CheckRecoverRequest) (cordon.CheckResult, error) {
		return cordon.CheckResult{}, cordon.ErrNoRun
	}
	s := serve(t, "build", backend)
	leaving := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	left := make(chan error, 1)
	go func() {
		_, err := leaving.Check(t.Context(), checkRequest("check-1"))
		left <- err
	}()
	<-began
	leaving.Detach()
	if err := <-left; err == nil {
		t.Fatal("a check whose client left has an end")
	}
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	req := cordon.CheckRecoverRequest{RunID: "check-1", MaxOutputBytes: 1 << 10}
	if _, err := c.RecoverCheck(t.Context(), req); !errors.Is(err, cordon.ErrRunEndUnproven) {
		t.Fatalf("RecoverCheck of a check the launcher holds = %v, want an unproven end", err)
	}
	close(release)
	eventually(t, time.Minute, "the launcher to be done with the check", func() bool {
		_, err := c.RecoverCheck(t.Context(), req)
		return errors.Is(err, cordon.ErrNoRun)
	})
}

// eventually polls cond until it holds or timeout passes. What it waits on
// happens in another process or behind a socket, so it waits on real time.
func eventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, timeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// TestDeviceHoldCrossesOnlyWellFormed shows a hold returns as the launcher's
// backend gave it, none as nil, and one that isn't a known reason and device
// identifiers is refused rather than shown.
func TestDeviceHoldCrossesOnlyWellFormed(t *testing.T) {
	t.Parallel()
	const device = "00000000-0000-0000-0000-00000000000A"
	for _, tc := range []struct {
		name string
		hold *cordon.DeviceHold
		ok   bool
	}{
		{"none", nil, true},
		{"unreadable", &cordon.DeviceHold{Reason: cordon.HoldUnreadable}, true},
		{"a running device", &cordon.DeviceHold{Reason: cordon.HoldRunningDevice, Devices: []string{device}}, true},
		{"a device's name", &cordon.DeviceHold{Reason: cordon.HoldRunningDevice, Devices: []string{"call this number"}}, false},
		{"an unknown reason", &cordon.DeviceHold{Reason: "call this number", Devices: []string{device}}, false},
		{"devices without a reason", &cordon.DeviceHold{Devices: []string{device}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeServed{digest: digestOf("config"), hold: func(_ context.Context, runID string) (*cordon.DeviceHold, error) {
				if runID != "run-1" {
					return nil, fmt.Errorf("asked about %s", runID)
				}
				return tc.hold, nil
			}}
			s := serve(t, "build", backend)
			c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
			got, err := c.DeviceHold(t.Context(), "run-1")
			if !tc.ok {
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("DeviceHold = %+v, %v; want ErrProtocol", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.hold) {
				t.Fatalf("DeviceHold = %+v, %v; want %+v", got, err, tc.hold)
			}
		})
	}
}

// TestLeftoversCrossOnlyWellFormed shows what is left on a host returns as
// the launcher's backend found it, with every staged seed's run added, and
// that a malformed report is refused rather than read as nothing left.
func TestLeftoversCrossOnlyWellFormed(t *testing.T) {
	t.Parallel()
	const device, other = "00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-00000000000B"
	for _, tc := range []struct {
		name   string
		left   cordon.Leftovers
		staged []string
		want   cordon.Leftovers
		ok     bool
	}{
		{"nothing", cordon.Leftovers{Complete: true}, nil, cordon.Leftovers{Complete: true, Runs: []string{}, Marked: []string{}, Running: []string{}}, true},
		{
			"runs and devices",
			cordon.Leftovers{Complete: true, Runs: []string{"run-2"}, Marked: []string{device}, Running: []string{other}},
			nil,
			cordon.Leftovers{Complete: true, Runs: []string{"run-2"}, Marked: []string{device}, Running: []string{other}},
			true,
		},
		{
			"a staged seed, and one the backend names too",
			cordon.Leftovers{Complete: true, Runs: []string{"run-2"}},
			[]string{"run-2", "run-1", ".stale"},
			cordon.Leftovers{Complete: true, Runs: []string{"run-1", "run-2"}, Marked: []string{}, Running: []string{}},
			true,
		},
		{"a run ID that isn't one", cordon.Leftovers{Runs: []string{"../run"}}, nil, cordon.Leftovers{}, false},
		{"a marked device's name", cordon.Leftovers{Marked: []string{"call this number"}}, nil, cordon.Leftovers{}, false},
		{"a running device's name", cordon.Leftovers{Running: []string{"call this number"}}, nil, cordon.Leftovers{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeServed{digest: digestOf("config"), leftovers: func(context.Context) (cordon.Leftovers, error) {
				return tc.left, nil
			}}
			s := serve(t, "build", backend)
			for _, name := range tc.staged {
				if err := os.Mkdir(filepath.Join(s.seeds, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
			got, err := c.Leftovers(t.Context())
			if !tc.ok {
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("Leftovers = %+v, %v; want ErrProtocol", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Leftovers = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// TestLeftoversRefusedAreNeverNothingLeft shows a backend that can't read
// everything gets an incomplete report of what it could, and a seed root that
// can't be read refuses it.
func TestLeftoversRefusedAreNeverNothingLeft(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config"), leftovers: func(context.Context) (cordon.Leftovers, error) {
		return cordon.Leftovers{Complete: true, Runs: []string{"run-1"}}, errors.New("simctl failed")
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	got, err := c.Leftovers(t.Context())
	want := cordon.Leftovers{Runs: []string{"run-1"}, Marked: []string{}, Running: []string{}}
	if err != nil || !reflect.DeepEqual(got, want) || got.Empty() {
		t.Fatalf("Leftovers of a host it can't read whole = %+v, %v; want %+v", got, err, want)
	}
	if err := os.Remove(s.seeds); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Leftovers(t.Context()); err == nil {
		t.Fatalf("Leftovers without a seed root = %+v, want it refused", got)
	}
}

// TestLeftoversFromALauncherThatAnswersWrongly covers the replies no
// launcher of this build sends: the client takes none of them as nothing
// left.
func TestLeftoversFromALauncherThatAnswersWrongly(t *testing.T) {
	t.Parallel()
	over := make([]string, 100)
	for i := range over {
		over[i] = fmt.Sprintf("run-%d", i)
	}
	none := []string{}
	for name, reply := range map[string]*replyBody{
		"no list":            {Leftovers: &leftoversBody{}},
		"no running list":    {Leftovers: &leftoversBody{Runs: none, Marked: none}},
		"no marked list":     {Leftovers: &leftoversBody{Runs: none, Running: none}},
		"no runs list":       {Leftovers: &leftoversBody{Marked: none, Running: none}},
		"no body":            {},
		"another answer":     {DeviceHold: &deviceHoldBody{}},
		"an answer besides":  {Leftovers: &leftoversBody{Runs: none, Marked: none, Running: none}, DeviceHold: &deviceHoldBody{}},
		"more than its most": {Leftovers: &leftoversBody{Runs: over, Marked: none, Running: none}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTestClient(t, replyingLauncher(t, reply), "build", &countingSeeder{}, &collectingRecorder{})
			if got, err := c.Leftovers(t.Context()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("Leftovers = %+v, %v; want ErrProtocol", got, err)
			}
		})
	}
}

// replyingLauncher is a launcher that answers one request with reply,
// whatever it asked, and returns its socket.
func replyingLauncher(t *testing.T, reply *replyBody) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "l.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := readFrame(conn, true); err != nil {
			return
		}
		_ = writeFrame(conn, frame{Kind: kindHello, Hello: &helloBody{
			Build: "build", Configurations: cordonedConfiguration(), Account: &Account{Name: "run", UID: 501},
		}})
		if _, err := readFrame(conn, false); err != nil {
			return
		}
		_ = writeFrame(conn, frame{Kind: kindReply, Reply: reply})
	}()
	return socket
}

// TestLiveTranscriptReadsCrossBounded shows a read of a running writer's
// transcript crosses to the launcher's backend and back, and that a read
// outside its bounds is refused on both sides: the client sends nothing
// and the launcher reads nothing.
func TestLiveTranscriptReadsCrossBounded(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var reads []string
	backend := &fakeServed{digest: digestOf("config"), read: func(_ context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, fmt.Sprintf("%s@%d+%d", runID, offset, maxBytes))
		if runID == "run-gone" {
			return nil, fmt.Errorf("%w: %s", cordon.ErrNoRun, runID)
		}
		return []byte("{\"a\":1}\n"), nil
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	ctx := t.Context()
	if got, err := c.ReadLiveTranscript(ctx, "run-1", 8, 64); err != nil || string(got) != "{\"a\":1}\n" {
		t.Fatalf("ReadLiveTranscript = %q, %v", got, err)
	}
	if _, err := c.ReadLiveTranscript(ctx, "run-gone", 0, 64); !errors.Is(err, cordon.ErrNoRun) {
		t.Fatalf("a run with no directory = %v, want ErrNoRun", err)
	}
	for _, r := range []struct {
		runID    string
		offset   int64
		maxBytes int
	}{
		{"run-1", -1, 64},
		{"run-1", 0, 0},
		{"run-1", 0, MaxLiveTranscriptReadBytes + 1},
		{"../run-1", 0, 64},
	} {
		if _, err := c.ReadLiveTranscript(ctx, r.runID, r.offset, r.maxBytes); err == nil {
			t.Errorf("ReadLiveTranscript(%q, %d, %d) was sent", r.runID, r.offset, r.maxBytes)
		}
	}
	if got, want := s.kinds(), []kind{kindHello, kindReadTranscript, kindHello, kindReadTranscript}; !slices.Equal(got, want) {
		t.Fatalf("the client sent %v, want only the two reads in bounds", got)
	}

	conn, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []frame{
		{Kind: kindHello, Hello: &helloBody{Build: "build"}},
		{Kind: kindReadTranscript, ReadTranscript: &transcriptReadBody{RunID: "run-1", MaxBytes: MaxLiveTranscriptReadBytes + 1}},
	} {
		if err := writeFrame(conn, f); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readFrame(conn, true); err != nil {
		t.Fatal(err)
	}
	reply, err := readFrame(conn, false)
	if err != nil || reply.Reply == nil || reply.Reply.Error == nil || reply.Reply.LiveTranscript != nil {
		t.Fatalf("the launcher's reply to an oversized read = %+v, %v, want a refusal", reply.Reply, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"run-1@8+64", "run-gone@0+64"}; !slices.Equal(reads, want) {
		t.Fatalf("the backend read %v, want %v", reads, want)
	}
}

// TestLiveTranscriptFromALauncherThatAnswersWrongly shows the client
// refuses a reply longer than it asked for, or one that carries another
// answer.
func TestLiveTranscriptFromALauncherThatAnswersWrongly(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]*replyBody{
		"longer than asked": {LiveTranscript: &liveTranscriptBody{Bytes: []byte("12345")}},
		"no body":           {},
		"another answer":    {DeviceHold: &deviceHoldBody{}},
		"an answer besides": {LiveTranscript: &liveTranscriptBody{Bytes: []byte("1")}, Leftovers: &leftoversBody{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTestClient(t, replyingLauncher(t, reply), "build", &countingSeeder{}, &collectingRecorder{})
			if got, err := c.ReadLiveTranscript(t.Context(), "run-1", 0, 4); !errors.Is(err, ErrProtocol) {
				t.Fatalf("ReadLiveTranscript = %q, %v; want ErrProtocol", got, err)
			}
		})
	}
}

// TestStartingOutlastsTheWait shows a launch counts as on its way until the
// client's operation returns, however long ago its caller gave up.
func TestStartingOutlastsTheWait(t *testing.T) {
	t.Parallel()
	arrived, end := make(chan struct{}), make(chan struct{})
	backend := &fakeServed{digest: digestOf("config"), launch: func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		close(arrived)
		<-end
		return cordon.LaunchResult{EndedBy: cordon.EndedByCanceled}, nil
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	req := launchRequest(t, "run-1")
	ctx, cancel := context.WithCancel(t.Context())
	returned := make(chan struct{})
	go func() {
		_, _ = c.Launch(ctx, req)
		close(returned)
	}()
	<-arrived
	cancel()
	if !c.Starting() {
		t.Error("a canceled launch the launcher hasn't ended isn't on its way")
	}
	close(end)
	<-returned
	if c.Starting() {
		t.Error("a returned launch is still on its way")
	}
}

func TestNewServerServesTheCordonedClassFirstAndEachClassOnce(t *testing.T) {
	t.Parallel()
	cordoned := &fakeServed{}
	simulator := &fakeServed{class: domain.BackendUncordonedSimulatorHostProcess}
	if _, err := newServer("build", []served{cordoned, simulator}, Account{Name: "run"}, t.TempDir(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("the cordoned class, then another: %v", err)
	}
	for name, backends := range map[string][]served{
		"none":               nil,
		"cordoned not first": {simulator, cordoned},
		"a class twice":      {cordoned, simulator, simulator},
	} {
		if _, err := newServer("build", backends, Account{Name: "run"}, t.TempDir(), slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("%s: newServer accepted it", name)
		}
	}
}

func TestHelloNamesNoFactsTheLauncherCouldNotRead(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config"), facts: func() (cordon.HostFacts, error) {
		return cordon.HostFacts{}, errors.New("approvals unreadable")
	}}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	hello, err := c.Hello(t.Context())
	if err != nil || hello.Facts != nil {
		t.Fatalf("hello facts = %+v, %v, want none", hello.Facts, err)
	}
}

func TestReadFailureBodySendsOnlyABoundedRegularFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("it failed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body := readFailureBody(small); body == nil || string(body.Bytes) != "it failed\n" {
		t.Fatalf("a small transcript = %+v", body)
	}
	large := filepath.Join(dir, "large")
	if err := os.WriteFile(large, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, ward.MaxFailureTranscriptBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", filepath.Join(dir, "absent"), large, dir, os.DevNull} {
		if body := readFailureBody(path); body != nil {
			t.Errorf("%q sent %d bytes", path, len(body.Bytes))
		}
	}
}

func TestALauncherSeedsALaunchOnlyFromItsOwnStagedBase(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	dir := t.TempDir()
	if err := (NoForgeSeeder{}).FetchBaseWorktree(t.Context(), "owner/repo", "main", sha, filepath.Join(dir, "forge")); err == nil {
		t.Fatal("the launcher's own seeder fetched a base")
	}
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := &stagedSeed{tree: tree, repository: "owner/repo", baseRef: "main", baseSHA: sha}
	if err := staged.FetchBaseWorktree(t.Context(), "owner/repo", "main", strings.Repeat("ab", 20), filepath.Join(dir, "other")); err == nil {
		t.Fatal("the staged seed seeded another base")
	}
	if err := staged.FetchBaseWorktree(t.Context(), "owner/repo", "main", sha, filepath.Join(dir, "run")); err != nil {
		t.Fatalf("the staged seed's own base: %v", err)
	}
	if err := staged.FetchBaseWorktree(t.Context(), "owner/repo", "main", sha, filepath.Join(dir, "again")); err == nil {
		t.Fatal("the staged seed seeded twice")
	}
}

func TestAStagedSeedThisConnectionDidNotStageStays(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		return cordon.LaunchResult{}, errors.New("a launch whose seed was another's started")
	}
	s := serve(t, "build", backend)
	other := filepath.Join(s.seeds, "run-1", "tree")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	if _, err := c.Launch(t.Context(), launchRequest(t, "run-1")); err == nil {
		t.Fatal("a launch staged over another's seed")
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("the other connection's seed went: %v", err)
	}
}

func TestARunCanceledAroundItsExportKeepsTheExportOrNeverExports(t *testing.T) {
	t.Parallel()
	exp := exportFixture(t, map[string]string{"README": "the change\n"})
	backend := &fakeServed{digest: digestOf("config")}
	backend.export = func(_ context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
		return cordon.ExportResult{}, fmt.Errorf("%w: %s", cordon.ErrAlreadyExported, req.RunID)
	}
	backend.recover = func(_ context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
		if req.RunID == "run-exported" {
			return cordon.RecoveryResult{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByCanceled, ExitCode: -1, Export: exp}, nil
		}
		return cordon.RecoveryResult{Outcome: cordon.RecoveryCanceled, EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	res, err := c.Recover(t.Context(), cordon.RecoverRequest{RunID: "run-exported", Export: cordon.ExportRequest{RunID: "run-exported"}})
	if err != nil || res.Outcome != cordon.RecoveryExported || res.EndedBy != cordon.EndedByExited {
		t.Fatalf("an export canceled after it was written recovered %+v, %v", res, err)
	}
	if _, err := c.Export(t.Context(), cordon.ExportRequest{RunID: "run-canceled"}); !errors.Is(err, cordon.ErrCanceled) || !errors.Is(err, cordon.ErrNotExportable) {
		t.Fatalf("an export of a run canceled before it = %v, want ErrCanceled and ErrNotExportable", err)
	}
}
