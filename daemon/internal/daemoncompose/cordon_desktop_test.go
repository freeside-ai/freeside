package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// desktopProofs is host B's two desktop classes, not yet proved, on a desktop
// whose runs the test scripts.
type desktopProofs struct {
	*cordonProofs
	desktop *hostDesktop
	suites  map[domain.RunnerBackendClass]*scriptedSuite
	// launches are the admitted runs, and started and err what the host says
	// of each.
	launches []string
	started  bool
	err      error
	// lost is whether the host was declared lost, and lostErr a failed read
	// of that.
	lost    bool
	lostErr error
}

var desktopClasses = []domain.RunnerBackendClass{
	domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
}

func newDesktopProofs() *desktopProofs {
	p := &desktopProofs{cordonProofs: newCordonProofs(nil, nil), suites: map[domain.RunnerBackendClass]*scriptedSuite{}}
	p.desktop = p.Desktop(proofsHostB)
	p.desktop.launches = func(context.Context) ([]string, error) { return p.launches, nil }
	p.desktop.started = func(context.Context, string) (bool, error) { return p.started, p.err }
	p.desktop.lost = func(context.Context) (bool, error) { return p.lost, p.lostErr }
	for _, class := range desktopClasses {
		p.suites[class] = &scriptedSuite{probes: make([]error, 8)}
	}
	return p
}

// join joins both classes as launcher answers.
func (p *desktopProofs) join(t *testing.T, launcher string) {
	t.Helper()
	for _, class := range desktopClasses {
		if err := p.Join(t.Context(), proofsHostB, class, p.suites[class],
			func() domain.Digest { return proofsDigest }, launcher); err != nil {
			t.Fatalf("join %s: %v", class, err)
		}
	}
}

func (p *desktopProofs) wantFulls(t *testing.T, what string, want int) {
	t.Helper()
	for class, suite := range p.suites {
		if suite.fulls != want {
			t.Fatalf("%s: %d full passes of %s, want %d", what, suite.fulls, class, want)
		}
	}
}

// TestDesktopPassesSkipWhileARunMayBeRunning: the joining and scheduled
// passes of both desktop classes skip while a desktop-control run has started
// on the host, or may have because the host doesn't say, a launch is in
// flight, or the host was declared lost, which ended its runs' attempts
// without asking it. A skip leaves what the classes were proved under as it was, so the
// job of a class already proved is still probed. An admitted run that never
// started skips nothing: after its launcher restarts it waits for a pass.
func TestDesktopPassesSkipWhileARunMayBeRunning(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]func(*desktopProofs) (ended func()){
		"a started run": func(p *desktopProofs) func() {
			p.launches, p.started = []string{"run-desktop"}, true
			return func() { p.launches, p.started = nil, false }
		},
		"a host that doesn't say": func(p *desktopProofs) func() {
			p.launches, p.err = []string{"run-desktop"}, errors.New("the forward is down")
			return func() { p.launches, p.err = nil, nil }
		},
		"a lost host that holds no attempt": func(p *desktopProofs) func() {
			p.lost = true
			return func() { p.lost = false }
		},
		"a launch in flight": func(p *desktopProofs) func() {
			ended, err := p.desktop.launch(context.Background())
			if err != nil {
				panic(err)
			}
			return ended
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newDesktopProofs()
			p.join(t, "launcher")
			p.wantFulls(t, "the first join", 1)
			ended := use(p)
			p.join(t, "restarted")
			if err := p.RunScheduled(t.Context()); err != nil {
				t.Fatal(err)
			}
			p.wantFulls(t, "in use", 1)
			for _, class := range desktopClasses {
				if err := p.PreJob(t.Context(), proofsHostB, class); err != nil {
					t.Fatalf("a job of %s, proved before the skip: %v", class, err)
				}
			}
			ended()
			p.join(t, "restarted")
			p.wantFulls(t, "the join after it", 2)
			if err := p.RunScheduled(t.Context()); err != nil {
				t.Fatal(err)
			}
			p.wantFulls(t, "the doctor after it", 3)
		})
	}
	t.Run("a declaration between the two reads", func(t *testing.T) {
		t.Parallel()
		p := newDesktopProofs()
		p.desktop.launches = func(context.Context) ([]string, error) {
			p.lost = true
			return nil, nil
		}
		p.join(t, "launcher")
		p.wantFulls(t, "declared lost as its run's attempt ended", 0)
	})
	t.Run("a host that can't be read as not lost", func(t *testing.T) {
		t.Parallel()
		p := newDesktopProofs()
		p.lostErr = errors.New("database is locked")
		for _, class := range desktopClasses {
			if err := p.Join(t.Context(), proofsHostB, class, p.suites[class],
				func() domain.Digest { return proofsDigest }, "launcher"); !errors.Is(err, p.lostErr) {
				t.Errorf("join %s = %v, want %v", class, err, p.lostErr)
			}
		}
		p.wantFulls(t, "unread", 0)
	})
	t.Run("an admitted run that never started", func(t *testing.T) {
		t.Parallel()
		p := newDesktopProofs()
		p.launches = []string{"run-desktop"}
		p.join(t, "launcher")
		p.join(t, "restarted")
		p.wantFulls(t, "a restarted launcher's join", 2)
	})
}

