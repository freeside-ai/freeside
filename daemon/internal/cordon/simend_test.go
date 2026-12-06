package cordon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// deviceStep is run's device step on f, over the baseline f gives now.
func deviceStep(t *testing.T, cfg Config, run string, f *fakeSimulator) *deviceEnd {
	t.Helper()
	l := layoutFor(cfg.RunsRoot, run)
	for _, dir := range []string{l.ctl, l.simulator} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	base, err := takeBaseline(t.Context(), f, run)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecordUpTo(l.baseline, base, maxSimulatorRecordBytes); err != nil {
		t.Fatal(err)
	}
	return &deviceEnd{sim: f, l: l, runID: run, base: base, tracked: map[string][]claimedProcess{}}
}

// readSimulatorEnd reads the device step's end record, or nil.
func readSimulatorEnd(t *testing.T, l layout) *simulatorEnd {
	t.Helper()
	var end simulatorEnd
	err := readRecordUpTo(l.simulatorEnd, &end, maxSimulatorRecordBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return &end
}

// TestDeviceStep has one row per state the step can find. The commands are
// compared whole, so no row can pass while a command names a device that was
// there before the run or lacks the run's prefix.
func TestDeviceStep(t *testing.T) {
	t.Parallel()
	const run = "run-1"
	tagged := simulatorPrefix(run) + "phone"
	removed := func(ids ...string) (commands []string) {
		for _, id := range ids {
			commands = append(commands, "shutdown "+id, "delete "+id)
		}
		return commands
	}
	hold := func(reason HoldReason, devices ...string) *DeviceHold {
		return &DeviceHold{Reason: reason, Devices: append([]string{}, devices...)}
	}
	for _, row := range []struct {
		name string
		// during is what happened on the host since the baseline.
		during   func(f *fakeSimulator)
		commands []string
		hold     *DeviceHold
		// unreadable is a step that can't tell.
		unreadable    bool
		deleted, left []string
	}{{
		name: "nothing happened", during: func(*fakeSimulator) {},
	}, {
		name:     "tagged and running",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700) },
		commands: removed(madeOne), deleted: []string{madeOne},
	}, {
		name:     "tagged and stopped",
		during:   func(f *fakeSimulator) { f.devs = append(f.devs, simDevice{id: madeOne, name: tagged}) },
		commands: []string{"delete " + madeOne}, deleted: []string{madeOne},
	}, {
		name: "two tagged",
		during: func(f *fakeSimulator) {
			f.boot(madeOne, tagged, 700)
			f.boot(madeTwo, tagged, 710)
		},
		commands: removed(madeOne, madeTwo), deleted: []string{madeOne, madeTwo},
	}, {
		name:   "untagged and running",
		during: func(f *fakeSimulator) { f.boot(madeOne, "phone", 700) },
		hold:   hold(HoldRunningDevice, madeOne),
	}, {
		name:   "untagged and stopped",
		during: func(f *fakeSimulator) { f.devs = append(f.devs, simDevice{id: madeOne, name: "phone"}) },
		left:   []string{madeOne},
	}, {
		name:   "another run's prefix",
		during: func(f *fakeSimulator) { f.boot(madeOne, simulatorPrefix("run-10")+"phone", 700) },
		hold:   hold(HoldRunningDevice, madeOne),
	}, {
		name: "the prefix inside the name",
		during: func(f *fakeSimulator) {
			f.devs = append(f.devs, simDevice{id: madeOne, name: " " + tagged})
		},
		left: []string{madeOne},
	}, {
		name: "there before, stopped, then booted",
		during: func(f *fakeSimulator) {
			f.run(ownerOff, 700)
		},
		hold: hold(HoldRunningDevice, ownerOff),
	}, {
		name:   "there before, running, then stopped",
		during: func(f *fakeSimulator) { f.stopLocked(ownerOn) },
	}, {
		name: "there before, running, then booted again",
		during: func(f *fakeSimulator) {
			f.stopLocked(ownerOn)
			f.run(ownerOn, 700)
		},
	}, {
		name: "there before, renamed to the prefix",
		during: func(f *fakeSimulator) {
			f.devs[0].name, f.devs[1].name = tagged, tagged
		},
	}, {
		name: "tagged beside untagged",
		during: func(f *fakeSimulator) {
			f.boot(madeOne, tagged, 700)
			f.boot(madeTwo, "phone", 710)
		},
		commands: removed(madeOne), hold: hold(HoldRunningDevice, madeTwo),
	}, {
		name: "running in another set",
		during: func(f *fakeSimulator) {
			f.procs = append(f.procs, simProcess{pid: 700, start: 700, name: launchdSim, device: offSet})
		},
		hold: hold(HoldRunningDevice, offSet),
	}, {
		name: "running with no device named",
		during: func(f *fakeSimulator) {
			f.procs = append(f.procs, simProcess{pid: 700, start: 700, name: launchdSim})
		},
		hold: hold(HoldRunningDevice),
	}, {
		name:       "an unreadable list",
		during:     func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.readErr = errors.New("simctl failed") },
		unreadable: true,
	}, {
		name:       "an unreadable process list",
		during:     func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.procErr = errors.New("sysctl failed") },
		unreadable: true,
	}, {
		name:     "a list unreadable before the delete",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.onShutdown = failReads },
		commands: []string{"shutdown " + madeOne}, unreadable: true,
	}, {
		name:     "a failed shutdown",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.ignores["shutdown"] = true },
		commands: []string{"shutdown " + madeOne}, hold: hold(HoldDeleteFailed, madeOne),
	}, {
		name:     "a failed delete",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.ignores["delete"] = true },
		commands: removed(madeOne), hold: hold(HoldDeleteFailed, madeOne),
	}, {
		name: "a failed delete beside a running device",
		during: func(f *fakeSimulator) {
			f.boot(madeTwo, tagged, 700)
			f.ignores["delete"] = true
			f.boot(madeOne, "phone", 710)
		},
		commands: removed(madeTwo), hold: hold(HoldDeleteFailed, madeOne, madeTwo),
	}, {
		name:     "a device renamed before the delete",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.onShutdown = renameMade },
		commands: []string{"shutdown " + madeOne}, hold: hold(HoldDeleteFailed, madeOne),
	}, {
		name:     "a launchd_sim that survives",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.survivors = []int{700} },
		commands: removed(madeOne), hold: hold(HoldDeleteFailed, madeOne),
	}, {
		name:     "a descendant that survives",
		during:   func(f *fakeSimulator) { f.boot(madeOne, tagged, 700); f.survivors = []int{701} },
		commands: removed(madeOne), hold: hold(HoldDeleteFailed, madeOne),
	}, {
		name: "a helper that may be the owner's",
		during: func(f *fakeSimulator) {
			f.boot(madeOne, tagged, 700)
			f.procs = append(f.procs, simProcess{pid: 900, start: 900, name: "SimRenderServer"})
		},
		commands: removed(madeOne), deleted: []string{madeOne},
	}, {
		name: "a helper that can only be the run's",
		during: func(f *fakeSimulator) {
			f.stopLocked(ownerOn)
			f.boot(madeOne, tagged, 700)
			f.procs = append(f.procs, simProcess{pid: 900, start: 900, name: "SimRenderServer"})
		},
		commands: removed(madeOne), hold: hold(HoldDeleteFailed),
	}, {
		name: "a helper with nothing deleted",
		during: func(f *fakeSimulator) {
			f.stopLocked(ownerOn)
			f.procs = append(f.procs, simProcess{pid: 900, start: 900, name: "SimRenderServer"})
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := ownedHost(run)
			d := deviceStep(t, testConfig(t), run, f)
			f.change(row.during)
			got, err := d.pass(t.Context())
			if (err != nil) != row.unreadable || !reflect.DeepEqual(got, row.hold) {
				t.Fatalf("pass = %+v, %v; want %+v, unreadable %v", got, err, row.hold, row.unreadable)
			}
			if !slices.Equal(f.commands, row.commands) {
				t.Fatalf("commands = %q, want %q", f.commands, row.commands)
			}
			end := readSimulatorEnd(t, d.l)
			if held := row.hold != nil || row.unreadable; held != (end == nil) {
				t.Fatalf("end record = %+v with the end held: %v", end, held)
			}
			if end != nil && (!slices.Equal(end.Deleted, row.deleted) || !slices.Equal(end.Left, row.left)) {
				t.Fatalf("end record = %+v, want deleted %q and left %q", end, row.deleted, row.left)
			}
		})
	}
}

