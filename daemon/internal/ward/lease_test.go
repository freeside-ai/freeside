package ward

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type fakeLeaser struct {
	rt            *fakeRuntime
	lease         domain.AuthStoreMutationLease
	released      bool
	volume        string
	identity      domain.AuthIdentity
	holders       []domain.InvocationID
	volumeHolders []domain.InvocationID
	releaseCtxErr error

	onAcquire func(id domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	onGet     func(current domain.AuthStoreMutationLease) (domain.AuthStoreMutationLease, error)
	onRenew   func(current domain.AuthStoreMutationLease, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	onRelease func(id domain.AuthIdentityID, holder domain.InvocationID, fence int64, releasedAt time.Time) error
	onVolume  func(id domain.AuthIdentityID) (string, error)

	readMu        sync.Mutex
	readHolds     map[domain.InvocationID]domain.AuthStoreReadHold
	readReleased  map[domain.InvocationID]bool
	onAcquireRead func(id domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time) (domain.AuthStoreReadHold, error)
	onGetRead     func(current domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error)
	onReleaseRead func(id domain.AuthIdentityID, holder domain.InvocationID, acquiredAt, releasedAt time.Time) error
}

func (l *fakeLeaser) grantRead(
	id domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreReadHold, error) {
	l.readMu.Lock()
	defer l.readMu.Unlock()
	if !l.released && l.lease.AuthIdentityID == id && l.lease.HeldAt(now) {
		return domain.AuthStoreReadHold{}, errors.New("fake leaser: mutation lease is live")
	}
	if current, ok := l.readHolds[holder]; ok && !l.readReleased[holder] && current.HeldAt(now) {
		return domain.AuthStoreReadHold{}, errors.New("fake leaser: holder already holds a live read window")
	}
	hold := domain.AuthStoreReadHold{AuthIdentityID: id, Holder: holder, AcquiredAt: now, ExpiresAt: expiresAt}
	if l.readHolds == nil {
		l.readHolds = map[domain.InvocationID]domain.AuthStoreReadHold{}
		l.readReleased = map[domain.InvocationID]bool{}
	}
	l.readHolds[holder] = hold
	delete(l.readReleased, holder)
	return hold, nil
}

func (l *fakeLeaser) liveReadHolds() int {
	l.readMu.Lock()
	defer l.readMu.Unlock()
	n := 0
	for holder := range l.readHolds {
		if !l.readReleased[holder] {
			n++
		}
	}
	return n
}

func (l *fakeLeaser) AcquireRead(_ context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreReadHold, error) {
	l.recordCall("read-acquire " + string(id))
	if l.onAcquireRead != nil {
		return l.onAcquireRead(id, holder, now, expiresAt)
	}
	return l.grantRead(id, holder, now, expiresAt)
}

func (l *fakeLeaser) GetRead(
	_ context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
) (domain.AuthStoreReadHold, error) {
	l.recordCall("read-get " + string(id))
	l.readMu.Lock()
	current, ok := l.readHolds[holder]
	if ok && l.readReleased[holder] {
		released := current.AcquiredAt
		current.ReleasedAt = &released
	}
	l.readMu.Unlock()
	if l.onGetRead != nil {
		return l.onGetRead(current)
	}
	if !ok {
		return domain.AuthStoreReadHold{}, errors.New("fake leaser: no read hold for holder")
	}
	return current, nil
}

func (l *fakeLeaser) ReleaseRead(_ context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	acquiredAt, releasedAt time.Time,
) error {
	l.recordCall("read-release " + string(id))
	if l.onReleaseRead != nil {
		return l.onReleaseRead(id, holder, acquiredAt, releasedAt)
	}
	l.readMu.Lock()
	defer l.readMu.Unlock()
	current, ok := l.readHolds[holder]
	if !ok || current.AuthIdentityID != id || !current.AcquiredAt.Equal(acquiredAt) {
		return fmt.Errorf("%w: fake leaser: caller does not hold the read window", ErrLeaseWindowEnded)
	}
	l.readReleased[holder] = true
	return nil
}

func (l *fakeLeaser) GetIdentity(
	_ context.Context, id domain.AuthIdentityID,
) (domain.AuthIdentity, error) {
	l.recordCall("identity-get " + string(id))
	if l.identity.ID != "" {
		return l.identity, nil
	}
	store := l.volume
	if store == "" {
		store = "provider-cred"
	} else if filepath.IsAbs(store) {
		if resolved, err := filepath.EvalSymlinks(store); err == nil {
			store = resolved
		}
	}
	return domain.AuthIdentity{
		ID: id, Provider: "openai", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: store, RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true},
	}, nil
}

func (l *fakeLeaser) recordCall(s string) {
	if l.rt == nil {
		return
	}
	l.rt.mu.Lock()
	defer l.rt.mu.Unlock()
	l.rt.calls = append(l.rt.calls, s)
}

func (l *fakeLeaser) AuthStoreVolume(
	_ context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
) (string, error) {
	l.volumeHolders = append(l.volumeHolders, holder)
	l.recordCall("identity-volume " + string(id))
	if l.onVolume != nil {
		return l.onVolume(id)
	}
	if l.volume == "" {
		return "provider-cred", nil
	}
	return l.volume, nil
}

func (l *fakeLeaser) Acquire(_ context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	l.recordCall("lease-acquire " + string(id))
	l.holders = append(l.holders, holder)
	if l.onAcquire != nil {
		return l.onAcquire(id, holder, now, expiresAt)
	}
	if l.liveReadHolds() > 0 {
		return domain.AuthStoreMutationLease{}, errors.New("fake leaser: a read hold is live")
	}
	l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: id, Holder: holder, Fence: 1,
		AcquiredAt: now, ExpiresAt: expiresAt,
	}
	return l.lease, nil
}

