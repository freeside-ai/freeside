package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const enrollmentManifest = domain.Digest(
	"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

const staleManifest = domain.Digest(
	"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

func enrollmentIdentity() domain.AuthIdentity {
	return domain.AuthIdentity{
		ID: "auth-1", Provider: "openai", AccountBinding: "acct-1",
		UsagePool: "pool-1", AuthStoreMutationLease: true,
		Enabled: true,
	}
}

func codexEnrollment() domain.ClientEnrollment {
	return domain.ClientEnrollment{
		ID: "enroll-1", AuthIdentityID: "auth-1",
		HarnessClient: domain.HarnessClientCodexCLI, Route: "openai_chatgpt_codex",
		AuthMethod:      domain.AuthMethodOAuth,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: "acct-1",
	}
}

func enrollmentEntry(fence int64) domain.EnrollmentGeneration {
	expiry := time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)
	return domain.EnrollmentGeneration{
		EnrollmentID: "enroll-1", AuthStoreVolume: "codex-store",
		StoreManifestDigest: new(enrollmentManifest), LeaseFence: fence,
		AccountBinding: "acct-1", TokenExpiry: &expiry,
		RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func openEnrollmentStore(t *testing.T) *Store {
	t.Helper()
	s := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	return s
}

func recordEnrollmentFixtures(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	if err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, enrollmentIdentity(),
			time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, codexEnrollment(),
			time.Date(2026, 1, 2, 3, 1, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("record fixtures: %v", err)
	}
}

func TestRecordClientEnrollment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recordedAt := time.Date(2026, 1, 2, 3, 1, 0, 0, time.UTC)

	t.Run("identity without account binding refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		unbound := enrollmentIdentity()
		unbound.AccountBinding = ""
		err := s.Write(ctx, func(tx *WriteTx) error {
			if err := tx.RecordAuthIdentity(ctx, unbound, recordedAt); err != nil {
				return err
			}
			return tx.RecordClientEnrollment(ctx, codexEnrollment(), recordedAt)
		})
		if !errors.Is(err, domain.ErrAccountBindingMismatch) {
			t.Fatalf("RecordClientEnrollment = %v, want %v", err, domain.ErrAccountBindingMismatch)
		}
	})

	t.Run("credential for another account refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		foreign := codexEnrollment()
		foreign.AccountBinding = "acct-2"
		err := s.Write(ctx, func(tx *WriteTx) error {
			if err := tx.RecordAuthIdentity(ctx, enrollmentIdentity(), recordedAt); err != nil {
				return err
			}
			return tx.RecordClientEnrollment(ctx, foreign, recordedAt)
		})
		if !errors.Is(err, domain.ErrAccountBindingMismatch) {
			t.Fatalf("RecordClientEnrollment = %v, want %v", err, domain.ErrAccountBindingMismatch)
		}
	})

	t.Run("replay converges and a rewrite fails", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		if err := s.Write(ctx, func(tx *WriteTx) error {
			return tx.RecordClientEnrollment(ctx, codexEnrollment(),
				time.Date(2026, 1, 2, 3, 1, 0, 0, time.UTC))
		}); err != nil {
			t.Fatalf("byte-identical replay = %v, want nil", err)
		}
		rewritten := codexEnrollment()
		rewritten.Route = "openai_platform"
		err := s.Write(ctx, func(tx *WriteTx) error {
			return tx.RecordClientEnrollment(ctx, rewritten, recordedAt)
		})
		if !errors.Is(err, ErrImmutableConflict) {
			t.Fatalf("rewrite = %v, want %v", err, ErrImmutableConflict)
		}
	})

	t.Run("read re-gates the identity binding", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		if _, err := s.db.ExecContext(ctx, `
UPDATE auth_identities
SET account_binding = 'acct-stolen',
    body = json_set(body, '$.identity.account_binding', 'acct-stolen')
WHERE id = 'auth-1'`); err != nil {
			t.Fatalf("tamper: %v", err)
		}
		err := s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetClientEnrollment(ctx, "enroll-1")
			return err
		})
		if !errors.Is(err, domain.ErrAccountBindingMismatch) {
			t.Fatalf("re-gated read = %v, want %v", err, domain.ErrAccountBindingMismatch)
		}
	})

	t.Run("column and body cross-checked", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		if _, err := s.db.ExecContext(ctx, `
UPDATE client_enrollments
SET body = json_set(body, '$.enrollment.route', 'openai_platform')
WHERE id = 'enroll-1'`); err != nil {
			t.Fatalf("tamper: %v", err)
		}
		err := s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetClientEnrollment(ctx, "enroll-1")
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("cross-checked read = %v, want %v", err, errRowInconsistent)
		}
	})
}

