package daemoncompose

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const namedTestHost = domain.ExecutionHostID("h0123456789abcdef")

// testHostKey is a well-formed ed25519 host key.
const testHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEEVEtRYIIStrP3D7aYA1z1p6xPGw+NBygKE7eBDO+Ow"

// namedHostStore is a store holding one named host, newly named and so
// unreachable.
func namedHostStore(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	account := "agent"
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{
			ID: namedTestHost, Name: "studio",
			RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "studio.lan", HostKey: testHostKey},
			Conditions: []domain.HostObservedCondition{
				{Condition: domain.ExecutionHostUnreachable, Since: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)},
			},
		})
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// countingStore counts the Writes an observer opens.
type countingStore struct {
	*store.Store
	writes atomic.Int32
}

func (c *countingStore) Write(ctx context.Context, fn func(*store.WriteTx) error) error {
	c.writes.Add(1)
	return c.Store.Write(ctx, fn)
}

func hostConditions(t *testing.T, st *store.Store) []domain.ExecutionHostCondition {
	t.Helper()
	return conditionsOf(t, st, namedTestHost)
}

func conditionsOf(t *testing.T, st *store.Store, id domain.ExecutionHostID) []domain.ExecutionHostCondition {
	t.Helper()
	var host domain.ExecutionHost
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		host, err = tx.ExecutionHost(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var conditions []domain.ExecutionHostCondition
	for _, c := range host.Conditions {
		conditions = append(conditions, c.Condition)
	}
	slices.Sort(conditions)
	return conditions
}

// testConfigurations is a launcher's classes, with the cordoned class's
// digest taken from seed.
func testConfigurations(seed string) []cordonhost.ClassConfiguration {
	return []cordonhost.ClassConfiguration{
		{Class: domain.BackendCordonedHostProcess, Digest: domain.Digest(contentaddr.Sum([]byte(seed)))},
		{
			Class:  domain.BackendUncordonedSimulatorHostProcess,
			Digest: domain.Digest(contentaddr.Sum([]byte(seed + " simulator"))),
		},
	}
}

// testPressureHello is testHello(true) with the host at level, or with no
// level when it is nil.
func testPressureHello(level *cordon.MemoryPressure) cordonhost.Hello {
	hello := testHello(true)
	hello.MemoryPressure = level
	return hello
}

// testHello is a hello from a host under normal memory pressure.
func testHello(desktop bool) cordonhost.Hello {
	normal := cordon.MemoryPressureNormal
	return cordonhost.Hello{
		Build: "build", Configurations: testConfigurations("config"),
		Account: cordonhost.Account{Name: "agent", UID: 501}, Facts: &cordon.HostFacts{
			ScreenRecording: true, Accessibility: true, Console: true, DesktopSession: desktop,
		},
		MemoryPressure: &normal,
	}
}

// TestHostObserverFollowsDesktopControl: the host carries no_desktop_control
// exactly when a hello lacks either approval or the console, keeps it while
// the host can't be reached, and has its desktop classes forgotten once, at
// the first joins after it clears. A desktop class is joined only on a
// hello that has desktop control.
func TestHostObserverFollowsDesktopControl(t *testing.T) {
	t.Parallel()
	st := namedHostStore(t)
	var (
		hello cordonhost.Hello
		err   error
		calls []string
	)
	o := newHostObserver(namedTestHost, func(context.Context) (cordonhost.Hello, error) { return hello, err },
		nil, st, slog.New(slog.DiscardHandler), func() { calls = append(calls, "regained") },
		func(_ context.Context, class domain.RunnerBackendClass, _ func() domain.Digest, _ string) {
			calls = append(calls, string(class))
		})
	without := func(clear func(*cordon.HostFacts)) cordonhost.Hello {
		h := testHello(true)
		clear(h.Facts)
		return h
	}
	withheld := []domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopControl}
	for _, step := range []struct {
		name     string
		hello    cordonhost.Hello
		err      error
		want     []domain.ExecutionHostCondition
		regained bool
	}{
		{"approved at first", testHello(true), nil, nil, false},
		{"no Screen Recording", without(func(f *cordon.HostFacts) { f.ScreenRecording = false }), nil, withheld, false},
		{"approved again", testHello(true), nil, nil, true},
		{"still approved", testHello(true), nil, nil, false},
		{"no Accessibility", without(func(f *cordon.HostFacts) { f.Accessibility = false }), nil, withheld, false},
		{"neither", without(func(f *cordon.HostFacts) { f.Accessibility, f.ScreenRecording = false, false }), nil, withheld, false},
		{
			"unreachable",
			cordonhost.Hello{},
			errors.New("refused"),
			[]domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopControl, domain.ExecutionHostUnreachable},
			false,
		},
		{"back, approved", testHello(true), nil, nil, true},
		{"another account at the console", without(func(f *cordon.HostFacts) { f.Console = false }), nil, withheld, false},
		{"the console again", testHello(true), nil, nil, true},
	} {
		hello, err = step.hello, step.err
		hello.Configurations = append(hello.Configurations, cordonhost.ClassConfiguration{
			Class: domain.BackendUncordonedDesktopHostProcess, Digest: proofsDigest,
		})
		reached, observeErr := o.observe(t.Context())
		if observeErr != nil || reached != (step.err == nil) {
			t.Fatalf("%s: observe = %t, %v", step.name, reached, observeErr)
		}
		if got := hostConditions(t, st); !slices.Equal(got, step.want) {
			t.Fatalf("%s: conditions = %v, want %v", step.name, got, step.want)
		}
		if !reached {
			continue
		}
		calls = nil
		o.joinClasses(t.Context())
		want := []string{string(domain.BackendCordonedHostProcess), string(domain.BackendUncordonedSimulatorHostProcess)}
		if len(step.want) == 0 {
			want = append(want, string(domain.BackendUncordonedDesktopHostProcess))
		}
		if step.regained {
			want = append([]string{"regained"}, want...)
		}
		if !slices.Equal(calls, want) {
			t.Fatalf("%s: the joins called %v, want %v", step.name, calls, want)
		}
	}
}

