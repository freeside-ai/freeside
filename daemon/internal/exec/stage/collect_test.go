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

var errNotConformant = errors.New("backend not conformant")

type replacedBuildAuthority struct {
	stubAuthority
	start    error
	passes   int
	collect  error
	admitted domain.Digest
	asked    []string
}

func (a *replacedBuildAuthority) AuthenticateAdmission(
	_ context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	if a.admitted != "" && spec.AdmissionID != a.admitted {
		return fmt.Errorf("%s cites %s: %w", id, spec.AdmissionID, domain.ErrParentKeyMismatch)
	}
	return a.err
}

func (a *replacedBuildAuthority) AuthenticateStart(
	_ context.Context, id domain.InvocationID, _ exec.StartSpec,
) error {
	a.asked = append(a.asked, "start")
	if a.passes > 0 {
		a.passes--
		return nil
	}
	if a.start == nil {
		return nil
	}
	return fmt.Errorf("start %s: %w", id, a.start)
}

func (a *replacedBuildAuthority) AuthenticateCollect(
	context.Context, domain.InvocationID, exec.StartSpec,
) error {
	a.asked = append(a.asked, "collect")
	return a.collect
}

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

func TestNeverStartedRunAfterBuildReplacedLaunchesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
	d, authority, exports, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	for range 2 {
		if _, err := inspectRecovered(t, ctx, d, testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
			t.Fatalf("Inspect = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
		}
		in, err := d.loadIntent(ctx, testInvoke)
		if err != nil || in.Phase != phaseRunning || in.HandedOver {
			t.Fatalf("intent = %q, handed over %t, %v; want the running phase as it was", in.Phase, in.HandedOver, err)
		}
	}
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

func replay(t *testing.T, d *Driver, cordon *fakeCordon, spec exec.StartSpec) error {
	t.Helper()
	err := d.StartWithInputs(t.Context(), testInvoke, spec, func(context.Context) (exec.StageInputs, error) {
		t.Error("the replay loaded its inputs")
		return exec.StageInputs{}, errors.New("not loaded")
	})
	if launches, cancels, releases, calls := cordon.snapshot(); len(launches)+len(cancels)+len(releases)+calls != 0 {
		t.Errorf("the host was asked for %d launches, %d cancels, %d releases, and %d recoveries; want nothing",
			len(launches), len(cancels), len(releases), calls)
	}
	return err
}

func TestReplayOfStartedRunAfterBuildReplaced(t *testing.T) {
	t.Parallel()
	for _, refusal := range []error{nil, errNotConformant} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, authority, _, base := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
			authority.collect = refusal
			want := refusal
			if refusal == nil {
				want = exec.ErrDuplicateStart
			}
			spec := cordonSpec(base)
			if err := d.AuthenticateStart(t.Context(), testInvoke, spec); !errors.Is(err, refusal) {
				t.Errorf("AuthenticateStart = %v, want %v", err, refusal)
			}
			if err := replay(t, d, cordon, spec); !errors.Is(err, want) {
				t.Errorf("StartWithInputs = %v, want %v", err, want)
			}
			if len(authority.asked) == 0 || slices.Contains(authority.asked, "start") {
				t.Errorf("checks = %v, want only collect", authority.asked)
			}
		})
	}
}

func TestReplayOfQuarantinedRun(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, authority, _, base := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
			authority.collect = errNotConformant
			report, err := d.Reconcile(t.Context(), func(error) bool { return false })
			if err != nil || len(report.Quarantined) != 1 {
				t.Fatalf("Reconcile = %+v, %v; want the intent quarantined", report, err)
			}
			authority.collect, authority.asked = nil, nil
			want := domain.ErrAdmissionConfigurationMismatch
			if !moved {
				authority.passes, want = 1, exec.ErrDuplicateStart
			}
			if err := replay(t, d, cordon, cordonSpec(base)); !errors.Is(err, want) {
				t.Errorf("StartWithInputs = %v, want %v", err, want)
			}
			if len(authority.asked) == 0 || authority.asked[0] != "start" {
				t.Errorf("checks = %v, want the start check first", authority.asked)
			}
		})
	}
}

