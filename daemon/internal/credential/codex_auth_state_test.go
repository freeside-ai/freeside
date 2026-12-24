package credential_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type codexStoreAdapters struct {
	Leaser     *credential.StoreLeaser
	AuthState  *credential.CodexAuthStore
	Enrollment *credential.CodexEnrollmentJournal
}

func newCodexStoreAdapters(st *store.Store) codexStoreAdapters {
	authState := credential.NewCodexAuthStore(st, time.Now)
	return codexStoreAdapters{
		Leaser: credential.NewStoreLeaser(st), AuthState: authState,
		Enrollment: credential.NewCodexEnrollmentJournal(st, authState),
	}
}

func TestLeaserHeldMutationBlocksExpiredTakeoverUntilFilesystemMutationReturns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, path, store.Options{})
	at := time.Date(2026, 8, 11, 20, 0, 0, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "codex-atomic-mutation", Provider: "openai", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "codex-auth", RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true},
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatal(err)
	}
	adapters := newCodexStoreAdapters(st)
	contenderStore := storetest.Open(t, path, store.Options{})
	contenderAdapters := newCodexStoreAdapters(contenderStore)
	lease, err := adapters.Leaser.Acquire(
		ctx, identity.ID, "holder-a", at, at.Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	releaseMutation := make(chan struct{})
	mutationDone := make(chan error, 1)
	go func() {
		mutationDone <- adapters.Leaser.WithHeldLeaseMutation(
			ctx, lease, func() time.Time { return at.Add(30 * time.Second) }, func() error {
				close(entered)
				<-releaseMutation
				return nil
			},
		)
	}()
	<-entered
	type acquireResult struct {
		lease domain.AuthStoreMutationLease
		err   error
	}
	takeoverDone := make(chan acquireResult, 1)
	takeoverStarted := make(chan struct{})
	go func() {
		close(takeoverStarted)
		now := at.Add(2 * time.Minute)
		next, err := contenderAdapters.Leaser.Acquire(
			ctx, identity.ID, "holder-b", now, now.Add(time.Minute),
		)
		takeoverDone <- acquireResult{lease: next, err: err}
	}()
	<-takeoverStarted
	select {
	case result := <-takeoverDone:
		t.Fatalf("successor entered held filesystem mutation: lease %+v, error %v", result.lease, result.err)
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseMutation)
	if err := <-mutationDone; err != nil {
		t.Fatal(err)
	}
	result := <-takeoverDone
	if result.err != nil || result.lease.Holder != "holder-b" || result.lease.Fence != lease.Fence+1 {
		t.Fatalf("successor after mutation = %+v, %v", result.lease, result.err)
	}
	staleMutationRan := false
	if err := adapters.Leaser.WithHeldLeaseMutation(
		ctx, lease, func() time.Time { return at.Add(2 * time.Minute) }, func() error {
			staleMutationRan = true
			return nil
		},
	); !errors.Is(err, runnerio.ErrLeaseWindowEnded) || staleMutationRan {
		t.Fatalf("stale mutation = ran %t, error %v", staleMutationRan, err)
	}
}

func TestLeaserExcludesConcurrentHolderAndMapsEndedWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "auth-1", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatalf("RecordAuthIdentity: %v", err)
	}
	adapters := newCodexStoreAdapters(st)
	lease, err := adapters.Leaser.Acquire(ctx, identity.ID, "inv-1", at, at.Add(time.Minute))
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if _, err := adapters.Leaser.Acquire(
		ctx, identity.ID, "inv-2", at.Add(time.Second), at.Add(2*time.Minute),
	); !errors.Is(err, store.ErrLeaseHeld) {
		t.Fatalf("concurrent holder acquire = %v, want %v", err, store.ErrLeaseHeld)
	}
	err = adapters.Leaser.Release(
		ctx, identity.ID, lease.Holder, lease.Fence, lease.ExpiresAt.Add(time.Second),
	)
	if !errors.Is(err, runnerio.ErrLeaseWindowEnded) {
		t.Fatalf("late release = %v, want %v", err, runnerio.ErrLeaseWindowEnded)
	}
}

