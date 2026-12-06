package cordon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
)

// TestLeftoversNamesEveryRunThatMayBeAlive has one row per state a run on a
// returning host can be in. The report changes none of them: no row kills a
// process or signals a supervisor.
func TestLeftoversNamesEveryRunThatMayBeAlive(t *testing.T) {
	t.Parallel()
	// gone is a run whose supervisor ended before it recorded an end.
	gone := func(t *testing.T, cfg Config, host *fakeHost, id string) {
		finished(t, cfg, host, id, 0)
		if err := os.Remove(layoutFor(cfg.RunsRoot, id).ended); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name  string
		id    string
		leave func(t *testing.T, cfg Config, host *fakeHost, id string)
		named bool
	}{
		{"no run", "run-1", func(*testing.T, Config, *fakeHost, string) {}, false},
		{"ended", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			finished(t, cfg, host, id, 0)
		}, false},
		{"never claimed", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			unsupervised(t, cfg, host, id, closeSpec)
		}, true},
		{"never claimed, with its cancellation recorded", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			unsupervised(t, cfg, host, id, closeSpec)
			if err := fakeBackend(t, cfg, &fakeLauncher{host: host}).RequestCancellation(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"claimed part way, with its cancellation recorded", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			// A launcher that died while it claimed the directory made no ctl/.
			if err := os.MkdirAll(layoutFor(cfg.RunsRoot, id).runRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			b := fakeBackend(t, cfg, &fakeLauncher{host: host})
			if left, err := b.Leftovers(t.Context()); err != nil || !slices.Equal(left.Runs, []string{id}) {
				t.Fatalf("Leftovers = %+v, %v; want it named before its cancellation", left, err)
			}
			if err := b.RequestCancellation(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"claimed by recovery", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			unsupervised(t, cfg, host, id, closeSpec)
			if won, err := claimRun(layoutFor(cfg.RunsRoot, id), id, nil); err != nil || !won {
				t.Fatalf("claim = %t, %v", won, err)
			}
		}, false},
		{"supervised", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			gone(t, cfg, host, id)
			host.setSupervisor(fakeSupervisorPID, func() {})
		}, true},
		{"supervisor gone, a process alive", "run-1", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			gone(t, cfg, host, id)
			host.set(201, true)
		}, true},
		{"supervisor gone, no process alive", "run-1", gone, false},
		{"the suite's own probe", probeRunPrefix + "n0nce", func(t *testing.T, cfg Config, host *fakeHost, id string) {
			gone(t, cfg, host, id)
			host.setSupervisor(fakeSupervisorPID, func() {})
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				host := newFakeHost()
				row.leave(t, cfg, host, row.id)
				before := host.alive()
				got, err := fakeBackend(t, cfg, &fakeLauncher{host: host}).Leftovers(t.Context())
				want := []string{}
				if row.named {
					want = append(want, row.id)
				}
				if err != nil || !slices.Equal(got.Runs, want) || got.Empty() == row.named || !got.Valid() {
					t.Fatalf("Leftovers = %+v, %v; want runs %v", got, err, want)
				}
				if after := host.alive(); !slices.Equal(after, before) || len(host.sigterms()) != 0 {
					t.Errorf("alive = %v and signaled %v, want %v and none", after, host.sigterms(), before)
				}
			})
		})
	}
}