// TestDesktopRegainedProvesBothClassesOnce: a host that regains desktop
// control has both desktop classes proved at the next joins, and only then.
func TestDesktopRegainedProvesBothClassesOnce(t *testing.T) {
	t.Parallel()
	p := newDesktopProofs()
	simulator := &scriptedSuite{}
	joinSimulator := func() {
		t.Helper()
		if err := p.Join(t.Context(), proofsHostB, domain.BackendUncordonedSimulatorHostProcess, simulator,
			func() domain.Digest { return proofsDigest }, "launcher"); err != nil {
			t.Fatal(err)
		}
	}
	p.join(t, "launcher")
	joinSimulator()
	p.ForgetDesktop(proofsHostB)
	for _, class := range desktopClasses {
		if err := p.PreJob(t.Context(), proofsHostB, class); err == nil {
			t.Fatalf("a job of %s ran before the class was proved again", class)
		}
	}
	for range 2 {
		p.join(t, "launcher")
		joinSimulator()
	}
	p.wantFulls(t, "the joins after it", 2)
	if simulator.fulls != 1 {
		t.Fatalf("%d Simulator passes, want 1: the Simulator class needs no desktop", simulator.fulls)
	}
}

// TestDesktopWithheldForAMomentIsProvedAgain: a host that can't grant desktop
// control for less than the time between two hellos never reports that it
// regained it. Whatever check failed meanwhile, the next join proves the
// class again, and a check that failed for another reason waits for the
// doctor.
func TestDesktopWithheldForAMomentIsProvedAgain(t *testing.T) {
	t.Parallel()
	class := domain.BackendUncordonedDesktopHostProcess
	withheld := (cordon.HostFacts{ScreenRecording: true, Accessibility: true}).Refusal(class)
	for name, check := range map[string]func(*desktopProofs, error) error{
		"a job's probe": func(p *desktopProofs, failure error) error {
			p.suites[class].probes[0] = failure
			return p.PreJob(t.Context(), proofsHostB, class)
		},
		"a launch's own probe": func(p *desktopProofs, failure error) error {
			return errors.Join(failure, p.Settle(t.Context(), proofsHostB, class, failure))
		},
		"the doctor's pass": func(p *desktopProofs, failure error) error {
			p.suites[class].full = failure
			defer func() { p.suites[class].full = nil }()
			p.suites[class].fulls--
			return errors.Join(failure, p.full(t.Context(), hostClass{proofsHostB, class}, p.proofs[hostClass{proofsHostB, class}]))
		},
	} {
		for failure, want := range map[error]int{
			withheld: 2,
			&cordon.ConformanceFailure{Check: "connect"}: 1,
		} {
			p := newDesktopProofs()
			p.join(t, "launcher")
			if err := check(p, failure); err == nil {
				t.Fatalf("%s: passed", name)
			}
			p.join(t, "launcher")
			p.join(t, "launcher")
			if got := p.suites[class].fulls; got != want {
				t.Errorf("%s failing on %q: %d full passes, want %d", name, failure, got, want)
			}
		}
	}
}