func renameMade(f *fakeSimulator) {
	for i := range f.devs {
		if f.devs[i].id == madeOne {
			f.devs[i].name = "the owner's now"
		}
	}
}

// TestDeviceStepAgain shows a second step, by a process that knows only the
// records, finishes what a first one began: the processes of a device that
// is already deleted still hold, and a finished step touches nothing.
func TestDeviceStepAgain(t *testing.T) {
	t.Parallel()
	const run = "run-1"
	f := ownedHost(run)
	first := deviceStep(t, testConfig(t), run, f)
	f.change(func(f *fakeSimulator) { f.boot(madeOne, simulatorPrefix(run)+"phone", 700); f.survivors = []int{701} })
	want := &DeviceHold{Reason: HoldDeleteFailed, Devices: []string{madeOne}}
	if got, err := first.pass(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("pass = %+v, %v; want %+v", got, err, want)
	}
	base, err := readBaseline(first.l.baseline, run)
	if err != nil {
		t.Fatal(err)
	}
	again := &deviceEnd{sim: f, l: first.l, runID: run, base: base, tracked: map[string][]claimedProcess{}}
	if got, err := again.pass(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("pass from the records = %+v, %v; want %+v", got, err, want)
	}
	f.change(func(f *fakeSimulator) { f.survivors = nil; f.procs = f.procs[:2] })
	if got, err := again.pass(t.Context()); err != nil || got != nil {
		t.Fatalf("pass once the process is gone = %+v, %v; want done", got, err)
	}
	f.change(func(f *fakeSimulator) {
		f.boot(madeOne, simulatorPrefix(run)+"phone", 700)
		f.boot(madeTwo, "phone", 710)
		f.commands = nil
	})
	if got, err := again.pass(t.Context()); err != nil || got != nil || len(f.commands) != 0 {
		t.Fatalf("pass after the end record = %+v, %v with commands %q; want done and none", got, err, f.commands)
	}
}

