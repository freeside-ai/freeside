package daemoncompose

import (
	"context"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
)

const usageManifest = domain.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

func seedUsageEnrollment(
	t *testing.T, st *store.Store, identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID,
	pool domain.UsagePoolID, harness domain.HarnessClientKind, at time.Time,
) {
	t.Helper()
	method := domain.AuthMethodOAuth
	if harness == domain.HarnessClientClaudeCode {
		method = domain.AuthMethodSetupToken
	}
	seedUsageEnrollmentWithMethod(t, st, identity, enrollment, pool, harness, method, at)
}

func seedUsageEnrollmentWithMethod(
	t *testing.T, st *store.Store, identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID,
	pool domain.UsagePoolID, harness domain.HarnessClientKind, method domain.AuthMethod, at time.Time,
) {
	t.Helper()
	seedUsageStore(t, st, identity, enrollment, pool, harness, method, at, "store-"+string(enrollment), usageManifest)
}

func seedUsageStore(
	t *testing.T, st *store.Store, identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID,
	pool domain.UsagePoolID, harness domain.HarnessClientKind, method domain.AuthMethod, at time.Time,
	path string, digest domain.Digest,
) {
	t.Helper()
	ctx := t.Context()
	account := "acct-" + string(identity)
	record := domain.ClientEnrollment{
		ID: enrollment, AuthIdentityID: identity, HarnessClient: harness,
		Route: "openai_chatgpt_codex", AuthMethod: method,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true, AccountBinding: account,
	}
	provider := domain.AuthProviderOpenAI
	if harness == domain.HarnessClientClaudeCode {
		provider = domain.AuthProviderClaude
		record.Route, record.RefreshStrategy = "anthropic-subscription", domain.RefreshExternal
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identity, Provider: provider, AccountBinding: account, UsagePool: string(pool),
			AuthStoreMutationLease: true, Enabled: true,
		}, at); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, record, at); err != nil {
			return err
		}
		binding := &domain.LeaseGenerationBinding{
			EnrollmentID: enrollment, AuthStoreVolume: path, StoreManifestDigest: &digest,
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity, "seed", binding, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		entry := domain.EnrollmentGeneration{
			EnrollmentID: enrollment, AuthStoreVolume: binding.AuthStoreVolume, StoreManifestDigest: &digest,
			LeaseFence: lease.Fence, AccountBinding: account, RecordedAt: at,
		}
		if record.AuthMethod == domain.AuthMethodOAuth {
			entry.TokenExpiry = new(at.Add(24 * time.Hour))
		}
		if _, err := tx.AppendEnrollmentGeneration(ctx, entry, at); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, identity, "seed", lease.Fence, at)
	}); err != nil {
		t.Fatalf("seed %s: %v", enrollment, err)
	}
}

type blockingUsageCollector struct {
	mu       sync.Mutex
	requests []runnerio.UsageCollectionRequest
	called   chan struct{}
	release  chan struct{}
}

func (c *blockingUsageCollector) CollectUsage(
	ctx context.Context, request runnerio.UsageCollectionRequest,
) (runnerio.UsageCollection, error) {
	c.mu.Lock()
	c.requests = append(c.requests, request)
	c.mu.Unlock()
	c.called <- struct{}{}
	select {
	case <-c.release:
	case <-ctx.Done():
		return runnerio.UsageCollection{}, ctx.Err()
	}
	return runnerio.UsageCollection{
		Availability: domain.AvailabilitySupported,
		Windows: []domain.WindowReading{{
			Window: "five_hour", EnrollmentID: request.Enrollment.ID, Generation: request.Generation,
			Status: domain.WindowStatusAllowed, UsedPercent: new(42), ObservedAt: time.Now().UTC(),
		}},
	}, nil
}

func TestPeriodicUsageReadsReachSyncWithNoClientOrCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		const pool = domain.UsagePoolID("pool-codex")
		seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", pool, domain.HarnessClientCodexCLI, time.Now().UTC())
		collector := &countingUsageCollector{}
		refreshAge, usage, _ := newUsageCollection(st, StartOptions{
			DoctorInterval:  24 * time.Hour,
			UsageCollectors: map[domain.HarnessClientKind]runnerio.UsageCollector{domain.HarnessClientCodexCLI: collector},
		}, &StartupBindings{})
		ctx, cancel := context.WithCancel(t.Context())
		defer func() {
			cancel()
			usage.Wait()
		}()
		usage.Start(ctx)
		synctest.Wait()
		first := readPoolRecord(t, st, pool)

		time.Sleep(usagecollect.PeriodicReadAge)
		synctest.Wait()
		second := readPoolRecord(t, st, pool)
		if collector.count() != 2 || len(first.Windows) != 1 || len(second.Windows) != 1 ||
			!second.Windows[0].ObservedAt.After(first.Windows[0].ObservedAt) {
			t.Fatalf("after %d reads: first %+v, then %+v; want two observations, the second newer",
				collector.count(), first.Windows, second.Windows)
		}

		boot, err := signet.NewService(st, signet.WithUsageRefreshAge(refreshAge)).Bootstrap(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var stored store.Snapshotted[domain.PoolUsageObservation]
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			records, err := tx.ListPoolUsageObservationSnapshots(t.Context())
			if len(records) == 1 {
				stored = records[0]
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(boot.UsagePools) != 1 {
			t.Fatalf("bootstrap usage pools = %+v, want one", boot.UsagePools)
		}
		synced := boot.UsagePools[0]
		want := second.Windows[0]
		if got := synced.Pool.Windows; len(got) != 1 || !got[0].ObservedAt.Equal(want.ObservedAt) ||
			got[0].Generation != want.Generation || *got[0].UsedPercent != *want.UsedPercent {
			t.Fatalf("synced windows = %+v, want %+v", got, want)
		}
		if !reflect.DeepEqual(synced.Pool.LastAttempt, second.LastAttempt) ||
			synced.EntityVersion != stored.Snapshot.EntityVersion || synced.AsOfRevision != stored.Snapshot.AsOfRevision {
			t.Fatalf("synced pool = %+v at %d/%d, want attempt %+v at %d/%d", synced.Pool.LastAttempt,
				synced.AsOfRevision, synced.EntityVersion, second.LastAttempt,
				stored.Snapshot.AsOfRevision, stored.Snapshot.EntityVersion)
		}
	})
}

type countingUsageCollector struct {
	mu    sync.Mutex
	calls int
}

func (c *countingUsageCollector) CollectUsage(
	_ context.Context, request runnerio.UsageCollectionRequest,
) (runnerio.UsageCollection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return runnerio.UsageCollection{
		Availability: domain.AvailabilitySupported,
		Windows: []domain.WindowReading{{
			Window: "five_hour", EnrollmentID: request.Enrollment.ID, Generation: request.Generation,
			Status: domain.WindowStatusAllowed, UsedPercent: new(10 + c.calls), ObservedAt: time.Now().UTC(),
		}},
	}, nil
}

func (c *countingUsageCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}