// heldSuite's full pass waits on release.
type heldSuite struct {
	began, release chan struct{}
}

func (s heldSuite) Full(context.Context) error {
	s.began <- struct{}{}
	<-s.release
	return nil
}

func (heldSuite) ProbeBeforeJob(context.Context) error { return nil }

// TestDesktopPassKeepsTheHostsDesktopToItself: while one desktop class's pass
// runs, the other class's pass waits, a job of either class is refused
// whether or not its launch requires proof, and a launch already past its
// PreJob starts nothing until the pass ends.
func TestDesktopPassKeepsTheHostsDesktopToItself(t *testing.T) {
	t.Parallel()
	for i, passing := range desktopClasses {
		other := desktopClasses[1-i]
		t.Run(string(passing), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newDesktopProofs()
				p.join(t, "launcher")
				held := heldSuite{began: make(chan struct{}), release: make(chan struct{})}
				p.proofs[hostClass{proofsHostB, passing}].suite = held
				pass := make(chan error, 2)
				digest := func() domain.Digest { return proofsDigest }
				go func() { pass <- p.Join(t.Context(), proofsHostB, passing, held, digest, "restarted") }()
				<-held.began

				go func() { pass <- p.Join(t.Context(), proofsHostB, other, p.suites[other], digest, "restarted") }()
				for _, unattended := range []bool{true, false} {
					for _, class := range desktopClasses {
						gate := desktopGate(t, p, class, unattended)
						if err := gate.PreJob(t.Context(), testCordonInvocation); err == nil {
							t.Fatalf("a job of %s passed PreJob (unattended %t) during a pass of %s", class, unattended, passing)
						}
					}
				}
				backend := newFakeCordonLauncher()
				gate := desktopGate(t, p, passing, true)
				gate.backend = backend
				launched := make(chan error, 1)
				go func() {
					_, err := gate.Launch(t.Context(), testGateLaunch())
					launched <- err
				}()
				synctest.Wait()
				if len(backend.launched()) != 0 || p.suites[other].fulls != 1 {
					t.Fatalf("during a pass of %s: %d launches and %d passes of %s began",
						passing, len(backend.launched()), p.suites[other].fulls-1, other)
				}
				close(held.release)
				if err := errors.Join(<-pass, <-pass, <-launched); err != nil {
					t.Fatal(err)
				}
				if len(backend.launched()) != 1 {
					t.Fatalf("%d launches after the pass, want 1", len(backend.launched()))
				}
				for _, class := range desktopClasses {
					gate := desktopGate(t, p, class, false)
					if err := gate.PreJob(t.Context(), testCordonInvocation); err != nil {
						t.Fatalf("a job of %s after the pass: %v", class, err)
					}
				}
			})
		})
	}
}

// TestDesktopLaunchWaitingOnAPassEndsWithItsContext: shutdown leaves a launch
// that still waits for recovery, and a cancellation ends it, with nothing
// started either way.
func TestDesktopLaunchWaitingOnAPassEndsWithItsContext(t *testing.T) {
	t.Parallel()
	for _, shutdown := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			p := newDesktopProofs()
			if err := p.desktop.take(t.Context()); err != nil {
				t.Fatal(err)
			}
			backend := newFakeCordonLauncher()
			gate := desktopGate(t, p, domain.BackendUncordonedDesktopHostProcess, true)
			gate.backend = backend
			ctx, cancel := context.WithCancel(t.Context())
			launched := make(chan error, 1)
			go func() {
				_, err := gate.Launch(ctx, testGateLaunch())
				launched <- err
			}()
			synctest.Wait()
			if shutdown {
				gate.Detach()
			}
			cancel()
			if err := <-launched; errors.Is(err, stage.ErrCordonDetached) != shutdown || !errors.Is(err, context.Canceled) {
				t.Fatalf("Launch at shutdown %t = %v", shutdown, err)
			}
			if len(backend.launched()) != 0 || p.desktop.launching.Load() != 0 {
				t.Fatal("a launch that never got the desktop started")
			}
		})
	}
}