// TestDeviceStepTracksWhatAppearsDuringIt shows the processes of a device
// are the ones it has when it is shut down, and that a later step knows them
// from the record: one that starts while another device goes, and one of a
// second boot, after a step whose shutdown failed.
func TestDeviceStepTracksWhatAppearsDuringIt(t *testing.T) {
	t.Parallel()
	const run = "run-1"
	tagged := simulatorPrefix(run) + "phone"
	for name, during := range map[string]func(t *testing.T, f *fakeSimulator, d *deviceEnd){
		"while another device goes": func(_ *testing.T, f *fakeSimulator, _ *deviceEnd) {
			f.boot(madeOne, tagged, 700)
			f.boot(madeTwo, tagged, 720)
			f.onShutdown = func(f *fakeSimulator) {
				f.onShutdown = nil
				f.procs = append(f.procs, simProcess{pid: 790, ppid: 720, start: 790, name: "late"})
			}
		},
		"on a second boot": func(t *testing.T, f *fakeSimulator, d *deviceEnd) {
			f.boot(madeTwo, tagged, 720)
			f.ignores["shutdown"], f.ignores["delete"] = true, true
			if hold, err := d.pass(t.Context()); err != nil || hold == nil {
				t.Errorf("pass with a shutdown that failed = %+v, %v; want a hold", hold, err)
			}
			clear(f.ignores)
			f.stopLocked(madeTwo)
			f.run(madeTwo, 780)
			f.procs = append(f.procs, simProcess{pid: 790, ppid: 780, start: 790, name: "late"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := ownedHost(run)
			f.survivors = []int{790}
			d := deviceStep(t, testConfig(t), run, f)
			during(t, f, d)
			want := &DeviceHold{Reason: HoldDeleteFailed, Devices: []string{madeTwo}}
			if got, err := d.pass(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("pass = %+v, %v; want %+v", got, err, want)
			}
			base, err := readBaseline(d.l.baseline, run)
			if err != nil {
				t.Fatal(err)
			}
			again := &deviceEnd{sim: f, l: d.l, runID: run, base: base, tracked: map[string][]claimedProcess{}}
			if got, err := again.pass(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("pass from the records = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

// TestDeviceRecordsOfAnotherRunHold shows a record the step can't use stops
// it before any command.
func TestDeviceRecordsOfAnotherRunHold(t *testing.T) {
	t.Parallel()
	const run = "run-1"
	f := ownedHost(run)
	d := deviceStep(t, testConfig(t), run, f)
	if err := writeRecord(filepath.Join(d.l.simulator, madeOne+".json"),
		deviceRecord{Version: deviceRecordVersion, RunID: "run-2", Device: madeOne, Processes: []claimedProcess{}}); err != nil {
		t.Fatal(err)
	}
	if got, err := d.pass(t.Context()); err == nil {
		t.Fatalf("pass = %+v, want the other run's record refused", got)
	}
}

// TestEveryEndingHoldsWhileADeviceRuns is a run that leaves a tagged and an
// untagged device booted. However it ended, it records no end and exports
// nothing until the untagged one stops, and then needs no operator.
func TestEveryEndingHoldsWhileADeviceRuns(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	for _, row := range []struct {
		name string
		// end ends a running agent, or is nil for one that exits.
		end  func(t *testing.T, b *Backend)
		want EndedBy
	}{
		{"exited", nil, EndedByExited},
		{"canceled", func(t *testing.T, b *Backend) {
			if err := b.RequestCancellation(t.Context(), id); err != nil {
				t.Error(err)
			}
		}, EndedByCanceled},
		{"stalled", func(_ *testing.T, b *Backend) { time.Sleep(b.cfg.StallLimit + time.Second) }, EndedByStalled},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l := layoutFor(cfg.RunsRoot, id)
				f, host := ownedHost(id), newFakeHost()
				f.onShutdown = func(*fakeSimulator) {
					if !exists(t, l.held) {
						t.Error("the step's first command ran before the end it holds was recorded")
					}
				}
				change := writingAChange(t)
				b, launcher := simulatorRun(t, cfg, host, f, func(spec processSpec, p *fakeProcess) {
					f.change(func(f *fakeSimulator) {
						f.boot(madeOne, simulatorPrefix(id)+"phone", 700)
						f.boot(madeTwo, "phone", 710)
					})
					if row.end == nil {
						agentWriting(0, change)(spec, p)
					}
				})
				launcher.obeyTerm = true
				done := launchInBackground(t, b, simulatorLaunch(id))
				synctest.Wait()
				if row.end != nil {
					row.end(t, b)
				}
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				want := &DeviceHold{Reason: HoldRunningDevice, Devices: []string{madeTwo}}
				if hold, err := b.DeviceHold(t.Context(), id); err != nil || !reflect.DeepEqual(hold, want) {
					t.Fatalf("DeviceHold = %+v, %v; want %+v", hold, err, want)
				}
				if exists(t, l.ended) || !exists(t, l.held) {
					t.Fatal("a held run has an end record, or none held")
				}
				if _, err := b.Export(t.Context(), exportRequest(id)); err == nil {
					t.Fatal("a held run was exported")
				}
				f.stop(madeTwo)
				got := <-done
				if got.err != nil || got.result.EndedBy != row.want {
					t.Fatalf("Launch = %+v, %v; want %s", got.result, got.err, row.want)
				}
				if hold, err := b.DeviceHold(t.Context(), id); err != nil || hold != nil {
					t.Fatalf("DeviceHold after the end = %+v, %v; want none", hold, err)
				}
				if !slices.Equal(f.commands, []string{"shutdown " + madeOne, "delete " + madeOne}) {
					t.Fatalf("commands = %q", f.commands)
				}
				// The records stay once the run's directory goes.
				if err := b.ReleaseFinished(t.Context(), []string{id}); err != nil || exists(t, l.dir) {
					t.Fatalf("ReleaseFinished: %v", err)
				}
				wantEnd := &simulatorEnd{Version: simulatorEndVersion, RunID: id, Deleted: []string{madeOne}, Left: []string{madeTwo}}
				if end := readSimulatorEnd(t, l); !reflect.DeepEqual(end, wantEnd) {
					t.Fatalf("device record = %+v, want %+v", end, wantEnd)
				}
			})
		})
	}
}

// TestCancellationDoesNotEndAHold cancels a run whose clean exit is held: it
// stays held, and ends canceled.
func TestCancellationDoesNotEndAHold(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		f := ownedHost(id)
		b, _ := simulatorRun(t, cfg, newFakeHost(), f, func(_ processSpec, p *fakeProcess) {
			f.change(func(f *fakeSimulator) { f.boot(madeTwo, "phone", 710) })
			p.exit(0)
		})
		done := launchInBackground(t, b, simulatorLaunch(id))
		synctest.Wait()
		if err := b.RequestCancellation(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if exists(t, layoutFor(cfg.RunsRoot, id).ended) {
			t.Fatal("a cancellation ended the hold")
		}
		f.stop(madeTwo)
		if got := <-done; got.err != nil || got.result.EndedBy != EndedByCanceled {
			t.Fatalf("Launch = %+v, %v; want canceled", got.result, got.err)
		}
	})
}

// TestHoldFollowsWhatHoldsIt shows the shown hold changing with its reason,
// and an unreadable host clearing by itself.
func TestHoldFollowsWhatHoldsIt(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		f := ownedHost(id)
		b, _ := simulatorRun(t, cfg, newFakeHost(), f, func(_ processSpec, p *fakeProcess) {
			f.change(failReads)
			p.exit(0)
		})
		done := launchInBackground(t, b, simulatorLaunch(id))
		for _, step := range []struct {
			change func(f *fakeSimulator)
			want   DeviceHold
		}{
			{func(*fakeSimulator) {}, DeviceHold{HoldUnreadable, []string{}}},
			{func(f *fakeSimulator) { f.readErr = nil; f.boot(madeTwo, "phone", 710) }, DeviceHold{HoldRunningDevice, []string{madeTwo}}},
			{func(f *fakeSimulator) { f.boot(madeOne, "phone", 700) }, DeviceHold{HoldRunningDevice, []string{madeOne, madeTwo}}},
		} {
			f.change(step.change)
			time.Sleep(2 * simulatorPollInterval)
			synctest.Wait()
			if hold, err := b.DeviceHold(t.Context(), id); err != nil || hold == nil || !reflect.DeepEqual(*hold, step.want) {
				t.Fatalf("DeviceHold = %+v, %v; want %+v", hold, err, step.want)
			}
		}
		f.stop(madeOne)
		f.stop(madeTwo)
		if got := <-done; got.err != nil {
			t.Fatalf("Launch: %v", got.err)
		}
	})
}