func TestListIdentitiesAndEnrollments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("lists in id order", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		interim := domain.AuthIdentity{
			ID: "auth-0", Provider: "claude", AuthStoreMutationLease: true,
			Enabled: true,
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: "claude-auth", RefreshStrategy: domain.RefreshOnDemand,
			},
		}
		if err := s.Write(ctx, func(tx *WriteTx) error {
			return tx.RecordAuthIdentity(ctx, interim, time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC))
		}); err != nil {
			t.Fatalf("record interim identity: %v", err)
		}
		var identities []domain.AuthIdentity
		var enrolled, none []domain.ClientEnrollment
		if err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			if identities, err = tx.ListAuthIdentities(ctx); err != nil {
				return err
			}
			if enrolled, err = tx.ListClientEnrollments(ctx, "auth-1"); err != nil {
				return err
			}
			none, err = tx.ListClientEnrollments(ctx, "auth-0")
			return err
		}); err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(identities) != 2 || identities[0] != interim || identities[1] != enrollmentIdentity() {
			t.Fatalf("identities = %+v", identities)
		}
		if len(enrolled) != 1 || enrolled[0] != codexEnrollment() {
			t.Fatalf("enrollments = %+v", enrolled)
		}
		if len(none) != 0 {
			t.Fatalf("interim identity enrollments = %+v, want none", none)
		}
	})

	t.Run("an enrollment failing the re-gate fails the listing", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		if _, err := s.db.ExecContext(ctx, `
UPDATE auth_identities
SET account_binding = '',
    body = json_set(body, '$.identity.account_binding', '')
WHERE id = 'auth-1'`); err != nil {
			t.Fatalf("tamper: %v", err)
		}
		err := s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListClientEnrollments(ctx, "auth-1")
			return err
		})
		if !errors.Is(err, domain.ErrAccountBindingMismatch) {
			t.Fatalf("listing = %v, want %v", err, domain.ErrAccountBindingMismatch)
		}
	})

	t.Run("an inconsistent identity row fails the listing", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		if _, err := s.db.ExecContext(ctx, `
UPDATE auth_identities SET cost_owner = 'someone-else' WHERE id = 'auth-1'`); err != nil {
			t.Fatalf("tamper: %v", err)
		}
		err := s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListAuthIdentities(ctx)
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("listing = %v, want %v", err, errRowInconsistent)
		}
	})
}

func TestAccountBindingUnique(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordedAt := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	second := enrollmentIdentity()
	second.ID = "auth-2"
	err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, enrollmentIdentity(), recordedAt); err != nil {
			return err
		}
		return tx.RecordAuthIdentity(ctx, second, recordedAt)
	})
	if !errors.Is(err, domain.ErrAccountBindingTaken) {
		t.Fatalf("second identity for one account = %v, want %v", err, domain.ErrAccountBindingTaken)
	}
}

func TestAppendEnrollmentGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leaseStart := time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC)
	leaseEnd := leaseStart.Add(10 * time.Minute)
	inWindow := leaseStart.Add(time.Minute)

	acquire := func(t *testing.T, s *Store, binding *domain.LeaseGenerationBinding) domain.AuthStoreMutationLease {
		t.Helper()
		var lease domain.AuthStoreMutationLease
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			var err error
			lease, err = tx.AcquireAuthStoreMutationLeaseBound(
				ctx, "auth-1", "inv-refresh", binding, leaseStart, leaseEnd)
			return err
		}); err != nil {
			t.Fatalf("acquire lease: %v", err)
		}
		return lease
	}

	t.Run("ordinal is store-assigned and contiguous", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0,
			AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
		})
		var stamped domain.EnrollmentGeneration
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			var err error
			stamped, err = tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), inWindow)
			return err
		}); err != nil {
			t.Fatalf("bootstrap append: %v", err)
		}
		if stamped.Ordinal != 1 {
			t.Fatalf("bootstrap append stamped ordinal %d", stamped.Ordinal)
		}
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), inWindow)
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseBindingStale) {
			t.Fatalf("append under a consumed binding = %v, want %v", err, ErrEnrollmentLeaseBindingStale)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.ReleaseAuthStoreMutationLease(
				ctx, "auth-1", "inv-refresh", 1, inWindow.Add(time.Minute))
		}); err != nil {
			t.Fatalf("release lease: %v", err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AcquireAuthStoreMutationLeaseBound(
				ctx, "auth-1", "inv-refresh", &domain.LeaseGenerationBinding{
					EnrollmentID: "enroll-1", Generation: 1,
					AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
				}, inWindow.Add(2*time.Minute), leaseEnd)
			return err
		}); err != nil {
			t.Fatalf("re-acquire lease: %v", err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			var err error
			stamped, err = tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(2), inWindow.Add(3*time.Minute))
			return err
		}); err != nil {
			t.Fatalf("second append: %v", err)
		}
		if stamped.Ordinal != 2 {
			t.Fatalf("second append stamped ordinal %d", stamped.Ordinal)
		}
		var current domain.EnrollmentGeneration
		if err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			current, err = tx.CurrentEnrollmentGeneration(ctx, "enroll-1")
			return err
		}); err != nil {
			t.Fatalf("current generation: %v", err)
		}
		if current.Ordinal != 2 {
			t.Fatalf("current ordinal = %d, want 2", current.Ordinal)
		}
		var first domain.EnrollmentGeneration
		if err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			first, err = tx.GetEnrollmentGeneration(ctx, "enroll-1", 1)
			return err
		}); err != nil {
			t.Fatalf("get generation 1: %v", err)
		}
		if first.Ordinal != 1 {
			t.Fatalf("generation 1 ordinal = %d", first.Ordinal)
		}
	})

	t.Run("caller-supplied ordinal refused", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, nil)
		entry := enrollmentEntry(1)
		entry.Ordinal = 1
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, entry, inWindow)
			return err
		})
		if !errors.Is(err, ErrEnrollmentOrdinalSupplied) {
			t.Fatalf("append = %v, want %v", err, ErrEnrollmentOrdinalSupplied)
		}
	})

	t.Run("no lease refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), inWindow)
			return err
		})
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("append without lease = %v, want %v", err, ErrNotFound)
		}
	})

	t.Run("stale fence refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, nil)
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(7), inWindow)
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseNotHeld) {
			t.Fatalf("append with stale fence = %v, want %v", err, ErrEnrollmentLeaseNotHeld)
		}
	})

	t.Run("expired window refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, nil)
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), leaseEnd.Add(time.Second))
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseNotHeld) {
			t.Fatalf("append past expiry = %v, want %v", err, ErrEnrollmentLeaseNotHeld)
		}
	})

	t.Run("bound lease guards its exact store", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		lease := acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0,
			AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
		})
		if lease.GenerationBinding == nil {
			t.Fatal("acquired lease carries no generation binding")
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(lease.Fence), inWindow)
			return err
		}); err != nil {
			t.Fatalf("append under matching binding: %v", err)
		}
		foreign := enrollmentEntry(lease.Fence)
		foreign.AuthStoreVolume = "other-store"
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, foreign, inWindow)
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseBindingMismatch) {
			t.Fatalf("append against another store = %v, want %v", err, ErrEnrollmentLeaseBindingMismatch)
		}
	})

	t.Run("unbound fence refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, nil)
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), inWindow)
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseBindingMismatch) {
			t.Fatalf("append under an unbound fence = %v, want %v", err, ErrEnrollmentLeaseBindingMismatch)
		}
	})

	t.Run("binding not naming the current generation refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 3,
			AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
		})
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), inWindow)
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseBindingStale) {
			t.Fatalf("append from a fabricated generation = %v, want %v",
				err, ErrEnrollmentLeaseBindingStale)
		}
	})

	t.Run("binding naming a superseded manifest refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0,
			AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
		})
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(1), inWindow)
			return err
		}); err != nil {
			t.Fatalf("bootstrap append: %v", err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.ReleaseAuthStoreMutationLease(
				ctx, "auth-1", "inv-refresh", 1, inWindow.Add(time.Minute))
		}); err != nil {
			t.Fatalf("release lease: %v", err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AcquireAuthStoreMutationLeaseBound(
				ctx, "auth-1", "inv-refresh", &domain.LeaseGenerationBinding{
					EnrollmentID: "enroll-1", Generation: 1,
					AuthStoreVolume: "codex-store", StoreManifestDigest: new(staleManifest),
				}, inWindow.Add(2*time.Minute), leaseEnd)
			return err
		}); err != nil {
			t.Fatalf("re-acquire lease: %v", err)
		}
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(2), inWindow.Add(3*time.Minute))
			return err
		})
		if !errors.Is(err, ErrEnrollmentLeaseBindingStale) {
			t.Fatalf("append from superseded bytes = %v, want %v",
				err, ErrEnrollmentLeaseBindingStale)
		}
	})

	t.Run("expiry the method cannot observe refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0,
			AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
		})
		entry := enrollmentEntry(1)
		entry.TokenExpiry = nil
		err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, entry, inWindow)
			return err
		})
		if !errors.Is(err, domain.ErrGenerationExpiryInconsistent) {
			t.Fatalf("append without observable expiry = %v, want %v",
				err, domain.ErrGenerationExpiryInconsistent)
		}
	})
}

