package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type AuthIdentity struct {
	ID                     AuthIdentityID     `json:"id"`
	Provider               AuthProvider       `json:"provider"`
	AccountBinding         string             `json:"account_binding"`
	UsagePool              string             `json:"usage_pool"`
	Budget                 int64              `json:"budget"`
	AuthStoreMutationLease bool               `json:"auth_store_mutation_lease"`
	Enabled                bool               `json:"enabled"`
	CostOwner              string             `json:"cost_owner"`
	Interim                InterimClientFacts `json:"interim"`
}

type InterimClientFacts struct {
	AuthStoreVolume              string          `json:"auth_store_volume"`
	RefreshStrategy              RefreshStrategy `json:"refresh_strategy"`
	SupportsReadOnlyAuthSnapshot bool            `json:"supports_read_only_auth_snapshot"`
}

func (f InterimClientFacts) Present() bool { return f != InterimClientFacts{} }

func (i AuthIdentity) SameFixedBindings(other AuthIdentity) bool {
	return i.Provider == other.Provider &&
		i.AuthStoreMutationLease == other.AuthStoreMutationLease &&
		i.Interim == other.Interim
}

func (i AuthIdentity) EffectiveUsagePool() UsagePoolID {
	if i.UsagePool != "" {
		return UsagePoolID(i.UsagePool)
	}
	return UsagePoolID("identity:" + string(i.ID))
}

func (i AuthIdentity) Validate() error {
	if i.ID == "" {
		return fmt.Errorf("auth identity id: %w", ErrEmptyID)
	}
	if !i.Provider.valid() {
		return fmt.Errorf("auth identity %s provider %q: %w", i.ID, i.Provider, ErrInvalidAuthProvider)
	}
	if i.Budget < 0 {
		return fmt.Errorf("auth identity %s budget %d: %w", i.ID, i.Budget, ErrNonPositive)
	}
	if i.Interim.Present() {
		if !i.Interim.RefreshStrategy.valid() {
			return fmt.Errorf("auth identity %s interim refresh_strategy %q: %w",
				i.ID, i.Interim.RefreshStrategy, ErrInvalidRefreshStrategy)
		}
		if i.AuthStoreMutationLease && i.Interim.AuthStoreVolume == "" {
			return fmt.Errorf("auth identity %s interim auth_store_volume: %w", i.ID, ErrEmptyField)
		}
	}
	return nil
}

type AuthStoreMutationLease struct {
	AuthIdentityID    AuthIdentityID          `json:"auth_identity_id"`
	Holder            InvocationID            `json:"holder"`
	Fence             int64                   `json:"fence"`
	AcquiredAt        time.Time               `json:"acquired_at"`
	ExpiresAt         time.Time               `json:"expires_at"`
	ReleasedAt        *time.Time              `json:"released_at"`
	GenerationBinding *LeaseGenerationBinding `json:"generation_binding"`
}

type LeaseGenerationBinding struct {
	EnrollmentID        ClientEnrollmentID `json:"enrollment_id"`
	Generation          int                `json:"generation"`
	AuthStoreVolume     string             `json:"auth_store_volume"`
	StoreManifestDigest *Digest            `json:"store_manifest_digest"`
}

func (b LeaseGenerationBinding) Validate() error {
	if b.EnrollmentID == "" {
		return fmt.Errorf("lease generation binding enrollment_id: %w", ErrEmptyID)
	}
	if b.Generation < 0 {
		return fmt.Errorf("lease generation binding %s generation %d: %w",
			b.EnrollmentID, b.Generation, ErrNonPositive)
	}
	if b.AuthStoreVolume == "" {
		return fmt.Errorf("lease generation binding %s auth_store_volume: %w", b.EnrollmentID, ErrEmptyField)
	}
	if b.StoreManifestDigest != nil && !contentaddr.Valid(string(*b.StoreManifestDigest)) {
		return fmt.Errorf("lease generation binding %s store_manifest_digest %q: %w",
			b.EnrollmentID, *b.StoreManifestDigest, ErrInvalidDigest)
	}
	return nil
}