func (l *fakeLeaser) Get(_ context.Context, id domain.AuthIdentityID) (domain.AuthStoreMutationLease, error) {
	l.recordCall("lease-get " + string(id))
	if l.onGet != nil {
		return l.onGet(l.lease)
	}
	return l.lease, nil
}

func (l *fakeLeaser) Renew(
	_ context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	fence int64, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	l.recordCall("lease-renew " + string(id))
	if l.onRenew != nil {
		return l.onRenew(l.lease, now, expiresAt)
	}
	if id != l.lease.AuthIdentityID || holder != l.lease.Holder || fence != l.lease.Fence ||
		!l.lease.HeldAt(now) {
		return domain.AuthStoreMutationLease{}, errors.New("fake leaser: caller cannot renew the lease")
	}
	l.lease.ExpiresAt = expiresAt
	return l.lease, nil
}

func (l *fakeLeaser) WithHeldLeaseMutation(
	_ context.Context, expected domain.AuthStoreMutationLease,
	now func() time.Time, mutation func() error,
) error {
	l.recordCall("lease-mutate " + string(expected.AuthIdentityID))
	current := l.lease
	if l.onGet != nil {
		var err error
		current, err = l.onGet(current)
		if err != nil {
			return err
		}
	}
	checkedAt := now()
	if expected.Validate() != nil || !expected.HeldAt(checkedAt) ||
		current.AuthIdentityID != expected.AuthIdentityID || current.Holder != expected.Holder ||
		current.Fence != expected.Fence || !current.AcquiredAt.Equal(expected.AcquiredAt) ||
		!current.ExpiresAt.Equal(expected.ExpiresAt) || !current.HeldAt(checkedAt) {
		return errors.New("fake leaser: caller cannot mutate under the lease")
	}
	return mutation()
}

func (l *fakeLeaser) Release(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	fence int64, releasedAt time.Time,
) error {
	l.recordCall("lease-release " + string(id))
	l.releaseCtxErr = ctx.Err()
	if l.onRelease != nil {
		return l.onRelease(id, holder, fence, releasedAt)
	}
	if id != l.lease.AuthIdentityID || holder != l.lease.Holder || fence != l.lease.Fence {
		return errors.New("fake leaser: caller does not hold the lease")
	}
	l.released = true
	return nil
}

