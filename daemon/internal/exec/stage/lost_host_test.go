package stage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

const testLostHost domain.ExecutionHostID = "h0123456789abcdef"

// lostHostFixture is a driver with a gate for a named host, which the test
// declares lost with lost.
type lostHostFixture struct {
	*Driver
	gate    *fakeCordon
	exports *stubExports
	spec    exec.StartSpec
	lost    atomic.Bool
}

func newLostHostFixture(t *testing.T) *lostHostFixture {
	t.Helper()
	f := &lostHostFixture{gate: &fakeCordon{}, exports: newStubExports()}
	driver, base := newCordonDriver(t, &fakeCordon{}, &stubGate{}, f.exports)
	f.Driver = driver
	f.gate.runsRoot = driver.cordonRunsRoot
	driver.cordons[testLostHost] = f.gate
	f.spec = cordonSpec(base)
	f.spec.ExecutionHostID = testLostHost
	driver.hostLost = func(_ context.Context, id domain.ExecutionHostID) (bool, error) {
		if id != testLostHost {
			t.Errorf("asked whether host %q is lost", id)
		}
		return f.lost.Load(), nil
	}
	return f
}

// restart makes a driver that has only what the last one made durable. Its
// host has no gate and no proof its starts can pass, as before a lost host
// says hello.
func (f *lostHostFixture) restart(t *testing.T) {
	t.Helper()
	if err := f.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	next, err := New(Config{
		ErrorPrefix: "test driver", DisplayName: "Test",
		Provider: f.provider, CredentialMount: testCredentialMountPolicy, Lifetime: context.Background(),
		Dir: f.dir, SeedRoot: f.seedRoot, ExportRoot: f.exportRoot,
		Gate: f.Driver.gate, Seeder: f.seeder, Exports: f.exports, ImportStarts: f.exports, Outcomes: f.exports,
		CordonRunsRoot: f.cordonRunsRoot, HostLost: f.hostLost,
		Authority: stubAuthority{startErr: domain.ErrAdmissionConfigurationMismatch},
		Artifacts: newStubArtifacts(), Now: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.Driver = next
}

// wantEnd requires the attempt's durable end, read without current policy,
// and an outcome that agrees with it.
func (f *lostHostFixture) wantEnd(t *testing.T, want exec.Status) {
	t.Helper()
	ctx := context.Background()
	if got, err := f.Inspect(ctx, testInvoke); err != nil || got.Status != want {
		t.Fatalf("Inspect = %+v, %v; want %s", got, err, want)
	}
	result, err := f.Collect(ctx, testInvoke)
	if want == exec.StatusGone {
		if !errors.Is(err, exec.ErrNoResult) {
			t.Errorf("Collect = %+v, %v; want ErrNoResult", result, err)
		}
	} else if err != nil || result.Status != want {
		t.Errorf("Collect = %+v, %v; want %s", result, err, want)
	}
	if want == exec.StatusFailed && !strings.Contains(result.Summary, "refused before the writer started") {
		t.Errorf("summary = %q, want the refusal", result.Summary)
	}
	if got := f.exports.outcomes[testInvoke].Status; string(got) != string(want) &&
		(want != exec.StatusGone || got != domain.ExecutionOutcomeLost) {
		t.Errorf("recorded outcome = %q, want %s", got, want)
	}
}

// TestLostHostEndsItsAttempts ends each attempt through every pass that may
// reach it first, with a restart before it and no word from the host.
func TestLostHostEndsItsAttempts(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name       string
		phase      phase
		handedOver bool
		want       exec.Status
	}{
		{"launched", phaseRunning, true, exec.StatusGone},
		{"launched by an earlier build", phaseRunning, false, exec.StatusGone},
		{"not handed over", phaseSeeding, false, exec.StatusFailed},
		{"handed over and returned to seeding", phaseSeeding, true, exec.StatusGone},
	} {
		for _, pass := range []struct {
			name string
			run  func(t *testing.T, f *lostHostFixture)
		}{
			{"startup", func(t *testing.T, f *lostHostFixture) { reconcileClean(t, context.Background(), f.Driver) }},
			{"inspect", func(t *testing.T, f *lostHostFixture) {
				if _, err := inspectRecovered(t, context.Background(), f.Driver, testInvoke); err != nil {
					t.Fatal(err)
				}
			}},
			{"cancel", func(t *testing.T, f *lostHostFixture) {
				if err := f.CancelAndConfirm(context.Background(), testInvoke); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(state.name+"/"+pass.name, func(t *testing.T) {
				t.Parallel()
				f := newLostHostFixture(t)
				in := orphanWithSpec(t, f.Driver, state.phase, nil, f.spec)
				in.HandedOver = state.handedOver
				if err := f.saveIntent(in); err != nil {
					t.Fatal(err)
				}
				f.lost.Store(true)
				f.restart(t)
				pass.run(t, f)
				f.wantEnd(t, state.want)
				// A second restart reads the same end.
				f.restart(t)
				reconcileClean(t, context.Background(), f.Driver)
				f.wantEnd(t, state.want)
			})
		}
	}
}

// TestLostHostLeavesWhatItReleased shows the loss never ends an attempt
// whose export the daemon already holds, even from a copy of the intent
// read before the release.
func TestLostHostLeavesWhatItReleased(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	in := orphanWithSpec(t, f.Driver, phaseRunning, nil, f.spec)
	released := cordonExport(t, f.cordonRunsRoot, in.RunID, f.spec.Base.BaseSHA)
	exported := in
	exported.Phase = phaseExported
	exported.Export = &releasedExport{
		Dir: released.Dir, Manifest: released.Manifest, ObservedBaseSHA: released.BaseSHA, RecordedAt: fixedNow,
	}
	if err := f.saveIntent(exported); err != nil {
		t.Fatal(err)
	}
	f.lost.Store(true)
	if ends, err := f.lostHostEnds(ctx, exported); ends || err != nil {
		t.Errorf("lostHostEnds(exported) = %t, %v; want it left to import", ends, err)
	}
	if err := f.recoverIntent(ctx, in); !errors.Is(err, ErrRecoveryRetryable) {
		t.Errorf("recover a stale copy = %v, want ErrRecoveryRetryable", err)
	}
	if len(f.exports.outcomes) != 0 {
		t.Errorf("outcomes = %v, want none", f.exports.outcomes)
	}
	if err := f.reconcileIntent(ctx, exported); err != nil {
		t.Fatal(err)
	}
	if result, err := f.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Errorf("Collect = %+v, %v; want the import", result, err)
	}
}

// TestUnreachableHostKeepsItsAttempts shows an undeclared host's silence
// ends nothing, across a restart, and that its answer does.
func TestUnreachableHostKeepsItsAttempts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		back func(f *lostHostFixture) (CordonRecovery, error)
		want exec.Status
	}{
		{"a shown end", func(f *lostHostFixture) (CordonRecovery, error) {
			return CordonRecovery{
				Outcome: CordonRecoveryExported, End: CordonEnd{EndedBy: CordonEndedByExited},
				Export: cordonExport(t, f.cordonRunsRoot, testRunIDFor(testInvoke), f.spec.Base.BaseSHA),
			}, nil
		}, exec.StatusCompleted},
		{"a run it ended", func(*lostHostFixture) (CordonRecovery, error) {
			return CordonRecovery{
				Outcome: CordonRecoveryLost, End: CordonEnd{EndedBy: CordonEndedByLost, ExitCode: -1},
				Reason: "no supervisor recorded its end",
			}, nil
		}, exec.StatusGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLostHostFixture(t)
			orphanWithSpec(t, f.Driver, phaseRunning, nil, f.spec)
			var back atomic.Bool
			f.gate.recoverFn = func(CordonExportRequest) (CordonRecovery, error) {
				if back.Load() {
					return tc.back(f)
				}
				return CordonRecovery{}, errors.New("connection refused")
			}
			for range 2 {
				if err := reconcileHeld(t, ctx, f.Driver); !errors.Is(err, ErrRecoveryRetryable) {
					t.Fatalf("Reconcile held %v, want a retryable hold", err)
				}
				if got, err := inspectRecovered(t, ctx, f.Driver, testInvoke); err != nil || got.Status != exec.StatusRunning {
					t.Fatalf("Inspect = %+v, %v; want running", got, err)
				}
				if len(f.exports.outcomes)+len(f.exports.records) != 0 {
					t.Fatalf("a silent host's attempt ended: %v", f.exports.outcomes)
				}
				f.restart(t)
				f.cordons = map[domain.ExecutionHostID]CordonGate{testLostHost: f.gate}
				f.authority = stubAuthority{}
			}
			back.Store(true)
			if _, err := inspectRecovered(t, ctx, f.Driver, testInvoke); err != nil {
				t.Fatal(err)
			}
			if got, err := f.Inspect(ctx, testInvoke); err != nil || got.Status != tc.want {
				t.Fatalf("Inspect = %+v, %v; want %s", got, err, tc.want)
			}
		})
	}
}

