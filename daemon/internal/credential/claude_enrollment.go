package credential

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	claudeEnrollmentLease          = 30 * time.Minute
	claudeEnrollmentReleaseTimeout = 30 * time.Second
)

var ErrHostEntryInUse = errors.New("the host token entry's name is already in use")

type ClaudeEnrollmentConfig struct {
	Token          runnerio.SetupToken
	AuthIdentityID domain.AuthIdentityID
	EnrollmentID   domain.ClientEnrollmentID
	Route          string
	CostOwner      string
	AccountBinding string
	EntryName      string

	Store      *EnrollmentStore
	HostTokens *claudetoken.Store
	CLI        *claudeinference.Driver
	Now        func() time.Time
}

type ClaudeEnrollmentResult struct {
	AuthIdentityID      domain.AuthIdentityID     `json:"auth_identity_id"`
	EnrollmentID        domain.ClientEnrollmentID `json:"enrollment_id"`
	AuthStoreVolume     string                    `json:"auth_store_volume"`
	StoreManifestDigest domain.Digest             `json:"store_manifest_digest"`
	Generation          int                       `json:"generation"`
}

func EnrollClaudeSetupToken(
	ctx context.Context, cfg ClaudeEnrollmentConfig,
) (_ ClaudeEnrollmentResult, retErr error) {
	if err := cfg.validate(); err != nil {
		return ClaudeEnrollmentResult{}, err
	}
	holder, err := newClaudeEnrollmentHolder()
	if err != nil {
		return ClaudeEnrollmentResult{}, err
	}
	digest := domain.Digest(contentaddr.Sum(cfg.Token.Reveal()))
	identity, bootstrap := cfg.records(digest)
	now := cfg.Now()
	lease, err := cfg.Store.beginHostEntry(ctx, identity, bootstrap, holder, now, now.Add(claudeEnrollmentLease))
	if err != nil {
		return ClaudeEnrollmentResult{}, fmt.Errorf("begin Claude auth enrollment: %w", err)
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claudeEnrollmentReleaseTimeout)
		defer cancel()
		if err := cfg.Store.releaseEnrollmentLease(releaseCtx, lease, cfg.Now()); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("release Claude auth enrollment lease: %w", err))
		}
	}()

	if err := probeSetupToken(ctx, cfg.CLI, cfg.Token); err != nil {
		return ClaudeEnrollmentResult{}, err
	}
	if err := cfg.HostTokens.Write(cfg.EntryName, cfg.Token.Reveal(), nil); err != nil {
		return ClaudeEnrollmentResult{}, fmt.Errorf("write the host token entry: %w", err)
	}
	recordedAt := cfg.Now()
	generation, err := cfg.Store.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.EntryName,
		StoreManifestDigest: &digest, LeaseFence: lease.Fence,
		AccountBinding: cfg.AccountBinding, RecordedAt: recordedAt,
	}, recordedAt)
	if err != nil {
		return ClaudeEnrollmentResult{}, fmt.Errorf(
			"record Claude enrollment generation (rerun auth add with the same -auth-volume): %w", err)
	}
	return ClaudeEnrollmentResult{
		AuthIdentityID: cfg.AuthIdentityID, EnrollmentID: cfg.EnrollmentID,
		AuthStoreVolume: cfg.EntryName, StoreManifestDigest: digest, Generation: generation.Ordinal,
	}, nil
}

func (cfg ClaudeEnrollmentConfig) validate() error {
	if len(cfg.Token.Reveal()) == 0 || cfg.AuthIdentityID == "" || cfg.EnrollmentID == "" ||
		cfg.Route == "" || cfg.AccountBinding == "" || cfg.EntryName == "" ||
		cfg.Store == nil || cfg.HostTokens == nil || cfg.CLI == nil || cfg.Now == nil {
		return errors.New("claude auth enrollment configuration is incomplete")
	}
	_, err := cfg.HostTokens.Read(cfg.EntryName)
	if err != nil && !errors.Is(err, claudetoken.ErrAbsent) && !errors.Is(err, claudetoken.ErrDamaged) {
		return fmt.Errorf("host token entry %q: %w", cfg.EntryName, err)
	}
	return nil
}

func (cfg ClaudeEnrollmentConfig) records(
	digest domain.Digest,
) (domain.AuthIdentity, runnerio.EnrollmentBootstrap) {
	return domain.AuthIdentity{
		ID: cfg.AuthIdentityID, Provider: domain.AuthProviderClaude, AccountBinding: cfg.AccountBinding,
		AuthStoreMutationLease: true, Enabled: true,
		CostOwner: cfg.CostOwner,
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: cfg.EntryName, RefreshStrategy: domain.RefreshOnDemand,
		},
	}, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: cfg.EnrollmentID, AuthIdentityID: cfg.AuthIdentityID,
			HarnessClient: domain.HarnessClientClaudeCode, Route: cfg.Route,
			AuthMethod:      domain.AuthMethodSetupToken,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: cfg.AccountBinding,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.EntryName, StoreManifestDigest: &digest,
		},
	}
}

func (a *EnrollmentStore) beginHostEntry(
	ctx context.Context, identity domain.AuthIdentity, bootstrap runnerio.EnrollmentBootstrap,
	holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	return a.begin(ctx, identity, bootstrap, holder, now, expiresAt, func(tx *store.ReadTx) error {
		return refuseUsedEntryName(ctx, tx, identity.ID, bootstrap.Binding.AuthStoreVolume)
	})
}

func refuseUsedEntryName(
	ctx context.Context, tx *store.ReadTx, enrolling domain.AuthIdentityID, name string,
) error {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return err
	}
	for _, identity := range identities {
		if identity.ID != enrolling && strings.EqualFold(identity.Interim.AuthStoreVolume, name) {
			return fmt.Errorf("%q, recorded for auth identity %s: %w", name, identity.ID, ErrHostEntryInUse)
		}
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return err
		}
		for _, enrollment := range enrollments {
			used, err := anyGenerationUses(ctx, tx, enrollment.ID, name)
			if err != nil {
				return err
			}
			if used {
				return fmt.Errorf("%q, recorded for client enrollment %s: %w", name, enrollment.ID, ErrHostEntryInUse)
			}
		}
	}
	return nil
}

func anyGenerationUses(
	ctx context.Context, tx *store.ReadTx, enrollment domain.ClientEnrollmentID, name string,
) (bool, error) {
	current, err := tx.CurrentEnrollmentGeneration(ctx, enrollment)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if strings.EqualFold(current.AuthStoreVolume, name) {
		return true, nil
	}
	for ordinal := 1; ordinal < current.Ordinal; ordinal++ {
		earlier, err := tx.GetEnrollmentGeneration(ctx, enrollment, ordinal)
		if err != nil {
			return false, err
		}
		if strings.EqualFold(earlier.AuthStoreVolume, name) {
			return true, nil
		}
	}
	return false, nil
}

func (a *EnrollmentStore) releaseEnrollmentLease(
	ctx context.Context, lease domain.AuthStoreMutationLease, releasedAt time.Time,
) error {
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreMutationLease(ctx, lease.AuthIdentityID, lease.Holder, lease.Fence, releasedAt)
	})
	if errors.Is(err, store.ErrLeaseNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return nil
	}
	return err
}

func newClaudeEnrollmentHolder() (domain.InvocationID, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("mint Claude auth enrollment holder")
	}
	return domain.InvocationID("claude-auth-enrollment-" + hex.EncodeToString(id[:])), nil
}

func cliSecret(token runnerio.SetupToken) inference.Secret { return inference.Secret(token.Reveal()) }
