package cordon

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// Device identifiers the tests use: two the owner's, and some a run makes.
const (
	ownerOff = "00000000-0000-0000-0000-00000000000A"
	ownerOn  = "00000000-0000-0000-0000-00000000000B"
	madeOne  = "00000000-0000-0000-0000-000000000001"
	madeTwo  = "00000000-0000-0000-0000-000000000002"
	offSet   = "00000000-0000-0000-0000-0000000000FF"
)

// fakeSimulator is a host's devices and processes. It records every command,
// and runs none.
type fakeSimulator struct {
	mu       sync.Mutex
	devs     []simDevice
	procs    []simProcess
	commands []string
	// readErr fails the device list and procErr the process list.
	readErr, procErr error
	// ignores names the commands that do nothing and fail.
	ignores map[string]bool
	// survivors are pids a shutdown leaves alive.
	survivors []int
	// onShutdown runs after a shutdown.
	onShutdown func(f *fakeSimulator)
}

func (f *fakeSimulator) devices(context.Context) ([]simDevice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.devs), f.readErr
}

func (f *fakeSimulator) processes() ([]simProcess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.procs), f.procErr
}

func (f *fakeSimulator) shutdown(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, "shutdown "+id)
	if f.ignores["shutdown"] {
		return errors.New("shutdown failed")
	}
	f.stopLocked(id)
	if f.onShutdown != nil {
		f.onShutdown(f)
	}
	return nil
}

func (f *fakeSimulator) delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, "delete "+id)
	if f.ignores["delete"] {
		return errors.New("delete failed")
	}
	f.devs = slices.DeleteFunc(f.devs, func(d simDevice) bool { return d.id == id })
	return nil
}

