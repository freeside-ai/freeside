package stage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

// errNotConformant stands in for the store's refusal, which the daemon's
// held classifier accepts; this package doesn't import the store.
var errNotConformant = errors.New("backend not conformant")

// replacedBuildAuthority is the authority once a host runs another build than
// the attempt was admitted under: the start check refuses, and reading a
// started run's end is refused only while collect is set (#3855).
type replacedBuildAuthority struct {
	stubAuthority
	start   error
	collect error
	asked   []string
}

func (a *replacedBuildAuthority) AuthenticateStart(
	_ context.Context, id domain.InvocationID, _ exec.StartSpec,
) error {
	a.asked = append(a.asked, "start")
	return fmt.Errorf("start %s: %w", id, a.start)
}

func (a *replacedBuildAuthority) AuthenticateCollect(
	context.Context, domain.InvocationID, exec.StartSpec,
) error {
	a.asked = append(a.asked, "collect")
	return a.collect
}

// newReplacedBuildDriver is newCordonDriver under that authority, with one
// orphaned intent of spec's class at ph.
func newReplacedBuildDriver(
	t *testing.T, cordon *fakeCordon, ph phase, mutate func(*exec.StartSpec),
) (*Driver, *replacedBuildAuthority, *stubExports, string) {
	t.Helper()
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	authority := &replacedBuildAuthority{start: domain.ErrAdmissionConfigurationMismatch}
	d.authority = authority
	spec := cordonSpec(base)
	if mutate != nil {
		mutate(&spec)
	}
	if port := spec.ExecutionHostID; port != "" {
		d.cordons[port] = cordon
	}
	orphanWithSpec(t, d, ph, nil, spec)
	return d, authority, exports, base
}

// TestCollectsStartedRunAfterBuildReplaced is #3855's driver half. A run its
// host still shows as started is held by startup, whether or not the new
// build's proof has landed, and ends at the Inspect that finds it landed.
func TestCollectsStartedRunAfterBuildReplaced(t *testing.T) {
	t.Parallel()
	for _, unproved := range []bool{false, true} {
		for _, outcome := range []CordonRecoveryOutcome{CordonRecoveryExported, CordonRecoveryLost} {
			t.Run(fmt.Sprintf("unproved=%t/%s", unproved, outcome), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				cordon := &fakeCordon{}
				d, authority, exports, base := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
				cordon.recoverFn = func(req CordonExportRequest) (CordonRecovery, error) {
					rec := CordonRecovery{Outcome: outcome, End: CordonEnd{EndedBy: CordonEndedByLost, ExitCode: -1}}
					if outcome == CordonRecoveryExported {
						rec.End = CordonEnd{EndedBy: CordonEndedByExited}
						rec.Export = cordonExport(t, cordon.runsRoot, req.RunID, base)
					}
					return rec, nil
				}
				held := ErrRecoveryRetryable
				if unproved {
					authority.collect, held = errNotConformant, errNotConformant
				}
				report, err := d.Reconcile(ctx, func(err error) bool {
					return errors.Is(err, ErrRecoveryRetryable) || errors.Is(err, errNotConformant)
				})
				if err != nil || len(report.Quarantined) != 0 || len(report.Held) != 1 ||
					!errors.Is(report.Held[0].Err, held) {
					t.Fatalf("Reconcile = %+v, %v; want the run held on %v", report, err, held)
				}
				if unproved {
					if _, err := inspectRecovered(t, ctx, d, testInvoke); !errors.Is(err, errNotConformant) {
						t.Fatalf("Inspect before the proof = %v, want %v", err, errNotConformant)
					}
					if _, _, _, calls := cordon.snapshot(); calls != 0 {
						t.Fatalf("the host was asked %d times before the proof", calls)
					}
					authority.collect = nil
				}
				if _, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
					t.Fatalf("Inspect: %v", err)
				}
				if _, ok := exports.records[testInvoke]; ok != (outcome == CordonRecoveryExported) {
					t.Errorf("export recorded = %t", ok)
				}
				if got := exports.outcomes[testInvoke].Status; outcome == CordonRecoveryLost &&
					got != domain.ExecutionOutcomeLost {
					t.Errorf("outcome = %q, want lost", got)
				}
				if slices.Contains(authority.asked, "start") {
					t.Errorf("checks = %v, want only collect", authority.asked)
				}
			})
		}
	}
}

// TestUnprovedEndAfterBuildReplacedKeepsTheRun: a host that can't show the
// run gone ends nothing, so the run keeps its phase, and with it its lease
// and place.
func TestUnprovedEndAfterBuildReplacedKeepsTheRun(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{recoverFn: func(CordonExportRequest) (CordonRecovery, error) {
		return CordonRecovery{}, errors.New("the run's processes may still be alive")
	}}
	d, _, exports, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	if got, err := inspectRecovered(t, t.Context(), d, testInvoke); err != nil || got.Status != exec.StatusRunning {
		t.Fatalf("Inspect = %+v, %v; want running", got, err)
	}
	if _, _, _, calls := cordon.snapshot(); calls == 0 {
		t.Fatal("the host wasn't asked")
	}
	in, err := d.loadIntent(t.Context(), testInvoke)
	if err != nil || in.Phase != phaseRunning {
		t.Fatalf("intent = %q, %v; want running", in.Phase, err)
	}
	if len(exports.outcomes) != 0 || len(exports.records) != 0 {
		t.Fatalf("recorded %v and %v, want nothing", exports.outcomes, exports.records)
	}
}