func TestLeaserMapsAWindowNoLongerHeldToTheEndedSentinel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "auth-1", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatal(err)
	}
	adapters := newCodexStoreAdapters(st)
	first, err := adapters.Leaser.Acquire(ctx, identity.ID, "inv-1", at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	takeover := at.Add(2 * time.Minute)
	if _, err := adapters.Leaser.Acquire(ctx, identity.ID, "inv-2", takeover, takeover.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(
		ctx, identity.ID, "inv-1", first.Fence, takeover.Add(time.Second),
	); !errors.Is(err, runnerio.ErrLeaseWindowEnded) || !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Errorf("release after a takeover = %v, want %v", err, runnerio.ErrLeaseWindowEnded)
	}
	if err := adapters.Leaser.ReleaseRead(
		ctx, identity.ID, "inv-unknown", takeover, takeover.Add(time.Second),
	); !errors.Is(err, runnerio.ErrLeaseWindowEnded) || !errors.Is(err, store.ErrReadHoldNotHeld) {
		t.Errorf("read release of a window never held = %v, want %v", err, runnerio.ErrLeaseWindowEnded)
	}
}

func TestReadHoldAdaptersShareIdentityAndExcludeTheLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "auth-1", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatalf("RecordAuthIdentity: %v", err)
	}
	adapters := newCodexStoreAdapters(st)
	first, err := adapters.Leaser.AcquireRead(ctx, identity.ID, "inv-1", at, at.Add(time.Hour))
	if err != nil {
		t.Fatalf("AcquireRead: %v", err)
	}
	second, err := adapters.Leaser.AcquireRead(ctx, identity.ID, "inv-2", at.Add(time.Second), at.Add(time.Minute))
	if err != nil {
		t.Fatalf("second AcquireRead = %v, want a shared hold", err)
	}
	if _, err := adapters.Leaser.Acquire(
		ctx, identity.ID, "inv-3", at.Add(2*time.Second), at.Add(time.Hour),
	); !errors.Is(err, store.ErrLeaseHeld) {
		t.Fatalf("lease beside read holds = %v, want %v", err, store.ErrLeaseHeld)
	}

	reread, err := adapters.Leaser.GetRead(ctx, identity.ID, "inv-1")
	if err != nil || !reread.AcquiredAt.Equal(first.AcquiredAt) || !reread.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("GetRead = %+v, %v, want the acquired window", reread, err)
	}

	if err := adapters.Leaser.ReleaseRead(ctx, identity.ID, "inv-1", first.AcquiredAt, at.Add(3*time.Second)); err != nil {
		t.Fatalf("ReleaseRead: %v", err)
	}
	err = adapters.Leaser.ReleaseRead(ctx, identity.ID, "inv-2", second.AcquiredAt, second.ExpiresAt.Add(time.Second))
	if !errors.Is(err, runnerio.ErrLeaseWindowEnded) {
		t.Fatalf("late read release = %v, want %v", err, runnerio.ErrLeaseWindowEnded)
	}
	if _, err := adapters.Leaser.Acquire(
		ctx, identity.ID, "inv-3", second.ExpiresAt.Add(2*time.Second), second.ExpiresAt.Add(time.Hour),
	); err != nil {
		t.Fatalf("lease after the read holds ended = %v, want nil", err)
	}
}