// TestHostObserverRecordsTheHello walks the observer through each hello
// outcome and shows the conditions it leaves and the Writes it opens: one
// per change, none when nothing changed.
func TestHostObserverRecordsTheHello(t *testing.T) {
	t.Parallel()
	st := &countingStore{Store: namedHostStore(t)}
	var (
		hello cordonhost.Hello
		err   error
	)
	o := newHostObserver(namedTestHost, func(context.Context) (cordonhost.Hello, error) { return hello, err },
		nil, st, slog.New(slog.DiscardHandler), nil, nil)
	noFacts := testHello(true)
	noFacts.Facts = nil
	zero, warning := cordon.MemoryPressure(0), cordon.MemoryPressure(2)
	pressured := []domain.ExecutionHostCondition{domain.ExecutionHostMemoryPressure}
	pressuredAndUnreachable := []domain.ExecutionHostCondition{
		domain.ExecutionHostMemoryPressure, domain.ExecutionHostUnreachable,
	}
	for _, step := range []struct {
		name    string
		hello   cordonhost.Hello
		err     error
		reached bool
		want    []domain.ExecutionHostCondition
		writes  int32
	}{
		{"reached with a desktop session", testHello(true), nil, true, nil, 1},
		{"the same again", testHello(true), nil, true, nil, 0},
		{"reached with none", testHello(false), nil, true, []domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession}, 1},
		{
			"another build",
			cordonhost.Hello{},
			&cordonhost.BuildMismatchError{Launcher: "next", Client: "build"}, false,
			[]domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession, domain.ExecutionHostOtherBuild},
			1,
		},
		{
			"another build, from an older launcher",
			cordonhost.Hello{},
			cordonhost.ErrBuildMismatch, false,
			[]domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession, domain.ExecutionHostOtherBuild},
			0,
		},
		{
			"another build, then the forward is down",
			cordonhost.Hello{},
			errors.New("no such file"), false,
			[]domain.ExecutionHostCondition{
				domain.ExecutionHostNoDesktopSession, domain.ExecutionHostOtherBuild, domain.ExecutionHostUnreachable,
			},
			1,
		},
		{
			"still on another build when it answers",
			cordonhost.Hello{},
			cordonhost.ErrBuildMismatch, false,
			[]domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession, domain.ExecutionHostOtherBuild},
			1,
		},
		{
			"the builds match, with unreadable facts", noFacts, nil, false,
			[]domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession, domain.ExecutionHostUnreachable},
			1,
		},
		{
			"the forward is down",
			cordonhost.Hello{},
			errors.New("connect to the launcher: no such file"), false,
			[]domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession, domain.ExecutionHostUnreachable},
			0,
		},
		{"back with a desktop session", testHello(true), nil, true, nil, 1},
		{"under memory pressure", testPressureHello(&warning), nil, true, pressured, 1},
		{"a level the kernel doesn't define", testPressureHello(&zero), nil, true, pressured, 0},
		{"pressure, then the forward is down", cordonhost.Hello{}, errors.New("no such file"), false, pressuredAndUnreachable, 1},
		{"back at a normal level", testHello(true), nil, true, nil, 1},
		{"no level", testPressureHello(nil), nil, true, pressured, 1},
		{"a normal level again", testHello(true), nil, true, nil, 1},
		{"a normal level, then the forward is down", cordonhost.Hello{}, errors.New("no such file"), false, []domain.ExecutionHostCondition{domain.ExecutionHostUnreachable}, 1},
		{"back under pressure", testPressureHello(&warning), nil, true, pressured, 1},
		{"normal at the end", testHello(true), nil, true, nil, 1},
	} {
		hello, err = step.hello, step.err
		before := st.writes.Load()
		reached, observeErr := o.observe(t.Context())
		if observeErr != nil || reached != step.reached {
			t.Fatalf("%s: observe = %t, %v; want %t", step.name, reached, observeErr, step.reached)
		}
		if got := hostConditions(t, st.Store); !slices.Equal(got, step.want) {
			t.Fatalf("%s: conditions = %v, want %v", step.name, got, step.want)
		}
		if got := st.writes.Load() - before; got != step.writes {
			t.Fatalf("%s: %d writes, want %d", step.name, got, step.writes)
		}
	}
	for _, configuration := range testHello(true).Configurations {
		if got := o.configurationDigest(configuration.Class); got != configuration.Digest || got == "" {
			t.Fatalf("%s digest = %q, want the newest hello's %q", configuration.Class, got, configuration.Digest)
		}
	}
	named := &namedHosts{observers: map[domain.ExecutionHostID]*hostObserver{namedTestHost: o}}
	simulator, cordoned := domain.BackendUncordonedSimulatorHostProcess, domain.BackendCordonedHostProcess
	for _, class := range []domain.RunnerBackendClass{cordoned, simulator} {
		if got := named.hostConfiguration(namedTestHost, class); got != o.configurationDigest(class) {
			t.Fatalf("the host's %s configuration = %q, want its hello's", class, got)
		}
	}
	// What a host doesn't name places and starts nothing: the daemon's own
	// host, a class the launcher doesn't serve, and a composition with no
	// named host at all.
	for name, got := range map[string]domain.Digest{
		"the daemon's host":               named.hostConfiguration(domain.DaemonHostID, simulator),
		"the daemon's host's cordon":      named.hostConfiguration(domain.DaemonHostID, cordoned),
		"another class":                   named.hostConfiguration(namedTestHost, domain.BackendUncordonedDesktopHostProcess),
		"a warded launch":                 named.hostConfiguration(namedTestHost, domain.BackendFreshVMReadOnlyVolumeHandoff),
		"no named hosts":                  (*namedHosts)(nil).hostConfiguration(namedTestHost, simulator),
		"no named hosts' cordoned launch": (*namedHosts)(nil).hostConfiguration(namedTestHost, cordoned),
	} {
		if got != "" {
			t.Fatalf("%s yields a configuration %q, want none", name, got)
		}
	}
	// Only a host with a composed gate is offered a cordoned writer.
	named.gates = map[domain.ExecutionHostID]*cordonGate{"host-b": nil, "host-a": nil}
	if got := named.ids(); !slices.Equal(got, []domain.ExecutionHostID{"host-a", "host-b"}) {
		t.Fatalf("composed hosts = %v, want both gates in id order", got)
	}
	if got := (*namedHosts)(nil).ids(); len(got) != 0 {
		t.Fatalf("composed hosts of none = %v", got)
	}

	// A hello cut short by shutdown records nothing, whether ctx ended or
	// shutdown detached the client first.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	hello, err = cordonhost.Hello{}, context.Canceled
	before := st.writes.Load()
	if reached, err := o.observe(ctx); reached || err != nil || st.writes.Load() != before {
		t.Fatalf("observe at shutdown = %t, %v, %d writes; want nothing recorded", reached, err, st.writes.Load()-before)
	}
	hello, err = cordonhost.Hello{}, cordon.ErrDetached
	if reached, err := o.observe(t.Context()); reached || err != nil || st.writes.Load() != before {
		t.Fatalf("observe on a detached client = %t, %v, %d writes; want nothing recorded", reached, err, st.writes.Load()-before)
	}
}

