package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// silentLauncher answers nothing: every wait on it lasts until its context
// or the test ends.
type silentLauncher struct {
	*fakeCordonLauncher
	released chan struct{}
	calls    chan string
}

func newSilentLauncher() *silentLauncher {
	return &silentLauncher{newFakeCordonLauncher(), make(chan struct{}), make(chan string, 16)}
}

func (s *silentLauncher) wait(ctx context.Context, call string) error {
	s.calls <- call
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.released:
		return errors.New("connection reset")
	}
}

func (s *silentLauncher) Launch(ctx context.Context, _ cordon.LaunchRequest) (cordon.LaunchResult, error) {
	return cordon.LaunchResult{}, s.wait(ctx, "launch")
}

func (s *silentLauncher) Export(ctx context.Context, _ cordon.ExportRequest) (cordon.ExportResult, error) {
	return cordon.ExportResult{}, s.wait(ctx, "export")
}

func (s *silentLauncher) Recover(ctx context.Context, _ cordon.RecoverRequest) (cordon.RecoveryResult, error) {
	return cordon.RecoveryResult{}, s.wait(ctx, "recover")
}

func (s *silentLauncher) Check(ctx context.Context, _ cordon.CheckRequest) (cordon.CheckResult, error) {
	return cordon.CheckResult{}, s.wait(ctx, "check")
}

func (s *silentLauncher) RecoverCheck(ctx context.Context, _ cordon.CheckRecoverRequest) (cordon.CheckResult, error) {
	return cordon.CheckResult{}, s.wait(ctx, "recover check")
}

func (s *silentLauncher) RequestCancellation(ctx context.Context, _ string) error {
	return s.wait(ctx, "cancel")
}

func (s *silentLauncher) ReleaseFinished(context.Context, []string) error {
	s.calls <- "release"
	return nil
}

// gateCalls is every gate call a lost host must not hold open.
var gateCalls = map[string]func(context.Context, *cordonGate) error{
	"launch": func(ctx context.Context, g *cordonGate) error {
		_, err := g.Launch(ctx, testGateLaunch())
		return err
	},
	"export": func(ctx context.Context, g *cordonGate) error {
		_, err := g.Export(ctx, stage.CordonExportRequest{RunID: "run"})
		return err
	},
	"recover": func(ctx context.Context, g *cordonGate) error {
		_, err := g.Recover(ctx, stage.CordonExportRequest{RunID: "run"})
		return err
	},
	"check": func(ctx context.Context, g *cordonGate) error {
		_, err := g.Check(ctx, testCheck("workspace", domain.ModeAttendedDev))
		return err
	},
	"check probe": func(ctx context.Context, g *cordonGate) error {
		launcher := g.backend.(*silentLauncher)
		g.probe = func(ctx context.Context, _ domain.RunnerBackendClass) error {
			return launcher.wait(ctx, "probe")
		}
		_, err := g.Check(ctx, testCheck("workspace", domain.ModeUnattended))
		return err
	},
	"recover check": func(ctx context.Context, g *cordonGate) error {
		_, err := g.RecoverCheck(ctx, "check-run-0")
		return err
	},
	"cancel": func(ctx context.Context, g *cordonGate) error { return g.RequestCancellation(ctx, "run") },
	// The driver holds its lock across this one.
	"pre-job": func(ctx context.Context, g *cordonGate) error {
		launcher := g.backend.(*silentLauncher)
		g.admission = func(ctx context.Context, _ domain.InvocationID) (domain.ExecutionAdmission, error) {
			return domain.ExecutionAdmission{}, launcher.wait(ctx, "probe")
		}
		return g.PreJob(ctx, testCordonInvocation)
	},
}

// A wait that a declaration interrupts ends as detached, never as a launch
// refused unsent: the host may have taken what was sent.
func TestGateGivesUpWaitingOnALostHost(t *testing.T) {
	t.Parallel()
	for name, call := range gateCalls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Outside the bubble, which creates no files.
			launcher := newSilentLauncher()
			gate, _ := newTestCordonGate(t, launcher.fakeCordonLauncher, false)
			gate.host = "h0123456789abcdef"
			synctest.Test(t, func(t *testing.T) {
				launcher := newSilentLauncher()
				gate.backend = launcher
				declared := time.Now().Add(time.Hour)
				gate.lost = func(context.Context) (bool, error) {
					// A failed read leaves the wait as it was.
					if time.Until(declared) < 10*time.Minute && time.Now().Before(declared) {
						return false, errors.New("database is locked")
					}
					return !time.Now().Before(declared), nil
				}
				started := time.Now()
				err := call(t.Context(), gate)
				if !errors.Is(err, stage.ErrCordonDetached) || errors.Is(err, stage.ErrCordonHostLost) {
					t.Errorf("%s = %v, want it detached", name, err)
				}
				if waited := time.Since(started); waited < time.Hour || waited > time.Hour+hostLostInterval {
					t.Errorf("%s waited %s past a declaration after an hour", name, waited)
				}
				close(launcher.released)
				synctest.Wait()
			})
		})
	}
}