func TestEnrollmentAdapterCreatesExclusiveRecoverableOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "codex-enrollment", Provider: "openai", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "/private/auth/codex.json", RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true},
	}
	lease, err := adapters.Enrollment.Begin(
		ctx, identity, "project-1", "enrollment-holder", nil, at, at.Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Fence != 1 || lease.Holder != "enrollment-holder" {
		t.Fatalf("enrollment lease = %+v", lease)
	}
	if _, err := adapters.Leaser.Acquire(
		ctx, identity.ID, "execution-holder", at.Add(time.Second), at.Add(2*time.Minute),
	); !errors.Is(err, store.ErrLeaseHeld) {
		t.Fatalf("execution acquired enrollment identity = %v, want lease held", err)
	}
	if recovery, found, err := adapters.Enrollment.RecoverableVerified(ctx, identity); err != nil || found {
		t.Fatalf("pending operation recovered = %+v, %t, %v", recovery, found, err)
	}
	digest := domain.Digest("sha256:rotated-auth-store")
	expiresAt := at.Add(4 * time.Hour)
	if err := adapters.Enrollment.Verify(
		ctx, identity.ID, lease.Holder, lease.Fence, digest, expiresAt, at.Add(2*time.Second), nil,
	); err != nil {
		t.Fatal(err)
	}
	recovery, found, err := adapters.Enrollment.RecoverableVerified(ctx, identity)
	if err != nil || !found || recovery.Finished {
		t.Fatalf("verified operation recovery = %+v, %t, %v; want pending", recovery, found, err)
	}
	binding := recovery.Binding
	if binding.AuthIdentityID != identity.ID || binding.LeaseFence != lease.Fence ||
		binding.AuthStoreDigest != digest || !binding.AccessTokenExpiresAt.Equal(expiresAt) {
		t.Fatalf("verified binding = %+v", binding)
	}
	item, initial, err := adapters.Enrollment.ProjectVerified(ctx, identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !initial || item.Status != domain.StatusResolved || item.CodexReenrollmentRecoveryBinding == nil ||
		*item.CodexReenrollmentRecoveryBinding != binding ||
		!item.Offers(domain.ActionResolveReenrollment) {
		t.Fatalf("projected item = %+v, initial %t", item, initial)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, lease.Holder, lease.Fence, at.Add(3*time.Second)); err != nil {
		t.Fatalf("release verified enrollment lease: %v", err)
	}
	if _, err := adapters.Enrollment.Begin(
		ctx, identity, "project-1", "replacement-holder", nil, at.Add(3*time.Second), at.Add(time.Minute),
	); err != nil {
		t.Fatalf("begin replacement after projected binding: %v", err)
	}
	needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID)
	if err != nil || !needs {
		t.Fatalf("replacement marker needs reenrollment = %t, %v", needs, err)
	}
}

func TestEnrollmentAdapterRefusesChangedIdentityBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	stored := domain.AuthIdentity{
		ID: "codex-fixed", Provider: "openai", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "/private/auth/original.json", RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true},
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, stored, at)
	}); err != nil {
		t.Fatal(err)
	}
	changed := stored
	changed.Interim.AuthStoreVolume = "/private/auth/rebound.json"
	if _, err := adapters.Enrollment.Begin(
		ctx, changed, "project-1", "enrollment-holder", nil, at, at.Add(time.Minute),
	); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("changed identity binding = %v, want immutable transition", err)
	}
}

func codexEnrollmentAdapterFixture(t *testing.T) (codexStoreAdapters, domain.AuthIdentity, domain.RunID) {
	t.Helper()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	run := domain.Run{
		ID: "run-codex-first", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	identity := domain.AuthIdentity{
		ID: "codex-first", Provider: domain.AuthProviderOpenAI, AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "/private/auth/codex.json", RefreshStrategy: domain.RefreshOnDemand,
			SupportsReadOnlyAuthSnapshot: true,
		},
	}
	return adapters, identity, run.ID
}