func recordCLIHeldFixtures(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	identity := enrollmentIdentity()
	identity.Provider = domain.AuthProviderGoogle
	enrollment := codexEnrollment()
	enrollment.HarnessClient = domain.HarnessClientAntigravityCLI
	enrollment.Route = "google_antigravity"
	enrollment.AuthMethod = domain.AuthMethodCLIHeld
	enrollment.RefreshStrategy = domain.RefreshExternal
	if err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, identity,
			time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, enrollment,
			time.Date(2026, 1, 2, 3, 1, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("record cli-held fixtures: %v", err)
	}
}

func TestRecordClientEnrollmentOneAntigravityAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recordedAt := time.Date(2026, 1, 2, 3, 5, 0, 0, time.UTC)
	s := openEnrollmentStore(t)
	recordCLIHeldFixtures(t, s)

	second := domain.AuthIdentity{
		ID: "auth-2", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-2",
		AuthStoreMutationLease: true, Enabled: true,
	}
	secondEnrollment := domain.ClientEnrollment{
		ID: "enroll-2", AuthIdentityID: "auth-2", HarnessClient: domain.HarnessClientAntigravityCLI,
		Route: "google_antigravity", AuthMethod: domain.AuthMethodCLIHeld,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: "acct-2",
	}
	err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, second, recordedAt); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, secondEnrollment, recordedAt)
	})
	if !errors.Is(err, ErrAntigravityEnrollmentExists) {
		t.Fatalf("second Antigravity enrollment = %v, want %v", err, ErrAntigravityEnrollmentExists)
	}

	if err := s.Write(ctx, func(tx *WriteTx) error {
		first, err := tx.GetClientEnrollment(ctx, "enroll-1")
		if err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, first, time.Date(2026, 1, 2, 3, 1, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("replay of the recorded Antigravity enrollment = %v, want nil", err)
	}

	claude := domain.AuthIdentity{
		ID: "auth-3", Provider: domain.AuthProviderClaude, AccountBinding: "acct-3",
		AuthStoreMutationLease: true, Enabled: true,
	}
	codex := enrollmentIdentity()
	codex.ID, codex.AccountBinding, codex.UsagePool = "auth-4", "acct-4", "pool-4"
	codexBeside := codexEnrollment()
	codexBeside.ID, codexBeside.AuthIdentityID, codexBeside.AccountBinding = "enroll-4", "auth-4", "acct-4"
	if err := s.Write(ctx, func(tx *WriteTx) error {
		for _, identity := range []domain.AuthIdentity{claude, codex} {
			if err := tx.RecordAuthIdentity(ctx, identity, recordedAt); err != nil {
				return err
			}
		}
		if err := tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
			ID: "enroll-3", AuthIdentityID: "auth-3", HarnessClient: domain.HarnessClientClaudeCode,
			Route: "anthropic_claude_code", AuthMethod: domain.AuthMethodSetupToken,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: "acct-3",
		}, recordedAt); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, codexBeside, recordedAt)
	}); err != nil {
		t.Fatalf("Claude and Codex enrollments beside an Antigravity one = %v, want nil", err)
	}
}

