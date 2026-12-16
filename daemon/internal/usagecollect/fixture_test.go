package usagecollect

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	sharedPool   = domain.UsagePoolID("pool-shared")
	otherPool    = domain.UsagePoolID("pool-other")
	enrollFirst  = domain.ClientEnrollmentID("enroll-first")
	enrollSecond = domain.ClientEnrollmentID("enroll-second")
	enrollOther  = domain.ClientEnrollmentID("enroll-other")
	enrollClaude = domain.ClientEnrollmentID("enroll-claude")
	claudePool   = domain.UsagePoolID("pool-claude")
	manifest     = domain.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
)

type fakeCollector struct {
	mu     sync.Mutex
	calls  []runnerio.UsageCollectionRequest
	answer func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error)
	gate   chan struct{}
	gates  map[domain.ClientEnrollmentID]chan struct{}
}

func (f *fakeCollector) CollectUsage(
	ctx context.Context, request runnerio.UsageCollectionRequest,
) (runnerio.UsageCollection, error) {
	f.mu.Lock()
	f.calls = append(f.calls, request)
	gate, answer := f.gate, f.answer
	if held, ok := f.gates[request.Enrollment.ID]; ok {
		gate = held
	}
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return runnerio.UsageCollection{}, ctx.Err()
		}
	}
	return answer(request)
}

func (f *fakeCollector) set(answer func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = answer
}

func (f *fakeCollector) block() chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = make(chan struct{})
	return f.gate
}

func (f *fakeCollector) blockEnrollment(enrollment domain.ClientEnrollmentID) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gates == nil {
		f.gates = map[domain.ClientEnrollmentID]chan struct{}{}
	}
	f.gates[enrollment] = make(chan struct{})
	return f.gates[enrollment]
}

func (f *fakeCollector) requests() []runnerio.UsageCollectionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runnerio.UsageCollectionRequest(nil), f.calls...)
}

func reports(windows ...string) func(runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	return func(request runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
		result := runnerio.UsageCollection{Availability: domain.AvailabilitySupported}
		for _, window := range windows {
			result.Windows = append(result.Windows, reading(request, window))
		}
		return result, nil
	}
}

func reading(request runnerio.UsageCollectionRequest, window string) domain.WindowReading {
	return domain.WindowReading{
		Window: window, EnrollmentID: request.Enrollment.ID, Generation: request.Generation,
		Status: domain.WindowStatusAllowed, UsedPercent: new(10), ObservedAt: time.Now().UTC(),
	}
}

type fixture struct {
	t         *testing.T
	st        *store.Store
	collector *fakeCollector
	coord     *Coordinator
	stop      func()
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := newStoppedFixture(t)
	f.start()
	return f
}

func newPeriodicFixture(t *testing.T) *fixture {
	t.Helper()
	f := newStoppedFixture(t)
	f.startWith(Config{RefreshAge: 24 * time.Hour, Periodic: true})
	return f
}

func newStoppedFixture(t *testing.T) *fixture {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	f := &fixture{t: t, st: st, collector: &fakeCollector{answer: reports("five_hour")}}
	f.enroll("auth-first", enrollFirst, sharedPool, domain.HarnessClientCodexCLI)
	f.tick()
	f.enroll("auth-second", enrollSecond, sharedPool, domain.HarnessClientCodexCLI)
	f.enroll("auth-other", enrollOther, otherPool, domain.HarnessClientCodexCLI)
	f.enroll("auth-claude", enrollClaude, claudePool, domain.HarnessClientClaudeCode)
	f.tick()
	return f
}

func (f *fixture) start() {
	f.t.Helper()
	f.startWith(Config{RefreshAge: 24 * time.Hour})
}

