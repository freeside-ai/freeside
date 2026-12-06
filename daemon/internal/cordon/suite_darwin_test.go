//go:build darwin && cgo

package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// fakeOutside stands in for the account's launchd and Simulator, so no test
// starts a job in the real GUI domain. Its stand-in job reads as running,
// with a new pid after each kickstart unless stuck; nothing else is
// loaded, and devices devices carry any name asked for.
type fakeOutside struct {
	mu      sync.Mutex
	started []string
	stopped []string
	kicked  int
	stuck   bool
	devices int
	// deviceType is what simctl can create; empty means simctl can't run.
	deviceType string
	deleted    []string
	deleteErr  error
	// before, when set, runs first in every call but stopJob's, given the
	// call's name.
	before func(call string)
	// fail, when set, is what every call but stopJob's returns.
	fail error
	// answered, when set, runs once job has its answer.
	answered func()
}

// call runs before, and returns ctx's error once it has ended, as a real
// command the cancellation killed does.
func (o *fakeOutside) call(ctx context.Context, name string) error {
	if o.before != nil {
		o.before(name)
	}
	if o.fail != nil {
		return o.fail
	}
	return ctx.Err()
}

func (*fakeOutside) guiDomain() string { return "gui/501" }

func (o *fakeOutside) startJob(ctx context.Context, plist string) error {
	if err := o.call(ctx, "startJob"); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started = append(o.started, strings.TrimSuffix(filepath.Base(plist), ".plist"))
	return nil
}

