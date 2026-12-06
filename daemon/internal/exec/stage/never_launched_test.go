package stage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestProveNeverLaunched(t *testing.T) {
	t.Parallel()
	runtimeHeld := errors.New("the ward holds a container of it")
	for name, test := range map[string]struct {
		arrange func(*testing.T, *Driver)
		gateErr error
		asked   bool
		want    error
		refused bool
	}{
		"nothing held": {asked: true},
		"stage intent": {
			arrange: func(t *testing.T, d *Driver) { orphan(t, d, phaseSeeding, nil) },
			refused: true,
		},
		"quarantined intent": {
			arrange: func(_ *testing.T, d *Driver) {
				d.quarantined = map[string]struct{}{
					filepath.Base(d.intentPath(testRunIDFor(testInvoke))): {},
				}
			},
			want: errIntentQuarantined, refused: true,
		},
		"running pipeline": {
			arrange: func(_ *testing.T, d *Driver) { d.running[testInvoke] = &session{} },
			want:    ErrRecoveryRetryable, refused: true,
		},
		"active recovery": {
			arrange: func(_ *testing.T, d *Driver) { d.recovering[testInvoke] = struct{}{} },
			want:    ErrRecoveryRetryable, refused: true,
		},
		"gate refuses": {gateErr: runtimeHeld, asked: true, want: runtimeHeld, refused: true},
		"gate has no proof": {
			arrange: func(_ *testing.T, d *Driver) { d.gate = struct{ Gate }{d.gate} },
			refused: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := false
			gate := &stubGate{neverLaunched: func(runID string, id domain.InvocationID) error {
				asked = true
				if runID != testRunIDFor(testInvoke) || id != testInvoke {
					t.Errorf("the gate was asked about run %q of %q", runID, id)
				}
				return test.gateErr
			}}
			d := newTestDriver(t, gate, newStubExports())
			if test.arrange != nil {
				test.arrange(t, d)
			}
			err := d.ProveNeverLaunched(t.Context(), testInvoke)
			if (err != nil) != test.refused || !errors.Is(err, test.want) && test.want != nil {
				t.Fatalf("proof = %v, want refused %t with %v", err, test.refused, test.want)
			}
			if asked != test.asked {
				t.Fatalf("gate asked = %t, want %t", asked, test.asked)
			}
		})
	}
}

func TestProveNeverLaunchedWaitsForAStartInItsProbe(t *testing.T) {
	t.Parallel()
	gate := &stubGate{neverLaunched: func(string, domain.InvocationID) error {
		t.Error("the proof reached the ward while a Start was in its probe")
		return nil
	}}
	d := newTestDriver(t, gate, newStubExports())
	proof := make(chan error, 1)
	d.preJob = func(context.Context, domain.InvocationID, domain.ImageRef) error {
		if d.mu.TryLock() {
			d.mu.Unlock()
			t.Error("the pre-job probe ran off the driver's lock")
		}
		asking := make(chan struct{})
		go func() {
			close(asking)
			proof <- d.ProveNeverLaunched(t.Context(), testInvoke)
		}()
		<-asking
		return nil
	}
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(t.Context(), testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
		t.Fatal(err)
	}
	if err := <-proof; err == nil {
		t.Fatal("an invocation whose Start was in its probe was proven never launched")
	}
	waitSessionDone(t, d, testInvoke)
}

func TestProveNeverLaunchedOutlivesAParkedStart(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.preJob = func(context.Context, domain.InvocationID, domain.ImageRef) error {
		t.Error("a Start canceled before the proof entered its probe after it")
		return nil
	}
	authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
	d.authority = authority
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	startCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan error, 1)
	go func() {
		started <- d.StartWithInputs(startCtx, testInvoke, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil })
	}()
	<-authority.reached
	cancel()
	if err := d.ProveNeverLaunched(t.Context(), testInvoke); err != nil {
		t.Fatalf("proof beside a parked Start = %v", err)
	}
	close(authority.release)
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("parked Start = %v, want its canceled context", err)
	}
}