// TestHostLostDuringALaunch covers a declaration while this process drives
// the attempt: a launch the gate gave up waiting on ends lost, one it never
// sent ends refused, and one sent by an earlier try ends lost.
func TestHostLostDuringALaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		launchErr  error
		handedOver bool
		want       exec.Status
	}{
		{"sent", ErrCordonDetached, false, exec.StatusGone},
		{"refused unsent", ErrCordonHostLost, false, exec.StatusFailed},
		{"refused after an earlier try", ErrCordonHostLost, true, exec.StatusGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLostHostFixture(t)
			f.gate.startedFn = func(string) (bool, error) {
				t.Error("asked a lost host whether it started the run")
				return false, nil
			}
			f.gate.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
				f.lost.Store(true)
				return CordonEnd{}, tc.launchErr
			}
			in := orphanWithSpec(t, f.Driver, phaseSeeding, nil, f.spec)
			in.HandedOver = tc.handedOver
			if err := f.saveIntent(in); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := inspectRecovered(t, ctx, f.Driver, testInvoke); err != nil {
					t.Fatal(err)
				}
				awaitPipeline(t, f.Driver)
			}
			f.wantEnd(t, tc.want)
			if launches, _, _, _ := f.gate.snapshot(); len(launches) != 1 {
				t.Errorf("launches = %d, want 1", len(launches))
			}
		})
	}
}