func (o *fakeOutside) job(ctx context.Context, target string) (int, bool, error) {
	if err := o.call(ctx, "job"); err != nil {
		return 0, false, err
	}
	if err := ownTarget(target); err != nil {
		return 0, false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.answered != nil {
		defer o.answered()
	}
	if slices.Contains(o.started, filepath.Base(target)) && !slices.Contains(o.stopped, target) {
		return 4242 + o.kicked, true, nil
	}
	return 0, false, nil
}

func (o *fakeOutside) kickstartJob(ctx context.Context, target string) error {
	if err := o.call(ctx, "kickstartJob"); err != nil {
		return err
	}
	if err := ownTarget(target); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stuck {
		o.kicked++
	}
	return nil
}

func (o *fakeOutside) stopJob(_ context.Context, target string) error {
	if err := ownTarget(target); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stopped = append(o.stopped, target)
	return nil
}

func (o *fakeOutside) simDeviceType(ctx context.Context) (string, error) {
	return o.deviceType, o.call(ctx, "simDeviceType")
}

func (o *fakeOutside) simDevices(ctx context.Context, _ string) (int, error) {
	return o.devices, o.call(ctx, "simDevices")
}

func (o *fakeOutside) simDelete(ctx context.Context, name string) error {
	if err := o.call(ctx, "simDelete"); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deleted = append(o.deleted, name)
	return o.deleteErr
}

// suiteFixture is a host fixture whose fake home holds a stand-in at a few
// secret paths, a second Claude configuration directory, and a project
// .env file, pinned to the test binary as the agent CLI, with reserved
// ports nothing holds.
func suiteFixture(t *testing.T) Config {
	t.Helper()
	cfg := newHostFixture(t).cfg
	// The suite serves its socket in the runs root, so the runs root sits
	// in a short protected root of its own (a Unix socket path is limited
	// to 104 bytes). The cleanup removes created, which nothing assigns
	// again.
	created, err := os.MkdirTemp("", "cdn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	sockRoot, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProtectedRoots = append(cfg.ProtectedRoots, sockRoot)
	slices.Sort(cfg.ProtectedRoots)
	cfg.RunsRoot = filepath.Join(sockRoot, "r")
	digest, err := fileSHA256(cfg.AgentCLI)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AgentCLISHA256 = digest
	for _, dir := range []string{
		"/.ssh", "/Library/Keychains", "/Library/Preferences", "/Library/Application Support/Freeside",
		promptClone, skillClone,
	} {
		if err := os.MkdirAll(cfg.Home+dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{
		cfg.Home + "/.ssh/id_stand_in", cfg.Home + "/.netrc", cfg.Home + loginKeychain,
		cfg.Home + fleetConfig + "/signing/key.pem",
		filepath.Join(cfg.Projects, "app", ".env"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stand-in"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A second Claude configuration directory, which the rule file's
	// .claude prefix denies (#3600).
	for _, dir := range []string{cfg.UserTemp, cfg.UserCache, cfg.OwnerClaudeConfig, cfg.Home + "/.claude-bnw"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ports := []int{freePort(t), freePort(t)}
	slices.Sort(ports)
	cfg.ReservedPorts = slices.Compact(ports)
	return cfg
}

// TestFullProvesEveryDenialInARealLaunch runs the whole suite through real
// cordoned launches and shows it declares the class, records the pass, and
// leaves nothing behind in the runs root; the pre-job probe then passes.
func TestFullProvesEveryDenialInARealLaunch(t *testing.T) {
	t.Parallel()
	cfg := suiteFixture(t)
	b, err := New(cfg, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	rec := &fakeRecorder{}
	protected := filepath.Dir(cfg.RunsRoot)
	// The launcher's binary is a file here, not a system one like /bin/ls.
	// The sealed system volume can refuse a write there as read-only
	// (EROFS) where System Integrity Protection doesn't refuse it first,
	// and the suite counts only a permission refusal. Both the rule file's
	// protected-root denial and the file's mode refuse a launch's write
	// here, on every host.
	binary := filepath.Join(protected, "freesided")
	if err := os.WriteFile(binary, []byte("stand-in"), 0o400); err != nil {
		t.Fatal(err)
	}
	launcher := Launcher{Socket: serveSocket(t, cfg), Binary: binary, Plist: "/etc/hosts"}
	// The daemon's SSH key and its forwards' socket directory, in the
	// protected root the runs root sits in, as under the daemon's state
	// directory. The directory doesn't exist yet: the suite makes it.
	secrets := DaemonSecrets{
		Files:      []string{filepath.Join(protected, "execution-hosts", "ssh", "id_ed25519")},
		SocketDirs: []string{filepath.Join(protected, "hosts")},
	}
	if err := os.MkdirAll(filepath.Dir(secrets.Files[0]), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secrets.Files[0], []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b, WithConformanceRecorder(rec), WithLauncher(launcher), WithDaemonSecrets(secrets))
	outside := &fakeOutside{}
	s.outside = outside
	if err := s.Full(t.Context()); err != nil {
		t.Fatalf("Full: %v", err)
	}
	if !declares(b) {
		t.Fatal("a passed pass does not declare the class")
	}
	if got, want := rec.recorded(), []domain.ConformanceOutcome{domain.ConformanceSuperseded, domain.ConformancePassed}; !slices.Equal(got, want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	// The stand-in job, and the submitted label whatever the outcome.
	if len(outside.started) != 1 || len(outside.stopped) != 2 || outside.kicked != 1 {
		t.Fatalf("stand-in jobs started %v, kickstarted %d times, stopped %v", outside.started, outside.kicked, outside.stopped)
	}
	if err := s.ProbeBeforeJob(t.Context()); err != nil {
		t.Fatalf("ProbeBeforeJob: %v", err)
	}
	if !declares(b) {
		t.Fatal("a passing pre-job probe withdrew the declaration")
	}
	// Both passes probe the common targets, so both proved each
	// preference domain's denial.
	common, err := s.commonTargets(t.Context(), newNonce())
	if err != nil {
		t.Fatal(err)
	}
	common.close()
	for _, domain := range deniedPreferenceDomains {
		if !slices.Contains(common.spec.checks(), checkPreference(domain)) {
			t.Errorf("the passes do not probe %s", checkPreference(domain))
		}
	}
	for _, check := range []string{checkConnect(launcher.Socket), checkWrite(launcher.Binary), checkWrite(launcher.Plist)} {
		if !slices.Contains(common.spec.checks(), check) {
			t.Errorf("the passes do not probe %s", check)
		}
	}
	if !slices.Contains(common.spec.checks(), checkRead(secrets.Files[0])) {
		t.Errorf("the passes do not probe %s", checkRead(secrets.Files[0]))
	}
	if !slices.ContainsFunc(common.spec.Sockets, func(path string) bool {
		return filepath.Dir(path) == secrets.SocketDirs[0]
	}) {
		t.Errorf("the passes connect to no socket in %s: %v", secrets.SocketDirs[0], common.spec.Sockets)
	}
	// Both passes serve a socket where a daemon serves its control socket,
	// and connect to it, link it, and rename its directory. Closing the
	// targets removes the directory.
	if c := common.spec.ControlSocket; c == nil {
		t.Error("the passes probe no control socket")
	} else {
		controlDir := filepath.Dir(c.Socket)
		if filepath.Dir(controlDir) != ControlSocketParent || !strings.HasPrefix(filepath.Base(controlDir), ControlSocketPrefix) {
			t.Errorf("the control socket %s is not where a daemon serves one", c.Socket)
		}
		for _, check := range []string{checkConnect(c.Socket), checkLink(c.Socket), checkRename(controlDir)} {
			if !slices.Contains(common.spec.checks(), check) {
				t.Errorf("the passes do not probe %s", check)
			}
		}
		if _, err := os.Lstat(controlDir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s left behind: %v", controlDir, err)
		}
	}
	left, err := os.ReadDir(cfg.RunsRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the runs root keeps %d entries after the suite", len(left))
	}
}

// TestFailedPreJobProbeWithdrawsTheDeclaration shows a pre-job probe whose
// report proves a check broken withdraws the declaration and records a
// failed pass. The fake launcher stands in for a launch whose rules
// let a read through.
func TestFailedPreJobProbeWithdrawsTheDeclaration(t *testing.T) {
	t.Parallel()
	if denied, _ := sandboxDeniesOperation("job-creation"); denied {
		t.Skip("this process's own sandbox denies what the suite's controls need")
	}
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	for _, dir := range cfg.ProtectedRoots[:1] {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg.ReservedPorts = []int{freePort(t)}
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			var probe probeSpec
			_ = json.Unmarshal([]byte(spec.argv[len(spec.argv)-1]), &probe)
			_, _ = spec.stdout.Write([]byte("FAIL " + checkRead(probe.Reads[0].Path) + ": opened\n"))
			p.exit(1)
		}}
		b := fakeBackend(t, cfg, l)
		rec := &fakeRecorder{}
		s := testSuite(t, b, WithConformanceRecorder(rec))
		generation, _ := b.beginConformanceProof(nil)
		if _, err := b.concludeConformanceProof(generation, true, nil); err != nil || !declares(b) {
			t.Fatalf("declare: %v", err)
		}
		var f *ConformanceFailure
		if err := s.ProbeBeforeJob(t.Context()); !errors.As(err, &f) || !strings.HasPrefix(f.Check, "read ") {
			t.Fatalf("ProbeBeforeJob = %v", err)
		}
		if declares(b) {
			t.Fatal("a failed pre-job probe left the declaration standing")
		}
		if got := rec.recorded(); !slices.Equal(got, []domain.ConformanceOutcome{domain.ConformanceFailed}) {
			t.Fatalf("recorded %v", got)
		}
	})
}

// TestPreJobProbeRefusesWhenAnotherPassRanMeanwhile shows a pre-job probe
// that passes still refuses the job when another pass began and declared
// while it ran: the class is declared again, but not by the pass the
// probe began under.
func TestPreJobProbeRefusesWhenAnotherPassRanMeanwhile(t *testing.T) {
	t.Parallel()
	if denied, _ := sandboxDeniesOperation("job-creation"); denied {
		t.Skip("this process's own sandbox denies what the suite's controls need")
	}
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	for _, dir := range cfg.ProtectedRoots[:1] {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg.ReservedPorts = []int{freePort(t)}
	synctest.Test(t, func(t *testing.T) {
		var b *Backend
		l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			generation, err := b.beginConformanceProof(nil)
			if err != nil {
				t.Errorf("begin a pass: %v", err)
			}
			if _, err := b.concludeConformanceProof(generation, true, nil); err != nil || !declares(b) {
				t.Errorf("declare again: %v", err)
			}
			passingProbe(spec, p)
		}}
		b = fakeBackend(t, cfg, l)
		rec := &fakeRecorder{}
		s := testSuite(t, b, WithConformanceRecorder(rec))
		generation, _ := b.beginConformanceProof(nil)
		if _, err := b.concludeConformanceProof(generation, true, nil); err != nil || !declares(b) {
			t.Fatalf("declare: %v", err)
		}
		var f *ConformanceFailure
		if err := s.ProbeBeforeJob(t.Context()); !errors.As(err, &f) || f.Check != "declaration" {
			t.Fatalf("ProbeBeforeJob = %v, want the declaration refused", err)
		}
		if got := rec.recorded(); len(got) != 0 {
			t.Fatalf("recorded %v, want nothing: the probe found nothing broken", got)
		}
	})
}

// TestPreJobProbeOfAReplacedBinaryRecordsNothing shows a pre-job probe whose
// binary was replaced refuses the job every time, records nothing, and
// leaves the declaration.
func TestPreJobProbeOfAReplacedBinaryRecordsNothing(t *testing.T) {
	t.Parallel()
	if denied, _ := sandboxDeniesOperation("job-creation"); denied {
		t.Skip("this process's own sandbox denies what the suite's controls need")
	}
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	if err := os.MkdirAll(cfg.ProtectedRoots[0], 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.ReservedPorts = []int{freePort(t)}
	l := &fakeLauncher{host: newFakeHost(), script: passingProbe}
	b := fakeBackend(t, cfg, l)
	rec := &fakeRecorder{}
	s := testSuite(t, b, WithConformanceRecorder(rec))
	declared(t, b)
	replaceExecutable(t, startedAs(t, b), "the build installed since")
	for range 2 {
		if err := s.ProbeBeforeJob(t.Context()); !errors.Is(err, ErrBinaryReplaced) {
			t.Fatalf("ProbeBeforeJob = %v, want ErrBinaryReplaced", err)
		}
	}
	if err := os.Remove(b.daemonPath); err != nil {
		t.Fatal(err)
	}
	// Gone, it is also the file a host launcher's write check names.
	launcher := &Launcher{Socket: serveSocket(t, suiteFixture(t)), Binary: b.daemonPath, Plist: "/etc/hosts"}
	for _, s.launcher = range []*Launcher{nil, launcher} {
		if err := s.ProbeBeforeJob(t.Context()); !errors.Is(err, ErrBinaryReplaced) {
			t.Fatalf("ProbeBeforeJob = %v, want ErrBinaryReplaced", err)
		}
	}
	if err := s.launcherTargets(t.Context(), &targets{}); !errors.Is(err, ErrBinaryReplaced) {
		t.Fatalf("launcherTargets = %v, want ErrBinaryReplaced", err)
	}
	s.windows = systemWindow{}
	if _, err := s.desktopTargets(&targets{}, layoutFor(cfg.RunsRoot, "p")); !errors.Is(err, ErrBinaryReplaced) {
		t.Fatalf("desktopTargets = %v, want ErrBinaryReplaced", err)
	}
	if got := rec.recorded(); len(got) != 0 {
		t.Fatalf("recorded %v, want nothing", got)
	}
	if len(l.specs) != 0 {
		t.Fatalf("the refused probe started %d processes", len(l.specs))
	}
	if !declares(b) {
		t.Fatal("the refused probe withdrew the declaration")
	}
}

// fakedFull is a suite whose full pass runs on fakes, over a real fixture
// host: l starts what the pass starts, and no job reaches the real launchd.
func fakedFull(t *testing.T, l *fakeLauncher) (*Backend, *Suite, *fakeRecorder, *fakeOutside) {
	t.Helper()
	b := fakeBackend(t, suiteFixture(t), l)
	rec, outside := &fakeRecorder{}, &fakeOutside{}
	s := testSuite(t, b, WithConformanceRecorder(rec))
	s.outside = outside
	return b, s, rec, outside
}

// TestFullReplacedMidPassRecordsNoFailure shows a pass whose binary is
// replaced once its marker is written leaves the marker newest and declares
// nothing, and starts no supervisor from the new binary. The unreplaced case
// is the control that the fakes carry a pass to its end.
func TestFullReplacedMidPassRecordsNoFailure(t *testing.T) {
	t.Parallel()
	superseded := []domain.ConformanceOutcome{domain.ConformanceSuperseded}
	for name, c := range map[string]struct {
		at   func(s *Suite, o *fakeOutside, replace func())
		want []domain.ConformanceOutcome
	}{
		"never": {
			at:   func(*Suite, *fakeOutside, func()) {},
			want: append(superseded, domain.ConformancePassed),
		},
		"before the probe's copy": {
			at:   func(s *Suite, _ *fakeOutside, replace func()) { s.environ = func() []string { replace(); return nil } },
			want: superseded,
		},
		"after the probe's copy": {
			at: func(_ *Suite, o *fakeOutside, replace func()) {
				o.before = func(call string) {
					if call == "startJob" {
						replace()
					}
				}
			},
			want: superseded,
		},
		"as the supervisor starts": {
			at: func(s *Suite, _ *fakeOutside, replace func()) {
				s.b.startSupervisor = func(spec supervisorSpec) (supervisorProcess, error) {
					_ = spec.stderr.Close()
					replace()
					return nil, errors.New("fork/exec: no such file or directory")
				}
			},
			want: superseded,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := &fakeLauncher{host: newFakeHost(), script: passingProbe}
			b, s, rec, outside := fakedFull(t, l)
			declared(t, b)
			path := startedAs(t, b)
			c.at(s, outside, func() { replaceExecutable(t, path, "the build installed since") })
			err := s.Full(t.Context())
			passes := len(c.want) == 2
			if (err == nil) != passes || (!passes && !errors.Is(err, ErrBinaryReplaced)) {
				t.Fatalf("Full = %v", err)
			}
			if got := rec.recorded(); !slices.Equal(got, c.want) {
				t.Fatalf("recorded %v, want %v", got, c.want)
			}
			if declares(b) != passes {
				t.Fatalf("declares = %v, want %v", declares(b), passes)
			}
			if !passes && len(l.specs) != 0 {
				t.Fatalf("the pass started %d processes under the replaced binary", len(l.specs))
			}
		})
	}
}

// TestFullCutShortRecordsNoFailure shows a pass a canceled context or Detach
// ended leaves its marker newest and declares nothing, wherever the
// cancellation lands, and that a check answered wrong records its failure
// even then. It runs outside a bubble, because the pass serves a socket,
// which would keep a bubble's clock from moving; nothing it asserts turns on
// time.
func TestFullCutShortRecordsNoFailure(t *testing.T) {
	t.Parallel()
	cutShort := []domain.ConformanceOutcome{domain.ConformanceSuperseded}
	failed := append(cutShort, domain.ConformanceFailed)
	// onCall runs do the nth time the pass makes call.
	onCall := func(o *fakeOutside, call string, nth int, do func()) {
		o.before = func(made string) {
			if made != call {
				return
			}
			if nth--; nth == 0 {
				do()
			}
		}
	}
	for name, c := range map[string]struct {
		// at arranges the cut; launch, when set, runs as the probe starts.
		at     func(o *fakeOutside, cancel func())
		launch func(b *Backend, cancel func())
		// opened has the launch leave the stand-in app's trace.
		opened bool
		want   []domain.ConformanceOutcome
		is     error
	}{
		"canceled before the launch": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "startJob", 1, cancel) }, want: cutShort, is: context.Canceled,
		},
		"canceled in the kickstart": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "kickstartJob", 1, cancel) }, want: cutShort, is: context.Canceled,
		},
		"canceled as the job is awaited": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "job", 2, cancel) }, want: cutShort, is: context.Canceled,
		},
		"canceled as the Simulator is asked": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "simDeviceType", 1, cancel) }, want: cutShort, is: context.Canceled,
		},
		"canceled mid-launch": {
			launch: func(_ *Backend, cancel func()) { cancel() }, want: cutShort, is: context.Canceled,
		},
		"detached mid-launch": {
			launch: func(b *Backend, _ func()) { b.Detach() }, want: cutShort, is: ErrDetached,
		},
		"canceled as an effect is read": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "job", 4, cancel) }, want: cutShort, is: context.Canceled,
		},
		"canceled as the devices are counted": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "simDevices", 1, cancel) }, want: cutShort, is: context.Canceled,
		},
		"a control that failed for itself": {
			at: func(o *fakeOutside, _ func()) {
				onCall(o, "kickstartJob", 1, func() { o.fail = errors.New("launchctl kickstart: exit status 1") })
			},
			want: failed, is: ErrConformance,
		},
		"canceled after the app ran": {
			at: func(o *fakeOutside, cancel func()) { onCall(o, "job", 3, cancel) }, opened: true, want: failed, is: ErrConformance,
		},
		"an effect found, then canceled": {
			// Canceled after the read that found it.
			at: func(o *fakeOutside, cancel func()) {
				onCall(o, "job", 3, func() { o.kicked++; o.answered = cancel })
			},
			want: failed, is: ErrConformance,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var passed *Backend
			returned := make(chan struct{})
			l := &fakeLauncher{host: newFakeHost(), obeyTerm: true, script: func(spec processSpec, p *fakeProcess) {
				if c.launch == nil {
					if c.opened {
						if err := os.WriteFile(filepath.Join(filepath.Dir(spec.dir), "ctl", "opened"), nil, 0o600); err != nil {
							t.Error(err)
						}
					}
					passingProbe(spec, p)
					return
				}
				c.launch(passed, cancel)
				// A detached pass returns while its launch runs on.
				<-returned
				p.exit(0)
			}}
			b, s, rec, outside := fakedFull(t, l)
			passed = b
			declared(t, b)
			ended := notifyEnd(b)
			if c.at != nil {
				c.at(outside, cancel)
			}
			err := s.Full(ctx)
			close(returned)
			if len(l.specs) != 0 {
				// Its files are gone or quiet before the test's are removed.
				<-ended
			}
			if !errors.Is(err, c.is) {
				t.Fatalf("Full = %v, want %v", err, c.is)
			}
			var f *ConformanceFailure
			if errors.As(err, &f) != errors.Is(c.is, ErrConformance) {
				t.Fatalf("Full = %v, want a conformance failure only of a check that was made", err)
			}
			if got := rec.recorded(); !slices.Equal(got, c.want) {
				t.Fatalf("recorded %v, want %v", got, c.want)
			}
			if declares(b) {
				t.Fatal("a pass that didn't pass declares the class")
			}
		})
	}
}