// desktopStarts are the gate calls that start a desktop run, each on a gate
// whose own probe passes.
var desktopStarts = map[string]func(context.Context, *cordonGate) error{
	"launch": func(ctx context.Context, g *cordonGate) error {
		_, err := g.Launch(ctx, testGateLaunch())
		return err
	},
	"check": func(ctx context.Context, g *cordonGate) error {
		g.probe = func(context.Context, domain.RunnerBackendClass) error { return nil }
		check := testCheck("workspace", domain.ModeUnattended)
		check.Class = domain.BackendUncordonedDesktopHostProcess
		_, err := g.Check(ctx, check)
		return err
	},
}

// startedRuns counts the launches and checks the backend was sent.
func startedRuns(backend *fakeCordonLauncher) int {
	return len(backend.launched()) + len(backend.checked())
}

// TestDeclarationEndsTheWaitForTheDesktop: a pass hung on a host that stopped
// answering doesn't hold a launch past the host's declaration, and the launch
// that gave up starts nothing once the pass ends, even when lost has cleared
// by then.
func TestDeclarationEndsTheWaitForTheDesktop(t *testing.T) {
	t.Parallel()
	for _, cleared := range []bool{false, true} {
		for name, start := range desktopStarts {
			t.Run(fmt.Sprintf("%s, cleared %t", name, cleared), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					p := newDesktopProofs()
					if err := p.desktop.take(t.Context()); err != nil {
						t.Fatal(err)
					}
					backend := newFakeCordonLauncher()
					gate := desktopGate(t, p, domain.BackendUncordonedDesktopHostProcess, true)
					gate.backend = backend
					declared := time.Now().Add(time.Hour)
					returned := declared.Add(time.Hour)
					gate.lost = func(context.Context) (bool, error) {
						now := time.Now()
						return !now.Before(declared) && (!cleared || now.Before(returned)), nil
					}
					err := start(t.Context(), gate)
					if !errors.Is(err, errHostLostMidWait) {
						t.Errorf("start = %v, want %v", err, errHostLostMidWait)
					}
					if waited := time.Until(declared); waited > 0 || waited < -hostLostInterval {
						t.Errorf("the launch ended %s after the declaration", -waited)
					}
					time.Sleep(2 * time.Hour)
					p.desktop.release()
					synctest.Wait()
					if startedRuns(backend) != 0 || p.desktop.launching.Load() != 0 {
						t.Error("a launch given up on started, or still holds the desktop")
					}
				})
			})
		}
	}
}

// TestEndedContextNeverGetsTheDesktop: a launch given up on doesn't begin
// when the desktop frees at that same moment.
func TestEndedContextNeverGetsTheDesktop(t *testing.T) {
	t.Parallel()
	p := newDesktopProofs()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		if _, err := p.desktop.launch(ctx); !errors.Is(err, context.Canceled) || p.desktop.launching.Load() != 0 {
			t.Fatalf("launch = %v, want %v and nothing begun", err, context.Canceled)
		}
	}
}

// TestDesktopGainedOnALostHostStartsNothing: a launch that gets the desktop
// before its next look at the host is refused unsent.
func TestDesktopGainedOnALostHostStartsNothing(t *testing.T) {
	t.Parallel()
	for name, start := range desktopStarts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newDesktopProofs()
				if err := p.desktop.take(t.Context()); err != nil {
					t.Fatal(err)
				}
				backend := newFakeCordonLauncher()
				gate := desktopGate(t, p, domain.BackendUncordonedDesktopHostProcess, true)
				gate.backend = backend
				var lost atomic.Bool
				gate.lost = func(context.Context) (bool, error) { return lost.Load(), nil }
				launched := make(chan error, 1)
				go func() {
					err := start(t.Context(), gate)
					launched <- err
				}()
				synctest.Wait()
				lost.Store(true)
				p.desktop.release()
				if err := <-launched; !errors.Is(err, stage.ErrCordonHostLost) {
					t.Errorf("start = %v, want %v", err, stage.ErrCordonHostLost)
				}
				if startedRuns(backend) != 0 || p.desktop.launching.Load() != 0 {
					t.Error("the launch started, or still holds the desktop")
				}
			})
		})
	}
}

