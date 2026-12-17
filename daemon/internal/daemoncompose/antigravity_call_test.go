package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type antigravityCallFixture struct {
	st     *store.Store
	host   *fakeCordonLauncher
	gate   *cordonGate
	home   cordon.AntigravityHome
	caller antigravityCaller
}

func newAntigravityCallFixture(t *testing.T, kinds ...domain.AntigravityCallKind) *antigravityCallFixture {
	t.Helper()
	f := &antigravityCallFixture{
		st:   storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{}),
		host: newFakeCordonLauncher(),
	}
	f.home = seedAntigravityEnrollment(t, f.st, antigravityTestIdentity, antigravityTestEnrollment,
		time.Now().UTC().Add(-time.Hour), kinds...)
	f.gate, _ = newTestCordonGate(t, f.host, true)
	f.gate.probe = func(context.Context, domain.RunnerBackendClass) error { return nil }
	f.caller = newAntigravityCaller(f.st, func() map[domain.ExecutionHostID]*cordonGate {
		return map[domain.ExecutionHostID]*cordonGate{domain.DaemonHostID: f.gate}
	}, slog.New(slog.DiscardHandler))
	return f
}

func (f *antigravityCallFixture) call(t *testing.T) (cordon.AntigravityAnswer, error) {
	t.Helper()
	return f.caller.call(t.Context(), antigravitySignIn{
		enrollment: antigravityTestEnrollment, identity: antigravityTestIdentity, host: domain.DaemonHostID, generation: 1,
	}, domain.AntigravityCallModelList, cordon.AntigravityModels)
}

func (f *antigravityCallFixture) signInAgain(t *testing.T) error {
	t.Helper()
	return f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		now := time.Now().UTC()
		_, err := tx.AcquireCLIHeldHomeLease(t.Context(), antigravityTestEnrollment, domain.DaemonHostID,
			cordon.NewAntigravityHome().Locator(), "sign-in", now, now.Add(time.Minute))
		return err
	})
}

func (f *antigravityCallFixture) withdraw(t *testing.T) {
	t.Helper()
	if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.EndAntigravityCallApprovals(t.Context(), antigravityTestEnrollment, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravityCallHoldsItsHostsHomeOnlyWhileItRuns(t *testing.T) {
	t.Parallel()
	f := newAntigravityCallFixture(t, domain.AntigravityCallModelList)
	f.host.callFn = func(_ context.Context, req cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error) {
		if req.Home != f.home || req.Operation != cordon.AntigravityModels || !req.RequireProof {
			t.Errorf("call = %+v, want a proved model list on %s", req, f.home.Locator())
		}
		var held *store.HomeReadHeldError
		if err := f.signInAgain(t); !errors.As(err, &held) {
			t.Errorf("a sign-in beside the call = %v, want it refused", err)
		}
		return cordon.AntigravityAnswer{Stdout: []byte("ok")}, nil
	}
	if answer, err := f.call(t); err != nil || string(answer.Stdout) != "ok" {
		t.Fatalf("call = %+v, %v", answer, err)
	}
	if err := f.signInAgain(t); err != nil {
		t.Fatalf("the finished call still holds the home: %v", err)
	}
}

func TestAntigravityCallNeverReachesTheHostWithoutItsApproval(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kinds []domain.AntigravityCallKind
		setup func(*testing.T, *antigravityCallFixture)
		want  error
	}{
		"never approved":     {want: domain.ErrAntigravityCallNotApproved},
		"another kind only":  {kinds: []domain.AntigravityCallKind{domain.AntigravityCallReview}, want: domain.ErrAntigravityCallNotApproved},
		"approval withdrawn": {kinds: []domain.AntigravityCallKind{domain.AntigravityCallModelList}, setup: func(t *testing.T, f *antigravityCallFixture) { f.withdraw(t) }, want: domain.ErrAntigravityCallNotApproved},
		"host declared lost": {
			kinds: []domain.AntigravityCallKind{domain.AntigravityCallModelList},
			setup: func(_ *testing.T, f *antigravityCallFixture) {
				f.gate.lost = func(context.Context) (bool, error) { return true, nil }
			},
		},
		"unproved cordon": {
			kinds: []domain.AntigravityCallKind{domain.AntigravityCallModelList},
			setup: func(_ *testing.T, f *antigravityCallFixture) {
				f.gate.probe = func(context.Context, domain.RunnerBackendClass) error { return errors.New("not declared") }
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAntigravityCallFixture(t, tc.kinds...)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			if _, err := f.call(t); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("call = %v, want a refusal (%v)", err, tc.want)
			}
			if len(f.host.calls) != 0 {
				t.Fatal("a refused call reached the host")
			}
		})
	}
}

