package credential_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var enrollmentTestAt = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

type enrollmentAdapters struct {
	Claude *credential.EnrollmentStore
	Leaser mutationLeaser
}

type mutationLeaser struct {
	st *store.Store
}

func (l mutationLeaser) Acquire(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := l.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		lease, err = tx.AcquireAuthStoreMutationLease(ctx, id, holder, now, expiresAt)
		return err
	})
	return lease, err
}

func (l mutationLeaser) Get(ctx context.Context, id domain.AuthIdentityID) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := l.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		lease, err = tx.GetAuthStoreMutationLease(ctx, id)
		return err
	})
	return lease, err
}

func (l mutationLeaser) Release(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID, fence int64, at time.Time,
) error {
	return l.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreMutationLease(ctx, id, holder, fence, at)
	})
}

func openEnrollmentStore(t *testing.T) (*store.Store, *enrollmentAdapters) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	return st, &enrollmentAdapters{Claude: credential.NewEnrollmentStore(st), Leaser: mutationLeaser{st: st}}
}

func TestClaudeEnrollmentBeginBindsIdentityEnrollmentAndLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if lease.GenerationBinding == nil || !reflect.DeepEqual(*lease.GenerationBinding, bootstrap.Binding) {
		t.Fatalf("lease binding = %+v, want the bootstrap binding", lease.GenerationBinding)
	}
	generation, err := adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "claude-main-auth",
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: "acct-fixture-0002", RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt)
	if err != nil || generation.Ordinal != 1 {
		t.Fatalf("append generation = %+v, %v", generation, err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	later := enrollmentTestAt.Add(2 * time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-2", later, later.Add(time.Minute)); !errors.Is(err, runnerio.ErrEnrollmentExists) {
		t.Fatalf("second bootstrap of an enrolled client = %v, want ErrEnrollmentExists", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAuthIdentity(ctx, identity.ID)
		if err == nil && stored != identity {
			t.Fatalf("stored identity = %+v, want %+v", stored, identity)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeEnrollmentBeginRaisesTheRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	revision := func() int64 {
		t.Helper()
		state, err := st.ServerState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Revision
	}
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	before := revision()
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1",
		enrollmentTestAt, enrollmentTestAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := revision(); got != before+1 {
		t.Fatalf("revision = %d, want %d", got, before+1)
	}
}

func TestClaudeEnrollmentBeginRetriesAFailedBootstrap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	retry := bootstrap
	retry.Binding.StoreManifestDigest = new(domain.Digest(contentaddr.Sum([]byte("retry-token"))))
	later := enrollmentTestAt.Add(time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, retry, "holder-2", later, later.Add(time.Minute)); err != nil {
		t.Fatalf("retry after failed bootstrap: %v", err)
	}
}

func TestClaudeEnrollmentBeginRefusesAChangedEnrollmentUnderItsID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	changed := bootstrap
	changed.Enrollment.SupportsReadOnlyAuthSnapshot = false
	later := enrollmentTestAt.Add(time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, changed, "holder-2", later, later.Add(time.Minute)); !errors.Is(err, runnerio.ErrEnrollmentExists) {
		t.Fatalf("a changed enrollment under a recorded id = %v, want ErrEnrollmentExists", err)
	}
}

func TestClaudeEnrollmentBeginRecordsNothingWhenTheLeaseIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, enrollmentTestAt)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Leaser.Acquire(ctx, identity.ID, "mutator", enrollmentTestAt, enrollmentTestAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute)); err == nil {
		t.Fatal("Begin took the lease another holder holds")
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetClientEnrollment(ctx, bootstrap.Enrollment.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("enrollment after a refused Begin = %v, want ErrNotFound", err)
	}
}

