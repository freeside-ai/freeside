package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const heldDevice = "00000000-0000-0000-0000-00000000000A"

var (
	heldByDevice  = &cordon.DeviceHold{Reason: cordon.HoldRunningDevice, Devices: []string{heldDevice}}
	heldByFailure = &cordon.DeviceHold{Reason: cordon.HoldUnreadable}
)

// A hold has one notice however often it is shown: a change rewrites it and
// the hold's end resolves it. Another run's notice is left alone, and the
// startup sweep resolves whatever a restart left open.
func TestSimulatorHoldNoticeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	now := func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }
	show := simulatorHoldNotice(st, "mini", now)
	open := func() []domain.AttentionItem {
		t.Helper()
		var items []domain.AttentionItem
		if err := st.Read(ctx, func(tx *store.ReadTx) (err error) {
			items, err = tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return items
	}
	revision := func() (r int64) {
		t.Helper()
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			state, err := tx.ServerState(ctx)
			r = state.Revision
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	step := func(runID string, hold *cordon.DeviceHold) {
		t.Helper()
		if err := show(ctx, runID, hold); err != nil {
			t.Fatalf("show %s: %v", runID, err)
		}
	}
	const run, other = "freeside-run-1", "freeside-run-1-2"

	before := revision()
	step(run, nil)
	if after := revision(); after != before {
		t.Errorf("showing no hold with no notice open moved the revision from %d to %d", before, after)
	}
	step(run, heldByDevice)
	items := open()
	if len(items) != 1 || !isSimulatorHoldNotice(string(items[0].ID), run) || isSimulatorHoldNotice(string(items[0].ID), other) {
		t.Fatalf("open notices = %+v, want one for %s", items, run)
	}
	first := items[0]
	if first.HealthDiagnostic == nil || first.HealthDiagnostic.Code != "simulator_devices_held" ||
		first.HealthDiagnostic.Impairs != domain.ImpairedCapabilityNone || first.Posture == nil ||
		*first.Posture != domain.HealthPostureAdvisory || first.Subject.Type != domain.SubjectSystem {
		t.Fatalf("hold notice = %+v", first)
	}
	for _, want := range []string{"mini", run, heldDevice} {
		if !strings.Contains(first.Reason, want) {
			t.Errorf("reason %q does not name %q", first.Reason, want)
		}
	}
	step(run, heldByFailure)
	if items = open(); len(items) != 1 || items[0].ID != first.ID || items[0].Reason == first.Reason {
		t.Fatalf("after the hold changed, open notices = %+v, want %s rewritten", items, first.ID)
	}
	step(other, heldByDevice)
	step(run, nil)
	if items = open(); len(items) != 1 || !isSimulatorHoldNotice(string(items[0].ID), other) {
		t.Fatalf("after %s ended, open notices = %+v, want %s's alone", run, items, other)
	}
	if err := concludeInvocationStallNotices(ctx, st); err != nil {
		t.Fatal(err)
	}
	if items = open(); len(items) != 0 {
		t.Fatalf("after a restart, open notices = %+v", items)
	}
}

// TestEveryHoldReasonSaysWhatToDo keeps a reason added later from opening a
// notice that says nothing.
func TestEveryHoldReasonSaysWhatToDo(t *testing.T) {
	t.Parallel()
	said := map[string]bool{}
	for _, reason := range cordon.AllHoldReasons {
		text := simulatorHoldReason("mini", "run-1", cordon.DeviceHold{Reason: reason})
		if strings.Contains(text, "yet:  (") || said[text] {
			t.Errorf("%s: %q", reason, text)
		}
		said[text] = true
	}
}

// holdGate is a gate over a launcher whose Launch and Recover wait for
// release, and the holds it was shown.
func holdGate(t *testing.T, host domain.ExecutionHostID, class domain.RunnerBackendClass, waitErr error) (
	gate *cordonGate, backend *fakeCordonLauncher, release func(), shown func() []*cordon.DeviceHold,
) {
	t.Helper()
	backend = newFakeCordonLauncher()
	released := make(chan struct{})
	backend.launchFn = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		<-released
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, waitErr
	}
	gate, _ = newTestCordonGate(t, backend, false)
	gate.host = host
	gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) {
		admission := testCordonAdmission()
		admission.Backend = string(class)
		return admission, nil
	}
	var mu sync.Mutex
	var holds []*cordon.DeviceHold
	gate.deviceHold = func(_ context.Context, runID string, hold *cordon.DeviceHold) error {
		mu.Lock()
		defer mu.Unlock()
		if runID != testGateLaunch().RunID {
			t.Errorf("showed a hold of %s", runID)
		}
		holds = append(holds, hold)
		return nil
	}
	return gate, backend, func() { close(released) }, func() []*cordon.DeviceHold {
		mu.Lock()
		defer mu.Unlock()
		return append([]*cordon.DeviceHold(nil), holds...)
	}
}