func TestAntigravityCallRefusesAHomeAWardSignedIn(t *testing.T) {
	t.Parallel()
	f := newAntigravityCallFixture(t)
	storetest.SignInAntigravity(t, f.st, antigravityTestEnrollment, domain.DaemonHostID, "freeside-google-main-home",
		time.Now().UTC().Add(-time.Minute), domain.AntigravityCallModelList)
	_, err := f.caller.discoverModels(t.Context(), antigravityTestEnrollment, antigravityTestIdentity)
	if !errors.Is(err, cordon.ErrAntigravityHome) || len(f.host.calls) != 0 {
		t.Fatalf("model list on a ward volume = %v after %d host calls, want it refused", err, len(f.host.calls))
	}
}

func TestAntigravityCallDiscardsAnAnswerWhoseApprovalEndedMeanwhile(t *testing.T) {
	t.Parallel()
	f := newAntigravityCallFixture(t, domain.AntigravityCallModelList)
	f.host.callFn = func(context.Context, cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error) {
		f.withdraw(t)
		return cordon.AntigravityAnswer{Stdout: []byte("ok")}, nil
	}
	if answer, err := f.call(t); !errors.Is(err, domain.ErrAntigravityCallNotApproved) || len(answer.Stdout) != 0 {
		t.Fatalf("call = %+v, %v; want the answer discarded", answer, err)
	}
}

func TestASignedOutAntigravityAnswerClosesTheHostWithoutARetry(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]struct {
		answer cordon.AntigravityAnswer
		err    error
	}{
		"the CLI said so":   {answer: cordon.AntigravityAnswer{ExitCode: 1, SignedOut: true}},
		"no stored sign-in": {err: cordon.ErrAntigravitySignedOut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAntigravityCallFixture(t, domain.AntigravityCallModelList)
			f.host.callFn = func(context.Context, cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error) {
				return answer.answer, answer.err
			}
			if _, err := f.call(t); !errors.Is(err, cordon.ErrAntigravitySignedOut) {
				t.Fatalf("call = %v, want signed out", err)
			}
			if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
				return tx.RequireAntigravitySignIn(t.Context(), antigravityTestEnrollment, domain.DaemonHostID, 1)
			}); err == nil {
				t.Fatal("the lapsed sign-in still opens the host")
			}
			if _, err := f.call(t); err == nil || len(f.host.calls) != 1 {
				t.Fatalf("second call = %v after %d host calls, want it refused before the host", err, len(f.host.calls))
			}
		})
	}
}

func TestAnAntigravityCallWhoseEndIsUnprovedKeepsTheHome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		held bool
	}{
		"its end is unproved":        {err: cordon.ErrRunEndUnproven, held: true},
		"the daemon let go of it":    {err: cordon.ErrDetached, held: true},
		"its answer was lost":        {err: fmt.Errorf("%w: %w", cordonhost.ErrAnswerLost, context.Canceled), held: true},
		"its answer made no sense":   {err: cordonhost.ErrProtocol, held: true},
		"it never started":           {err: cordon.ErrNoAntigravityCLI},
		"the host refused its rules": {err: cordon.ErrConformance},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAntigravityCallFixture(t, domain.AntigravityCallModelList)
			f.host.err = tc.err
			if _, err := f.call(t); !errors.Is(err, tc.err) {
				t.Fatalf("call = %v", err)
			}
			var held *store.HomeReadHeldError
			if err := f.signInAgain(t); errors.As(err, &held) != tc.held || (!tc.held && err != nil) {
				t.Fatalf("a sign-in after the call = %v, want it refused %t", err, tc.held)
			}
		})
	}
}