// TestRecoverEndsASimulatorRun has one row per state a dead supervisor, or a
// reboot, can leave a Simulator run in. In each an untagged device is
// running when recovery starts, and it stops a minute later.
func TestRecoverEndsASimulatorRun(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	for _, row := range []struct {
		name string
		// leave removes what the supervisor hadn't written yet.
		leave func(t *testing.T, l layout)
		want  RecoveryOutcome
		holds bool
		// deletes is whether recovery deletes the run's tagged device.
		deletes bool
	}{{
		name: "before the baseline",
		leave: func(t *testing.T, l layout) {
			removeAll(t, l.simulator)
		},
		want: RecoveryLost,
	}, {
		name:  "before its program's end",
		leave: func(*testing.T, layout) {},
		want:  RecoveryLost, holds: true, deletes: true,
	}, {
		name: "in the hold",
		leave: func(t *testing.T, l layout) {
			if err := writeHeld(l, endRecord{RunID: id, EndedBy: EndedByExited, BaseSHA: request(id).BaseSHA, Repository: request(id).Repository, BaseRef: request(id).BaseRef}); err != nil {
				t.Fatal(err)
			}
		},
		want: RecoveryExported, holds: true, deletes: true,
	}, {
		name: "in a canceled run's hold",
		leave: func(t *testing.T, l layout) {
			if err := writeHeld(l, endRecord{RunID: id, EndedBy: EndedByCanceled, ExitCode: -1}); err != nil {
				t.Fatal(err)
			}
		},
		want: RecoveryCanceled, holds: true, deletes: true,
	}, {
		name: "after the device record",
		leave: func(t *testing.T, l layout) {
			if err := writeHeld(l, endRecord{RunID: id, EndedBy: EndedByExited, BaseSHA: request(id).BaseSHA, Repository: request(id).Repository, BaseRef: request(id).BaseRef}); err != nil {
				t.Fatal(err)
			}
			if err := writeRecord(l.simulatorEnd, simulatorEnd{Version: simulatorEndVersion, RunID: id, Deleted: []string{}, Left: []string{}}); err != nil {
				t.Fatal(err)
			}
		},
		want: RecoveryExported,
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l := layoutFor(cfg.RunsRoot, id)
				f, host := ownedHost(id), newFakeHost()
				first, _ := simulatorRun(t, cfg, host, f, agentWriting(0, writingAChange(t)))
				if _, err := first.Launch(t.Context(), simulatorLaunch(id)); err != nil {
					t.Fatal(err)
				}
				removeAll(t, l.ended)
				removeAll(t, l.simulatorEnd)
				removeAll(t, l.held)
				row.leave(t, l)
				f.change(func(f *fakeSimulator) {
					f.boot(madeOne, simulatorPrefix(id)+"phone", 700)
					f.boot(madeTwo, "phone", 710)
				})
				launcher := &fakeLauncher{host: host, simulator: f}
				b := fakeBackend(t, cfg, launcher)
				done := make(chan RecoveryResult, 1)
				go func() {
					res, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: exportRequest(id)})
					if err != nil {
						t.Errorf("Recover: %v", err)
					}
					done <- res
				}()
				time.Sleep(time.Minute)
				synctest.Wait()
				if hold, err := b.DeviceHold(t.Context(), id); err != nil || (hold != nil) != row.holds {
					t.Fatalf("DeviceHold = %+v, %v; want a hold: %v", hold, err, row.holds)
				}
				if exists(t, l.ended) == row.holds {
					t.Fatalf("end recorded: %v, with the run held: %v", !row.holds, row.holds)
				}
				f.stop(madeTwo)
				if res := <-done; res.Outcome != row.want {
					t.Fatalf("Recover = %+v, want %s", res, row.want)
				}
				if len(launcher.specs) != 1 || !slices.Contains(launcher.specs[0].argv, canaryProgram) {
					t.Fatalf("recovery started %d processes, want the proof's canary", len(launcher.specs))
				}
				if deleted := slices.Contains(f.commands, "delete "+madeOne); deleted != row.deletes {
					t.Fatalf("commands = %q, want the tagged device deleted: %v", f.commands, row.deletes)
				}
			})
		})
	}
}