func TestClaudeEnrollmentBeginEnforcesIdentityBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		seed   *domain.AuthIdentity
		mutate func(*domain.AuthIdentity, *runnerio.EnrollmentBootstrap)
		want   error
	}{
		"new identity without cost owner": {
			mutate: func(identity *domain.AuthIdentity, _ *runnerio.EnrollmentBootstrap) { identity.CostOwner = "" },
		},
		"account taken by another identity": {
			seed: &domain.AuthIdentity{
				ID: "claude-other", Provider: "claude", AccountBinding: "acct-fixture-0002",
				AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
			},
			want: domain.ErrAccountBindingTaken,
		},
		"identity bound to another account": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "acct-fixture-9999")
				return &identity
			}(),
			want: domain.ErrAccountBindingMismatch,
		},
		"enrollment binding differs from its identity": {
			mutate: func(_ *domain.AuthIdentity, bootstrap *runnerio.EnrollmentBootstrap) {
				bootstrap.Enrollment.AccountBinding = "acct-fixture-7777"
			},
			want: domain.ErrAccountBindingMismatch,
		},
		"existing identity with another cost owner": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
				identity.CostOwner = "someone-else"
				return &identity
			}(),
		},
		"existing ownerless identity without cost owner": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
				identity.CostOwner = ""
				return &identity
			}(),
			mutate: func(identity *domain.AuthIdentity, _ *runnerio.EnrollmentBootstrap) { identity.CostOwner = "" },
		},
		"existing identity with other fixed bindings": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "")
				identity.Interim.AuthStoreVolume = "other-volume"
				return &identity
			}(),
			want: domain.ErrImmutableTransition,
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, adapters := openEnrollmentStore(t)
			if tc.seed != nil {
				if err := st.Write(ctx, func(tx *store.WriteTx) error {
					return tx.RecordAuthIdentity(ctx, *tc.seed, enrollmentTestAt)
				}); err != nil {
					t.Fatal(err)
				}
			}
			identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
			if tc.mutate != nil {
				tc.mutate(&identity, &bootstrap)
			}
			_, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("Begin = %v, want refusal %v", err, tc.want)
			}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				enrollments, err := tx.ListClientEnrollments(ctx, "claude-main")
				if err == nil && len(enrollments) != 0 {
					t.Fatalf("refused bootstrap recorded %+v", enrollments)
				}
				if errors.Is(err, store.ErrNotFound) {
					return nil
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClaudeEnrollmentBeginBindsAnUnboundInterimIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	stored, _ := claudeEnrollmentFixture("claude-main", "")
	stored.CostOwner, stored.Enabled = "", false
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, stored, enrollmentTestAt)
	}); err != nil {
		t.Fatal(err)
	}
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	later := enrollmentTestAt.Add(time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", later, later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := stored
	want.AccountBinding, want.CostOwner = "acct-fixture-0002", "operator"
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAuthIdentity(ctx, "claude-main")
		if err == nil && got != want {
			t.Fatalf("bound identity = %+v, want %+v", got, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeEnrollmentBeginEnablesAnIdentityWhenAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored, _ := claudeEnrollmentFixture("claude-main", "")
	stored.CostOwner, stored.Enabled = "", false
	bound := stored
	bound.AccountBinding, bound.CostOwner, bound.Enabled = "acct-fixture-0002", "operator", true
	for name, tc := range map[string]struct {
		accountHolder bool
		wantErr       error
		want          domain.AuthIdentity
	}{
		"first enrollment":                  {want: bound},
		"account taken by another identity": {accountHolder: true, wantErr: domain.ErrAccountBindingTaken, want: stored},
	} {
		t.Run(name, func(t *testing.T) {
			st, adapters := openEnrollmentStore(t)
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				if tc.accountHolder {
					if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
						ID: "claude-other", Provider: "claude", AccountBinding: "acct-fixture-0002",
						AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
					}, enrollmentTestAt); err != nil {
						return err
					}
				}
				return tx.RecordAuthIdentity(ctx, stored, enrollmentTestAt)
			}); err != nil {
				t.Fatal(err)
			}
			identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
			bootstrap.EnableIdentity = true
			later := enrollmentTestAt.Add(time.Minute)
			_, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", later, later.Add(time.Minute))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Begin = %v, want %v", err, tc.wantErr)
			}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				got, err := tx.GetAuthIdentity(ctx, "claude-main")
				if err == nil && got != tc.want {
					t.Fatalf("identity = %+v, want %+v", got, tc.want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClaudeEnrollmentBeginRefusesEnablingAnEnrolledIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "claude-main-auth",
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: "acct-fixture-0002", RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	disabled := identity
	disabled.Enabled = false
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, disabled, enrollmentTestAt.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}

	second := bootstrap
	second.Enrollment.ID = "claude-main/second"
	second.Binding.EnrollmentID = second.Enrollment.ID
	second.EnableIdentity = true
	later := enrollmentTestAt.Add(2 * time.Minute)
	_, err = adapters.Claude.Begin(ctx, identity, second, "holder-2", later, later.Add(time.Minute))
	if err == nil || !strings.Contains(err.Error(), "is already enrolled") {
		t.Fatalf("enabling bootstrap of an enrolled identity = %v, want the already-enrolled refusal", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAuthIdentity(ctx, identity.ID)
		if err != nil {
			return err
		}
		if got != disabled {
			t.Fatalf("identity = %+v, want it left disabled: %+v", got, disabled)
		}
		if _, err := tx.GetClientEnrollment(ctx, second.Enrollment.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("second enrollment = %v, want it unrecorded", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeEnrollmentDaemonInternalWritesLeaveTheRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	revision := func() int64 {
		t.Helper()
		state, err := st.ServerState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Revision
	}
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	before := revision()
	if _, err := adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "claude-main-auth",
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: identity.AccountBinding, RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	if got := revision(); got != before {
		t.Errorf("revision after AppendGeneration = %d, want %d", got, before)
	}
}

func claudeEnrollmentFixture(id domain.AuthIdentityID, account string) (domain.AuthIdentity, runnerio.EnrollmentBootstrap) {
	enrollmentID := domain.ClientEnrollmentID(string(id) + "/claude_code")
	return domain.AuthIdentity{
		ID: id, Provider: "claude", AccountBinding: account, AuthStoreMutationLease: true,
		Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-main-auth", RefreshStrategy: domain.RefreshOnDemand},
	}, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: id, HarnessClient: domain.HarnessClientClaudeCode,
			Route: "anthropic-subscription", AuthMethod: domain.AuthMethodSetupToken,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollmentID, AuthStoreVolume: "claude-main-auth",
			StoreManifestDigest: new(domain.Digest(contentaddr.Sum([]byte("token")))),
		},
	}
}