func (fx *handoffFixture) leased(t *testing.T) (HandoffSpec, *fakeLeaser) {
	t.Helper()
	base := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	fx.cfg.Now = func() time.Time { return base }
	l := &fakeLeaser{rt: fx.rt}
	fx.cfg.AuthStoreLeaser = l
	if j, ok := fx.cfg.Journal.(*fakeJournal); ok {
		j.leaser = l
	}
	return testLeasedHandoffSpec(), l
}

func (fx *handoffFixture) runSpec(t *testing.T, hs HandoffSpec) (*HandoffResult, error) {
	t.Helper()
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	return res, err
}

func TestHandoffLeasedLifecycle(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)

	if _, err := fx.runSpec(t, hs); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	if !l.released {
		t.Error("lease was not released")
	}
	acquire := fx.rt.callIndex("lease-acquire identity-fixture")
	get := fx.rt.callIndex("lease-get identity-fixture")
	release := fx.rt.callIndex("lease-release identity-fixture")
	firstObject := fx.rt.callIndex("create-volume " + names.Workspace)
	start := fx.rt.callIndex("start-container " + names.Agent)
	switch {
	case acquire == -1 || get == -1 || release == -1:
		t.Fatalf("lease calls missing: acquire=%d get=%d release=%d", acquire, get, release)
	case firstObject != -1 && acquire > firstObject:
		t.Errorf("lease acquired at %d, after the first runtime object at %d", acquire, firstObject)
	case start != -1 && get > start:
		t.Errorf("lease re-verified at %d, after the writer started at %d", get, start)
	case release < start:
		t.Errorf("lease released at %d, before the writer started at %d", release, start)
	}
	fx.assertReaped(t)
}

func TestHandoffLeasedNilLeaserFailsClosed(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, _ := fx.leased(t)
	fx.cfg.AuthStoreLeaser = nil

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if n := len(fx.rt.calls); n != 0 {
		t.Errorf("runtime saw %d calls before the lease refusal; want none (calls: %v)", n, fx.rt.calls)
	}
}

func TestHandoffLeasedAcquireRefusalStopsRun(t *testing.T) {
	t.Parallel()
	errHeld := errors.New("fixture: lease held by another holder")
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	l.onAcquire = func(domain.AuthIdentityID, domain.InvocationID, time.Time, time.Time) (domain.AuthStoreMutationLease, error) {
		return domain.AuthStoreMutationLease{}, errHeld
	}

	_, err := fx.runSpec(t, hs)
	if !errors.Is(err, errHeld) {
		t.Fatalf("Handoff error = %v, want the store refusal reachable via errors.Is", err)
	}
	if errors.Is(err, ErrConformance) {
		t.Error("store refusal was converted into a conformance failure; it must stay an operational error")
	}
	for _, c := range fx.rt.calls {
		if c == "identity-volume identity-fixture" || c == "lease-acquire identity-fixture" {
			continue
		}
		t.Errorf("runtime call %q happened despite the acquire refusal", c)
	}
}

func TestHandoffLeasedWrongBoundVolumeRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	l.volume = "other-provider-cred"

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if fx.rt.callIndex("lease-acquire identity-fixture") != -1 {
		t.Error("lease acquired despite the identity-to-volume mismatch")
	}
	for _, call := range fx.rt.calls {
		if call != "identity-volume identity-fixture" {
			t.Errorf("call %q happened after the binding refusal", call)
		}
	}
	if !slices.Equal(l.volumeHolders, []domain.InvocationID{hs.AuthStoreLease.Holder}) {
		t.Errorf("volume looked up for holders %v, want the lease claim's holder %q",
			l.volumeHolders, hs.AuthStoreLease.Holder)
	}
}

func TestHandoffLeasedShortWindowRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)
	l.onAcquire = func(id domain.AuthIdentityID, holder domain.InvocationID, now, _ time.Time) (domain.AuthStoreMutationLease, error) {
		return domain.AuthStoreMutationLease{
			AuthIdentityID: id, Holder: holder, Fence: 1,
			AcquiredAt: now, ExpiresAt: now.Add(time.Second),
		}, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if i := fx.rt.callIndex("create-volume " + names.Workspace); i != -1 {
		t.Error("workspace volume was created despite the short lease window")
	}
	if fx.rt.callIndex("lease-release identity-fixture") == -1 {
		t.Error("the refused short window was never released")
	}
}

func TestHandoffLeasedConvergedWindowRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)
	l.onAcquire = func(id domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error) {
		return domain.AuthStoreMutationLease{
			AuthIdentityID: id, Holder: holder, Fence: 1,
			AcquiredAt: now.Add(-time.Minute), ExpiresAt: expiresAt.Add(time.Hour),
		}, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if fx.rt.callIndex("create-volume "+names.Workspace) != -1 {
		t.Error("workspace volume was created despite the converged window")
	}
}

func TestHandoffLeasedInProcessSlotSerializesIdentity(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	_ = l
	b := fx.backend(t)
	claim := AuthStoreLeaseClaim{AuthIdentityID: "identity-fixture", Holder: "holder-fixture"}
	ctx := context.Background()

	first := &runState{}
	if err := b.acquireAuthStoreLease(ctx, claim, first); err != nil {
		t.Fatalf("first acquire = %v, want nil", err)
	}
	second := &runState{}
	err := b.acquireAuthStoreLease(ctx, claim, second)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)

	b.freeLeaseSlot(first)
	third := &runState{}
	if err := b.acquireAuthStoreLease(ctx, claim, third); err != nil {
		t.Fatalf("acquire after the slot freed = %v, want nil", err)
	}
}

func TestHandoffLeasedWrongIdentityRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	l.onAcquire = func(_ domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error) {
		return domain.AuthStoreMutationLease{
			AuthIdentityID: "other-identity", Holder: holder, Fence: 1,
			AcquiredAt: now, ExpiresAt: expiresAt,
		}, nil
	}
	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
}

func TestHandoffLeasedTakeoverRefusesWriterStart(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)
	l.onGet = func(current domain.AuthStoreMutationLease) (domain.AuthStoreMutationLease, error) {
		current.Fence++
		current.Holder = "usurper"
		return current, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if fx.rt.callIndex("start-container "+names.Agent) != -1 {
		t.Fatal("writer started after the lease was taken over")
	}
	fx.assertReaped(t)
}

func TestHandoffLeasedReVerifyRowRegated(t *testing.T) {
	t.Parallel()
	cases := map[string]func(domain.AuthStoreMutationLease) domain.AuthStoreMutationLease{
		"malformed": func(cur domain.AuthStoreMutationLease) domain.AuthStoreMutationLease {
			cur.AcquiredAt = time.Time{}
			return cur
		},
		"other-identity": func(cur domain.AuthStoreMutationLease) domain.AuthStoreMutationLease {
			cur.AuthIdentityID = "other-identity"
			return cur
		},
		"moved-window": func(cur domain.AuthStoreMutationLease) domain.AuthStoreMutationLease {
			cur.AcquiredAt = cur.AcquiredAt.Add(-time.Hour)
			return cur
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			hs, l := fx.leased(t)
			names := namesFor(hs.RunID)
			l.onGet = func(current domain.AuthStoreMutationLease) (domain.AuthStoreMutationLease, error) {
				return mutate(current), nil
			}

			_, err := fx.runSpec(t, hs)
			wantCheckFailure(t, err, CheckAuthStoreMutationLease)
			if fx.rt.callIndex("start-container "+names.Agent) != -1 {
				t.Fatal("writer started over an untrusted re-read lease row")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffLeasedExpiredBeforeStartRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)
	l.onGet = func(current domain.AuthStoreMutationLease) (domain.AuthStoreMutationLease, error) {
		released := current.AcquiredAt
		current.ReleasedAt = &released
		return current, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if fx.rt.callIndex("start-container "+names.Agent) != -1 {
		t.Fatal("writer started under a lapsed lease")
	}
	fx.assertReaped(t)
}

func TestReleaseAuthStoreLeaseDetachesFromCancelledContext(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	_, l := fx.leased(t)
	b := fx.backend(t)
	l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: "identity-fixture", Holder: "holder-fixture", Fence: 1,
		AcquiredAt: time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC),
		ExpiresAt:  time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC),
	}
	st := &runState{leaseHeld: true, lease: l.lease}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if problems := b.releaseAuthStoreLease(ctx, st); len(problems) != 0 {
		t.Fatalf("release under a cancelled context reported %v", problems)
	}
	if !l.released {
		t.Fatal("release never reached the store")
	}
	if l.releaseCtxErr != nil {
		t.Fatalf("Release observed context error %v; the release must run detached", l.releaseCtxErr)
	}
}