func TestReplayOfEndedRunAfterBuildReplaced(t *testing.T) {
	t.Parallel()
	for _, ended := range []phase{phaseCommitted, phaseLost} {
		t.Run(string(ended), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			cordon := &fakeCordon{}
			from := phaseRunning
			if ended == phaseCommitted {
				from = phaseSeeding
			}
			d, authority, _, base := newReplacedBuildDriver(t, cordon, from, nil)
			var err error
			if ended == phaseLost {
				err = d.commitLost(ctx, testInvoke, nil)
			} else {
				err = d.commitResult(testInvoke, exec.StageResult{
					InvocationID: testInvoke, Status: exec.StatusFailed, Summary: "failed",
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			authority.collect, authority.asked = errNotConformant, nil
			spec := cordonSpec(base)
			if err := d.AuthenticateStart(ctx, testInvoke, spec); err != nil {
				t.Errorf("AuthenticateStart = %v, want it passed", err)
			}
			if err := replay(t, d, cordon, spec); !errors.Is(err, exec.ErrDuplicateStart) {
				t.Errorf("StartWithInputs = %v, want %v", err, exec.ErrDuplicateStart)
			}
			if len(authority.asked) != 0 {
				t.Errorf("checks = %v, want none", authority.asked)
			}
		})
	}
}

func TestReplayUnderAnotherAdmissionIsRefused(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	d, authority, _, base := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	spec := cordonSpec(base)
	authority.admitted = spec.AdmissionID
	spec.AdmissionID = "sha256:another"
	if err := replay(t, d, cordon, spec); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("StartWithInputs = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestNewInvocationMakesTheStartCheckBeforeItsIntent(t *testing.T) {
	t.Parallel()
	for passes := range 2 {
		t.Run(fmt.Sprintf("after %d passed", passes), func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
			authority := &replacedBuildAuthority{start: domain.ErrAdmissionConfigurationMismatch, passes: passes}
			d.authority = authority
			if err := startCordoned(t, d, cordonSpec(base)); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
				t.Fatalf("StartWithInputs = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
			}
			if len(authority.asked) != passes+1 || slices.Contains(authority.asked, "collect") {
				t.Errorf("checks = %v, want %d start checks", authority.asked, passes+1)
			}
			if _, err := d.loadIntentAdmission(t.Context(), testInvoke); !errors.Is(err, exec.ErrUnknownInvocation) {
				t.Errorf("intent = %v, want none saved", err)
			}
			if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
				t.Errorf("launches = %d, want none", len(launches))
			}
		})
	}
}

func TestStartRegatesBeforeReadingAdoptionsOrRecordingARefusal(t *testing.T) {
	t.Parallel()
	t.Run("prompt refusal", func(t *testing.T) {
		t.Parallel()
		exports := newStubExports()
		d := newTestDriver(t, &stubGate{}, exports)
		d.authority = &replacedBuildAuthority{stubAuthority: stubAuthority{err: domain.ErrAdmissionConfigurationMismatch}}
		d.provider = refusingProvider{
			testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}},
			refusal:      fmt.Errorf("%w: prompt refused", ErrUnsupportedStart),
		}
		spec := testStartSpec()
		inputs := stageInputs(t, &spec)
		err := d.StartWithInputs(t.Context(), testInvoke, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil })
		if !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
			t.Fatalf("StartWithInputs = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
		}
		if len(exports.outcomes) != 0 {
			t.Fatalf("outcomes = %v, want none recorded past the refused check", exports.outcomes)
		}
		if _, err := d.loadIntentAdmission(t.Context(), testInvoke); !errors.Is(err, exec.ErrUnknownInvocation) {
			t.Fatalf("intent = %v, want none saved", err)
		}
	})
	t.Run("registry start", func(t *testing.T) {
		t.Parallel()
		d := newTestDriver(t, &stubGate{}, newStubExports())
		d.authority = &replacedBuildAuthority{start: domain.ErrAdmissionConfigurationMismatch, passes: 1}
		d.adoptedHosts = func(context.Context, int64) ([]string, error) {
			t.Error("the adopted hosts were read before the repository was authenticated")
			return nil, nil
		}
		spec := testStartSpec()
		inputs := registryInputs(t, &spec)
		err := d.StartWithInputs(t.Context(), testInvoke, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil })
		if !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
			t.Fatalf("StartWithInputs = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
		}
	})
}

func TestOtherRunsKeepTheStartCheck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		phase  phase
		mutate func(*exec.StartSpec)
		want   string
	}{
		"a cordoned run not handed over": {phaseSeeding, nil, "start"},
		"a running ward run": {phaseRunning, func(s *exec.StartSpec) {
			s.BackendClass, s.ExecutionHostID, s.EgressProfile = "", "", domain.EgressProviderOnly
		}, "start"},
		"a running uncordoned run": {phaseRunning, func(s *exec.StartSpec) {
			s.BackendClass, s.ExecutionHostID = domain.BackendUncordonedSimulatorHostProcess, "mac-studio"
		}, "collect"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, authority, exports, base := newReplacedBuildDriver(t, cordon, test.phase, test.mutate)
			authority.collect = domain.ErrAdmissionConfigurationMismatch
			if _, err := inspectRecovered(t, t.Context(), d, testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
				t.Fatalf("Inspect = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
			}
			spec := cordonSpec(base)
			if test.mutate != nil {
				test.mutate(&spec)
			}
			if err := replay(t, d, cordon, spec); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
				t.Fatalf("StartWithInputs = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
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
