package ward

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func testReadHeldHandoffSpec(runID string, holder domain.InvocationID) HandoffSpec {
	hs := testLeasedHandoffSpec()
	hs.RunID = runID
	hs.Agent.CredentialMounts[0].Writable = false
	hs.AuthStoreLease.Holder = holder
	return hs
}

func TestHandoffReadHeldConcurrentHoldersShareIdentity(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	_, l := fx.leased(t)
	b := fx.backend(t)
	first := testReadHeldHandoffSpec("run-read-a", "inv-a")
	second := testReadHeldHandoffSpec("run-read-b", "inv-b")

	var (
		secondResult *HandoffResult
		secondErr    error
		overlapped   bool
	)
	l.onGetRead = func(current domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
		if current.Holder == "inv-a" && !overlapped {
			overlapped = true
			if n := l.liveReadHolds(); n != 1 {
				t.Errorf("live read holds before the second handoff = %d, want 1", n)
			}
			secondResult, secondErr = b.Handoff(context.Background(), second)
		}
		return current, nil
	}

	res, err := b.Handoff(context.Background(), first)
	if err != nil {
		t.Fatalf("first Handoff = %v, want success", err)
	}
	if !overlapped {
		t.Fatal("the second handoff never ran inside the first one's window")
	}
	if secondErr != nil {
		t.Fatalf("second Handoff = %v, want success beside the first read hold", secondErr)
	}
	for _, r := range []*HandoffResult{res, secondResult} {
		if !r.AuthStore.Leased || !r.AuthStore.Shared || r.AuthStore.Fence != 0 {
			t.Errorf("AuthStore = %+v, want a shared read window with no fence", r.AuthStore)
		}
	}
	if n := l.liveReadHolds(); n != 0 {
		t.Errorf("live read holds after both handoffs = %d, want 0", n)
	}
	for _, call := range []string{"lease-acquire identity-fixture", "journal-begin-leased " + first.RunID} {
		if i := fx.rt.callIndex(call); i != -1 {
			t.Errorf("a read-held handoff took the exclusive lease (%q at call %d)", call, i)
		}
	}
	begin := fx.rt.callIndex("journal-begin-read-held " + first.RunID)
	verify := fx.rt.callIndex("read-get identity-fixture")
	start := fx.rt.callIndex("start-container " + namesFor(first.RunID).Agent)
	if begin == -1 || verify == -1 || start == -1 || begin >= verify || verify >= start {
		t.Errorf("call order begin=%d read-get=%d start=%d, want the hold opened and re-verified before the writer", begin, verify, start)
	}
	for _, runID := range []string{first.RunID, second.RunID} {
		rec := j.snapshot(runID)
		if rec == nil || rec.ReadHold == nil || rec.Lease != nil ||
			rec.Outcome == nil || *rec.Outcome != HandoffCompleted {
			t.Errorf("journal record for %s = %+v, want a completed read-held record", runID, rec)
		}
	}
}

func TestHandoffReadHeldSlotModes(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	b := fx.backend(t)
	ctx := context.Background()
	readA := AuthStoreLeaseClaim{AuthIdentityID: "identity-fixture", Holder: "inv-a"}
	readB := AuthStoreLeaseClaim{AuthIdentityID: "identity-fixture", Holder: "inv-b"}

	a := &runState{sharedWindow: true}
	if err := b.acquireAuthStoreReadHold(ctx, readA, a); err != nil {
		t.Fatalf("read A = %v, want nil", err)
	}
	bState := &runState{sharedWindow: true}
	if err := b.acquireAuthStoreReadHold(ctx, readB, bState); err != nil {
		t.Fatalf("read B beside A = %v, want nil", err)
	}
	wantCheckFailure(t, b.acquireAuthStoreReadHold(ctx, readA, &runState{sharedWindow: true}),
		CheckAuthStoreMutationLease)
	wantCheckFailure(t, b.acquireAuthStoreLease(ctx, readA, &runState{}), CheckAuthStoreMutationLease)

	for _, st := range []*runState{a, bState} {
		if problems := b.releaseAuthStoreLease(ctx, st); len(problems) > 0 {
			t.Fatalf("release = %v", problems)
		}
		b.freeLeaseSlot(st)
	}
	exclusive := &runState{}
	if err := b.acquireAuthStoreLease(ctx, readA, exclusive); err != nil {
		t.Fatalf("exclusive after readers left = %v, want nil", err)
	}
	wantCheckFailure(t, b.acquireAuthStoreReadHold(ctx, readB, &runState{sharedWindow: true}),
		CheckAuthStoreMutationLease)
	if !l.lease.HeldAt(fx.cfg.Now()) {
		t.Fatal("exclusive lease is not held")
	}
}