// TestAnEarlierBuildsLaunchStaysHandedOver: recovery returns a running
// intent the host had no directory for to seeding, and one written before
// the handoff was recorded must not forget it there.
func TestAnEarlierBuildsLaunchStaysHandedOver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	f.gate.startedFn = func(string) (bool, error) { return false, nil }
	f.gate.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
		f.lost.Store(true)
		return CordonEnd{}, ErrCordonHostLost
	}
	orphanWithSpec(t, f.Driver, phaseRunning, nil, f.spec)
	for range 2 {
		if _, err := inspectRecovered(t, ctx, f.Driver, testInvoke); err != nil {
			t.Fatal(err)
		}
		awaitPipeline(t, f.Driver)
	}
	f.wantEnd(t, exec.StatusGone)
}

// TestCordonedHandoffIsRecordedBeforeItsLaunch is what a crash between the
// two leaves for a later loss to read, whatever the host answers meanwhile.
func TestCordonedHandoffIsRecordedBeforeItsLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	f.gate.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
		if in, err := f.loadIntent(ctx, testInvoke); err != nil || !in.HandedOver || in.Phase != phaseRunning {
			t.Errorf("intent at launch = %q, handed over %t, %v", in.Phase, in.HandedOver, err)
		}
		return CordonEnd{}, ErrCordonDetached
	}
	if err := startCordoned(t, f.Driver, f.spec); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, f.Driver)
	f.gate.startedFn = func(string) (bool, error) { return false, nil }
	f.lost.Store(true)
	f.restart(t)
	reconcileClean(t, ctx, f.Driver)
	f.wantEnd(t, exec.StatusGone)
}