func TestAppendEnrollmentGenerationDigestByMethod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leaseStart := time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC)
	leaseEnd := leaseStart.Add(10 * time.Minute)
	inWindow := leaseStart.Add(time.Minute)

	acquire := func(t *testing.T, s *Store, binding *domain.LeaseGenerationBinding, at time.Time) {
		t.Helper()
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AcquireAuthStoreMutationLeaseBound(
				ctx, "auth-1", "inv-refresh", binding, at, leaseEnd)
			return err
		}); err != nil {
			t.Fatalf("acquire lease: %v", err)
		}
	}
	undigestedEntry := func(fence int64) domain.EnrollmentGeneration {
		entry := enrollmentEntry(fence)
		entry.StoreManifestDigest, entry.TokenExpiry = nil, nil
		return entry
	}
	appendEntry := func(s *Store, entry domain.EnrollmentGeneration, at time.Time) error {
		return s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.AppendEnrollmentGeneration(ctx, entry, at)
			return err
		})
	}

	t.Run("cli-held generations record and read back no digest", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordCLIHeldFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0, AuthStoreVolume: "codex-store",
		}, leaseStart)
		if err := appendEntry(s, undigestedEntry(1), inWindow); err != nil {
			t.Fatalf("bootstrap append: %v", err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.ReleaseAuthStoreMutationLease(
				ctx, "auth-1", "inv-refresh", 1, inWindow.Add(time.Minute))
		}); err != nil {
			t.Fatalf("release lease: %v", err)
		}
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 1, AuthStoreVolume: "codex-store",
		}, inWindow.Add(2*time.Minute))
		if err := appendEntry(s, undigestedEntry(2), inWindow.Add(3*time.Minute)); err != nil {
			t.Fatalf("second append: %v", err)
		}

		var current, first domain.EnrollmentGeneration
		if err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			if current, err = tx.CurrentEnrollmentGeneration(ctx, "enroll-1"); err != nil {
				return err
			}
			first, err = tx.GetEnrollmentGeneration(ctx, "enroll-1", 1)
			return err
		}); err != nil {
			t.Fatalf("read generations: %v", err)
		}
		if current.Ordinal != 2 || current.StoreManifestDigest != nil {
			t.Fatalf("current generation = ordinal %d, digest %v; want 2, none",
				current.Ordinal, current.StoreManifestDigest)
		}
		if first.Ordinal != 1 || first.StoreManifestDigest != nil {
			t.Fatalf("generation 1 = ordinal %d, digest %v; want 1, none",
				first.Ordinal, first.StoreManifestDigest)
		}
	})

	t.Run("cli-held binding with a digest refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordCLIHeldFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0,
			AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
		}, leaseStart)
		err := appendEntry(s, undigestedEntry(1), inWindow)
		if !errors.Is(err, ErrEnrollmentLeaseBindingMismatch) {
			t.Fatalf("append under a digested cli-held binding = %v, want %v",
				err, ErrEnrollmentLeaseBindingMismatch)
		}
	})

	t.Run("store-read binding without a digest refuses", func(t *testing.T) {
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		acquire(t, s, &domain.LeaseGenerationBinding{
			EnrollmentID: "enroll-1", Generation: 0, AuthStoreVolume: "codex-store",
		}, leaseStart)
		err := appendEntry(s, enrollmentEntry(1), inWindow)
		if !errors.Is(err, ErrEnrollmentLeaseBindingMismatch) {
			t.Fatalf("append under an undigested oauth binding = %v, want %v",
				err, ErrEnrollmentLeaseBindingMismatch)
		}
	})
}