func (f *fixture) startWith(cfg Config) {
	f.t.Helper()
	f.coord = New(f.st, map[domain.HarnessClientKind]runnerio.UsageCollector{
		domain.HarnessClientCodexCLI: f.collector,
	}, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	f.coord.Start(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.coord.Wait()
	}()
	f.stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	f.t.Cleanup(f.stop)
	synctest.Wait()
}

func (f *fixture) tick() { time.Sleep(time.Minute) }

func (f *fixture) enroll(
	identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID, pool domain.UsagePoolID,
	harness domain.HarnessClientKind,
) {
	f.t.Helper()
	ctx := context.Background()
	at := time.Now().UTC()
	account := "acct-" + string(identity)
	record := domain.ClientEnrollment{
		ID: enrollment, AuthIdentityID: identity, HarnessClient: harness,
		Route: "openai_chatgpt_codex", AuthMethod: domain.AuthMethodOAuth,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: account,
	}
	provider := domain.AuthProviderOpenAI
	if harness == domain.HarnessClientClaudeCode {
		provider = domain.AuthProviderClaude
		record.Route, record.AuthMethod, record.RefreshStrategy = "anthropic-subscription", domain.AuthMethodSetupToken, domain.RefreshExternal
	}
	if err := f.st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identity, Provider: provider, AccountBinding: account, UsagePool: string(pool),
			AuthStoreMutationLease: true, Enabled: true,
		}, at); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, record, at)
	}); err != nil {
		f.t.Fatalf("enroll %s: %v", enrollment, err)
	}
	f.appendGeneration(enrollment)
}

func (f *fixture) appendGeneration(enrollment domain.ClientEnrollmentID) {
	f.t.Helper()
	ctx := context.Background()
	at := time.Now().UTC()
	if err := f.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		record, err := tx.GetClientEnrollment(ctx, enrollment)
		if err != nil {
			return err
		}
		binding := &domain.LeaseGenerationBinding{
			EnrollmentID: enrollment, AuthStoreVolume: "store-" + string(enrollment), StoreManifestDigest: new(manifest),
		}
		if current, err := tx.CurrentEnrollmentGeneration(ctx, enrollment); err == nil {
			binding.Generation = current.Ordinal
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, record.AuthIdentityID, "fixture", binding, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		entry := domain.EnrollmentGeneration{
			EnrollmentID: enrollment, AuthStoreVolume: binding.AuthStoreVolume, StoreManifestDigest: new(manifest),
			LeaseFence: lease.Fence, AccountBinding: record.AccountBinding, RecordedAt: at,
		}
		if record.AuthMethod == domain.AuthMethodOAuth {
			entry.TokenExpiry = new(at.Add(24 * time.Hour))
		}
		if _, err := tx.AppendEnrollmentGeneration(ctx, entry, at); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, record.AuthIdentityID, "fixture", lease.Fence, at)
	}); err != nil {
		f.t.Fatalf("append generation of %s: %v", enrollment, err)
	}
}

func (f *fixture) record(pool domain.UsagePoolID) domain.PoolUsageObservation {
	f.t.Helper()
	var record domain.PoolUsageObservation
	if err := f.st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetPoolUsageObservation(context.Background(), pool)
		return err
	}); err != nil {
		f.t.Fatalf("read record of %s: %v", pool, err)
	}
	return record
}

func (f *fixture) hasRecord(pool domain.UsagePoolID) bool {
	f.t.Helper()
	var held []domain.PoolUsageObservation
	if err := f.st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		held, err = tx.ListPoolUsageObservations(context.Background())
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	for _, record := range held {
		if record.Pool == pool {
			return true
		}
	}
	return false
}

func (f *fixture) refresh(pool domain.UsagePoolID) Report {
	f.t.Helper()
	report, err := f.coord.Refresh(context.Background(), pool)
	if err != nil {
		f.t.Fatalf("refresh %s: %v", pool, err)
	}
	return report
}

func windowNames(record domain.PoolUsageObservation) []string {
	names := []string{}
	for _, reading := range record.Windows {
		names = append(names, reading.Window)
	}
	return names
}