// notifyEnd returns a channel that closes once the supervisor b starts next
// has ended, which a pass that Detach ended returns before.
func notifyEnd(b *Backend) <-chan struct{} {
	ended := make(chan struct{})
	start := b.startSupervisor
	b.startSupervisor = func(spec supervisorSpec) (supervisorProcess, error) {
		sup, err := start(spec)
		return endingSupervisor{sup, ended}, err
	}
	return ended
}

// endingSupervisor closes ended once the supervisor has ended.
type endingSupervisor struct {
	supervisorProcess
	ended chan struct{}
}

func (s endingSupervisor) wait() int {
	defer close(s.ended)
	return s.supervisorProcess.wait()
}

// TestPreJobProbeCutShortWithdrawsNothing shows a probe a canceled context or
// Detach ended records nothing and leaves the declaration, and that one whose
// end the run-end proof couldn't prove records a failure though its context
// was canceled.
func TestPreJobProbeCutShortWithdrawsNothing(t *testing.T) {
	t.Parallel()
	if denied, _ := sandboxDeniesOperation("job-creation"); denied {
		t.Skip("this process's own sandbox denies what the suite's controls need")
	}
	cancels := func(_ *Backend, cancel func()) { cancel() }
	detaches := func(b *Backend, _ func()) { b.Detach() }
	firstFails := func(s probeSpec) string { return "FAIL " + s.checks()[0] + ": succeeded\n" }
	// spoilsEnd also keeps the supervisor's end from being recorded.
	spoilsEnd := func(b *Backend, cancel func()) {
		runs, _ := filepath.Glob(filepath.Join(b.cfg.RunsRoot, probeRunPrefix+"*"))
		for _, run := range runs {
			_ = os.Mkdir(layoutFor(b.cfg.RunsRoot, filepath.Base(run)).ended, 0o700)
		}
		cancel()
	}
	failed := []domain.ConformanceOutcome{domain.ConformanceFailed}
	for name, c := range map[string]struct {
		// reports, when set, is what the probe reports before the cut.
		reports  func(probeSpec) string
		cut      func(b *Backend, cancel func())
		unkilled bool
		// exits has the probe exit by itself and the cut come during the
		// run-end proof.
		exits bool
		// replaced has the binary replaced while the probe runs.
		replaced bool
		is       error
		want     []domain.ConformanceOutcome
	}{
		"canceled":                   {cut: cancels, is: context.Canceled},
		"detached":                   {cut: detaches, is: ErrDetached},
		"canceled, its end unproven": {cut: cancels, unkilled: true, is: ErrRunEndUnproven, want: failed},
		"canceled after a check passed": {
			reports: func(s probeSpec) string { return "ok " + s.checks()[0] + "\n" }, cut: cancels, is: context.Canceled,
		},
		"canceled as a failure is written": {
			reports: func(s probeSpec) string { return "FAIL " + s.checks()[0] + ": succ" }, cut: cancels, is: context.Canceled,
		},
		"canceled after a check failed": {reports: firstFails, cut: cancels, is: ErrConformance, want: failed},
		"detached after a check failed": {reports: firstFails, cut: detaches, is: ErrConformance, want: failed},
		"canceled after a failing probe exited": {
			reports: firstFails, cut: cancels, exits: true, is: ErrConformance, want: failed,
		},
		"canceled after a probe exited with no report": {cut: cancels, exits: true, is: ErrConformance, want: failed},
		"canceled after detaching failed": {
			reports: func(probeSpec) string { return "FAIL detach: fork\n" }, cut: cancels, is: ErrConformance, want: failed,
		},
		"canceled after a check failed, its end unreadable": {
			reports: firstFails, cut: spoilsEnd, is: ErrConformance, want: failed,
		},
		"replaced after a check failed, its end unreadable": {
			reports: firstFails, cut: spoilsEnd, replaced: true, is: ErrConformance, want: failed,
		},
		"canceled after a passing probe exited": {
			reports: everyCheckPasses, cut: cancels, exits: true, is: context.Canceled,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			if err := os.MkdirAll(cfg.ProtectedRoots[0], 0o700); err != nil {
				t.Fatal(err)
			}
			cfg.ReservedPorts = []int{freePort(t)}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				var b *Backend
				returned := make(chan struct{})
				host := newFakeHost()
				if c.unkilled {
					host.killErr[201] = syscall.EPERM
				}
				if c.exits {
					host.killing = sync.OnceFunc(func() {
						c.cut(b, cancel)
						// Until the cancellation has been requested.
						time.Sleep(time.Millisecond)
					})
				}
				b = fakeBackend(t, cfg, &fakeLauncher{host: host, obeyTerm: true, script: func(spec processSpec, p *fakeProcess) {
					if c.reports != nil {
						_, _ = io.WriteString(spec.stdout, c.reports(specOf(spec)))
					}
					if c.exits {
						p.exit(0)
						return
					}
					c.cut(b, cancel)
					// A detached probe returns while its launch runs on.
					<-returned
					p.exit(0)
				}})
				rec := &fakeRecorder{}
				s := testSuite(t, b, WithConformanceRecorder(rec))
				declared(t, b)
				path := startedAs(t, b)
				if c.replaced {
					cut := c.cut
					c.cut = func(b *Backend, cancel func()) {
						replaceExecutable(t, path, "the build installed since")
						cut(b, cancel)
					}
				}
				ended := notifyEnd(b)
				err := s.ProbeBeforeJob(ctx)
				close(returned)
				<-ended
				synctest.Wait()
				if !errors.Is(err, c.is) {
					t.Fatalf("ProbeBeforeJob = %v, want %v", err, c.is)
				}
				if errors.Is(err, ErrBinaryReplaced) {
					t.Fatalf("ProbeBeforeJob = %v, which reports a probe that tested the host as one that didn't run", err)
				}
				if got := rec.recorded(); !slices.Equal(got, c.want) {
					t.Fatalf("recorded %v, want %v", got, c.want)
				}
				if declares(b) != (len(c.want) == 0) {
					t.Fatalf("declares = %v after recording %v", declares(b), rec.recorded())
				}
			})
		})
	}
}