// TestAbandonedLaunchKeepsTheDesktop: a launch given up on when its host is
// declared lost, and settling its failure, keep passes off the desktop until
// both have returned.
func TestAbandonedLaunchKeepsTheDesktop(t *testing.T) {
	t.Parallel()
	for name, start := range desktopStarts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newDesktopProofs()
				gate := desktopGate(t, p, domain.BackendUncordonedDesktopHostProcess, true)
				launcher := stubbornLauncher{newFakeCordonLauncher(), make(chan struct{})}
				gate.backend = launcher
				declared := time.Now().Add(time.Minute)
				gate.lost = func(context.Context) (bool, error) { return !time.Now().Before(declared), nil }
				settling, settled := make(chan struct{}), make(chan struct{})
				gate.settle = func(context.Context, domain.RunnerBackendClass, error) error {
					close(settling)
					<-settled
					return nil
				}
				if err := start(t.Context(), gate); !errors.Is(err, errHostLostMidWait) {
					t.Fatalf("start = %v, want %v", err, errHostLostMidWait)
				}
				inUse := func(want bool, when string) {
					t.Helper()
					synctest.Wait()
					if used, err := p.desktop.inUse(t.Context()); err != nil || used != want {
						t.Errorf("%s: the desktop in use = %t, %v; want %t", when, used, err, want)
					}
				}
				inUse(true, "before the launch returned")
				close(launcher.release)
				<-settling
				inUse(true, "before its failure was settled")
				close(settled)
				inUse(false, "after both")
			})
		})
	}
}

// stubbornLauncher's launch or check returns only on release, as one does that
// is stuck on a connection its context doesn't end.
type stubbornLauncher struct {
	*fakeCordonLauncher
	release chan struct{}
}

func (s stubbornLauncher) Launch(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
	<-s.release
	return cordon.LaunchResult{}, errors.New("connection reset")
}

func (s stubbornLauncher) Check(context.Context, cordon.CheckRequest) (cordon.CheckResult, error) {
	<-s.release
	return cordon.CheckResult{}, errors.New("connection reset")
}

// TestPreJobRefusesWhatTheLauncherWouldRefuse: without a proof to fail, an
// attempt waits at PreJob on the approvals the host last reported, rather
// than failing at its launch. A host that has reported none takes no job that
// needs desktop control.
func TestPreJobRefusesWhatTheLauncherWouldRefuse(t *testing.T) {
	t.Parallel()
	approved := &cordon.HostFacts{ScreenRecording: true, Accessibility: true, Console: true}
	for _, tc := range []struct {
		name            string
		facts           *cordon.HostFacts
		simulator, desk bool
	}{
		{"approved", approved, false, true},
		{"not approved", &cordon.HostFacts{Console: true}, true, false},
		{"approved without the console", &cordon.HostFacts{ScreenRecording: true, Accessibility: true}, false, false},
		{"no hello", nil, true, false},
		{"approved, covered", &cordon.HostFacts{ScreenRecording: true, Accessibility: true, Covered: true}, false, false},
	} {
		for class, want := range map[domain.RunnerBackendClass]bool{
			domain.BackendCordonedHostProcess:                   tc.simulator || tc.facts != nil && tc.facts.Covered,
			domain.BackendUncordonedSimulatorHostProcess:        tc.simulator,
			domain.BackendUncordonedDesktopHostProcess:          tc.desk,
			domain.BackendUncordonedSimulatorDesktopHostProcess: tc.desk,
		} {
			gate := desktopGate(t, newDesktopProofs(), class, false)
			gate.facts = func() *cordon.HostFacts { return tc.facts }
			if err := gate.PreJob(t.Context(), testCordonInvocation); (err == nil) != want {
				t.Errorf("%s: a job of %s = %v, want taken %t", tc.name, class, err, want)
			}
		}
	}
}

