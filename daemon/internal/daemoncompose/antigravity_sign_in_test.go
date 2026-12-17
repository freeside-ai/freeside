package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type signInFixture struct {
	st      *store.Store
	removed int
}

func (f *signInFixture) signIn(console func(context.Context) (string, error), kinds ...domain.AntigravityCallKind) AntigravitySignIn {
	return AntigravitySignIn{
		Store: f.st, EnrollmentID: antigravityTestEnrollment, Host: domain.DaemonHostID, Home: cordon.NewAntigravityHome(),
		AccountBinding: "acct-" + string(antigravityTestIdentity), CallApproval: kinds,
		AtConsole: console, RemoveNewHome: func() error { f.removed++; return nil },
		Now: func() time.Time { return time.Now().UTC() },
	}
}

func (f *signInFixture) approved(t *testing.T, kind domain.AntigravityCallKind) (generation domain.EnrollmentGeneration, err error) {
	t.Helper()
	err = f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		generation, err = tx.AntigravityCallApproved(t.Context(), antigravityTestEnrollment, domain.DaemonHostID, kind)
		return err
	})
	return generation, err
}

func signedIn(context.Context) (string, error) { return "pro", nil }

func newSignInFixture(t *testing.T, kinds ...domain.AntigravityCallKind) (*signInFixture, cordon.AntigravityHome) {
	t.Helper()
	f := &signInFixture{st: storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})}
	home := seedAntigravityEnrollment(t, f.st, antigravityTestIdentity, antigravityTestEnrollment,
		time.Now().UTC().Add(-time.Hour), kinds...)
	return f, home
}

func TestAntigravitySignInReplacesTheHomeAndTakesItsOwnApproval(t *testing.T) {
	t.Parallel()
	f, old := newSignInFixture(t, domain.AntigravityCallReview)
	signIn := f.signIn(signedIn, domain.AntigravityCallModelList)
	result, err := signIn.Record(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 2 || result.Tier != "pro" || result.ReplacedHome != old.Locator() ||
		result.AuthStoreVolume != signIn.Home.Locator() || f.removed != 0 {
		t.Fatalf("result = %+v, removed %d homes", result, f.removed)
	}
	if generation, err := f.approved(t, domain.AntigravityCallModelList); err != nil || generation.Ordinal != 2 {
		t.Fatalf("new approval = %+v, %v", generation, err)
	}
	if _, err := f.approved(t, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("the replaced sign-in's approval carried over: %v", err)
	}
	if _, err := f.signIn(signedIn).Record(t.Context()); err != nil {
		t.Fatalf("a third sign-in = %v, want the lease released", err)
	}
	if _, err := f.approved(t, domain.AntigravityCallModelList); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("a sign-in with no kinds left an approval: %v", err)
	}
}

func TestAFailedAntigravitySignInEndsTheApprovalAndRecordsNothing(t *testing.T) {
	t.Parallel()
	f, _ := newSignInFixture(t, domain.AntigravityCallReview)
	failed := errors.New("the CLI gave up")
	if _, err := f.signIn(func(context.Context) (string, error) { return "", failed },
		domain.AntigravityCallReview).Record(t.Context()); !errors.Is(err, failed) {
		t.Fatalf("record = %v", err)
	}
	if _, err := f.approved(t, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("approval after a failed sign-in = %v, want it ended", err)
	}
	if result, err := f.signIn(signedIn).Record(t.Context()); err != nil || result.Generation != 2 {
		t.Fatalf("retry = %+v, %v; want the second generation", result, err)
	}
}

func TestAntigravitySignInRemovesTheNewHomeItCannotRecord(t *testing.T) {
	t.Parallel()
	f, _ := newSignInFixture(t)
	signIn := f.signIn(nil, domain.AntigravityCallReview)
	signIn.AtConsole = func(ctx context.Context) (string, error) {
		return "", f.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			lease, err := tx.GetCLIHeldHomeLease(ctx, antigravityTestEnrollment, domain.DaemonHostID)
			if err != nil {
				return err
			}
			return tx.ReleaseCLIHeldHomeLease(ctx, lease.EnrollmentID, lease.ExecutionHostID, lease.Holder, lease.Fence, signIn.Now())
		})
	}
	if _, err := signIn.Record(t.Context()); err == nil || f.removed != 1 {
		t.Fatalf("record without the lease = %v, removed %d homes; want it refused and the home removed", err, f.removed)
	}
	if _, err := f.approved(t, domain.AntigravityCallReview); err == nil {
		t.Fatal("the unrecorded sign-in left an approval")
	}
}

func TestAntigravitySignInRefusesBeforeTheConsole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*testing.T, *signInFixture, *AntigravitySignIn)
		want   error
	}{
		"another account": {
			change: func(_ *testing.T, _ *signInFixture, s *AntigravitySignIn) { s.AccountBinding = "acct-other" },
			want:   domain.ErrAccountBindingMismatch,
		},
		"a Claude enrollment": {change: func(t *testing.T, f *signInFixture, s *AntigravitySignIn) {
			seedUsageEnrollment(t, f.st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, time.Now().UTC())
			s.EnrollmentID = "enroll-claude"
		}},
		"a home a run reads": {
			change: func(t *testing.T, f *signInFixture, _ *AntigravitySignIn) {
				if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
					_, err := tx.AcquireCLIHeldHomeHold(t.Context(), antigravityTestEnrollment, domain.DaemonHostID, 1,
						"review-1", time.Now().UTC(), nil)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		"the home already recorded": {change: func(t *testing.T, f *signInFixture, s *AntigravitySignIn) {
			generation, err := f.approved(t, domain.AntigravityCallReview)
			if err != nil {
				t.Fatal(err)
			}
			if s.Home, err = cordon.ParseAntigravityHome(generation.AuthStoreVolume); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := newSignInFixture(t, domain.AntigravityCallReview)
			signIn := f.signIn(func(context.Context) (string, error) {
				t.Error("a refused sign-in reached the console")
				return "", nil
			})
			tc.change(t, f, &signIn)
			if _, err := signIn.Record(t.Context()); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("record = %v, want a refusal (%v)", err, tc.want)
			}
			if _, err := f.approved(t, domain.AntigravityCallReview); err != nil {
				t.Fatalf("a refused sign-in ended the approval: %v", err)
			}
		})
	}
}
