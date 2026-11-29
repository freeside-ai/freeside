package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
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
			for _, name := range []string{"launch", "recover"} {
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
