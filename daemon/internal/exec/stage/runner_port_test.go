package stage

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const namedTestHost domain.ExecutionHostID = "h0123456789abcdef"

func TestEveryRunnerClassHasItsOwnPortOrNone(t *testing.T) {
	t.Parallel()
	d, _ := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
	want := map[domain.RunnerBackendClass]runnerPort{
		domain.BackendFreshVMReadOnlyVolumeHandoff:          wardRunner{d},
		domain.BackendCredentialFreeHostVerification:        nil,
		domain.BackendCordonedHostProcess:                   cordonRunner{d},
		domain.BackendUncordonedSimulatorHostProcess:        cordonRunner{d},
		domain.BackendUncordonedDesktopHostProcess:          cordonRunner{d},
		domain.BackendUncordonedSimulatorDesktopHostProcess: cordonRunner{d},
	}
	for _, class := range domain.AllRunnerBackendClasses {
		port, placed := want[class]
		if !placed {
			t.Errorf("runner class %q has no expected port: place it before a start can name it", class)
			continue
		}
		got, err := d.portOf(exec.StartSpec{BackendClass: class})
		if got != port || (port == nil) != errors.Is(err, ErrUnsupportedStart) {
			t.Errorf("portOf(%q) = %T, %v; want %T", class, got, err, port)
		}
	}
	if port, err := d.portOf(exec.StartSpec{}); port != nil || !errors.Is(err, ErrUnsupportedStart) {
		t.Errorf("portOf(no class) = %T, %v; want no port, since the caller must say whether it is new or stored", port, err)
	}
}

func TestNewStartsReachOnlyTheGateOfTheirClassAndHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		class domain.RunnerBackendClass
		host  domain.ExecutionHostID
		runs  domain.RunnerBackendClass
		image *domain.ImageRef
	}{
		{"no class on the daemon's host", "", domain.DaemonHostID, domain.BackendCordonedHostProcess, new(testImage)},
		{"no class on a named host", "", namedTestHost, domain.BackendCordonedHostProcess, new(testImage)},
		{
			"cordoned on the daemon's host with no image", domain.BackendCordonedHostProcess, domain.DaemonHostID,
			domain.BackendCordonedHostProcess, nil,
		},
		{
			"cordoned on a named host", domain.BackendCordonedHostProcess, namedTestHost,
			domain.BackendCordonedHostProcess, new(testImage),
		},
		{
			"simulator and desktop on a named host with no image", domain.BackendUncordonedSimulatorDesktopHostProcess, namedTestHost,
			domain.BackendUncordonedSimulatorDesktopHostProcess, nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			local, named, gate := &fakeCordon{}, &fakeCordon{}, &stubGate{}
			d, base := newCordonDriver(t, local, gate, newStubExports())
			named.runsRoot = local.runsRoot
			d.cordons[namedTestHost] = named
			chosen, other := local, named
			if tc.host == namedTestHost {
				chosen, other = named, local
			}
			runID := testRunIDFor(testInvoke)
			chosen.exportFn = func(CordonExportRequest) (CordonExport, error) {
				return cordonExport(t, local.runsRoot, runID, base), nil
			}
			spec := cordonSpec(base)
			spec.BackendClass, spec.ExecutionHostID, spec.ImageRef = tc.class, tc.host, tc.image
			if err := startCordoned(t, d, spec); err != nil {
				t.Fatal(err)
			}
			awaitPipeline(t, d)
			if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
				t.Fatalf("Collect = %+v, %v; want completed", result, err)
			}
			if launches, _, _, _ := chosen.snapshot(); len(launches) != 1 {
				t.Errorf("the start's own gate launched %d times, want once", len(launches))
			}
			if _, _, _, calls := other.snapshot(); calls != 0 {
				t.Errorf("the other host's gate got %d calls", calls)
			}
			if handoffs := gate.handoffs(); handoffs != 0 {
				t.Errorf("the ward got %d handoffs", handoffs)
			}
			in := mustLoadIntent(t, d)
			if in.Spec.BackendClass != tc.runs || !reflect.DeepEqual(in.Spec.ImageRef, tc.image) {
				t.Errorf("stored intent class = %q, image %v; want %q, %v", in.Spec.BackendClass, in.Spec.ImageRef, tc.runs, tc.image)
			}
			if err := startCordoned(t, d, spec); !errors.Is(err, exec.ErrDuplicateStart) {
				t.Errorf("second start = %v, want a duplicate", err)
			}
			if launches, _, _, _ := chosen.snapshot(); len(launches) != 1 {
				t.Errorf("a duplicate start launched again: %d launches", len(launches))
			}
		})
	}
}

func TestAWardStartWithALauncherKeepsItsLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mutate  func(*exec.StartSpec)
		forHost bool
	}{
		{"on another host", func(s *exec.StartSpec) { s.ExecutionHostID = namedTestHost }, true},
		{"with no image", func(s *exec.StartSpec) { s.ImageRef = nil }, false},
		{"under the host profile", func(s *exec.StartSpec) { s.EgressProfile = domain.EgressHostOpen }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate := &stubGate{}
			d, base := newCordonDriver(t, &fakeCordon{}, gate, newStubExports())
			d.wardLauncher = gate
			spec := testStartSpec()
			spec.Base.BaseSHA = base
			tc.mutate(&spec)
			err := startCordoned(t, d, spec)
			if !errors.Is(err, ErrUnsupportedStart) || errors.Is(err, domain.ErrWardRetired) ||
				errors.Is(err, exec.ErrStartHostUnsupported) != tc.forHost {
				t.Fatalf("start = %v, want it refused for its own limit", err)
			}
			if handoffs := gate.handoffs(); handoffs != 0 {
				t.Fatalf("a refused start reached the ward %d times", handoffs)
			}
		})
	}
}

type startClassAuthority struct {
	stubAuthority
	class *domain.RunnerBackendClass
}

func (a startClassAuthority) AuthenticateStart(_ context.Context, _ domain.InvocationID, spec exec.StartSpec) error {
	*a.class = spec.BackendClass
	return nil
}

func TestAStartThatNamesNoClassIsAuthenticatedAsCordoned(t *testing.T) {
	t.Parallel()
	d, base := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
	var class domain.RunnerBackendClass
	d.authority = startClassAuthority{class: &class}
	spec := cordonSpec(base)
	spec.BackendClass = ""
	if err := d.AuthenticateStart(t.Context(), testInvoke, spec); err != nil || class != domain.BackendCordonedHostProcess {
		t.Fatalf("authenticated class = %q, %v; want the cordon", class, err)
	}
}

func requireStoredWithoutAClass(t *testing.T, d *Driver) {
	t.Helper()
	body, err := os.ReadFile(d.intentPath(testRunIDFor(testInvoke)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "runner_class") {
		t.Fatalf("a ward's intent names a runner class, which no earlier build wrote: %s", body)
	}
}

func TestAnIntentStoredWithNoClassNeverLaunches(t *testing.T) {
	t.Parallel()
	for _, phase := range []phase{phaseSeeding, phaseRunning} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			cordon, exports := &fakeCordon{}, newStubExports()
			gate := &stubGate{handoffStarted: func(string) (bool, error) { return false, nil }}
			d, base := newCordonDriver(t, cordon, gate, exports)
			spec := testStartSpec()
			spec.Base.BaseSHA = base
			orphanWithSpec(t, d, phase, nil, spec)
			requireStoredWithoutAClass(t, d)

			if _, err := d.Reconcile(ctx, nil); err != nil {
				t.Fatal(err)
			}
			awaitPipeline(t, d)
			if _, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			awaitPipeline(t, d)
			result, err := d.Collect(ctx, testInvoke)
			if err != nil || result.Status != exec.StatusFailed ||
				!strings.Contains(result.Summary, domain.ErrWardRetired.Error()) {
				t.Fatalf("Collect = %+v, %v; want a failure that names the ward's retirement", result, err)
			}
			if handoffs := gate.handoffs(); handoffs != 0 {
				t.Errorf("the ward got %d handoffs", handoffs)
			}
			if _, _, _, calls := cordon.snapshot(); calls != 0 {
				t.Errorf("a ward's intent made %d cordon calls", calls)
			}
			requireStoredWithoutAClass(t, d)
		})
	}
}

func TestAStartedWardIntentDrainsThroughTheWardAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		outcome runnerio.RecoveryResult
		want    exec.Status
	}{
		{"ended", runnerio.RecoveryResult{Outcome: runnerio.RecoveryFailed, FailureStatus: 7}, exec.StatusFailed},
		{"canceled", runnerio.RecoveryResult{Outcome: runnerio.RecoveryCanceled}, exec.StatusCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			cordon := &fakeCordon{}
			var canceled []string
			gate := &stubGate{
				handoffStarted: func(string) (bool, error) { return true, nil },
				cancelFn: func(runID string) error {
					canceled = append(canceled, runID)
					return nil
				},
				recoverFn: func(string, runnerio.HandoffSpec) (*runnerio.RecoveryResult, error) {
					return &tc.outcome, nil
				},
			}
			d, base := newCordonDriver(t, cordon, gate, newStubExports())
			spec := testStartSpec()
			spec.Base.BaseSHA = base
			orphanWithSpec(t, d, phaseRunning, nil, spec)
			if tc.want == exec.StatusCanceled {
				if err := d.Cancel(ctx, testInvoke); err != nil {
					t.Fatalf("Cancel: %v", err)
				}
				if !slices.Equal(canceled, []string{testRunIDFor(testInvoke)}) {
					t.Fatalf("ward cancellations = %v", canceled)
				}
			}
			reconcileClean(t, ctx, d)
			if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != tc.want {
				t.Fatalf("Collect = %+v, %v; want %s", result, err, tc.want)
			}
			if handoffs := gate.handoffs(); handoffs != 0 {
				t.Errorf("draining a started run handed off %d times", handoffs)
			}
			if _, _, _, calls := cordon.snapshot(); calls != 0 {
				t.Errorf("a ward's intent made %d cordon calls", calls)
			}
			requireStoredWithoutAClass(t, d)
		})
	}
}