func TestHandoffReadHeldRefusalStopsRun(t *testing.T) {
	t.Parallel()
	errMutating := errors.New("fixture: mutation lease is live")
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	l.onAcquireRead = func(domain.AuthIdentityID, domain.InvocationID, time.Time, time.Time) (domain.AuthStoreReadHold, error) {
		return domain.AuthStoreReadHold{}, errMutating
	}
	_, err := fx.runSpec(t, testReadHeldHandoffSpec("run-read-refused", "inv-a"))
	if !errors.Is(err, errMutating) {
		t.Fatalf("Handoff = %v, want the store refusal", err)
	}
	for _, call := range fx.rt.calls {
		if call == "create-volume "+namesFor("run-read-refused").Workspace {
			t.Fatal("a runtime object was created after the read hold was refused")
		}
	}
}

func TestHandoffReadHeldChangedBeforeStartRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	l.onGetRead = func(current domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
		current.AcquiredAt = current.AcquiredAt.Add(-time.Minute)
		return current, nil
	}
	hs := testReadHeldHandoffSpec("run-read-moved", "inv-a")
	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if i := fx.rt.callIndex("start-container " + namesFor(hs.RunID).Agent); i != -1 {
		t.Errorf("writer started at %d over a changed read window", i)
	}
	if n := l.liveReadHolds(); n != 0 {
		t.Errorf("live read holds after the refusal = %d, want 0", n)
	}
}

type exclusiveOnlyLeaser struct{ AuthStoreLeaser }

func TestHandoffReadHeldWithoutSeamFailsClosed(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	fx.cfg.AuthStoreLeaser = exclusiveOnlyLeaser{l}
	_, err := fx.runSpec(t, testReadHeldHandoffSpec("run-read-noseam", "inv-a"))
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
}

func TestHandoffReadHeldReleaseFailureFailsGate(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	l.onReleaseRead = func(domain.AuthIdentityID, domain.InvocationID, time.Time, time.Time) error {
		return errors.New("fixture: store unavailable")
	}
	_, err := fx.runSpec(t, testReadHeldHandoffSpec("run-read-release", "inv-a"))
	wantCheckFailure(t, err, CheckTeardown)
}