func TestHandoffLeasedReleaseFailureFailsGate(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	l.onRelease = func(domain.AuthIdentityID, domain.InvocationID, int64, time.Time) error {
		return errors.New("fixture: release refused")
	}

	res, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("release failure still delivered a result")
	}
	fx.assertReaped(t)
}

func TestHandoffLeasedPreflightRefusalOpensNoWindow(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	hs.Agent.CredentialMounts = append(hs.Agent.CredentialMounts,
		CredentialMount{
			Volume: "collide", Target: fx.cfg.withDefaults().WorkspaceTarget,
			Manifest: CredentialManifestOpaque,
		})

	_, err := fx.runSpec(t, hs)
	if err == nil {
		t.Fatal("Handoff succeeded; fixture meant to fail preflight")
	}
	if l.lease.AuthIdentityID != "" || l.released {
		t.Errorf("preflight refusal touched the lease: lease=%+v released=%v", l.lease, l.released)
	}
}

func TestHandoffLeasedMutationAttested(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, _ := fx.leased(t)
	names := namesFor(hs.RunID)
	vol := hs.Agent.CredentialMounts[0].Volume
	fx.rt.onStart = func(id string) error {
		if id == names.Agent {
			fx.rt.credState[vol] = "mutated-by-writer"
		}
		return nil
	}

	res, err := fx.runSpec(t, hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	obs := res.AuthStore
	if !obs.Leased || !obs.Mutated {
		t.Errorf("AuthStore = %+v, want Leased and Mutated", obs)
	}
	if obs.PreDigest == obs.PostDigest {
		t.Error("digests are equal despite the mutation")
	}
	if !sha256HexPattern.MatchString(obs.PreDigest) || !sha256HexPattern.MatchString(obs.PostDigest) {
		t.Errorf("digests are not tree-digest shaped: pre=%q post=%q", obs.PreDigest, obs.PostDigest)
	}
	if obs.AuthIdentityID != "identity-fixture" || obs.Holder != "holder-fixture" || obs.Fence != 1 {
		t.Errorf("AuthStore identity fields = %+v, want the acquired lease's", obs)
	}
	fx.assertReaped(t)
}

func TestHandoffLeasedUnchangedStoreAttestedUnmutated(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, _ := fx.leased(t)

	res, err := fx.runSpec(t, hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	obs := res.AuthStore
	if !obs.Leased || obs.Mutated {
		t.Errorf("AuthStore = %+v, want Leased and not Mutated", obs)
	}
	if obs.PreDigest != obs.PostDigest || obs.PreDigest == "" {
		t.Errorf("digests: pre=%q post=%q, want equal and non-empty", obs.PreDigest, obs.PostDigest)
	}
	fx.assertReaped(t)
}

func TestHandoffNonLeasedZeroAuthStoreObservation(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	res, err := fx.run(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	if res.AuthStore != (AuthStoreObservation{}) {
		t.Errorf("AuthStore = %+v, want zero", res.AuthStore)
	}
	names := namesFor(testHandoffSpec().RunID)
	for _, id := range []string{names.CredObsPre, names.CredObsPost} {
		if fx.rt.callIndex("create-container "+id) != -1 {
			t.Errorf("credential observer %q ran on a non-leased handoff", id)
		}
	}
}

func TestHandoffLeasedTamperedCredProofRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, _ := fx.leased(t)
	names := namesFor(hs.RunID)
	fx.rt.observerProof = func(id string, proof []byte) []byte {
		if id == names.CredObsPre {
			return credProofFor("0000feedbeef0000feedbeef0000feed", credStateDigest("forged"))
		}
		return proof
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	fx.assertReaped(t)
}

func TestHandoffLeasedRuntimeReadOnlyLeasedMountRefused(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, _ := fx.leased(t)
	names := namesFor(hs.RunID)
	target := hs.writableCredentialTarget()
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent {
			for i, m := range rep.Mounts {
				if m.Target == target {
					rep.Mounts[i].ReadOnly = true
				}
			}
		}
		return rep, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckCredentialSeparation)
	if fx.rt.callIndex("start-container "+names.Agent) != -1 {
		t.Fatal("writer started with a diverged mount topology")
	}
	fx.assertReaped(t)
}

func TestHandoffLeasedWriterSurvivalKeepsLease(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)
	started := false
	fx.rt.onStart = func(id string) error {
		if id == names.Agent {
			started = true
		}
		return nil
	}
	fx.rt.onStop = func(id string) error {
		if id == names.Agent {
			return errors.New("fixture: stop refused")
		}
		return nil
	}
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent && started {
			rep.State = StateRunning
		}
		return rep, nil
	}
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id == names.Agent {
			return true, nil
		}
		return false, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckWriterTermination)
	if err == nil || !strings.Contains(err.Error(), "kept held") {
		t.Errorf("error does not record the kept-held lease: %v", err)
	}
	if l.released {
		t.Fatal("lease released while the writer's absence was unproven")
	}
	if fx.rt.callIndex("lease-release identity-fixture") != -1 {
		t.Error("release was attempted despite the surviving writer")
	}
}