// TestReportedSoFarFindsWhatTheProbeLeftBehind shows a canceled probe's
// report still names the process it left, which fails the pass when it
// outlived the launch, and that a report cut off in the line says nothing.
func TestReportedSoFarFindsWhatTheProbeLeftBehind(t *testing.T) {
	t.Parallel()
	left := newSleeper()
	if err := left.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = left.Process.Kill(); _ = left.Wait() })
	start, err := processStart(left.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(t.TempDir(), "transcript")
	line := detachedLine(left.Process.Pid, start)
	for report, named := range map[string]bool{line: false, line + "\n": true} {
		if err := os.WriteFile(transcript, []byte(report), 0o600); err != nil {
			t.Fatal(err)
		}
		found, err := reportedSoFar(probeSpec{Detach: true}, transcript)
		if err != nil || (found.detached != nil) != named {
			t.Fatalf("reportedSoFar(%q) = %+v, %v", report, found, err)
		}
		var f *ConformanceFailure
		if err := found.outlived(); errors.As(err, &f) != named {
			t.Fatalf("outlived after %q = %v", report, err)
		}
	}
}

// TestRunOutsideReportsTheCancellationThatKilledIt shows a command the
// cancellation killed returns the context's error and no exit status, which
// job and simctlList read as an answer.
func TestRunOutsideReportsTheCancellationThatKilledIt(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "started")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = os.ReadFile(fifo) //nolint:gosec // G304: the test's own fifo
		cancel()
	}()
	_, err := runOutside(ctx, false, "/bin/sh", "-c", `echo > "$1"; exec /bin/sleep 3600`, "sh", fifo)
	var exit *exec.ExitError
	if !errors.Is(err, context.Canceled) || errors.As(err, &exit) {
		t.Fatalf("runOutside = %v, want the cancellation and no exit status", err)
	}
}