// TestLeftoversIsIncompleteBesideWhatItCantRead shows an unread run or device
// is never taken for one that isn't there, nor hides a live run.
func TestLeftoversIsIncompleteBesideWhatItCantRead(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	for _, row := range []struct {
		name  string
		leave func(t *testing.T, cfg Config, l *fakeLauncher)
		// run is whether what it can't read is the run itself.
		run bool
	}{
		{"a claim that isn't the run's", func(t *testing.T, cfg Config, l *fakeLauncher) {
			unsupervised(t, cfg, l.host, id, closeSpec)
			if err := writeRecord(layoutFor(cfg.RunsRoot, id).claim, supervisorClaim{Version: claimVersion, RunID: "run-2"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"a proof that finds no canary", func(t *testing.T, cfg Config, l *fakeLauncher) {
			finished(t, cfg, l.host, id, 0)
			if err := os.Remove(layoutFor(cfg.RunsRoot, id).ended); err != nil {
				t.Fatal(err)
			}
			l.canaryNeverJoins = true
		}, true},
		{"devices simctl can't list", func(t *testing.T, cfg Config, l *fakeLauncher) {
			l.simulator = ownedHost(id)
			deviceStep(t, cfg, id, l.simulator)
			l.simulator.readErr = errors.New("simctl failed")
			if err := os.RemoveAll(layoutFor(cfg.RunsRoot, id).dir); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a new device process that names no device", func(t *testing.T, cfg Config, l *fakeLauncher) {
			l.simulator = ownedHost(id)
			deviceStep(t, cfg, id, l.simulator)
			l.simulator.procs = append(l.simulator.procs, simProcess{pid: 700, start: 700, name: launchdSim})
			if err := os.RemoveAll(layoutFor(cfg.RunsRoot, id).dir); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l := &fakeLauncher{host: newFakeHost()}
				row.leave(t, cfg, l)
				// Beside it, a run that may yet start.
				unsupervised(t, cfg, l.host, "run-9", closeSpec)
				got, err := fakeBackend(t, cfg, l).Leftovers(t.Context())
				if err == nil || got.Complete || got.Empty() || !slices.Contains(got.Runs, "run-9") {
					t.Fatalf("Leftovers = %+v, %v; want it incomplete, naming run-9", got, err)
				}
				if unread := slices.Contains(got.Runs, id); unread != row.run {
					t.Errorf("Leftovers = %+v; named the run = %t, want %t", got, unread, row.run)
				}
				if (Leftovers{}).Empty() {
					t.Error("an incomplete report that names nothing is empty")
				}
			})
		})
	}
}

// TestLeftoversNamesTheDevicesARunLeft reads the devices of a run whose
// directory is already released, and of one whose device step is done.
func TestLeftoversNamesTheDevicesARunLeft(t *testing.T) {
	t.Parallel()
	const run = "run-1"
	tagged := simulatorPrefix(run) + "phone"
	for _, row := range []struct {
		name            string
		during          func(f *fakeSimulator)
		done            bool
		marked, running []string
	}{
		{"nothing", func(*fakeSimulator) {}, false, nil, nil},
		{"a marked device, stopped", func(f *fakeSimulator) {
			f.devs = append(f.devs, simDevice{id: madeOne, name: tagged})
		}, false, []string{madeOne}, nil},
		{"a marked device beside one it booted", func(f *fakeSimulator) {
			f.boot(madeOne, tagged, 700)
			f.run(ownerOff, 710)
		}, false, []string{madeOne}, []string{ownerOff}},
		{"a device in another set", func(f *fakeSimulator) {
			f.procs = append(f.procs, simProcess{pid: 700, start: 700, name: launchdSim, device: offSet})
		}, false, nil, []string{offSet}},
		{"an unmarked device, stopped", func(f *fakeSimulator) {
			f.devs = append(f.devs, simDevice{id: madeOne, name: "phone"})
		}, false, nil, nil},
		{"the owner's device, booted after the step was done", func(f *fakeSimulator) {
			f.run(ownerOff, 710)
		}, true, nil, nil},
		{"a marked device, after the step was done", func(f *fakeSimulator) {
			f.devs = append(f.devs, simDevice{id: madeOne, name: tagged})
		}, true, []string{madeOne}, nil},
		{"more than a report names", func(f *fakeSimulator) {
			for i := range maxLeftovers + 1 {
				f.devs = append(f.devs, simDevice{id: "00000000-0000-0000-0000-0000000001" + strconv.Itoa(10+i), name: tagged})
			}
		}, false, func() (ids []string) {
			for i := range maxLeftovers {
				ids = append(ids, "00000000-0000-0000-0000-0000000001"+strconv.Itoa(10+i))
			}
			return ids
		}(), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			sim := ownedHost(run)
			step := deviceStep(t, cfg, run, sim)
			if row.done {
				if hold, err := step.pass(t.Context()); err != nil || hold != nil {
					t.Fatalf("pass = %+v, %v", hold, err)
				}
			}
			if err := os.RemoveAll(step.l.dir); err != nil {
				t.Fatal(err)
			}
			row.during(sim)
			got, err := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), simulator: sim}).Leftovers(t.Context())
			want := Leftovers{Runs: []string{}, Marked: append([]string{}, row.marked...), Running: append([]string{}, row.running...), Complete: true}
			if err != nil || !reflect.DeepEqual(got, want) || !got.Valid() {
				t.Fatalf("Leftovers = %+v, %v; want %+v", got, err, want)
			}
			if len(sim.commands) != 0 {
				t.Errorf("ran %v, want no command", sim.commands)
			}
		})
	}
}

// TestLeftoversAsksNoSimulatorWithoutARunThatUsedOne keeps the report of a
// host with no Simulator readable.
func TestLeftoversAsksNoSimulatorWithoutARunThatUsedOne(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	// A run whose baseline was never recorded started no program.
	if err := os.MkdirAll(filepath.Join(cfg.RunsRoot, ".simulator-devices", "run-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	sim := &fakeSimulator{readErr: errors.New("no simctl")}
	if got, err := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), simulator: sim}).Leftovers(t.Context()); err != nil || !got.Empty() {
		t.Fatalf("Leftovers = %+v, %v; want none", got, err)
	}
}

func TestLeftoversValidRefusesAListPastTheBound(t *testing.T) {
	t.Parallel()
	devices := func(n int) []string {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
		}
		return ids
	}
	runs := func(n int) []string {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = "run-" + strconv.Itoa(i)
		}
		return ids
	}
	if !(Leftovers{Runs: runs(maxLeftovers), Marked: devices(maxLeftovers), Running: devices(maxLeftovers)}).Valid() {
		t.Fatal("lists at the bound are refused")
	}
	for name, l := range map[string]Leftovers{
		"runs":    {Runs: runs(maxLeftovers + 1)},
		"marked":  {Marked: devices(maxLeftovers + 1)},
		"running": {Running: devices(maxLeftovers + 1)},
	} {
		if l.Valid() {
			t.Errorf("%s past the bound is valid", name)
		}
	}
}

func TestLeftoversCountsARunReleasedSinceTheListingEnded(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	host := newFakeHost()
	alive, err := fakeBackend(t, cfg, &fakeLauncher{host: host}).mayBeAlive(t.Context(), "run-gone", host)
	if err != nil || alive {
		t.Fatalf("mayBeAlive of a released run = %t, %v; want ended", alive, err)
	}
}