func enrollCodexThroughAdapter(
	t *testing.T, adapters codexStoreAdapters, identity domain.AuthIdentity,
	holder domain.InvocationID, at time.Time,
) (domain.AttentionItem, bool) {
	t.Helper()
	ctx := context.Background()
	lease, err := adapters.Enrollment.Begin(ctx, identity, "project-1", holder, nil, at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Enrollment.Verify(
		ctx, identity.ID, holder, lease.Fence, "sha256:"+domain.Digest(holder), at.Add(4*time.Hour), at.Add(time.Second), nil,
	); err != nil {
		t.Fatal(err)
	}
	item, initial, err := adapters.Enrollment.ProjectVerified(ctx, identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, holder, lease.Fence, at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	return item, initial
}

func TestFirstCodexEnrollmentLeavesNoHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapters, identity, runID := codexEnrollmentAdapterFixture(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

	item, initial := enrollCodexThroughAdapter(t, adapters, identity, "first-holder", at)
	if !initial || item.Status != domain.StatusResolved || item.Conclusion == nil ||
		item.Conclusion.Cause != domain.ConcludedByDaemon {
		t.Fatalf("first enrollment marker = %+v, initial %t", item, initial)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || needs {
		t.Fatalf("first enrollment hold = %t, %v", needs, err)
	}

	recovery, found, err := adapters.Enrollment.RecoverableVerified(ctx, identity)
	if err != nil || !found || !recovery.Finished || recovery.Binding != *item.CodexReenrollmentRecoveryBinding {
		t.Fatalf("finished first enrollment recovery = %+v, %t, %v", recovery, found, err)
	}
	again, initial, err := adapters.Enrollment.ProjectVerified(ctx, identity.ID)
	if err != nil || !initial || again.ID != item.ID || again.ItemVersion != item.ItemVersion ||
		again.Status != domain.StatusResolved {
		t.Fatalf("finished first enrollment re-projection = %+v, %t, %v", again, initial, err)
	}

	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, runID, identity.ID); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("revocation after first enrollment hold = %t, %v", needs, err)
	}
	if _, found, err := adapters.Enrollment.RecoverableVerified(ctx, identity); err != nil || found {
		t.Fatalf("revoked first enrollment recovery = %t, %v", found, err)
	}
	replaced, initial := enrollCodexThroughAdapter(t, adapters, identity, "replacement-holder", at.Add(time.Hour))
	if initial || replaced.Status != domain.StatusOpen || !replaced.Offers(domain.ActionResolveReenrollment) {
		t.Fatalf("revoked chain replacement marker = %+v, initial %t", replaced, initial)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("revoked chain replacement hold before resolve = %t, %v", needs, err)
	}
	if recovery, found, err := adapters.Enrollment.RecoverableVerified(ctx, identity); err != nil || !found ||
		recovery.Finished {
		t.Fatalf("revoked chain replacement recovery = %+v, %t, %v; want pending", recovery, found, err)
	}
}

func TestFirstCodexEnrollmentRetryAfterFailureStaysInitial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapters, identity, _ := codexEnrollmentAdapterFixture(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	lease, err := adapters.Enrollment.Begin(ctx, identity, "project-1", "failed-holder", nil, at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Enrollment.Fail(
		ctx, identity.ID, "failed-holder", lease.Fence, credential.CodexAuthEnrollmentVerificationFailed, at.Add(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "failed-holder", lease.Fence, at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("failed first enrollment hold = %t, %v", needs, err)
	}
	item, initial := enrollCodexThroughAdapter(t, adapters, identity, "retry-holder", at.Add(time.Minute))
	if !initial || item.Status != domain.StatusResolved {
		t.Fatalf("retried first enrollment marker = %+v, initial %t", item, initial)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || needs {
		t.Fatalf("retried first enrollment hold = %t, %v", needs, err)
	}
}

func TestRevokedCodexChainKeepsResolveStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapters, identity, runID := codexEnrollmentAdapterFixture(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, runID, identity.ID); err != nil {
		t.Fatal(err)
	}
	item, initial := enrollCodexThroughAdapter(t, adapters, identity, "replacement-holder", at)
	if initial || item.Status != domain.StatusOpen || !item.Offers(domain.ActionResolveReenrollment) {
		t.Fatalf("revoked chain marker = %+v, initial %t", item, initial)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("revoked chain hold before resolve = %t, %v", needs, err)
	}
}

func TestCodexAuthStateIsIdentityScopedAndAdvisory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	run := domain.Run{
		ID: "run-codex-auth", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	project, err := domain.NewProject(run.ProjectID, "owner/repo", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		return tx.PutRun(ctx, run)
	}); err != nil {
		t.Fatalf("PutRun: %v", err)
	}

	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, "codex-a"); err != nil {
		t.Fatalf("first mark: %v", err)
	}
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, "codex-a"); err != nil {
		t.Fatalf("convergent mark: %v", err)
	}
	needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, "codex-a")
	if err != nil || !needs {
		t.Fatalf("codex-a needs re-enrollment = %t, %v", needs, err)
	}
	needs, err = adapters.AuthState.NeedsCodexAuthReenrollment(ctx, "codex-b")
	if err != nil || needs {
		t.Fatalf("codex-b needs re-enrollment = %t, %v", needs, err)
	}

	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		if len(items) != 1 {
			t.Fatalf("attention items = %d, want one converged marker", len(items))
		}
		item := items[0].Value
		if item.Type != domain.AttentionSystemHealth || item.Posture == nil ||
			*item.Posture != domain.HealthPostureAdvisory || item.Status != domain.StatusOpen {
			t.Fatalf("attention item = %#v, want open advisory system health", item)
		}
		if item.ProjectID != run.ProjectID || item.Subject.Type != domain.SubjectSystem {
			t.Fatalf("attention binding = project %q, subject %#v", item.ProjectID, item.Subject)
		}
		if item.CreatedAt == nil {
			t.Fatal("re-enrollment marker created_at is nil")
		}
		if item.DisplayNames == nil || item.DisplayNames.Project != (domain.DisplayName{
			Text: project.Repo, Source: domain.DisplayNameSourceName,
		}) {
			t.Fatalf("re-enrollment marker display names = %#v", item.DisplayNames)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	decidedAt := time.Date(2026, 8, 10, 19, 0, 0, 0, time.UTC)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		resolved := items[0].Value
		resolved.ItemVersion++
		resolved.Status = domain.StatusResolved
		resolved, err = resolved.WithDecidedAt(decidedAt)
		if err != nil {
			return err
		}
		resolved = domaintest.MustConclude(resolved)
		return tx.PutAttentionItem(ctx, resolved)
	}); err != nil {
		t.Fatalf("resolve marker: %v", err)
	}
	needs, err = adapters.AuthState.NeedsCodexAuthReenrollment(ctx, "codex-a")
	if err != nil || !needs {
		t.Fatalf("human-only marker resolution refusal = %t, %v", needs, err)
	}
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, "codex-a"); err != nil {
		t.Fatalf("second occurrence: %v", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		if len(items) != 2 || items[1].Value.Status != domain.StatusOpen {
			t.Fatalf("attention occurrences = %#v, want resolved then open", items)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCodexAuthStateRequiresVerifiedCommandBackedRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	at := time.Date(2026, 8, 11, 1, 2, 3, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "codex-primary", Provider: domain.AuthProviderOpenAI, AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "codex-auth", RefreshStrategy: domain.RefreshOnDemand},
	}
	run := domain.Run{
		ID: "run-codex-recovery", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	var markerID domain.ItemID
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err == nil && len(items) == 1 {
			markerID = items[0].Value.ID
		}
		return err
	}); err != nil || markerID == "" {
		t.Fatalf("read re-enrollment marker = %q, %v", markerID, err)
	}
	var rec store.CodexReenrollmentJournal
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		rec, _, err = tx.BeginCodexReenrollmentJournal(
			ctx, identity.ID, markerID, "enroll-1", at, at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("pending admission refusal = %t, %v", needs, err)
	}
	if _, _, err := adapters.AuthState.ProjectVerifiedCodexReenrollment(ctx, identity.ID); !errors.Is(err, store.ErrCodexReenrollmentNotVerified) {
		t.Fatalf("pending projection = %v, want not verified", err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.VerifyCodexReenrollment(
			ctx, identity.ID, rec.Holder, rec.LeaseFence,
			"sha256:replacement", at.Add(24*time.Hour), at.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	projected, _, err := adapters.AuthState.ProjectVerifiedCodexReenrollment(ctx, identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if projected.CodexReenrollmentRecoveryBinding == nil ||
		!projected.Offers(domain.ActionResolveReenrollment) ||
		projected.Offers(domain.ActionStopUnattended) {
		t.Fatalf("projected marker = %+v", projected)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("projected but unresolved refusal = %t, %v", needs, err)
	}

	device := domain.Device{
		ID: "device-1", DisplayName: "operator", Status: domain.DeviceActive, PairedAt: at,
		Scope: domain.DeviceScopeOperator,
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutDevice(ctx, device) }); err != nil {
		t.Fatal(err)
	}
	service := signet.NewService(st,
		signet.WithPairingKey([]byte("codex-recovery-test-key")),
		signet.WithClock(func() time.Time { return at.Add(2 * time.Second) }),
	)
	var entityVersion int64
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, snapshot, err := tx.GetAttentionItemSnapshot(ctx, projected.ID)
		entityVersion = snapshot.EntityVersion
		return err
	}); err != nil {
		t.Fatal(err)
	}
	command := signet.ClientCommand{
		CommandID: "command-resolve-reenrollment", DeviceID: device.ID,
		ExpectedEntityVersion: entityVersion,
		Payload: signet.DecisionPayload{
			ItemID: projected.ID, Action: domain.ActionResolveReenrollment,
			ItemVersion: projected.ItemVersion, PRHeadSHA: projected.PRHeadSHA,
			ArtifactDigests: projected.ArtifactDigests,
		},
	}
	if _, err := service.Submit(ctx, command); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || needs {
		t.Fatalf("verified command-backed recovery refusal = %t, %v", needs, err)
	}
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("new occurrence hidden by historical recovery = %t, %v", needs, err)
	}
	var newest domain.AttentionItem
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		for _, snapshot := range items {
			if snapshot.Value.Status == domain.StatusOpen {
				newest = snapshot.Value
			}
		}
		return nil
	}); err != nil || newest.ID == "" {
		t.Fatalf("read newest occurrence = %q, %v", newest.ID, err)
	}
	newest.Status = domain.StatusResolved
	newest.ItemVersion++
	newest, err = newest.WithDecidedAt(at.Add(3 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		newest = domaintest.MustConclude(newest)
		return tx.PutAttentionItem(ctx, newest)
	}); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("newer unverified terminal occurrence hidden by historical recovery = %t, %v", needs, err)
	}
}