// A gate whose host is lost, or can't be read as not lost, sends the host
// nothing and reads no token. What it sends on a cancellation is bounded by
// the wait above.
func TestGateRefusesALostHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		lost bool
		err  error
		want error
	}{
		{"lost", true, nil, stage.ErrCordonHostLost},
		{"unread", false, errors.New("database is locked"), stage.ErrCordonDetached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			launcher := newSilentLauncher()
			gate, reads := newTestCordonGate(t, launcher.fakeCordonLauncher, true)
			gate.backend, gate.host = launcher, "h0123456789abcdef"
			gate.lost = func(context.Context) (bool, error) { return tc.lost, tc.err }
			gate.probe = func(context.Context, domain.RunnerBackendClass) error {
				t.Error("probed a lost host")
				return nil
			}
			if err := gate.PreJob(ctx, testCordonInvocation); !errors.Is(err, tc.want) {
				t.Errorf("PreJob = %v, want %v", err, tc.want)
			}
			for _, name := range []string{"launch", "recover", "check", "recover check"} {
				if err := gateCalls[name](ctx, gate); !errors.Is(err, tc.want) {
					t.Errorf("%s = %v, want %v", name, err, tc.want)
				}
			}
			gate.ReleaseFinished(ctx, []string{"run"})
			if len(launcher.calls) != 0 || len(*reads) != 0 {
				t.Errorf("a lost host got %d calls after %d token reads", len(launcher.calls), len(*reads))
			}
		})
	}
}

// TestProbePastADeclarationStartsNoCheck: a probe that outlasts a declaration
// the wait hasn't looked for yet is followed by no check.
func TestProbePastADeclarationStartsNoCheck(t *testing.T) {
	t.Parallel()
	launcher := newSilentLauncher()
	gate, _ := newTestCordonGate(t, launcher.fakeCordonLauncher, true)
	gate.backend, gate.host = launcher, "h0123456789abcdef"
	lost := false
	gate.lost = func(context.Context) (bool, error) { return lost, nil }
	gate.probe = func(context.Context, domain.RunnerBackendClass) error {
		lost = true
		return nil
	}
	if _, err := gate.Check(t.Context(), testCheck("workspace", domain.ModeUnattended)); !errors.Is(err, stage.ErrCordonHostLost) {
		t.Errorf("Check = %v, want %v", err, stage.ErrCordonHostLost)
	}
	if len(launcher.calls) != 0 {
		t.Error("a lost host got the check")
	}
}

func TestHostLostReadsTheStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	account := "runner"
	const host domain.ExecutionHostID = "h0123456789abcdef"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(ctx, domain.ExecutionHost{
			ID: host, Name: "studio", RunAccount: domain.HostRunAccount{Name: &account},
			Reach: &domain.HostReach{Address: "studio.local", HostKey: "ssh-ed25519 AAAA"},
			Conditions: []domain.HostObservedCondition{
				{Condition: domain.ExecutionHostUnreachable, Since: time.Now().UTC()},
			},
		})
	}); err != nil {
		t.Fatal(err)
	}
	check := func(id domain.ExecutionHostID, want bool) {
		t.Helper()
		if got, err := hostLost(st)(ctx, id); err != nil || got != want {
			t.Errorf("hostLost(%s) = %t, %v; want %t", id, got, err, want)
		}
	}
	check(host, false)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(ctx, host, domain.ExecutionHostLost, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(host, true)
	check("hfedcba9876543210", false)
	check(domain.DaemonHostID, false)
}

// fakeLeftovers answers what is left on a host and records what the daemon
// asked it to cancel.
type fakeLeftovers struct {
	left     cordon.Leftovers
	err      error
	asked    int
	canceled []string
	starting bool
	// during runs while the host makes its report.
	during func()
}

func (f *fakeLeftovers) Leftovers(context.Context) (cordon.Leftovers, error) {
	f.asked++
	if f.during != nil {
		f.during()
	}
	return f.left, f.err
}

func (f *fakeLeftovers) RequestCancellation(_ context.Context, runID string) error {
	f.canceled = append(f.canceled, runID)
	return cordon.ErrNoRun
}

func (f *fakeLeftovers) Starting() bool { return f.starting }