// TestNeverStartedRunAfterBuildReplacedLaunchesNothing: the check that lets a
// run's end be read authorizes no launch, so a handed-over run its host never
// started is refused at the relaunch and reported for the engine to hold.
func TestNeverStartedRunAfterBuildReplacedLaunchesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
	d, authority, exports, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	// Nothing is spent by the refusal: every later cycle asks again.
	for range 2 {
		if _, err := inspectRecovered(t, ctx, d, testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
			t.Fatalf("Inspect = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
		}
		in, err := d.loadIntent(ctx, testInvoke)
		if err != nil || in.Phase != phaseRunning || in.HandedOver {
			t.Fatalf("intent = %q, handed over %t, %v; want the running phase as it was", in.Phase, in.HandedOver, err)
		}
	}
	// A Stop of a run whose launch claims its directory late reaches recovery
	// without a current-policy check of its own, so the relaunch's is the only
	// one before a launch.
	if err := d.Cancel(ctx, testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
		t.Fatalf("Cancel = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
	}
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
		t.Fatalf("launches = %d, want none", len(launches))
	}
	if len(exports.outcomes) != 0 || !slices.Contains(authority.asked, "start") {
		t.Fatalf("outcomes = %v, checks = %v; want a refused start and no outcome", exports.outcomes, authority.asked)
	}
}

// TestUnreachableAuthorityAtTheRelaunchIsRetried: a relaunch check that can't
// reach its authority refuses nothing for good, and launches nothing.
func TestUnreachableAuthorityAtTheRelaunchIsRetried(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
	d, authority, exports, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	authority.start = ErrAuthorityUnavailable
	if got, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || got.Status != exec.StatusRunning {
		t.Fatalf("Inspect = %+v, %v; want running", got, err)
	}
	if in, err := d.loadIntent(ctx, testInvoke); err != nil || in.Phase != phaseRunning {
		t.Fatalf("intent = %q, %v; want running", in.Phase, err)
	}
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 || len(exports.outcomes) != 0 {
		t.Fatalf("launches = %d, outcomes = %v; want none", len(launches), exports.outcomes)
	}
}

// TestStopFreesNeverStartedRunAfterBuildReplaced: a Stop needs no
// current-policy check, so it is the way out for a never-started run whose
// relaunch is refused.
func TestStopFreesNeverStartedRunAfterBuildReplaced(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cordon := &fakeCordon{
		startedFn: func(string) (bool, error) { return false, nil },
		cancelErr: ErrCordonNoRun,
	}
	d, _, exports, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	if err := d.CancelAndConfirm(ctx, testInvoke); err != nil {
		t.Fatalf("CancelAndConfirm: %v", err)
	}
	if got := exports.outcomes[testInvoke].Status; got != domain.ExecutionOutcomeCanceled {
		t.Errorf("outcome = %q, want canceled", got)
	}
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
		t.Errorf("launches = %d, want none", len(launches))
	}
}

// TestOtherRunsKeepTheStartCheck: only a cordoned run the driver handed over
// is read under the collect check. An uncordoned one reaches it too, where
// the authority gives its class the exact check.
func TestOtherRunsKeepTheStartCheck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		phase  phase
		mutate func(*exec.StartSpec)
		want   string
	}{
		"a cordoned run not handed over": {phaseSeeding, nil, "start"},
		"a running ward run": {phaseRunning, func(s *exec.StartSpec) {
			s.RunnerClass, s.ExecutionHostID, s.EgressProfile = "", "", domain.EgressProviderOnly
		}, "start"},
		"a running uncordoned run": {phaseRunning, func(s *exec.StartSpec) {
			s.RunnerClass, s.ExecutionHostID = domain.BackendUncordonedSimulatorHostProcess, "mac-studio"
		}, "collect"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, authority, exports, _ := newReplacedBuildDriver(t, cordon, test.phase, test.mutate)
			authority.collect = domain.ErrAdmissionConfigurationMismatch
			if _, err := inspectRecovered(t, t.Context(), d, testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
				t.Fatalf("Inspect = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
			}
			if len(authority.asked) == 0 || slices.ContainsFunc(authority.asked, func(c string) bool { return c != test.want }) {
				t.Errorf("checks = %v, want only %s", authority.asked, test.want)
			}
			if _, _, _, calls := cordon.snapshot(); calls != 0 || len(exports.outcomes) != 0 {
				t.Errorf("host calls = %d, outcomes = %v; want none", calls, exports.outcomes)
			}
		})
	}
}