func TestRecoverReadHeldRecordReleasesItsWindow(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	fx.j.leaser = fx.l
	hs := testReadHeldHandoffSpec("run-read-recover", "inv-a")
	digest, err := specDigest(hs)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	hold, err := fx.l.grantRead("identity-fixture", "inv-a", opened, opened.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	fx.j.put(HandoffJournalRecord{
		RunID: hs.RunID, OwnershipToken: testRecoveryToken, SpecDigest: digest, OpenedAt: opened,
		ReadHold: &HandoffJournalReadHold{
			AuthIdentityID: hold.AuthIdentityID, Holder: hold.Holder,
			AcquiredAt: hold.AcquiredAt, ExpiresAt: hold.ExpiresAt,
		},
	})

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if n := fx.l.liveReadHolds(); n != 0 {
		t.Fatalf("live read holds after recovery = %d, want 0", n)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverReadHeldWriterCompleteReportsWindow(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	fx.j.leaser = fx.l
	hs := testReadHeldHandoffSpec("run-read-adopt", "inv-a")
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	hold, err := fx.l.grantRead("identity-fixture", "inv-a", opened, opened.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	fx.putReadHeldRecord(t, hs, hold)
	if err := fx.j.MarkCredentialObserved(context.Background(), hs.RunID, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported || !res.AuthStore.Shared {
		t.Fatalf("result = %+v, want a read-held export", res)
	}
	if !res.AuthStore.AcquiredAt.Equal(hold.AcquiredAt) || !res.AuthStore.ExpiresAt.Equal(hold.ExpiresAt) {
		t.Errorf("recovered window = [%v, %v], want the recorded [%v, %v]",
			res.AuthStore.AcquiredAt, res.AuthStore.ExpiresAt, hold.AcquiredAt, hold.ExpiresAt)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverPreUpgradeLeasedReadOnlyRecord(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testReadHeldHandoffSpec("run-read-legacy", "holder-fixture")
	rec := fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.Lease.AcquiredAt, ExpiresAt: rec.Lease.ExpiresAt,
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if !fx.l.released {
		t.Fatal("the pre-upgrade exclusive lease was not released")
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverReadHoldForWritableMountRefused(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	digest, err := specDigest(hs)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	fx.j.put(HandoffJournalRecord{
		RunID: hs.RunID, OwnershipToken: testRecoveryToken, SpecDigest: digest, OpenedAt: opened,
		ReadHold: &HandoffJournalReadHold{
			AuthIdentityID: hs.AuthStoreLease.AuthIdentityID, Holder: hs.AuthStoreLease.Holder,
			AcquiredAt: opened, ExpiresAt: opened.Add(time.Hour),
		},
	})
	if _, err := fx.recover(t, hs.RunID, hs); !errors.Is(err, ErrInvalidJournalRecord) {
		t.Fatalf("Recover = %v, want %v", err, ErrInvalidJournalRecord)
	}
}

func (fx *recoveryFixture) putReadHeldRecord(t *testing.T, hs HandoffSpec, recorded domain.AuthStoreReadHold) HandoffJournalRecord {
	t.Helper()
	digest, err := specDigest(hs)
	if err != nil {
		t.Fatal(err)
	}
	rec := HandoffJournalRecord{
		RunID: hs.RunID, OwnershipToken: testRecoveryToken, SpecDigest: digest, OpenedAt: recorded.AcquiredAt,
		ReadHold: &HandoffJournalReadHold{
			AuthIdentityID: recorded.AuthIdentityID, Holder: recorded.Holder,
			AcquiredAt: recorded.AcquiredAt, ExpiresAt: recorded.ExpiresAt,
		},
	}
	fx.j.put(rec)
	return rec
}

func TestRecoverReadHeldLaterWindowNeverReleased(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testReadHeldHandoffSpec("run-read-later", "inv-a")
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	fx.putReadHeldRecord(t, hs, domain.AuthStoreReadHold{
		AuthIdentityID: "identity-fixture", Holder: "inv-a", AcquiredAt: opened, ExpiresAt: opened.Add(100 * time.Hour),
	})
	later := opened.Add(30 * time.Minute)
	if _, err := fx.l.grantRead("identity-fixture", "inv-a", later, later.Add(100*time.Hour)); err != nil {
		t.Fatal(err)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if fx.rt.callIndex("read-release identity-fixture") != -1 {
		t.Fatal("recovery released a read window opened after its own record")
	}
	if n := fx.l.liveReadHolds(); n != 1 {
		t.Fatalf("live read holds = %d, want the later window kept", n)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverReadHeldIncoherentRowFailsClosed(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testReadHeldHandoffSpec("run-read-incoherent", "inv-a")
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	recorded := domain.AuthStoreReadHold{
		AuthIdentityID: "identity-fixture", Holder: "inv-a", AcquiredAt: opened, ExpiresAt: opened.Add(100 * time.Hour),
	}
	fx.putReadHeldRecord(t, hs, recorded)
	fx.l.onGetRead = func(current domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
		current.Holder = "inv-other"
		return current, nil
	}
	if _, err := fx.l.grantRead("identity-fixture", "inv-a", opened, recorded.ExpiresAt); err != nil {
		t.Fatal(err)
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover = nil, want the incoherent row refused")
	}
	if fx.rt.callIndex("read-release identity-fixture") != -1 {
		t.Fatal("recovery released a window through an incoherent row")
	}
	if rec := fx.j.snapshot(hs.RunID); rec == nil || rec.Outcome != nil {
		t.Fatalf("journal record = %+v, want it left open for a retry", rec)
	}
}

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
