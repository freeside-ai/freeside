package daemoncompose

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
)

// desktopProofs is host B's two desktop classes, not yet proved, on a desktop
// whose runs the test scripts.
type desktopProofs struct {
	*cordonProofs
	desktop *hostDesktop
	suites  map[domain.RunnerBackendClass]*scriptedSuite
	// launches are the admitted runs, and started and err what the host says
	// of each.
	launches []domain.InvocationID
	started  bool
	err      error
}

var desktopClasses = []domain.RunnerBackendClass{
	domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
}

func newDesktopProofs() *desktopProofs {
	p := &desktopProofs{cordonProofs: newCordonProofs(nil, nil), suites: map[domain.RunnerBackendClass]*scriptedSuite{}}
	p.desktop = p.Desktop(proofsHostB)
	p.desktop.launches = func(context.Context) ([]domain.InvocationID, error) { return p.launches, nil }
	p.desktop.started = func(context.Context, string) (bool, error) { return p.started, p.err }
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
// on the host, or may have because the host doesn't say or a launch is in
// flight. A skip leaves what the classes were proved under as it was, so the
// job of a class already proved is still probed. An admitted run that never
// started skips nothing: after its launcher restarts it waits for a pass.
func TestDesktopPassesSkipWhileARunMayBeRunning(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]func(*desktopProofs) (ended func()){
		"a started run": func(p *desktopProofs) func() {
			p.launches, p.started = []domain.InvocationID{"inv-desktop"}, true
			return func() { p.launches, p.started = nil, false }
		},
		"a host that doesn't say": func(p *desktopProofs) func() {
			p.launches, p.err = []domain.InvocationID{"inv-desktop"}, errors.New("the forward is down")
			return func() { p.launches, p.err = nil, nil }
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
	t.Run("an admitted run that never started", func(t *testing.T) {
		t.Parallel()
		p := newDesktopProofs()
		p.launches = []domain.InvocationID{"inv-desktop"}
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
	} {
		for class, want := range map[domain.RunnerBackendClass]bool{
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