// TestLostHostRefusesANeverStartedLaunch gives an admitted launch its
// terminal without starting it, whether or not its host has a gate and
// whatever current policy says.
func TestLostHostRefusesANeverStartedLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	f.lost.Store(true)
	f.restart(t)
	// The outcome releases the host, so lost may clear once it exists, and
	// only the intent then keeps the invocation from starting.
	f.exports.afterOutcome = func() {
		if _, err := os.Stat(f.intentPath(testRunIDFor(testInvoke))); err != nil {
			t.Errorf("intent when the outcome was recorded = %v, want one", err)
		}
	}
	if err := startCordoned(t, f.Driver, f.spec); err != nil {
		t.Fatalf("start on a lost host = %v, want its refusal recorded", err)
	}
	f.wantEnd(t, exec.StatusFailed)
	if err := startCordoned(t, f.Driver, f.spec); !errors.Is(err, exec.ErrDuplicateStart) {
		t.Errorf("second start = %v, want ErrDuplicateStart", err)
	}
	f.restart(t)
	reconcileClean(t, ctx, f.Driver)
	f.wantEnd(t, exec.StatusFailed)

	// The admission still binds the start: one it doesn't match gets no
	// outcome and no intent.
	f = newLostHostFixture(t)
	f.lost.Store(true)
	f.restart(t)
	f.authority = stubAuthority{err: errors.New("no such admission")}
	if err := startCordoned(t, f.Driver, f.spec); err == nil {
		t.Error("a start its admission doesn't authenticate was recorded")
	}
	if _, err := f.Inspect(ctx, testInvoke); !errors.Is(err, exec.ErrUnknownInvocation) || len(f.exports.outcomes) != 0 {
		t.Errorf("after the refusal Inspect = %v and outcomes = %v, want neither", err, f.exports.outcomes)
	}
}

// TestUnreadHostLossHolds shows a loss that can't be read ends nothing and
// asks the host nothing.
func TestUnreadHostLossHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	orphanWithSpec(t, f.Driver, phaseRunning, nil, f.spec)
	f.hostLost = func(context.Context, domain.ExecutionHostID) (bool, error) {
		return true, errors.New("database is locked")
	}
	if err := reconcileHeld(t, ctx, f.Driver); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("Reconcile held %v, want a retryable hold", err)
	}
	if got, err := f.Inspect(ctx, testInvoke); err != nil || got.Status != exec.StatusRunning {
		t.Fatalf("Inspect = %+v, %v; want running", got, err)
	}
	if _, _, _, calls := f.gate.snapshot(); calls != 0 || len(f.exports.outcomes) != 0 {
		t.Errorf("calls = %d, outcomes = %v; want none", calls, f.exports.outcomes)
	}
}

func TestLostHostNeverEndsTheDaemonsHostOrAWardedRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	f.hostLost = func(context.Context, domain.ExecutionHostID) (bool, error) { return true, nil }
	daemon := f.spec
	daemon.ExecutionHostID = domain.DaemonHostID
	unnamed := f.spec
	unnamed.ExecutionHostID = ""
	warded := testStartSpec()
	warded.ExecutionHostID = testLostHost
	for name, spec := range map[string]exec.StartSpec{"daemon's host": daemon, "no host": unnamed, "warded": warded} {
		if lost, err := f.onLostHost(ctx, spec); lost || err != nil {
			t.Errorf("onLostHost(%s) = %t, %v; want not lost", name, lost, err)
		}
	}
	if lost, err := f.onLostHost(ctx, f.spec); !lost || err != nil {
		t.Fatalf("onLostHost(lost host) = %t, %v; want lost", lost, err)
	}
}

func TestLostHostStartKeepsAPromptRefusalsOwnSummary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLostHostFixture(t)
	f.lost.Store(true)
	f.restart(t)
	refusal := fmt.Errorf("%w: rendered prompt is too large", ErrUnsupportedStart)
	f.provider = refusingProvider{testProvider: f.provider.(cordonProvider).testProvider, refusal: refusal}
	if err := startCordoned(t, f.Driver, f.spec); err != nil {
		t.Fatalf("start on a lost host with a refused prompt = %v, want its refusal recorded", err)
	}
	result, err := f.Collect(ctx, testInvoke)
	if err != nil || result.Status != exec.StatusFailed || result.Summary != truncateFailureSummary(refusal.Error()) {
		t.Fatalf("Collect = %+v, %v; want failed with the prompt's refusal", result, err)
	}
}