// TestAnAttendedJobWaitsForAPassOfItsDesktop: while a pass uses the host's
// desktop, a job whose class's own pass would use it is refused where it
// waits, without proof as well. The cordoned class is one on an approved host.
func TestAnAttendedJobWaitsForAPassOfItsDesktop(t *testing.T) {
	t.Parallel()
	covered := approvedFacts(true)()
	covered.Covered = true
	for name, tc := range map[string]struct {
		facts *cordon.HostFacts
		class domain.RunnerBackendClass
		waits bool
	}{
		"cordoned, approved":     {covered, domain.BackendCordonedHostProcess, true},
		"cordoned, unknown":      {nil, domain.BackendCordonedHostProcess, true},
		"cordoned, not approved": {&cordon.HostFacts{Console: true}, domain.BackendCordonedHostProcess, false},
		"desktop":                {covered, domain.BackendUncordonedDesktopHostProcess, true},
	} {
		p := newDesktopProofs()
		gate := desktopGate(t, p, tc.class, false)
		gate.facts = func() *cordon.HostFacts { return tc.facts }
		p.desktop.facts = gate.facts
		if err := p.desktop.take(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := gate.PreJob(t.Context(), testCordonInvocation); (err != nil) != tc.waits {
			t.Errorf("%s: a job during a pass = %v, want it to wait %t", name, err, tc.waits)
		}
		p.desktop.release()
		if err := gate.PreJob(t.Context(), testCordonInvocation); err != nil {
			t.Errorf("%s: a job after the pass = %v", name, err)
		}
	}
}

// desktopGate is host B's gate over p, whose admission names class.
func desktopGate(t *testing.T, p *desktopProofs, class domain.RunnerBackendClass, unattended bool) *cordonGate {
	t.Helper()
	gate, _ := newTestCordonGate(t, newFakeCordonLauncher(), unattended)
	gate.host, gate.desktop = proofsHostB, p.desktop
	gate.probe = func(ctx context.Context, class domain.RunnerBackendClass) error {
		return p.PreJob(ctx, proofsHostB, class)
	}
	gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) {
		admission := testCordonAdmission()
		admission.Backend = string(class)
		return admission, nil
	}
	return gate
}

// TestDesktopChecksRunsAreTheHostsLaunches: a pass asks the host about every
// run an open desktop check can have started there, and about none once the
// check has ended. A check on another host isn't this one's.
func TestDesktopChecksRunsAreTheHostsLaunches(t *testing.T) {
	t.Parallel()
	st := namedHostStore(t)
	seedCaptureRun(t, st, "run-desktop")
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(t.Context(), namedTestHost, domain.ExecutionHostUnreachable)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	class, invocation := domain.BackendUncordonedDesktopHostProcess, domain.InvocationID("verify-desktop")
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AdmitCordonedCheck(t.Context(), domain.CordonedCheckAdmission{
			InvocationID: invocation, RunID: "run-desktop", IsolationClass: class, ExecutionHostID: namedTestHost,
			BackendConfigurationDigest: proofsDigest, OperatingMode: domain.ModeAttendedDev, Commands: 2,
			AdmittedAt: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC),
		}, domain.UncordonedCapabilities(class))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := func(host domain.ExecutionHostID, runs []string) {
		t.Helper()
		if got, err := newHostDesktop(st, host).launches(t.Context()); err != nil || !slices.Equal(got, runs) {
			t.Fatalf("launches on %s = %v, %v; want %v", host, got, err, runs)
		}
	}
	want(namedTestHost, engine.CordonedCheckRunIDs(invocation, 2))
	want("other", nil)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.EndCordonedCheck(t.Context(), invocation, time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatal(err)
	}
	want(namedTestHost, nil)
}

// approvedFacts are a host's whose launcher holds both approvals.
func approvedFacts(console bool) func() *cordon.HostFacts {
	return func() *cordon.HostFacts {
		return &cordon.HostFacts{ScreenRecording: true, Accessibility: true, Console: console}
	}
}