func removeAll(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// TestRecoverNeverEndsAHeldRunWithoutItsBaseline covers a baseline that is
// gone and one that isn't this run's: the run stays unexported.
func TestRecoverNeverEndsAHeldRunWithoutItsBaseline(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	for _, row := range []struct {
		name   string
		damage func(t *testing.T, l layout)
	}{
		{"gone", func(t *testing.T, l layout) { removeAll(t, l.simulator) }},
		{"another run's", func(t *testing.T, l layout) {
			removeAll(t, l.baseline)
			if err := writeRecord(l.baseline, simBaseline{Version: baselineVersion, RunID: "run-2"}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l := layoutFor(cfg.RunsRoot, id)
				f, host := ownedHost(id), newFakeHost()
				first, _ := simulatorRun(t, cfg, host, f, agentWriting(0, writingAChange(t)))
				if _, err := first.Launch(t.Context(), simulatorLaunch(id)); err != nil {
					t.Fatal(err)
				}
				removeAll(t, l.ended)
				row.damage(t, l)
				b := fakeBackend(t, cfg, &fakeLauncher{host: host, simulator: f})
				res, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: exportRequest(id)})
				if err == nil || exists(t, l.ended) || exists(t, l.exportRecord) {
					t.Fatalf("Recover = %+v, %v; want an error and no end", res, err)
				}
			})
		})
	}
}