func TestFailedCodexReenrollmentCannotProjectOrClearAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	at := time.Date(2026, 8, 11, 1, 2, 3, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "codex-failed", Provider: domain.AuthProviderOpenAI, AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "codex-auth-failed", RefreshStrategy: domain.RefreshOnDemand},
	}
	run := domain.Run{
		ID: "run-codex-failed", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	var rec store.CodexReenrollmentJournal
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	var markerID domain.ItemID
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err == nil && len(items) == 1 {
			markerID = items[0].Value.ID
		}
		return err
	}); err != nil || markerID == "" {
		t.Fatalf("read failed re-enrollment marker = %q, %v", markerID, err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		rec, _, err = tx.BeginCodexReenrollmentJournal(
			ctx, identity.ID, markerID, "enroll-failed", at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		return tx.FailCodexReenrollment(
			ctx, identity.ID, rec.Holder, rec.LeaseFence,
			store.CodexReenrollmentVerificationFailed, at.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, identity.ID); err != nil || !needs {
		t.Fatalf("failed admission refusal = %t, %v", needs, err)
	}
	if _, _, err := adapters.AuthState.ProjectVerifiedCodexReenrollment(ctx, identity.ID); !errors.Is(err, store.ErrCodexReenrollmentNotVerified) {
		t.Fatalf("failed projection = %v, want not verified", err)
	}
}

func TestCodexReenrollmentOperationCannotCrossMarkerOccurrences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	at := time.Date(2026, 8, 11, 1, 2, 3, 0, time.UTC)
	identity := domain.AuthIdentity{
		ID: "codex-occurrence", Provider: domain.AuthProviderOpenAI, AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "codex-auth-occurrence", RefreshStrategy: domain.RefreshOnDemand},
	}
	run := domain.Run{
		ID: "run-codex-occurrence", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, at)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	markers := func() []domain.AttentionItem {
		t.Helper()
		var got []domain.AttentionItem
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			items, err := tx.ListAttentionItems(ctx)
			if err != nil {
				return err
			}
			for _, snapshot := range items {
				if snapshot.Value.Type == domain.AttentionSystemHealth {
					got = append(got, snapshot.Value)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	verify := func(markerID domain.ItemID, holder domain.InvocationID, start time.Time) store.CodexReenrollmentJournal {
		t.Helper()
		var rec store.CodexReenrollmentJournal
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			rec, _, err = tx.BeginCodexReenrollmentJournal(
				ctx, identity.ID, markerID, holder, start, start.Add(time.Minute))
			if err != nil {
				return err
			}
			return tx.VerifyCodexReenrollment(
				ctx, identity.ID, holder, rec.LeaseFence,
				domain.Digest("sha256:"+string(holder)), start.Add(24*time.Hour), start.Add(time.Second))
		}); err != nil {
			t.Fatal(err)
		}
		return rec
	}

	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	first := markers()[0]
	firstOp := verify(first.ID, "enroll-first", at)
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	got := markers()
	if len(got) != 2 || got[0].Status != domain.StatusSuperseded || got[1].Status != domain.StatusOpen {
		t.Fatalf("post-verification occurrences = %+v", got)
	}
	if _, _, err := adapters.AuthState.ProjectVerifiedCodexReenrollment(ctx, identity.ID); !errors.Is(err, domain.ErrCodexReenrollmentMarkerMismatch) {
		t.Fatalf("old operation projection = %v, want marker mismatch", err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreMutationLease(
			ctx, identity.ID, firstOp.Holder, firstOp.LeaseFence, at.Add(2*time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	verify(got[1].ID, "enroll-second", at.Add(3*time.Second))
	projected, _, err := adapters.AuthState.ProjectVerifiedCodexReenrollment(ctx, identity.ID)
	if err != nil || projected.ID != got[1].ID {
		t.Fatalf("second occurrence projection = %s, %v", projected.ID, err)
	}
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, run.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	got = markers()
	if len(got) != 3 || got[1].Status != domain.StatusSuperseded || got[2].Status != domain.StatusOpen {
		t.Fatalf("post-projection occurrences = %+v", got)
	}
	if _, _, err := adapters.AuthState.ProjectVerifiedCodexReenrollment(ctx, identity.ID); !errors.Is(err, domain.ErrCodexReenrollmentMarkerMismatch) {
		t.Fatalf("projected old operation reuse = %v, want marker mismatch", err)
	}
}

func adaptersCodexStore(t *testing.T) (*store.Store, codexStoreAdapters, domain.AuthIdentity, domain.RunID) {
	t.Helper()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters := newCodexStoreAdapters(st)
	run := domain.Run{
		ID: "run-codex-first", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	identity := domain.AuthIdentity{
		ID: "codex-first", Provider: domain.AuthProviderOpenAI, AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "/private/auth/codex.json", RefreshStrategy: domain.RefreshOnDemand,
			SupportsReadOnlyAuthSnapshot: true,
		},
	}
	return st, adapters, identity, run.ID
}

func adaptersAssertSupersededBy(t *testing.T, st *store.Store, old domain.ItemID) {
	t.Helper()
	ctx := context.Background()
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		closed, err := tx.GetAttentionItem(ctx, old)
		if err != nil {
			return err
		}
		if closed.Conclusion == nil || closed.Conclusion.Cause != domain.ConcludedBySupersession ||
			closed.Conclusion.SuccessorItemID == nil {
			t.Fatalf("superseded marker = %+v, want a supersession naming its successor", closed)
		}
		successor, err := tx.GetAttentionItem(ctx, *closed.Conclusion.SuccessorItemID)
		if err != nil {
			return err
		}
		if successor.ID == old || successor.Status != domain.StatusOpen {
			t.Errorf("named successor = %+v, want the open replacement marker", successor)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCodexRevocationSupersedesAVerifiedMarkerAndNamesItsSuccessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters, identity, runID := adaptersCodexStore(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, runID, identity.ID); err != nil {
		t.Fatal(err)
	}
	verified, _ := enrollCodexThroughAdapter(t, adapters, identity, "replacement-holder", at)
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, runID, identity.ID); err != nil {
		t.Fatal(err)
	}
	adaptersAssertSupersededBy(t, st, verified.ID)
}

func TestCodexReplacementEnrollmentSupersedesAProjectedMarkerAndNamesItsSuccessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters, identity, runID := adaptersCodexStore(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	if err := adapters.AuthState.MarkCodexAuthNeedsReenrollment(ctx, runID, identity.ID); err != nil {
		t.Fatal(err)
	}
	projected, _ := enrollCodexThroughAdapter(t, adapters, identity, "first-holder", at)
	later := at.Add(time.Hour)
	if _, err := adapters.Enrollment.Begin(
		ctx, identity, "project-1", "second-holder", nil, later, later.Add(time.Minute),
	); err != nil {
		t.Fatalf("replacement enrollment over a projected marker = %v", err)
	}
	adaptersAssertSupersededBy(t, st, projected.ID)
}

func TestCodexEnrollmentAcceptsAnIdentityTheOperatorHasCharacterized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters, identity, _ := adaptersCodexStore(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	characterized := identity
	characterized.Enabled = true
	characterized.CostOwner = "operator"
	characterized.AccountBinding = "acct-codex-first"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, characterized, at)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Enrollment.Begin(ctx, identity, "project-1", "holder", nil, at, at.Add(time.Minute)); err != nil {
		t.Fatalf("enrollment of an identity the operator characterized = %v", err)
	}
}

func TestCodexEnrollmentFailAfterItsLeaseEndedRecordsLeaseLost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters, identity, _ := adaptersCodexStore(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	lease, err := adapters.Enrollment.Begin(ctx, identity, "project-1", "holder", nil, at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Enrollment.Fail(
		ctx, identity.ID, "holder", lease.Fence, credential.CodexAuthEnrollmentVerificationFailed, at.Add(2*time.Minute),
	); err != nil {
		t.Fatalf("Fail after the lease ended = %v", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		latest, found, err := tx.LatestCodexReenrollmentJournal(ctx, identity.ID)
		if err != nil {
			return err
		}
		if !found || latest.Terminal == nil || latest.Terminal.FailureClass == nil ||
			*latest.Terminal.FailureClass != store.CodexReenrollmentLeaseLost {
			t.Errorf("journal = %+v, want a lease_lost terminal", latest)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCodexEnrollmentVerifyWhoseGenerationFailsRecordsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters, identity, _ := adaptersCodexStore(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	lease, err := adapters.Enrollment.Begin(ctx, identity, "project-1", "holder", nil, at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	unrecorded := &domain.EnrollmentGeneration{
		EnrollmentID: "codex-first/codex_cli", AuthStoreVolume: identity.Interim.AuthStoreVolume,
		StoreManifestDigest: new(domain.Digest("sha256:holder")), LeaseFence: lease.Fence,
		AccountBinding: "acct-codex-first", RecordedAt: at.Add(time.Second),
	}
	if err := adapters.Enrollment.Verify(
		ctx, identity.ID, "holder", lease.Fence, "sha256:holder", at.Add(4*time.Hour), at.Add(time.Second), unrecorded,
	); err == nil {
		t.Fatal("Verify appended a generation for an unrecorded enrollment")
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		latest, found, err := tx.LatestCodexReenrollmentJournal(ctx, identity.ID)
		if err == nil && (!found || latest.Terminal != nil) {
			t.Errorf("journal after a failed Verify = %+v, want it still open", latest)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := adapters.Enrollment.RecoverableVerified(ctx, identity); err != nil || found {
		t.Errorf("recoverable after a failed Verify = %t, %v; want none", found, err)
	}
}
