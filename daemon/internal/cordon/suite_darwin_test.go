//go:build darwin && cgo

package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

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
	// onStart, when set, runs as the stand-in job is started.
	onStart func()
}

func (*fakeOutside) guiDomain() string { return "gui/501" }

func (o *fakeOutside) startJob(_ context.Context, plist string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started = append(o.started, strings.TrimSuffix(filepath.Base(plist), ".plist"))
	if o.onStart != nil {
		o.onStart()
	}
	return nil
}

func (o *fakeOutside) job(_ context.Context, target string) (int, bool, error) {
	if err := ownTarget(target); err != nil {
		return 0, false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if slices.Contains(o.started, filepath.Base(target)) && !slices.Contains(o.stopped, target) {
		return 4242 + o.kicked, true, nil
	}
	return 0, false, nil
}

func (o *fakeOutside) kickstartJob(_ context.Context, target string) error {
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

func (o *fakeOutside) simDeviceType(context.Context) (string, error) { return o.deviceType, nil }

func (o *fakeOutside) simDevices(context.Context, string) (int, error) { return o.devices, nil }

func (o *fakeOutside) simDelete(_ context.Context, name string) error {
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
	common, err := s.commonTargets(newNonce())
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
	if err := s.launcherTargets(&targets{}); !errors.Is(err, ErrBinaryReplaced) {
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
			at:   func(_ *Suite, o *fakeOutside, replace func()) { o.onStart = replace },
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
	}{
		"the device":        {outside: &fakeOutside{devices: 1}, deleted: []string{device}},
		"no device":         {outside: &fakeOutside{}, wantCheck: "simctl create"},
		"two devices":       {outside: &fakeOutside{devices: 2}, wantCheck: "simctl create"},
		"a failed delete":   {outside: &fakeOutside{devices: 1, deleteErr: errors.New("busy")}, wantCheck: "simctl create", deleted: []string{device}},
		"the job restarted": {outside: &fakeOutside{devices: 1, kicked: 1}, wantCheck: "launchctl stop"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := testSuite(t, simulatorBackend(t))
			outside := c.outside
			outside.started = []string{probeLabelPrefix + "x"}
			s.outside = outside
			err := s.effects(t.Context(), launchStandIns{
				job: job, submitted: job + ".submit", device: device,
				opened: filepath.Join(t.TempDir(), "opened"), jobPid: 4242,
				allowed: []probeCommand{{Name: "simctl create", Argv: []string{"/usr/bin/xcrun"}}},
			})
			var f *ConformanceFailure
			if c.wantCheck == "" && err != nil {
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
			err = s.launcherTargets(tg)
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
	b, err := New(cfg, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSuite(b, WithLauncher(Launcher{Socket: "l.sock", Binary: "/bin/ls", Plist: "/etc/hosts"})); err == nil {
		t.Fatal("a relative launcher socket was accepted")
	}
	if _, err := NewSuite(b, WithDaemonSecrets(DaemonSecrets{SocketDirs: []string{"hosts"}})); err == nil {
		t.Fatal("a relative forward socket directory was accepted")
	}
}