func TestBoundLeaseSurvivesRenewal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	start := time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC)
	binding := &domain.LeaseGenerationBinding{
		EnrollmentID: "enroll-1", Generation: 1,
		AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(
			ctx, "auth-1", "inv-refresh", binding, start, start.Add(5*time.Minute))
		if err != nil {
			return err
		}
		renewed, err := tx.RenewAuthStoreMutationLease(
			ctx, "auth-1", "inv-refresh", lease.Fence,
			start.Add(time.Minute), start.Add(10*time.Minute))
		if err != nil {
			return err
		}
		if renewed.GenerationBinding == nil || !reflect.DeepEqual(*renewed.GenerationBinding, *binding) {
			return fmt.Errorf("renewed lease binding = %+v, want %+v",
				renewed.GenerationBinding, binding)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var got domain.AuthStoreMutationLease
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		got, err = tx.GetAuthStoreMutationLease(ctx, "auth-1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got.GenerationBinding == nil || !reflect.DeepEqual(*got.GenerationBinding, *binding) {
		t.Fatalf("reconstructed lease binding = %+v, want %+v", got.GenerationBinding, binding)
	}
}

func appendBootstrapGeneration(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	start := time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(
			ctx, "auth-1", "inv-refresh", &domain.LeaseGenerationBinding{
				EnrollmentID: "enroll-1", Generation: 0,
				AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
			}, start, start.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(lease.Fence), start.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("bootstrap append: %v", err)
	}
}

func secondCodexEnrollment(id domain.ClientEnrollmentID) domain.ClientEnrollment {
	e := codexEnrollment()
	e.ID, e.Route = id, "openai_api"
	return e
}

func TestRecordClientEnrollmentRefusesAnUnrecordedIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordClientEnrollment(ctx, codexEnrollment(),
			time.Date(2026, 1, 2, 3, 1, 0, 0, time.UTC))
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("enrollment under an unrecorded identity = %v, want ErrNotFound", err)
	}
}

func TestGetClientEnrollmentCrossChecksRecordedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	if _, err := s.db.ExecContext(ctx, `
UPDATE client_enrollments SET recorded_at = '2026-01-02T03:09:00Z' WHERE id = 'enroll-1'`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetClientEnrollment(ctx, "enroll-1")
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("recorded_at column off its body = %v, want errRowInconsistent", err)
	}
}

func TestListClientEnrollmentsInIDOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordClientEnrollment(ctx, secondCodexEnrollment("enroll-0"),
			time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("record second enrollment: %v", err)
	}
	var listed []domain.ClientEnrollment
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		listed, err = tx.ListClientEnrollments(ctx, "auth-1")
		return err
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != 2 || listed[0].ID != "enroll-0" || listed[1].ID != "enroll-1" {
		t.Fatalf("listed = %+v, want enroll-0 then enroll-1", listed)
	}
}

func TestAppendEnrollmentGenerationRefusesABindingForAnotherEnrollment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordClientEnrollment(ctx, secondCodexEnrollment("enroll-2"),
			time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC))
	}); err != nil {
		t.Fatalf("record second enrollment: %v", err)
	}
	start := time.Date(2026, 1, 2, 3, 3, 0, 0, time.UTC)
	err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(
			ctx, "auth-1", "inv-refresh", &domain.LeaseGenerationBinding{
				EnrollmentID: "enroll-2", Generation: 0,
				AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
			}, start, start.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(ctx, enrollmentEntry(lease.Fence), start.Add(time.Minute))
		return err
	})
	if !errors.Is(err, ErrEnrollmentLeaseBindingMismatch) {
		t.Fatalf("append under another enrollment's binding = %v, want %v", err, ErrEnrollmentLeaseBindingMismatch)
	}
}

func TestEnrollmentGenerationReadReGatesTheAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	appendBootstrapGeneration(t, s)
	if _, err := s.db.ExecContext(ctx, `
UPDATE client_enrollment_generations
SET account_binding = 'acct-stolen',
    body = json_set(body, '$.account_binding', 'acct-stolen')
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetEnrollmentGeneration(ctx, "enroll-1", 1)
		return err
	})
	if !errors.Is(err, domain.ErrAccountBindingMismatch) {
		t.Fatalf("generation re-homed to another account = %v, want %v", err, domain.ErrAccountBindingMismatch)
	}
}

func TestEnrollmentGenerationReadCrossChecksColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	appendBootstrapGeneration(t, s)
	if _, err := s.db.ExecContext(ctx, `
UPDATE client_enrollment_generations SET lease_fence = 7
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.CurrentEnrollmentGeneration(ctx, "enroll-1")
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("lease_fence column off its body = %v, want errRowInconsistent", err)
	}
}

func TestGetClientEnrollmentCrossChecksEveryKeyColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ field, value string }{
		{"id", `"enroll-2"`},
		{"auth_identity_id", `"auth-2"`},
		{"auth_method", `"setup_token"`},
		{"credential_mode", `"local_trusted"`},
		{"refresh_strategy", `"refresh_external"`},
		{"supports_read_only_auth_snapshot", `false`},
		{"account_binding", `"acct-2"`},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			s := openEnrollmentStore(t)
			recordEnrollmentFixtures(t, s)
			if _, err := s.db.ExecContext(ctx, `UPDATE client_enrollments
SET body = json_set(body, ?, json(?))
WHERE id = 'enroll-1'`, "$.enrollment."+tc.field, tc.value); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err := s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetClientEnrollment(ctx, "enroll-1")
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("body %s disagreeing with its column = %v, want %v", tc.field, err, errRowInconsistent)
			}
		})
	}
}

func TestGetClientEnrollmentCrossChecksTheHarnessColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordEnrollmentFixtures(t, s)
	if _, err := s.db.ExecContext(ctx, `UPDATE client_enrollments SET harness_client = 'claude_code'
WHERE id = 'enroll-1'`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetClientEnrollment(ctx, "enroll-1")
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("harness column disagreeing with its body = %v, want %v", err, errRowInconsistent)
	}
}