// A lost host stays lost on every report but a valid, empty one, and while
// the daemon holds an attempt on it. Each report's live runs are canceled,
// and an observation that changes nothing opens no Write.
func TestLostClearsOnlyOnAnEmptyReport(t *testing.T) {
	t.Parallel()
	const device = "00000000-0000-0000-0000-00000000000A"
	st := troubleStore(t)
	var helloErr error
	hello := testHello(true)
	left := &fakeLeftovers{}
	o := newHostObserver(namedTestHost, func(context.Context) (cordonhost.Hello, error) { return hello, helloErr },
		left, st, slog.New(slog.DiscardHandler), nil, nil)
	changes := 0
	o.changed = func() { changes++ }
	now := activeResourceTestTime.Add(time.Hour)
	o.now = func() time.Time { return now }
	observe := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if _, err := o.observe(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	observe(hostSettleTime)
	if left.asked != 0 {
		t.Fatal("a host that isn't lost was asked what is left on it")
	}
	// Admission refuses a host in any condition, so the attempt comes first.
	held := holdLaunch(t, st.Store, "held")
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostUnreachable, true)
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostLost, true)
	changes = 0
	none := cordon.Leftovers{Complete: true}
	for _, step := range []struct {
		name     string
		helloErr error
		left     cordon.Leftovers
		err      error
		during   func()
		before   func()
		starting bool
		early    bool
		asked    bool
		canceled []string
		want     []domain.ExecutionHostCondition
		writes   int32
	}{
		{
			name: "still unreachable", helloErr: errors.New("connection refused"),
			want: []domain.ExecutionHostCondition{domain.ExecutionHostLost, domain.ExecutionHostUnreachable},
		},
		{
			name: "returned, with a live run", left: cordon.Leftovers{Complete: true, Runs: []string{"run-1", "run-2"}}, asked: true,
			canceled: []string{"run-1", "run-2"}, writes: 1,
		},
		{name: "asked again", left: cordon.Leftovers{Complete: true, Runs: []string{"run-1"}}, asked: true, canceled: []string{"run-1"}},
		{name: "a marked device", left: cordon.Leftovers{Complete: true, Marked: []string{device}}, asked: true},
		{name: "a running device", left: cordon.Leftovers{Complete: true, Running: []string{device}}, asked: true},
		{name: "unreadable", err: errors.New("simctl failed"), asked: true},
		{name: "an older launcher or an invalid report", err: cordonhost.ErrProtocol, asked: true},
		{name: "the connection lost", err: cordon.ErrDetached, asked: true},
		{name: "an incomplete report that names nothing", left: cordon.Leftovers{}, asked: true},
		{
			name: "an incomplete report beside a live run", left: cordon.Leftovers{Runs: []string{"run-1"}}, asked: true,
			canceled: []string{"run-1"},
		},
		{name: "nothing left, but an attempt held", left: none, asked: true},
		{name: "again, with the attempt still held", left: none, asked: true},
		{
			name: "an abandoned launch still on its way", left: none, asked: true, starting: true,
			before: func() { cancelLaunch(t, st.Store, held) },
		},
		{name: "a first empty report", left: none, asked: true},
		{
			name: "unreachable again", helloErr: errors.New("connection refused"), writes: 1,
			want: []domain.ExecutionHostCondition{domain.ExecutionHostLost, domain.ExecutionHostUnreachable},
		},
		{name: "a first empty report after its return", left: none, asked: true, writes: 1},
		{
			name: "on another build", helloErr: cordonhost.ErrBuildMismatch, writes: 1,
			want: []domain.ExecutionHostCondition{domain.ExecutionHostLost, domain.ExecutionHostOtherBuild},
		},
		{name: "a first empty report once the builds match", left: none, asked: true, writes: 1},
		{name: "a device stopped it", left: cordon.Leftovers{Complete: true, Running: []string{device}}, asked: true},
		{name: "a first empty report after the device", left: none, asked: true},
		{
			name: "declared again while the host reported", left: none, asked: true,
			during: func() {
				setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostLost, false)
				if _, err := applyHostConditions(t.Context(), st.Store, namedTestHost, now,
					[]hostConditionWant{{domain.ExecutionHostLost, true}}); err != nil {
					t.Fatal(err)
				}
			},
			writes: 1,
		},
		{name: "a first empty report after the second declaration", left: none, asked: true},
		{name: "an empty report before the settle time is over", left: none, asked: true, early: true},
		{
			name: "nothing left", left: none, asked: true,
			want: []domain.ExecutionHostCondition{}, writes: 1,
		},
		{name: "no longer lost", want: []domain.ExecutionHostCondition{}},
	} {
		if step.before != nil {
			step.before()
		}
		if step.want == nil {
			step.want = []domain.ExecutionHostCondition{domain.ExecutionHostLost}
		}
		helloErr, left.left, left.err, left.during = step.helloErr, step.left, step.err, step.during
		left.starting = step.starting
		left.asked, left.canceled = 0, nil
		writes := st.writes.Load()
		// The settle time passes before each report, unless the step says less.
		after := hostSettleTime
		if step.early {
			after -= hostObserveInterval
		}
		observe(after)
		if got := hostConditions(t, st.Store); !slices.Equal(got, step.want) {
			t.Errorf("%s: the host carries %v, want %v", step.name, got, step.want)
		}
		if got := st.writes.Load() - writes; got != step.writes {
			t.Errorf("%s: %d writes, want %d", step.name, got, step.writes)
		}
		if (left.asked == 1) != step.asked || !slices.Equal(left.canceled, step.canceled) {
			t.Errorf("%s: asked %d times and canceled %v, want %t and %v",
				step.name, left.asked, left.canceled, step.asked, step.canceled)
		}
	}
	if changes != 6 {
		t.Errorf("the conditions changed %d times, want 6: reached, not, reached, another build, reached, and no longer lost", changes)
	}
}
