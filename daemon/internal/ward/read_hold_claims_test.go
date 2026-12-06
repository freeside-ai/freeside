package ward

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type readHoldReleaseContextLeaser struct {
	*fakeLeaser
	releaseCtxErr error
}

func (l *readHoldReleaseContextLeaser) ReleaseRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	acquiredAt, releasedAt time.Time,
) error {
	l.releaseCtxErr = ctx.Err()
	return l.fakeLeaser.ReleaseRead(ctx, id, holder, acquiredAt, releasedAt)
}

func TestReadHeldHandoffReservesTheSlotBeforeItOpensTheJournal(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.journalled()
	fx.leased(t)
	b := fx.backend(t)
	hs := testReadHeldHandoffSpec("run-read-slot", "inv-a")
	if err := b.reserveAuthStoreLeaseSlot(*hs.AuthStoreLease, &runState{sharedWindow: true}); err != nil {
		t.Fatal(err)
	}
	_, err := b.Handoff(context.Background(), hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if i := fx.rt.callIndex("journal-begin-read-held " + hs.RunID); i != -1 {
		t.Errorf("a refused slot still opened the journal at call %d: %q", i, fx.rt.calls)
	}
}

func TestReadHeldHandoffLeavesTheRecordOpenWhenTheReturnedHoldFailsTrust(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	_, l := fx.leased(t)
	l.onAcquireRead = func(id domain.AuthIdentityID, _ domain.InvocationID, now, expiresAt time.Time) (domain.AuthStoreReadHold, error) {
		return domain.AuthStoreReadHold{AuthIdentityID: id, Holder: "inv-other", AcquiredAt: now, ExpiresAt: expiresAt}, nil
	}
	hs := testReadHeldHandoffSpec("run-read-untrusted", "inv-a")
	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if rec := j.snapshot(hs.RunID); rec == nil || rec.Outcome != nil {
		t.Fatalf("journal record = %+v, want it left open for recovery", rec)
	}
}

func TestReadHoldAcceptanceRefusesAWindowThatIsNotExactlyThisAcquisition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reshape func(l *fakeLeaser, hold domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error)
	}{
		{"another-identity", func(_ *fakeLeaser, hold domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
			hold.AuthIdentityID = "identity-other"
			return hold, nil
		}},
		{"another-holder", func(_ *fakeLeaser, hold domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
			hold.Holder = "inv-other"
			return hold, nil
		}},
		{"released", func(_ *fakeLeaser, hold domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
			released := hold.AcquiredAt
			hold.ReleasedAt = &released
			return hold, nil
		}},
		{"earlier-acquisition", func(_ *fakeLeaser, hold domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
			hold.AcquiredAt = hold.AcquiredAt.Add(-time.Minute)
			return hold, nil
		}},
		{"short-of-the-budget", func(l *fakeLeaser, hold domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
			return l.grantRead(hold.AuthIdentityID, hold.Holder, hold.AcquiredAt, hold.ExpiresAt.Add(-time.Minute))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			_, l := fx.leased(t)
			l.onAcquireRead = func(id domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time) (domain.AuthStoreReadHold, error) {
				return tc.reshape(l, domain.AuthStoreReadHold{AuthIdentityID: id, Holder: holder, AcquiredAt: now, ExpiresAt: expiresAt})
			}
			b := fx.backend(t)
			claim := AuthStoreLeaseClaim{AuthIdentityID: "identity-fixture", Holder: "inv-a"}
			wantCheckFailure(t, b.acquireAuthStoreReadHold(context.Background(), claim, &runState{sharedWindow: true}),
				CheckAuthStoreMutationLease)
			if n := l.liveReadHolds(); n != 0 {
				t.Errorf("live read holds after the refusal = %d, want the run's own window released", n)
			}
		})
	}
}

func TestReadHoldReverifyRefusesAWindowThatEndedOrMovedBeforeTheWriter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, l *fakeLeaser, now time.Time) domain.AuthStoreReadHold
		refused bool
	}{
		{"unchanged", func(t *testing.T, l *fakeLeaser, now time.Time) domain.AuthStoreReadHold {
			return readHoldClaimsGrant(t, l, now, now.Add(time.Hour))
		}, false},
		{"released", func(t *testing.T, l *fakeLeaser, now time.Time) domain.AuthStoreReadHold {
			hold := readHoldClaimsGrant(t, l, now, now.Add(time.Hour))
			if err := l.ReleaseRead(context.Background(), hold.AuthIdentityID, hold.Holder, hold.AcquiredAt, now); err != nil {
				t.Fatal(err)
			}
			return hold
		}, true},
		{"expired", func(t *testing.T, l *fakeLeaser, now time.Time) domain.AuthStoreReadHold {
			return readHoldClaimsGrant(t, l, now.Add(-2*time.Hour), now.Add(-time.Hour))
		}, true},
		{"expiry-moved", func(t *testing.T, l *fakeLeaser, now time.Time) domain.AuthStoreReadHold {
			hold := readHoldClaimsGrant(t, l, now, now.Add(time.Hour))
			l.onGetRead = func(current domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
				current.ExpiresAt = current.ExpiresAt.Add(time.Hour)
				return current, nil
			}
			return hold
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			_, l := fx.leased(t)
			hold := tc.arrange(t, l, fx.cfg.Now())
			err := fx.backend(t).verifyAuthStoreReadHoldLive(context.Background(), &runState{sharedWindow: true, readHold: hold})
			if !tc.refused {
				if err != nil {
					t.Fatalf("re-verify of the acquired live window = %v", err)
				}
				return
			}
			wantCheckFailure(t, err, CheckAuthStoreMutationLease)
		})
	}
}

func readHoldClaimsGrant(t *testing.T, l *fakeLeaser, acquiredAt, expiresAt time.Time) domain.AuthStoreReadHold {
	t.Helper()
	hold, err := l.grantRead("identity-fixture", "inv-a", acquiredAt, expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	return hold
}

func TestReadHoldReleaseOutlivesTheRunContextAndTreatsAnEndedWindowAsReleased(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		t.Run(map[bool]string{false: "canceled-run", true: "window-ended"}[ended], func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			_, l := fx.leased(t)
			leaser := &readHoldReleaseContextLeaser{fakeLeaser: l}
			fx.cfg.AuthStoreLeaser = leaser
			now := fx.cfg.Now()
			hold := readHoldClaimsGrant(t, l, now, now.Add(time.Hour))
			if ended {
				l.onReleaseRead = func(domain.AuthIdentityID, domain.InvocationID, time.Time, time.Time) error {
					return fmt.Errorf("%w: window replaced", ErrLeaseWindowEnded)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			st := &runState{sharedWindow: true, readHold: hold, leaseHeld: true}
			if problems := fx.backend(t).releaseAuthStoreReadHold(ctx, st); len(problems) != 0 {
				t.Fatalf("release problems = %q, want none", problems)
			}
			if st.leaseHeld {
				t.Error("release left the window marked held")
			}
			if leaser.releaseCtxErr != nil {
				t.Errorf("release ran on a context already ended: %v", leaser.releaseCtxErr)
			}
			if !ended && l.liveReadHolds() != 0 {
				t.Error("a canceled run's release left its window live")
			}
		})
	}
}