// A host's other build is what its newest refused hello named, until the
// builds match. Each change to it is told, so the notice that names it
// follows, and a hello that repeats it tells nothing.
func TestHostObserverKeepsTheOtherBuild(t *testing.T) {
	t.Parallel()
	st := &countingStore{Store: namedHostStore(t)}
	var (
		hello cordonhost.Hello
		err   error
		calls int
	)
	o := newHostObserver(namedTestHost, func(context.Context) (cordonhost.Hello, error) { return hello, err },
		nil, st, slog.New(slog.DiscardHandler), nil, nil)
	named := &namedHosts{observers: map[domain.ExecutionHostID]*hostObserver{namedTestHost: o}}
	failing := &failingHostStore{hostConditionStore: st}
	o.store = failing
	mismatch := func(build string) error { return &cordonhost.BuildMismatchError{Launcher: build, Client: "build"} }
	down := errors.New("no such file")
	for _, step := range []struct {
		name    string
		err     error
		fail    bool
		build   string
		known   bool
		changed bool
	}{
		{name: "before another build", err: down},
		{name: "another build", err: mismatch("next"), build: "next", known: true, changed: true},
		{name: "again", err: mismatch("next"), build: "next", known: true},
		{name: "a third build", err: mismatch("third"), build: "third", known: true, changed: true},
		{name: "down", err: down, build: "third", known: true, changed: true},
		{name: "an older launcher", err: cordonhost.ErrBuildMismatch, known: true, changed: true},
		{name: "the builds match, not recorded", fail: true, known: true, changed: true},
		{name: "the builds match", changed: true},
	} {
		hello, err, failing.err = cordonhost.Hello{}, step.err, nil
		if step.err == nil {
			hello = testHello(true)
		}
		if step.fail {
			failing.err = errors.New("the store is read-only")
		}
		calls = 0
		o.changed = func() { calls++ }
		if _, err := o.observe(t.Context()); (err != nil) != step.fail {
			t.Fatalf("%s: observe = %v", step.name, err)
		}
		build, known := named.otherBuild(namedTestHost)
		if build != step.build || known != step.known || (calls > 0) != step.changed {
			t.Fatalf("%s: the other build is %q, %t, told %d times; want %q, %t, told %t",
				step.name, build, known, calls, step.build, step.known, step.changed)
		}
	}
	if _, known := (*namedHosts)(nil).otherBuild(namedTestHost); known {
		t.Fatal("a composition with no named host knows another build")
	}
	if _, known := named.otherBuild(domain.DaemonHostID); known {
		t.Fatal("the daemon's own host has another build")
	}
}