func TestGetClientEnrollmentRefusesARecordedInstantOutsideUTC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		tamper string
		want   error
	}{
		{
			"the same instant at another offset",
			`UPDATE client_enrollments SET body = json_set(body, '$.recorded_at', '2026-01-02T04:01:00+01:00')
WHERE id = 'enroll-1'`,
			domain.ErrTimestampNotUTC,
		},
		{
			"a zero instant in column and body",
			`UPDATE client_enrollments SET recorded_at = '0001-01-01T00:00:00Z',
body = json_set(body, '$.recorded_at', '0001-01-01T00:00:00Z') WHERE id = 'enroll-1'`,
			domain.ErrMissingTimestamp,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openEnrollmentStore(t)
			recordEnrollmentFixtures(t, s)
			result, err := s.db.ExecContext(ctx, tc.tamper)
			if err != nil {
				t.Fatalf("tamper: %v", err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("tamper changed %d rows, %v", changed, err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetClientEnrollment(ctx, "enroll-1")
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("enrollment with %s = %v, want %v", tc.name, err, tc.want)
			}
		})
	}
}

func TestEnrollmentGenerationReadCrossChecksEachColumnAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ name, tamper string }{
		{"auth_store_volume", `UPDATE client_enrollment_generations SET auth_store_volume = 'other-store'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"store_manifest_digest", `UPDATE client_enrollment_generations SET store_manifest_digest =
			'sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"account_binding", `UPDATE client_enrollment_generations SET account_binding = 'acct-2'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"token_expiry", `UPDATE client_enrollment_generations SET token_expiry = '2026-01-09T00:00:00Z'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"absent token_expiry", `UPDATE client_enrollment_generations SET token_expiry = NULL
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"recorded_at", `UPDATE client_enrollment_generations SET recorded_at = '2026-01-09T00:00:00Z'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"body ordinal", `UPDATE client_enrollment_generations SET body = json_set(body, '$.ordinal', 2)
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openEnrollmentStore(t)
			recordEnrollmentFixtures(t, s)
			appendBootstrapGeneration(t, s)
			result, err := s.db.ExecContext(ctx, tc.tamper)
			if err != nil {
				t.Fatalf("tamper: %v", err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("tamper changed %d rows, %v", changed, err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.CurrentEnrollmentGeneration(ctx, "enroll-1")
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("%s off its body = %v, want %v", tc.name, err, errRowInconsistent)
			}
		})
	}
}

func TestRecordedAdmissionResolvesItsOwnGenerationAfterASuccessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openAgentAdmissionStore(t)
	first := seedAgentClosure(t, s)
	admission := agentBoundAdmission(t, first)
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("record admission on generation %d: %v", first.Ordinal, err)
	}
	leaseStart := time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC)
	rotated := enrollmentEntry(2)
	rotated.StoreManifestDigest = new(domain.Digest("sha256:" + strings.Repeat("c", 64)))
	var second domain.EnrollmentGeneration
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.ReleaseAuthStoreMutationLease(
			ctx, "auth-1", "inv-refresh", 1, leaseStart.Add(2*time.Minute)); err != nil {
			return err
		}
		if _, err := tx.AcquireAuthStoreMutationLeaseBound(
			ctx, "auth-1", "inv-refresh", &domain.LeaseGenerationBinding{
				EnrollmentID: "enroll-1", Generation: 1,
				AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
			}, leaseStart.Add(3*time.Minute), leaseStart.Add(10*time.Minute)); err != nil {
			return err
		}
		var err error
		second, err = tx.AppendEnrollmentGeneration(ctx, rotated, leaseStart.Add(4*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("append a generation with another store manifest: %v", err)
	}
	if second.Ordinal == first.Ordinal || *second.StoreManifestDigest == *first.StoreManifestDigest {
		t.Fatalf("second generation %+v does not differ from the first %+v", second, first)
	}
	var got domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		got, err = tx.GetExecutionAdmission(ctx, admission.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("read an admission on generation %d once %d is current: %v", first.Ordinal, second.Ordinal, err)
	}
	if got.AgentBinding == nil || got.AgentBinding.EnrollmentGeneration != first.Ordinal {
		t.Fatalf("read binding = %+v, want generation %d", got.AgentBinding, first.Ordinal)
	}
}