// TestDetachLeavesAHeldRecovery shows Detach ending recovery's wait at once
// with nothing recorded, and a later recovery taking it up.
func TestDetachLeavesAHeldRecovery(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := layoutFor(cfg.RunsRoot, id)
		f, host := ownedHost(id), newFakeHost()
		first, _ := simulatorRun(t, cfg, host, f, agentWriting(0, writingAChange(t)))
		if _, err := first.Launch(t.Context(), simulatorLaunch(id)); err != nil {
			t.Fatal(err)
		}
		removeAll(t, l.ended)
		removeAll(t, l.simulatorEnd)
		f.change(func(f *fakeSimulator) { f.boot(madeTwo, "phone", 710) })
		b := fakeBackend(t, cfg, &fakeLauncher{host: host, simulator: f})
		done := make(chan error, 1)
		go func() {
			_, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: exportRequest(id)})
			done <- err
		}()
		time.Sleep(time.Minute)
		b.Detach()
		if err := <-done; !errors.Is(err, ErrDetached) || exists(t, l.ended) {
			t.Fatalf("Recover after Detach = %v, want ErrDetached and no end", err)
		}
		again := fakeBackend(t, cfg, &fakeLauncher{host: host, simulator: f})
		if _, err := again.Recover(canceled(t), RecoverRequest{RunID: id, Export: exportRequest(id)}); err == nil {
			t.Fatal("Recover under a canceled context ended a held run")
		}
		f.stop(madeTwo)
		if res, err := again.Recover(t.Context(), RecoverRequest{RunID: id, Export: exportRequest(id)}); err != nil || res.Outcome != RecoveryExported {
			t.Fatalf("Recover = %+v, %v; want the clean end it was holding", res, err)
		}
	})
}