func (f *fakeSimulator) change(fn func(f *fakeSimulator)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// stop stops a device as the owner would.
func (f *fakeSimulator) stop(id string) { f.change(func(f *fakeSimulator) { f.stopLocked(id) }) }

func (f *fakeSimulator) stopLocked(id string) {
	for i := range f.devs {
		if f.devs[i].id == id {
			f.devs[i].running = false
		}
	}
	tree := processTree(f.procs, id)
	f.procs = slices.DeleteFunc(f.procs, func(p simProcess) bool {
		return slices.Contains(tree, p.claimed()) && !slices.Contains(f.survivors, p.pid)
	})
}

// boot adds a device, running, with its launchd_sim and one child.
func (f *fakeSimulator) boot(id, name string, pid int) {
	f.devs = append(f.devs, simDevice{id: id, name: name, running: true})
	f.run(id, pid)
}

// run starts a device's processes.
func (f *fakeSimulator) run(id string, pid int) {
	for i := range f.devs {
		if f.devs[i].id == id {
			f.devs[i].running = true
		}
	}
	f.procs = append(f.procs,
		simProcess{pid: pid, ppid: 1, start: int64(pid), name: launchdSim, device: id},
		simProcess{pid: pid + 1, ppid: pid, start: int64(pid + 1), name: "SpringBoard"})
}

// ownedHost is a host with a stopped and a running device of the owner's,
// whose names start as the run's would.
func ownedHost(runID string) *fakeSimulator {
	f := &fakeSimulator{ignores: map[string]bool{}}
	f.devs = []simDevice{{id: ownerOff, name: simulatorPrefix(runID) + "off"}}
	f.boot(ownerOn, simulatorPrefix(runID)+"on", 500)
	return f
}

func TestSimulatorPrefixIsTheRunsOwn(t *testing.T) {
	t.Parallel()
	shape := regexp.MustCompile(`^freeside-[0-9a-f]{16}-$`)
	seen := map[string]bool{}
	for _, id := range []string{"r", "run-1", "run-10", "run-1.0", strings.Repeat("r", 128)} {
		p := simulatorPrefix(id)
		if !shape.MatchString(p) || p != simulatorPrefix(id) || seen[p] || strings.HasPrefix("freeside-probe-", p) {
			t.Errorf("simulatorPrefix(%q) = %q, want its own fixed-width prefix, apart from the suite's", id, p)
		}
		seen[p] = true
	}
}

func TestParseDevices(t *testing.T) {
	t.Parallel()
	list := func(devices ...string) string {
		return `{"devices":{"iOS-27-0":[` + strings.Join(devices, ",") + `],"empty":[]}}`
	}
	dev := func(id, state string) string {
		return `{"udid":"` + id + `","name":"phone","state":"` + state + `","isAvailable":true}`
	}
	got, err := parseDevices([]byte(list(dev(madeTwo, "Booted"), dev(madeOne, "Shutdown"), dev(offSet, "Shutting Down"))))
	want := []simDevice{{madeOne, "phone", false}, {madeTwo, "phone", true}, {offSet, "phone", true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseDevices = %+v, %v; want %+v", got, err, want)
	}
	if got, err := parseDevices([]byte(`{"devices":{}}`)); err != nil || len(got) != 0 {
		t.Fatalf("parseDevices of no devices = %+v, %v", got, err)
	}
	for name, out := range map[string]string{
		"no output":            ``,
		"no device map":        `{"runtimes":[]}`,
		"a null device map":    `{"devices":null}`,
		"trailing text":        list() + "x",
		"an identifier twice":  list(dev(madeOne, "Shutdown"), dev(madeOne, "Booted")),
		"a word":               list(dev("booted", "Booted")),
		"a padded identifier":  list(dev(madeOne+" ", "Booted")),
		"a missing identifier": list(`{"name":"phone","state":"Booted"}`),
		"a missing state":      list(`{"udid":"` + madeOne + `","name":"phone"}`),
	} {
		if got, err := parseDevices([]byte(out)); err == nil {
			t.Errorf("%s: parseDevices = %+v, want it refused", name, got)
		}
	}
}

// TestSimctlActsOnlyOnAnIdentifier shows a word simctl reads as many devices
// never reaches it. simctl here is a path that can't run, so a command that
// got past the check would fail differently.
func TestSimctlActsOnlyOnAnIdentifier(t *testing.T) {
	t.Parallel()
	for _, device := range []string{"", "all", "booted", "unavailable", "phone", strings.ToLower(madeOne[:8]) + "x", "--set"} {
		err := systemSimulator{}.onDevice(canceled(t), "delete", device)
		if err == nil || !strings.Contains(err.Error(), "no device identifier") {
			t.Errorf("onDevice(%q) = %v, want it refused before simctl", device, err)
		}
	}
}

func canceled(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func TestTakeBaseline(t *testing.T) {
	t.Parallel()
	f := ownedHost("run-1")
	f.procs = append(f.procs,
		simProcess{pid: 600, start: 6, name: launchdSim, device: offSet},
		simProcess{pid: 601, start: 7, name: launchdSim},
		simProcess{pid: 602, start: 8, name: "SimRenderServer"})
	base, err := takeBaseline(t.Context(), f, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	on, off := ownerOn, offSet
	want := simBaseline{
		Version: baselineVersion, RunID: "run-1",
		Devices: []baselineDevice{{ownerOff, false}, {ownerOn, true}},
		Simulators: []baselineSimulator{
			{claimedProcess{500, 500}, &on}, {claimedProcess{600, 6}, &off}, {claimedProcess{601, 7}, nil},
		},
		Helpers: []claimedProcess{{602, 8}},
	}
	if !reflect.DeepEqual(base, want) {
		t.Fatalf("baseline = %+v, want %+v", base, want)
	}
	path := t.TempDir() + "/baseline.json"
	if err := writeRecordUpTo(path, base, maxSimulatorRecordBytes); err != nil {
		t.Fatal(err)
	}
	if got, err := readBaseline(path, "run-1"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("readBaseline = %+v, %v; want %+v", got, err, want)
	}
	if _, err := readBaseline(path, "run-2"); err == nil {
		t.Fatal("another run's baseline was read")
	}
	if _, err := readBaseline(path+".missing", "run-1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing baseline = %v, want os.ErrNotExist", err)
	}
	for _, broken := range []func(*fakeSimulator){
		func(f *fakeSimulator) { f.readErr = errors.New("simctl failed") },
		func(f *fakeSimulator) { f.procErr = errors.New("sysctl failed") },
	} {
		f := ownedHost("run-1")
		broken(f)
		if base, err := takeBaseline(t.Context(), f, "run-1"); err == nil {
			t.Fatalf("an unreadable host gave the baseline %+v", base)
		}
	}
}

func failReads(f *fakeSimulator) { f.readErr = errors.New("simctl failed") }

// simulatorRun is a launch of class Simulator over f, in process, whose
// agent does work and then exits or waits.
func simulatorRun(t *testing.T, cfg Config, host *fakeHost, f *fakeSimulator, script agentScript) (*Backend, *fakeLauncher) {
	t.Helper()
	l := &fakeLauncher{host: host, script: script, simulator: f}
	b, err := NewForClass(cfg, domain.BackendUncordonedSimulatorHostProcess, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	useFakes(b, l)
	return b, l
}

// simulatorLaunch is request for the Simulator class.
func simulatorLaunch(id string) LaunchRequest {
	req := request(id)
	req.Class = domain.BackendUncordonedSimulatorHostProcess
	return req
}

// TestBaselineIsRecordedBeforeTheProgramStarts covers the two orders: the
// record is on disk when the agent starts, and no agent starts without it.
func TestBaselineIsRecordedBeforeTheProgramStarts(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	for _, row := range []struct {
		name   string
		broken func(f *fakeSimulator)
		starts bool
	}{
		{"readable", func(*fakeSimulator) {}, true},
		{"an unreadable list", failReads, false},
		{"an unreadable process list", func(f *fakeSimulator) { f.procErr = errors.New("sysctl failed") }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l := layoutFor(cfg.RunsRoot, id)
				f := ownedHost(id)
				f.change(row.broken)
				started, recorded := false, false
				b, _ := simulatorRun(t, cfg, newFakeHost(), f, func(_ processSpec, p *fakeProcess) {
					started, recorded = true, exists(t, l.baseline)
					p.exit(0)
				})
				_, err := b.Launch(t.Context(), simulatorLaunch(id))
				if started != row.starts || recorded != row.starts || (err == nil) != row.starts || exists(t, l.ended) != row.starts {
					t.Fatalf("started %v over a record %v, launch error %v; want started %v", started, recorded, err, row.starts)
				}
			})
		})
	}
}

// TestSimulatorLaunchGivesItsAgentTheRunsPrefix: the variable carries the
// prefix the supervisor deletes by, each run's is its own, and only the agent
// gets it. TestLaunchEnvironmentIsTheFixedList pins a cordoned agent's whole
// environment, which has no such variable.
func TestSimulatorLaunchGivesItsAgentTheRunsPrefix(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		prefixes := map[string]string{}
		for _, id := range []string{"run-1", "run-2"} {
			b, l := simulatorRun(t, cfg, newFakeHost(), ownedHost("another-run"), func(_ processSpec, p *fakeProcess) { p.exit(0) })
			if _, err := b.Launch(t.Context(), simulatorLaunch(id)); err != nil {
				t.Fatal(err)
			}
			var req supervisorRequest
			if err := readRecord(layoutFor(cfg.RunsRoot, id).request, &req); err != nil {
				t.Fatal(err)
			}
			if req.Simulator == nil || req.Simulator.Prefix != simulatorPrefix(id) {
				t.Fatalf("request's Simulator part = %+v, want prefix %s", req.Simulator, simulatorPrefix(id))
			}
			entry := SimulatorPrefixVariable + "=" + req.Simulator.Prefix
			for i, spec := range l.specs {
				if got, want := slices.Contains(spec.env, entry), i == 1; got != want {
					t.Errorf("process %d carries %s: %v, want %v", i, entry, got, want)
				}
			}
			prefixes[req.Simulator.Prefix] = id
		}
		if len(prefixes) != 2 {
			t.Fatalf("prefixes = %v, want one per run", prefixes)
		}
	})
}

func TestSimctlEnvIsHomeAndPathAlone(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	want := []string{"HOME=" + cfg.Home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	if got := simctlEnv(cfg); !slices.Equal(got, want) {
		t.Fatalf("simctlEnv = %q, want %q and no DEVELOPER_DIR", got, want)
	}
}

func TestBoundedOutputKeepsNoMoreThanItsBound(t *testing.T) {
	t.Parallel()
	var out boundedOutput
	for _, size := range []int{maxSimctlOutput - 1, 2, 1} {
		if n, err := out.Write(make([]byte, size)); n != size || err != nil {
			t.Fatalf("Write(%d bytes) = %d, %v; want every byte taken", size, n, err)
		}
	}
	if !out.over || out.buf.Len() != maxSimctlOutput-1 {
		t.Fatalf("over %v with %d bytes kept, want over with the %d before the bound was passed", out.over, out.buf.Len(), maxSimctlOutput-1)
	}
}