// TestACordonedPassTakesItsHostsDesktop: the cordoned class's pass skips while
// a desktop-control run may be running, and holds the desktop while it runs.
// What the host last said it holds makes no difference, since it may hold more
// by now.
func TestACordonedPassTakesItsHostsDesktop(t *testing.T) {
	t.Parallel()
	for name, facts := range map[string]func() *cordon.HostFacts{
		"approved":     approvedFacts(true),
		"unknown":      func() *cordon.HostFacts { return nil },
		"not approved": func() *cordon.HostFacts { return &cordon.HostFacts{Console: true} },
	} {
		_, p, suites := twoHostProofs(t)
		suite, desktop := suites[proofsHostB], p.Desktop(proofsHostB)
		desktop.facts = facts
		free := true
		suite.onFull = func() { free = desktop.free() }
		desktop.launches = func(context.Context) ([]string, error) { return []string{"run-desktop"}, nil }
		desktop.started = func(context.Context, string) (bool, error) { return true, nil }
		join := func() error {
			return p.Join(t.Context(), proofsHostB, suite.class, suite, func() domain.Digest { return suite.digest }, "restarted")
		}
		if err := join(); err != nil || suite.fulls.Load() != 1 {
			t.Errorf("%s: a join beside a run = %v, %d passes, want 1", name, err, suite.fulls.Load())
		}
		desktop.launches = func(context.Context) ([]string, error) { return nil, nil }
		if err := join(); err != nil {
			t.Fatal(err)
		}
		if free {
			t.Errorf("%s: the pass left the desktop free", name)
		}
	}
}

// TestTheDaemonsHostHasNoDesktopPass: what its program holds changes nothing
// about an attended job there, since no pass of its uses the desktop.
func TestTheDaemonsHostHasNoDesktopPass(t *testing.T) {
	t.Parallel()
	if newHostDesktop(nil, domain.DaemonHostID).usedByPass(domain.BackendCordonedHostProcess) {
		t.Error("the daemon's host has a cordoned pass that uses the desktop")
	}
}

// TestACordonedProofTheConsoleWithheldIsMadeAgain: a pass that failed because
// the host didn't hold the console leaves the host's proof not current. The
// class is proved again at the next join while the host was last heard to
// hold the console, and otherwise once it is heard to hold it again, not at
// every hello. Another failure, and a pass that stands, are left alone.
func TestACordonedProofTheConsoleWithheldIsMadeAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		check   string
		console bool
		again   bool
		forgot  bool
	}{
		"no console, as last heard":   {check: cordon.CheckDesktop, forgot: true},
		"no console, for a moment":    {check: cordon.CheckDesktop, console: true, again: true},
		"a route got through":         {check: "reach the desktop", console: true, forgot: true},
		"the approvals changed":       {check: cordon.CheckApprovals, console: true, forgot: true},
		"a pass that stands, no need": {},
	} {
		st, p, suites := twoHostProofs(t)
		suite := suites[proofsHostB]
		p.Desktop(proofsHostB).facts = approvedFacts(tc.console)
		// A pass that is to run again at the next join doesn't complete.
		join := func(completes bool) {
			t.Helper()
			err := p.Join(t.Context(), proofsHostB, suite.class, suite, func() domain.Digest { return suite.digest }, "launcher")
			if completes && err != nil || !completes && !errors.Is(err, cordonhost.ErrNoAnswer) {
				t.Fatalf("%s: join = %v, want it to complete %t", name, err, completes)
			}
		}
		suite.fullFails, suite.check = tc.check != "", tc.check
		join(!tc.again)
		suite.fullFails = false
		if current := latestCordoned(t, st, proofsHostB).Outcome == domain.ConformancePassed; current == (tc.check != "") {
			t.Errorf("%s: the proof reads as current %t", name, current)
		}
		join(true)
		want := int32(2)
		if tc.again {
			want++
		}
		if got := suite.fulls.Load(); got != want {
			t.Errorf("%s: %d passes after the next join, want %d", name, got, want)
		}
		p.ForgetDesktop(proofsHostB)
		join(true)
		if tc.forgot {
			want++
		}
		if got := suite.fulls.Load(); got != want {
			t.Errorf("%s: %d passes after the console came back, want %d", name, got, want)
		}
	}
}