// TestDeviceHoldRefusesWhatItCantShow shows the hold's file is only ever
// read as identifiers and a known reason.
func TestDeviceHoldRefusesWhatItCantShow(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	cfg := testConfig(t)
	l := layoutFor(cfg.RunsRoot, id)
	if err := os.MkdirAll(l.ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
	good := holdRecord{Version: holdVersion, RunID: id, Reason: HoldRunningDevice, Devices: []string{madeOne}}
	for _, row := range []struct {
		name   string
		change func(r *holdRecord)
		shown  bool
	}{
		{"as written", func(*holdRecord) {}, true},
		{"a name for an identifier", func(r *holdRecord) { r.Devices = []string{"call this number"} }, false},
		{"no reason", func(r *holdRecord) { r.Reason = "" }, false},
		{"too many devices", func(r *holdRecord) { r.Devices = slices.Repeat([]string{madeOne}, maxHeldDevices+1) }, false},
		{"another run's", func(r *holdRecord) { r.RunID = "run-2" }, false},
	} {
		rec := good
		row.change(&rec)
		if err := replaceRecord(l.deviceHold, rec); err != nil {
			t.Fatal(err)
		}
		if hold, err := b.DeviceHold(t.Context(), id); (hold != nil) != row.shown || (err == nil) != row.shown {
			t.Errorf("%s: DeviceHold = %+v, %v; want it shown: %v", row.name, hold, err, row.shown)
		}
	}
	for _, r := range AllHoldReasons {
		if !r.valid() {
			t.Errorf("%q is registered but invalid", r)
		}
	}
}

func TestDeviceHoldIsNothingForAnUnknownRunOrARecordedEnd(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	cfg := testConfig(t)
	b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
	if hold, err := b.DeviceHold(t.Context(), id); hold != nil || err != nil {
		t.Fatalf("DeviceHold(no directory) = %+v, %v; want nothing", hold, err)
	}
	l := layoutFor(cfg.RunsRoot, id)
	if err := os.MkdirAll(l.ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceRecord(l.deviceHold, holdRecord{Version: holdVersion, RunID: id, Reason: HoldRunningDevice, Devices: []string{madeOne}}); err != nil {
		t.Fatal(err)
	}
	if err := writeEndRecord(l, endRecord{RunID: id, EndedBy: EndedByExited}); err != nil {
		t.Fatal(err)
	}
	if hold, err := b.DeviceHold(t.Context(), id); hold != nil || err != nil {
		t.Fatalf("DeviceHold(recorded end) = %+v, %v; want the stale hold ignored", hold, err)
	}
}

func TestHeldDevicesAreBoundedSortedAndDistinct(t *testing.T) {
	t.Parallel()
	var devices []string
	for i := 2*maxHeldDevices - 1; i >= 0; i-- {
		id := fmt.Sprintf("00000000-0000-0000-0000-%012X", i)
		devices = append(devices, id, id)
	}
	hold := heldBy(HoldRunningDevice, devices)
	if len(hold.Devices) != maxHeldDevices || !slices.IsSorted(hold.Devices) || len(slices.Compact(slices.Clone(hold.Devices))) != maxHeldDevices {
		t.Fatalf("heldBy named %d devices %v, want the first %d, sorted, each once", len(hold.Devices), hold.Devices, maxHeldDevices)
	}
	if !hold.Valid() {
		t.Fatalf("heldBy = %+v, which Valid refuses", hold)
	}
}

func TestDeviceStepSaysAnUnchangedFailureOnce(t *testing.T) {
	t.Parallel()
	var said []string
	d := &deviceEnd{said: func(err error) { said = append(said, err.Error()) }}
	for _, msg := range []string{"a", "a", "b", "a"} {
		d.say(errors.New(msg))
	}
	if want := []string{"a", "b", "a"}; !slices.Equal(said, want) {
		t.Fatalf("said %q, want %q", said, want)
	}
}

func TestDeviceStepRetriesAHoldItCouldNotShow(t *testing.T) {
	t.Parallel()
	const id = "run-1"
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		f := ownedHost(id)
		d := deviceStep(t, cfg, id, f)
		f.boot(madeTwo, "phone", 710)
		if err := os.Mkdir(d.l.deviceHold, 0o700); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- d.await(t.Context()) }()
		synctest.Wait()
		if err := os.Remove(d.l.deviceHold); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * simulatorPollInterval)
		synctest.Wait()
		var rec holdRecord
		if err := readRecord(d.l.deviceHold, &rec); err != nil || rec.Reason != HoldRunningDevice || !slices.Equal(rec.Devices, []string{madeTwo}) {
			t.Fatalf("hold record = %+v, %v; want the running device shown once it could be", rec, err)
		}
		f.stop(madeTwo)
		if err := <-done; err != nil {
			t.Fatalf("await = %v", err)
		}
	})
}
