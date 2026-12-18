package credential

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var codexReviewEpoch = time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

type fakeCalls struct {
	mu    sync.Mutex
	calls []string
}

func testCodexAuth(t *testing.T) (*fakeCalls, CodexAuthConfig, CodexAuthLaunch) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // fixture is a private directory, not a file
		t.Fatal(err)
	}
	auth, err := json.Marshal(map[string]any{
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      "fixture-id-token",
			"access_token":  codexReviewJWT(t, codexReviewEpoch.Add(2*time.Hour)),
			"refresh_token": "",
		},
		"last_refresh": codexReviewEpoch.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(root, "auth.json")
	if err := os.WriteFile(snapshot, auth, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := &fakeCalls{}
	cfg := CodexAuthConfig{
		InputRoot:                root,
		AccessTokenLifetimeFloor: time.Hour,
		AuthStoreLeaser:          &fakeLeaser{rt: calls, volume: snapshot},
		AuthRefresher:            &fakeCodexAuthRefresher{},
		AuthState:                &fakeCodexAuthState{},
		Now:                      func() time.Time { return codexReviewEpoch },
		LeaseDuration:            20 * time.Minute,
		ReleaseTimeout:           2 * time.Minute,
	}
	launch := CodexAuthLaunch{
		WorkflowRunID: "review-1", AuthMode: runnerio.CodexAuthSubscription,
		AuthIdentityID: "codex-reviewer", AuthSnapshot: snapshot,
	}
	return calls, cfg, launch
}

func codexReviewJWT(t *testing.T, expires time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]int64{"exp": expires.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

type fakeLeaser struct {
	rt            *fakeCalls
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
		return fmt.Errorf("%w: fake leaser: caller does not hold the read window", runnerio.ErrLeaseWindowEnded)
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

func wantCheckFailure(t *testing.T, err error, want runnerio.Check) {
	t.Helper()
	var cf *runnerio.ConformanceFailure
	if !errors.As(err, &cf) {
		t.Fatalf("error = %v, want ConformanceFailure", err)
	}
	if cf.Check != want {
		t.Fatalf("Check = %q, want %q (reason: %s)", cf.Check, want, cf.Reason)
	}
	if !errors.Is(err, runnerio.ErrConformance) {
		t.Error("failure does not unwrap to ErrConformance")
	}
}