func TestHandoffLeasedTargetCoveringProofPathRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/handoff-cred.txt", "/handoff-cred.txt/store", "/handoff-cred.txt/nested-under-proof"} {
		t.Run(target, func(t *testing.T) {
			fx := newHandoffFixture(t)
			hs, _ := fx.leased(t)
			switch target {
			case "/handoff-cred.txt/store":
				fx.cfg.CredProofPath = "/handoff-cred.txt/store/proof.txt"
				hs.Agent.CredentialMounts[0].Target = "/handoff-cred.txt/store"
			default:
				hs.Agent.CredentialMounts[0].Target = target
			}

			_, err := fx.runSpec(t, hs)
			if !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Fatalf("Handoff = %v, want ErrInvalidHandoffSpec", err)
			}
			if len(fx.rt.calls) != 0 {
				t.Errorf("runtime saw calls before the refusal: %v", fx.rt.calls)
			}
			if fx.rt.callIndex("lease-acquire identity-fixture") != -1 {
				t.Error("lease acquired despite the covered proof path")
			}
		})
	}
}

func TestHandoffRefusedBeforeAnyObjectStillReleasesAHeldWindow(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	names := namesFor(hs.RunID)
	l.onAcquire = func(id domain.AuthIdentityID, holder domain.InvocationID, now, _ time.Time) (domain.AuthStoreMutationLease, error) {
		l.lease = domain.AuthStoreMutationLease{
			AuthIdentityID: id, Holder: holder, Fence: 1,
			AcquiredAt: now, ExpiresAt: now.Add(time.Second),
		}
		return l.lease, nil
	}
	releases := 0
	l.onRelease = func(domain.AuthIdentityID, domain.InvocationID, int64, time.Time) error {
		releases++
		if releases == 1 {
			return errors.New("fixture: first release refused")
		}
		l.released = true
		return nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if fx.rt.callIndex("create-volume "+names.Workspace) != -1 {
		t.Fatal("workspace volume was created despite the short lease window")
	}
	if releases != 2 || !l.released {
		t.Fatalf("release attempts = %d, released = %v; want teardown to retry the held window", releases, l.released)
	}
}

func TestHandoffFailedLeasedRunFreesItsIdentityForTheNextRun(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs, l := fx.leased(t)
	b := fx.backend(t)
	l.onAcquire = func(id domain.AuthIdentityID, holder domain.InvocationID, now, _ time.Time) (domain.AuthStoreMutationLease, error) {
		l.lease = domain.AuthStoreMutationLease{
			AuthIdentityID: id, Holder: holder, Fence: 1,
			AcquiredAt: now, ExpiresAt: now.Add(time.Second),
		}
		return l.lease, nil
	}

	_, err := b.Handoff(context.Background(), hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)

	l.onAcquire = nil
	l.released = false
	res, err := b.Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("second Handoff on the same identity = %v, want success once the failed run freed its slot", err)
	}
	fx.assertReaped(t)
}