// TestCordonGateShowsAHoldWhileItWaits: a hold is shown once while the
// launch waits, a change is shown, an answer the launcher can't give changes
// nothing, and the end of the wait shows that nothing holds the run.
func TestCordonGateShowsAHoldWhileItWaits(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			showsAHoldWhileItWaits(t, class)
		})
	}
}

func showsAHoldWhileItWaits(t *testing.T, class domain.RunnerBackendClass) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		gate, backend, release, shown := holdGate(t, "mini", class, nil)
		set := func(hold *cordon.DeviceHold, err error) {
			backend.mu.Lock()
			backend.hold, backend.holdErr = hold, err
			backend.mu.Unlock()
			time.Sleep(2 * deviceHoldInterval)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := gate.Launch(ctx, testGateLaunch())
			done <- err
		}()
		synctest.Wait()
		set(heldByDevice, nil)
		// A canceled launch still waits for its devices.
		cancel()
		set(heldByFailure, nil)
		set(nil, errors.New("the forward is down"))
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got, want := shown(), []*cordon.DeviceHold{nil, heldByDevice, heldByFailure, nil}; !reflect.DeepEqual(got, want) {
			t.Fatalf("shown %v, want %v", got, want)
		}
	})
}

// TestAWaitThatFailedLeavesTheNoticeToTheHold: a connection that drops
// leaves the run held, so its notice stays; a wait that failed after the
// hold ended shows that it did.
func TestAWaitThatFailedLeavesTheNoticeToTheHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		hold    *cordon.DeviceHold
		holdErr error
		want    []*cordon.DeviceHold
	}{
		{"still held", heldByDevice, nil, []*cordon.DeviceHold{heldByDevice}},
		{"can't be read", nil, errors.New("the forward is down"), []*cordon.DeviceHold{heldByDevice}},
		{"no longer held", nil, nil, []*cordon.DeviceHold{heldByDevice, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gate, backend, release, shown := holdGate(t, "mini", domain.BackendUncordonedSimulatorHostProcess, errors.New("dropped"))
				backend.hold = heldByDevice
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = gate.Launch(t.Context(), testGateLaunch())
				}()
				synctest.Wait()
				backend.mu.Lock()
				backend.hold, backend.holdErr = tc.hold, tc.holdErr
				backend.mu.Unlock()
				release()
				<-done
				if got := shown(); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("shown %v, want %v", got, tc.want)
				}
			})
		})
	}
}

// TestCordonGateWatchesOnlyRunsThatMayBeHeld: a cordoned launch is never
// held, and recovery, which doesn't know the class, watches every run on a
// named host and none on the daemon's.
func TestCordonGateWatchesOnlyRunsThatMayBeHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		host    domain.ExecutionHostID
		recover bool
		want    bool
	}{
		{"cordoned launch on a named host", "mini", false, false},
		{"recovery on a named host", "mini", true, true},
		{"recovery on the daemon's host", domain.DaemonHostID, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate, backend, release, shown := holdGate(t, tc.host, domain.BackendCordonedHostProcess, nil)
			release()
			backend.recover = cordon.RecoveryResult{Outcome: cordon.RecoveryLost}
			var err error
			if tc.recover {
				_, err = gate.Recover(t.Context(), stage.CordonExportRequest{RunID: testGateLaunch().RunID})
			} else {
				_, err = gate.Launch(t.Context(), testGateLaunch())
			}
			if err != nil || (len(shown()) > 0) != tc.want {
				t.Fatalf("shown %v, err %v; want watched %v", shown(), err, tc.want)
			}
		})
	}
}

// TestCordonGateShowsACheckHeldByItsDevices: a Simulator check's hold is
// shown while the check waits, and no other check is watched.
func TestCordonGateShowsACheckHeldByItsDevices(t *testing.T) {
	t.Parallel()
	for class, want := range map[domain.RunnerBackendClass][]*cordon.DeviceHold{
		domain.BackendUncordonedSimulatorHostProcess: {heldByDevice, nil},
		domain.BackendUncordonedDesktopHostProcess:   nil,
		domain.BackendCordonedHostProcess:            nil,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gate, backend, _, shown := holdGate(t, "mini", class, nil)
				backend.hold = heldByDevice
				backend.checkFn = func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error) {
					time.Sleep(2 * deviceHoldInterval)
					return cordon.CheckResult{EndedBy: cordon.EndedByExited}, nil
				}
				check := testCheck(t.TempDir(), domain.ModeAttendedDev)
				check.Class, check.RunID = class, testGateLaunch().RunID
				if _, err := gate.Check(t.Context(), check); err != nil {
					t.Fatal(err)
				}
				if got := shown(); !reflect.DeepEqual(got, want) {
					t.Fatalf("shown %v, want %v", got, want)
				}
			})
		})
	}
}