func (l AuthStoreMutationLease) Validate() error {
	if l.AuthIdentityID == "" {
		return fmt.Errorf("auth store mutation lease identity: %w", ErrEmptyID)
	}
	if l.Holder == "" {
		return fmt.Errorf("auth store mutation lease %s holder: %w", l.AuthIdentityID, ErrEmptyID)
	}
	if l.Fence < 1 {
		return fmt.Errorf("auth store mutation lease %s fence %d: %w", l.AuthIdentityID, l.Fence, ErrNonPositive)
	}
	if l.AcquiredAt.IsZero() {
		return fmt.Errorf("auth store mutation lease %s acquired_at: %w", l.AuthIdentityID, ErrMissingTimestamp)
	}
	if l.ExpiresAt.IsZero() {
		return fmt.Errorf("auth store mutation lease %s expires_at: %w", l.AuthIdentityID, ErrMissingTimestamp)
	}
	if !l.ExpiresAt.After(l.AcquiredAt) {
		return fmt.Errorf("auth store mutation lease %s expires_at %s, acquired_at %s: %w",
			l.AuthIdentityID, l.ExpiresAt, l.AcquiredAt, ErrTimestampOutOfOrder)
	}
	if l.ReleasedAt != nil {
		if l.ReleasedAt.Before(l.AcquiredAt) || l.ReleasedAt.After(l.ExpiresAt) {
			return fmt.Errorf("auth store mutation lease %s released_at %s, window %s..%s: %w",
				l.AuthIdentityID, l.ReleasedAt, l.AcquiredAt, l.ExpiresAt, ErrTimestampOutOfOrder)
		}
	}
	if l.GenerationBinding != nil {
		if err := l.GenerationBinding.Validate(); err != nil {
			return fmt.Errorf("auth store mutation lease %s: %w", l.AuthIdentityID, err)
		}
	}
	return nil
}

func (l AuthStoreMutationLease) HeldAt(now time.Time) bool {
	if l.ReleasedAt != nil {
		return false
	}
	return !now.Before(l.AcquiredAt) && now.Before(l.ExpiresAt)
}

type AuthStoreReadHold struct {
	AuthIdentityID AuthIdentityID `json:"auth_identity_id"`
	Holder         InvocationID   `json:"holder"`
	AcquiredAt     time.Time      `json:"acquired_at"`
	ExpiresAt      time.Time      `json:"expires_at"`
	ReleasedAt     *time.Time     `json:"released_at"`
}

func (h AuthStoreReadHold) Validate() error {
	if h.AuthIdentityID == "" {
		return fmt.Errorf("auth store read hold identity: %w", ErrEmptyID)
	}
	if h.Holder == "" {
		return fmt.Errorf("auth store read hold %s holder: %w", h.AuthIdentityID, ErrEmptyID)
	}
	if h.AcquiredAt.IsZero() {
		return fmt.Errorf("auth store read hold %s acquired_at: %w", h.AuthIdentityID, ErrMissingTimestamp)
	}
	if h.ExpiresAt.IsZero() {
		return fmt.Errorf("auth store read hold %s expires_at: %w", h.AuthIdentityID, ErrMissingTimestamp)
	}
	if !h.ExpiresAt.After(h.AcquiredAt) {
		return fmt.Errorf("auth store read hold %s expires_at %s, acquired_at %s: %w",
			h.AuthIdentityID, h.ExpiresAt, h.AcquiredAt, ErrTimestampOutOfOrder)
	}
	if h.ReleasedAt != nil && (h.ReleasedAt.Before(h.AcquiredAt) || h.ReleasedAt.After(h.ExpiresAt)) {
		return fmt.Errorf("auth store read hold %s released_at %s, window %s..%s: %w",
			h.AuthIdentityID, h.ReleasedAt, h.AcquiredAt, h.ExpiresAt, ErrTimestampOutOfOrder)
	}
	return nil
}

func (h AuthStoreReadHold) HeldAt(now time.Time) bool {
	if h.ReleasedAt != nil {
		return false
	}
	return !now.Before(h.AcquiredAt) && now.Before(h.ExpiresAt)
}

func ValidateAuthIdentityTransition(old, updated AuthIdentity) error {
	if updated.ID != old.ID {
		return fmt.Errorf("auth identity %s: identity would change from %s: %w",
			updated.ID, old.ID, ErrImmutableTransition)
	}
	if !updated.SameFixedBindings(old) {
		return fmt.Errorf("auth identity %s: fixed bindings would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	if old.AccountBinding != "" && updated.AccountBinding != old.AccountBinding {
		return fmt.Errorf("auth identity %s: account binding would change from %q: %w",
			updated.ID, old.AccountBinding, ErrImmutableTransition)
	}
	if old.UsagePool != "" && updated.UsagePool != old.UsagePool {
		return fmt.Errorf("auth identity %s: usage pool would change from %q: %w",
			updated.ID, old.UsagePool, ErrImmutableTransition)
	}
	return nil
}