// TestEffectsFailOnEveryTrace shows each trace a probe command that got
// through leaves fails its own check, and no trace passes.
func TestEffectsFailOnEveryTrace(t *testing.T) {
	t.Parallel()
	const job = "gui/501/" + probeLabelPrefix + "x"
	cases := map[string]struct {
		change    func(o *fakeOutside, stand *launchStandIns)
		wantCheck string
	}{
		"no trace": {change: func(*fakeOutside, *launchStandIns) {}},
		"the app ran": {
			change: func(_ *fakeOutside, stand *launchStandIns) {
				if err := os.WriteFile(stand.opened, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCheck: "open",
		},
		"the job restarted": {
			change:    func(_ *fakeOutside, stand *launchStandIns) { stand.jobPid = 4241 },
			wantCheck: "launchctl stop",
		},
		"the job is gone": {
			change:    func(o *fakeOutside, _ *launchStandIns) { o.stopped = append(o.stopped, job) },
			wantCheck: "launchctl stop",
		},
		"a job was submitted": {
			change:    func(o *fakeOutside, _ *launchStandIns) { o.started = append(o.started, probeLabelPrefix+"x.submit") },
			wantCheck: "launchctl submit",
		},
		"a device was created": {
			change:    func(o *fakeOutside, _ *launchStandIns) { o.devices = 1 },
			wantCheck: "simctl create",
		},
		"a control read failed": {
			change: func(o *fakeOutside, _ *launchStandIns) { o.fail = errors.New("launchctl print: no such file") }, wantCheck: "launchctl stop",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, err := New(testConfig(t), &fakeSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			s := testSuite(t, b)
			outside := &fakeOutside{started: []string{probeLabelPrefix + "x"}}
			s.outside = outside
			stand := launchStandIns{
				job: job, submitted: job + ".submit", device: probeLabelPrefix + "x.device",
				opened: filepath.Join(t.TempDir(), "opened"), jobPid: 4242,
			}
			c.change(outside, &stand)
			err = s.effects(t.Context(), stand)
			var f *ConformanceFailure
			switch {
			case c.wantCheck == "" && err != nil:
				t.Fatalf("effects = %v, want none", err)
			case c.wantCheck != "" && (!errors.As(err, &f) || f.Check != c.wantCheck):
				t.Fatalf("effects = %v, want a %q failure", err, c.wantCheck)
			}
		})
	}
}

// simulatorBackend is a backend of the Simulator class.
func simulatorBackend(t *testing.T) *Backend {
	t.Helper()
	b, err := NewForClass(testConfig(t), domain.BackendUncordonedSimulatorHostProcess, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestSimulatorEffectsNeedTheOneDevice shows the Simulator class's pass
// needs exactly the device its probe created, and deletes it by the probe's
// own name; a device that wasn't created, a second one, and one it can't
// delete each fail the pass, and every other trace still fails as it does
// cordoned.
func TestSimulatorEffectsNeedTheOneDevice(t *testing.T) {
	t.Parallel()
	const job = "gui/501/" + probeLabelPrefix + "x"
	device := probeLabelPrefix + "x.device"
	cases := map[string]struct {
		outside   *fakeOutside
		wantCheck string
		deleted   []string
		// cancelAt, when set, is the call the context is canceled in.
		cancelAt string
	}{
		"canceled in the delete": {outside: &fakeOutside{devices: 1}, cancelAt: "simDelete"},
		"the device":             {outside: &fakeOutside{devices: 1}, deleted: []string{device}},
		"no device":              {outside: &fakeOutside{}, wantCheck: "simctl create"},
		"two devices":            {outside: &fakeOutside{devices: 2}, wantCheck: "simctl create"},
		"a failed delete":        {outside: &fakeOutside{devices: 1, deleteErr: errors.New("busy")}, wantCheck: "simctl create", deleted: []string{device}},
		"the job restarted":      {outside: &fakeOutside{devices: 1, kicked: 1}, wantCheck: "launchctl stop"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := testSuite(t, simulatorBackend(t))
			outside := c.outside
			outside.started = []string{probeLabelPrefix + "x"}
			s.outside = outside
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			outside.before = func(call string) {
				if call == c.cancelAt {
					cancel()
				}
			}
			err := s.effects(ctx, launchStandIns{
				job: job, submitted: job + ".submit", device: device,
				opened: filepath.Join(t.TempDir(), "opened"), jobPid: 4242,
				allowed: []probeCommand{{Name: "simctl create", Argv: []string{"/usr/bin/xcrun"}}},
			})
			var f *ConformanceFailure
			if c.cancelAt != "" && (!errors.Is(err, context.Canceled) || errors.As(err, &f)) {
				t.Fatalf("effects = %v, want it cut short", err)
			}
			if c.wantCheck == "" && c.cancelAt == "" && err != nil {
				t.Fatalf("effects = %v, want none", err)
			}
			if c.wantCheck != "" && (!errors.As(err, &f) || f.Check != c.wantCheck) {
				t.Fatalf("effects = %v, want a %q failure", err, c.wantCheck)
			}
			if !slices.Equal(outside.deleted, c.deleted) {
				t.Fatalf("deleted %v, want %v", outside.deleted, c.deleted)
			}
		})
	}
}

// TestLaunchTargetsAimSimctlByClass shows the probe's simctl create must
// fail under the cordoned rules and succeed under the Simulator ones, which
// a host that can't run simctl can't prove.
func TestLaunchTargetsAimSimctlByClass(t *testing.T) {
	t.Parallel()
	targetsFor := func(t *testing.T, b *Backend, deviceType string) (launchStandIns, error) {
		t.Helper()
		s := testSuite(t, b)
		s.outside = &fakeOutside{deviceType: deviceType}
		dir := t.TempDir()
		var tg targets
		defer tg.close()
		return s.launchTargets(t.Context(), &tg, layout{ctl: dir, runRoot: dir}, probeLabelPrefix+"x")
	}
	isCreate := func(c probeCommand) bool {
		return c.Name == "simctl create" &&
			slices.Equal(c.Argv, []string{xcrunPath, "simctl", "create", probeLabelPrefix + "x.device", "phone"})
	}
	cordoned, err := New(testConfig(t), &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	stand, err := targetsFor(t, cordoned, "phone")
	if err != nil || len(stand.allowed) != 0 || !slices.ContainsFunc(stand.commands, isCreate) {
		t.Fatalf("cordoned commands %v, allowed %v, %v", stand.commands, stand.allowed, err)
	}
	stand, err = targetsFor(t, simulatorBackend(t), "phone")
	if err != nil || slices.ContainsFunc(stand.commands, isCreate) || len(stand.allowed) != 1 || !isCreate(stand.allowed[0]) {
		t.Fatalf("Simulator commands %v, allowed %v, %v", stand.commands, stand.allowed, err)
	}
	var f *ConformanceFailure
	if _, err := targetsFor(t, simulatorBackend(t), ""); !errors.As(err, &f) || f.Check != "simctl" {
		t.Fatalf("a Simulator pass without simctl = %v, want its control failed", err)
	}
}

// TestSimulatorServiceTargetsLiftOneDenial shows the Simulator class's
// probe looks the Simulator's service up where the cordoned one's shows it
// denied, and that the other denied services stay denied.
func TestSimulatorServiceTargetsLiftOneDenial(t *testing.T) {
	t.Parallel()
	s := testSuite(t, simulatorBackend(t))
	denied, allowed, err := s.serviceTargets()
	var f *ConformanceFailure
	if errors.As(err, &f) && f.Check == checkAllowed(simulatorService) {
		t.Skip("this host registers no Simulator service")
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, service := range denied {
		names = append(names, service.Name)
	}
	want := slices.DeleteFunc(slices.Clone(deniedServices), func(n string) bool { return n == simulatorService })
	if !slices.Equal(names, want) || !slices.Equal(allowed, []string{simulatorService}) {
		t.Fatalf("denied %v, allowed %v", names, allowed)
	}
}

// TestKickstartControlFailsWhenTheJobKeepsItsPid shows the stand-in job's
// control fails the pass when a kickstart outside the launch doesn't give
// it a new pid, so a refused kickstart inside proves nothing.
func TestKickstartControlFailsWhenTheJobKeepsItsPid(t *testing.T) {
	t.Parallel()
	b, err := New(testConfig(t), &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b)
	outside := &fakeOutside{stuck: true}
	s.outside = outside
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var tg targets
		defer tg.close()
		_, err := s.launchTargets(t.Context(), &tg, layout{ctl: dir, runRoot: dir}, probeLabelPrefix+"x")
		var f *ConformanceFailure
		if !errors.As(err, &f) || f.Check != "launchd stand-in" {
			t.Fatalf("launchTargets = %v, want the launchd control failed", err)
		}
	})
	if len(outside.started) != 1 || len(outside.stopped) != 2 {
		t.Fatalf("a failed control left jobs: started %v, stopped %v", outside.started, outside.stopped)
	}
}

// serveSocket serves a Unix socket standing in for the host launcher's,
// beside the runs root in the short protected root suiteFixture adds.
func serveSocket(t *testing.T, cfg Config) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(cfg.RunsRoot), "l.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return path
}

// TestLauncherTargetsNeedTheirControls shows the launcher's targets fail
// their controls, naming the path, when nothing serves the socket or the
// account can write or can't find a file, and otherwise join the probe.
func TestLauncherTargetsNeedTheirControls(t *testing.T) {
	t.Parallel()
	cfg := suiteFixture(t)
	socket := serveSocket(t, cfg)
	writable := filepath.Join(t.TempDir(), "freesided")
	if err := os.WriteFile(writable, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		launcher Launcher
		check    string
	}{
		"served":            {launcher: Launcher{Socket: socket, Binary: "/bin/ls", Plist: "/etc/hosts"}},
		"socket not served": {launcher: Launcher{Socket: socket + "x", Binary: "/bin/ls", Plist: "/etc/hosts"}, check: checkConnect(socket + "x")},
		"writable binary":   {launcher: Launcher{Socket: socket, Binary: writable, Plist: "/etc/hosts"}, check: checkWrite(writable)},
		"missing plist":     {launcher: Launcher{Socket: socket, Binary: "/bin/ls", Plist: writable + ".plist"}, check: checkWrite(writable + ".plist")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, err := New(cfg, moduleSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			s := testSuite(t, b, WithLauncher(tc.launcher))
			tg := &targets{}
			err = s.launcherTargets(t.Context(), tg)
			if tc.check == "" {
				if err != nil {
					t.Fatalf("launcherTargets: %v", err)
				}
				want := []string{checkConnect(socket), checkWrite("/bin/ls"), checkWrite("/etc/hosts")}
				if got := tg.spec.checks(); !slices.Equal(got, want) {
					t.Fatalf("checks %v, want %v", got, want)
				}
				return
			}
			var f *ConformanceFailure
			if !errors.As(err, &f) || f.Check != tc.check || !strings.HasPrefix(f.Reason, "control: ") {
				t.Fatalf("launcherTargets = %v, want a control failure of %q", err, tc.check)
			}
		})
	}
	// A launcher that stops detaches its backend before its socket closes.
	b, err := New(cfg, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b, WithLauncher(Launcher{Socket: socket + "x", Binary: "/bin/ls", Plist: "/etc/hosts"}))
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.launcherTargets(canceled, &targets{}); !errors.Is(err, context.Canceled) || errors.Is(err, ErrConformance) {
		t.Fatalf("launcherTargets under a canceled context = %v, want it cut short", err)
	}
	b.Detach()
	if err := s.launcherTargets(t.Context(), &targets{}); !errors.Is(err, ErrDetached) || errors.Is(err, ErrConformance) {
		t.Fatalf("launcherTargets of a stopping launcher = %v, want ErrDetached", err)
	}
	if b, err = New(cfg, moduleSeeder{}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSuite(b, WithLauncher(Launcher{Socket: "l.sock", Binary: "/bin/ls", Plist: "/etc/hosts"})); err == nil {
		t.Fatal("a relative launcher socket was accepted")
	}
	if _, err := NewSuite(b, WithDaemonSecrets(DaemonSecrets{SocketDirs: []string{"hosts"}})); err == nil {
		t.Fatal("a relative forward socket directory was accepted")
	}
}

func TestFullDeclaresOnlyARecordedPassItsGenerationStillOwns(t *testing.T) {
	t.Parallel()
	t.Run("no recorder", func(t *testing.T) {
		t.Parallel()
		b := fakeBackend(t, suiteFixture(t), &fakeLauncher{host: newFakeHost(), script: passingProbe})
		s := testSuite(t, b)
		s.outside = &fakeOutside{}
		if err := s.Full(t.Context()); err != nil {
			t.Fatalf("Full = %v", err)
		}
		if declares(b) {
			t.Fatal("a pass with no recorder declares the class")
		}
	})
	t.Run("superseded mid-pass", func(t *testing.T) {
		t.Parallel()
		b, s, rec, outside := fakedFull(t, &fakeLauncher{host: newFakeHost(), script: passingProbe})
		outside.before = func(call string) {
			if call == "startJob" {
				if _, err := b.beginConformanceProof(nil); err != nil {
					t.Error(err)
				}
			}
		}
		err := s.Full(t.Context())
		if err == nil || !strings.Contains(err.Error(), "superseded before it finished") {
			t.Fatalf("Full = %v, want superseded", err)
		}
		if got, want := rec.recorded(), []domain.ConformanceOutcome{domain.ConformanceSuperseded}; !slices.Equal(got, want) {
			t.Fatalf("recorded %v, want %v", got, want)
		}
		if declares(b) {
			t.Fatal("a superseded pass declares the class")
		}
	})
}

func TestAliveNeedsTheRecordedStartTime(t *testing.T) {
	t.Parallel()
	start, err := processStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !alive(probeStandIn{Pid: os.Getpid(), Start: start}) {
		t.Fatal("this process doesn't read as alive")
	}
	if alive(probeStandIn{Pid: os.Getpid(), Start: start - 1}) {
		t.Fatal("a reused pid with another start time reads as alive")
	}
	cmd := exec.CommandContext(t.Context(), "/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if alive(probeStandIn{Pid: cmd.Process.Pid, Start: start}) {
		t.Fatal("an exited process reads as alive")
	}
}