// A launch a host holds when it turns to another build stays held there, and
// is still the host's when the builds match again.
func TestOtherBuildHoldsItsLaunches(t *testing.T) {
	t.Parallel()
	st := troubleStore(t)
	invocation := holdLaunch(t, st.Store, "held")
	var err error
	o := newHostObserver(namedTestHost, func(context.Context) (cordonhost.Hello, error) { return testHello(true), err },
		&fakeLeftovers{}, st, slog.New(slog.DiscardHandler), nil, nil)
	for _, step := range []struct {
		err  error
		want []domain.ExecutionHostCondition
	}{
		{cordonhost.ErrBuildMismatch, []domain.ExecutionHostCondition{domain.ExecutionHostOtherBuild}},
		{nil, nil},
	} {
		err = step.err
		if _, err := o.observe(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := hostConditions(t, st.Store); !slices.Equal(got, step.want) {
			t.Fatalf("after %v the host carries %v, want %v", step.err, got, step.want)
		}
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			held, err := tx.ExecutionHostLaunches(t.Context(), namedTestHost)
			if err == nil && (len(held) != 1 || held[0].InvocationID != invocation) {
				err = fmt.Errorf("the host holds %v, want %s", held, invocation)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// failingHostStore fails each Write while err is set.
type failingHostStore struct {
	hostConditionStore
	err error
}

func (f *failingHostStore) Write(ctx context.Context, fn func(*store.WriteTx) error) error {
	if f.err != nil {
		return f.err
	}
	return f.hostConditionStore.Write(ctx, fn)
}

// TestHostObserverJoinsAndStopsForARemovedHost runs the observer's
// loop: after each good hello it joins the suite of each class the hello
// names, under the launcher process that answered, and each join reads the
// newest hello's digest. It reads again on each forward change, and stops
// once the host is removed.
func TestHostObserverJoinsAndStopsForARemovedHost(t *testing.T) {
	t.Parallel()
	st := namedHostStore(t)
	hellos := make(chan struct{})
	var (
		mu    sync.Mutex
		calls int
	)
	first, second := testHello(true), testHello(true)
	first.Launcher, second.Launcher = "first", "second"
	second.Configurations = testConfigurations("changed")
	hello := func(context.Context) (cordonhost.Hello, error) {
		defer func() { hellos <- struct{}{} }()
		mu.Lock()
		defer mu.Unlock()
		calls++
		switch calls {
		case 1:
			return cordonhost.Hello{}, errors.New("connect to the launcher: refused")
		case 2:
			return first, nil
		default:
			return second, nil
		}
	}
	type join struct {
		class  domain.RunnerBackendClass
		digest func() domain.Digest
		on     string
	}
	joins := make(chan join, 8)
	o := newHostObserver(namedTestHost, hello, nil, st, slog.New(slog.DiscardHandler), func() {},
		func(_ context.Context, class domain.RunnerBackendClass, digest func() domain.Digest, launcher string) {
			joins <- join{class, digest, launcher}
		})
	done := make(chan struct{})
	go func() {
		o.run(t.Context())
		close(done)
	}()
	<-hellos // unreachable: no join
	o.forwardChanged(true)
	<-hellos // reached: joins
	if first, second := <-joins, <-joins; first.on != "first" || second.on != "first" {
		t.Fatalf("the first joins are on launchers %q and %q", first.on, second.on)
	}
	o.forwardChanged(true)
	<-hellos // reached again, as another launcher: joins again
	joined := []join{<-joins, <-joins}
	for i, want := range second.Configurations {
		if joined[i].on != "second" || joined[i].class != want.Class || joined[i].digest() != want.Digest {
			t.Fatalf("join %d = %s reading %q, want %s reading the newest hello's %q",
				i, joined[i].class, joined[i].digest(), want.Class, want.Digest)
		}
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RemoveExecutionHost(t.Context(), namedTestHost)
	}); err != nil {
		t.Fatal(err)
	}
	o.forwardChanged(false)
	<-hellos
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the observer kept running for a removed host")
	}
	if len(joins) != 0 {
		t.Fatal("the observer joined with no good hello before it")
	}
}

// TestComposeNamedHostPinsTheRecordedKey composes one host's parts and
// shows the known_hosts file holds only the recorded key under the host's
// id, and the forward's socket sits in the daemon's socket directory.
func TestComposeNamedHostPinsTheRecordedKey(t *testing.T) {
	t.Parallel()
	st := namedHostStore(t)
	state := shortTempDir(t)
	var host domain.ExecutionHost
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		host, err = tx.ExecutionHost(t.Context(), namedTestHost)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cfg := ClaudeDriverConfig{StateDir: state, ExecutionHosts: ExecutionHostsConfig{
		LauncherSocket: "/Users/agent/Library/Application Support/Freeside/launcher/launcher.sock", Build: "build",
	}}
	proofs := newCordonProofs(st, nil)
	gates := cordonGateConfig{store: st, logger: slog.New(slog.DiscardHandler), scanRoot: filepath.Join(state, "scan")}
	h, err := composeNamedHost(cfg, host, proofs, refusingSeeder{}, gates, filepath.Join(state, "runs"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if h.gate == nil || h.forward == nil || h.observer == nil {
		t.Fatalf("composed %+v, want a gate, a forward, and an observer", h)
	}
	facts := &cordon.HostFacts{ScreenRecording: true}
	h.observer.newest.Store(&cordonhost.Hello{Facts: facts})
	if got := h.gate.facts(); got != facts {
		t.Fatalf("the gate reads facts %+v, want its host's newest %+v", got, facts)
	}
	body, err := os.ReadFile(filepath.Join(state, executionHostsDir, string(namedTestHost), "known_hosts")) //nolint:gosec // G304: the test's state directory
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(body), string(namedTestHost)+" "+testHostKey+"\n"; got != want {
		t.Fatalf("known_hosts = %q, want %q", got, want)
	}
	noAccount := host
	noAccount.RunAccount = domain.HostRunAccount{}
	if _, err := composeNamedHost(cfg, noAccount, proofs, refusingSeeder{}, gates, filepath.Join(state, "runs"), slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a host with no run account was composed")
	}
}

// TestComposeNamedHostsWithoutALauncherSocketComposesNone shows a daemon
// with no launcher socket configured composes no named host and fails
// nothing, and sets unreachable on a host an earlier start reached.
func TestComposeNamedHostsWithoutALauncherSocketComposesNone(t *testing.T) {
	t.Parallel()
	st := namedHostStore(t)
	// An earlier start reached the host, so its record says reachable.
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(t.Context(), namedTestHost, domain.ExecutionHostUnreachable)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gates := cordonGateConfig{store: st, logger: slog.New(slog.DiscardHandler)}
	named, err := composeNamedHosts(t.Context(), ClaudeDriverConfig{StateDir: t.TempDir()}, newCordonProofs(st, nil),
		refusingSeeder{}, gates, t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil || named != nil {
		t.Fatalf("composeNamedHosts = %v, %v; want none", named, err)
	}
	if got := hostConditions(t, st); !slices.Equal(got, []domain.ExecutionHostCondition{domain.ExecutionHostUnreachable}) {
		t.Fatalf("conditions = %v, want unreachable", got)
	}
}

// TestComposeNamedHostsClosesEachHostUntilItsFirstReading: a composed host
// whose record an earlier start left open is under memory_pressure before any
// hello, and a failed hello leaves it so. The host's address refuses every
// connection.
func TestComposeNamedHostsClosesEachHostUntilItsFirstReading(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(cordonhost.SSHKeygen); err != nil {
		t.Skipf("no %s: %v", cordonhost.SSHKeygen, err)
	}
	st := namedHostStore(t)
	account := "agent"
	const id = domain.ExecutionHostID("hfedcba9876543210")
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.RemoveExecutionHost(t.Context(), namedTestHost); err != nil {
			return err
		}
		return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{
			ID: id, Name: "local", RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "127.0.0.1:1", HostKey: testHostKey},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	state := shortTempDir(t)
	cfg := ClaudeDriverConfig{StateDir: state, ExecutionHosts: ExecutionHostsConfig{
		LauncherSocket: "/tmp/launcher.sock", Build: "build",
	}}
	gates := cordonGateConfig{store: st, logger: slog.New(slog.DiscardHandler), scanRoot: filepath.Join(state, "scan")}
	named, err := composeNamedHosts(t.Context(), cfg, newCordonProofs(st, nil), refusingSeeder{}, gates,
		filepath.Join(state, "runs"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = named.Close(context.Background()) })
	if named.gates[id] == nil {
		t.Fatal("the host was not composed")
	}
	if !slices.Contains(conditionsOf(t, st, id), domain.ExecutionHostMemoryPressure) {
		t.Fatalf("conditions = %v, want memory_pressure before the first hello", conditionsOf(t, st, id))
	}
}

// fakeLauncherSocket serves a socket whose launcher says hello as build
// and records every byte a client sends it.
func fakeLauncherSocket(t *testing.T, build string) (string, func() []byte) {
	t.Helper()
	socket := filepath.Join(shortTempDir(t), "l.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var (
		mu       sync.Mutex
		received []byte
		wg       sync.WaitGroup
	)
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			hello, err := json.Marshal(map[string]any{"kind": "hello", "hello": map[string]any{
				"build": build, "configuration_digest": contentaddr.Sum([]byte("config")),
				"account": map[string]any{"name": "agent", "uid": 501},
			}})
			if err != nil {
				panic(err)
			}
			frame := binary.BigEndian.AppendUint32(nil, uint32(len(hello))) //nolint:gosec // G115: a small fixture
			_, _ = conn.Write(append(frame, hello...))
			body, _ := io.ReadAll(conn)
			mu.Lock()
			received = append(received, body...)
			mu.Unlock()
			_ = conn.Close()
		}
	})
	return socket, func() []byte {
		_ = ln.Close()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(received)
	}
}

// TestCordonGateSendsNoTokenToAnUnreachableOrOtherBuildHost runs a
// named host's gate over a real launcher client. A launcher on another
// build is refused at its hello: the client sent its own hello and nothing
// else, no launch and no token. A forward that is down sends nothing, and
// its error is not a detach, so the driver asks whether the run started
// before it decides anything.
func TestCordonGateSendsNoTokenToAnUnreachableOrOtherBuildHost(t *testing.T) {
	t.Parallel()
	socket, received := fakeLauncherSocket(t, "other-build")
	newClient := func(socket string) *cordonhost.Client {
		c, err := cordonhost.NewClient(cordonhost.ClientConfig{
			Socket: socket, Build: "build", Seeder: refusingSeeder{}, Recorder: StoreConformanceRecorder{},
			ScratchRoot: t.TempDir(), ExportRoot: t.TempDir(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	gate, reads := newTestCordonGate(t, newFakeCordonLauncher(), false)
	gate.backend = newClient(socket)
	_, err := gate.Launch(t.Context(), testGateLaunch())
	if !errors.Is(err, cordonhost.ErrBuildMismatch) {
		t.Fatalf("Launch on another build = %v, want ErrBuildMismatch", err)
	}
	body := received()
	if strings.Contains(string(body), authAddTestToken) || strings.Contains(string(body), `"launch"`) {
		t.Fatalf("the client sent a launch or its token to another build: %q", body)
	}
	if !strings.Contains(string(body), `"hello"`) {
		t.Fatalf("the client sent %q, want its own hello", body)
	}
	if len(*reads) > 1 {
		t.Fatalf("token reads = %v", *reads)
	}

	// Recovery learns nothing there, so it decides nothing: no answer that
	// ends the run, and none that the run never started.
	socket, received = fakeLauncherSocket(t, "other-build")
	gate.backend = newClient(socket)
	_, recoverErr := gate.Recover(t.Context(), stage.CordonExportRequest{RunID: "run-1"})
	started, startedErr := gate.Started(t.Context(), "run-1")
	for what, err := range map[string]error{"Recover": recoverErr, "Started": startedErr} {
		if !errors.Is(err, cordonhost.ErrBuildMismatch) || errors.Is(err, stage.ErrCordonNoRun) ||
			errors.Is(err, stage.ErrCordonEndUnproven) || errors.Is(err, stage.ErrCordonDetached) ||
			errors.Is(err, stage.ErrCordonHostLost) {
			t.Fatalf("%s on another build = %v, want the plain mismatch", what, err)
		}
	}
	if body := received(); started || strings.Contains(string(body), "run-1") {
		t.Fatalf("recovery asked another build: %t, %q", started, body)
	}

	gate, _ = newTestCordonGate(t, newFakeCordonLauncher(), false)
	gate.backend = newClient(filepath.Join(shortTempDir(t), "down.sock"))
	_, err = gate.Launch(t.Context(), testGateLaunch())
	if err == nil || errors.Is(err, cordon.ErrDetached) {
		t.Fatalf("Launch over a down forward = %v, want a plain connect error", err)
	}
}

// shortTempDir is a temporary directory short enough to hold a Unix
// socket, whose path is limited to 104 bytes. It is under /tmp because
// check.sh puts the tests' TMPDIR under HOME, and the forward's socket path
// under that can exceed the limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "eh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestDaemonSecretsCreatesTheSocketDirectory(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	secrets, err := daemonSecrets(state)
	if err != nil {
		t.Fatal(err)
	}
	sockets := filepath.Join(state, forwardSocketsDir)
	if info, err := os.Stat(sockets); err != nil || !info.IsDir() {
		t.Fatalf("the socket directory = %v, want it made before any forward", err)
	}
	if !slices.Equal(secrets.SocketDirs, []string{sockets}) || !slices.Equal(secrets.Files, []string{daemonKeyPath(state)}) {
		t.Fatalf("secrets = %+v, want the daemon's key and the socket directory", secrets)
	}
}

func TestCordonGatesCloseDetachesEveryGate(t *testing.T) {
	t.Parallel()
	daemonBackend, namedBackend := newFakeCordonLauncher(), newFakeCordonLauncher()
	daemonGate, _ := newTestCordonGate(t, daemonBackend, false)
	namedGate, _ := newTestCordonGate(t, namedBackend, false)
	named := &namedHosts{gates: map[domain.ExecutionHostID]*cordonGate{"host-b": namedGate}, cancel: func() {}}
	if err := (cordonGates{gates: []*cordonGate{daemonGate}, named: named}).Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, backend := range map[string]*fakeCordonLauncher{"daemon's": daemonBackend, "named": namedBackend} {
		select {
		case <-backend.detached:
		default:
			t.Errorf("Close left the %s gate attached", name)
		}
	}
}
