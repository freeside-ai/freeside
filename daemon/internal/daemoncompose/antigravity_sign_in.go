package daemoncompose

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	antigravitySignInLease    = 45 * time.Minute
	antigravitySignInTeardown = time.Minute
)

func AntigravitySignInBackend(ctx context.Context, st *store.Store, stateDir string) (*cordon.Backend, error) {
	var settings RunSettings
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		settings, err = readInstanceRunSettings(ctx, tx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the cordon settings: %w", err)
	}
	if settings.Instance.Cordon == nil {
		return nil, errors.New("an Antigravity sign-in is checked under the cordon, and no cordon section is saved; " +
			"set it with freesided settings set -section cordon")
	}
	account, err := cordon.LookupAccount()
	if err != nil {
		return nil, err
	}
	config, err := cordon.NewDaemonConfig(newCordonBackendConfig(settings.Instance.Cordon), account, stateDir, nil, nil)
	if err != nil {
		return nil, err
	}
	return cordon.New(config, cordonhost.NoForgeSeeder{})
}

type AntigravityFirstSignIn struct {
	AuthIdentityID domain.AuthIdentityID
	Route          string
	CostOwner      string
}

type AntigravitySignIn struct {
	Store          *store.Store
	EnrollmentID   domain.ClientEnrollmentID
	Host           domain.ExecutionHostID
	Home           cordon.AntigravityHome
	AccountBinding string
	CallApproval   []domain.AntigravityCallKind
	First          *AntigravityFirstSignIn

	AtConsole     func(context.Context) (tier string, err error)
	RemoveNewHome func() error

	Now func() time.Time
}

type AntigravitySignInResult struct {
	AuthIdentityID  domain.AuthIdentityID     `json:"auth_identity_id"`
	EnrollmentID    domain.ClientEnrollmentID `json:"enrollment_id"`
	ExecutionHostID domain.ExecutionHostID    `json:"execution_host_id"`
	AuthStoreVolume string                    `json:"auth_store_volume"`
	Generation      int                       `json:"generation"`
	Tier            string                    `json:"tier,omitempty"`
	ReplacedHome    string                    `json:"replaced_home,omitempty"`
}

func (s AntigravitySignIn) Record(ctx context.Context) (_ AntigravitySignInResult, err error) {
	if err := domain.ValidateAntigravityCallKinds(s.CallApproval); err != nil {
		return AntigravitySignInResult{}, err
	}
	if s.AccountBinding == "" || (s.AtConsole == nil) != (s.RemoveNewHome == nil) {
		return AntigravitySignInResult{}, errors.New("the Antigravity sign-in is incomplete")
	}
	holder := domain.InvocationID("antigravity-sign-in-" + rand.Text())
	lease, enrollment, replaced, err := s.begin(ctx, holder)
	if err != nil {
		return AntigravitySignInResult{}, fmt.Errorf("begin the Antigravity sign-in: %w", err)
	}
	defer func() { err = errors.Join(err, s.release(ctx, lease)) }()
	var tier string
	if s.AtConsole != nil {
		if tier, err = s.AtConsole(ctx); err != nil {
			return AntigravitySignInResult{}, err
		}
	}
	generation, err := s.append(ctx, lease)
	if err != nil {
		err = fmt.Errorf("record the Antigravity sign-in: %w", err)
		if s.RemoveNewHome != nil {
			err = errors.Join(err, s.RemoveNewHome())
		}
		return AntigravitySignInResult{}, err
	}
	return AntigravitySignInResult{
		AuthIdentityID: enrollment.AuthIdentityID, EnrollmentID: enrollment.ID, ExecutionHostID: s.Host,
		AuthStoreVolume: generation.AuthStoreVolume, Generation: generation.Ordinal, Tier: tier, ReplacedHome: replaced,
	}, nil
}

func (s AntigravitySignIn) begin(ctx context.Context, holder domain.InvocationID) (
	lease domain.CLIHeldHomeLease, enrollment domain.ClientEnrollment, replaced string, err error,
) {
	now := s.Now()
	acquire := func(tx *store.InternalTx) error {
		var err error
		if enrollment, err = tx.GetClientEnrollment(ctx, s.EnrollmentID); err != nil {
			return err
		}
		if enrollment.HarnessClient != domain.HarnessClientAntigravityCLI || !enrollment.AuthMethod.SignsInPerHost() {
			return fmt.Errorf("client enrollment %s is a %s enrollment with auth method %s, not an antigravity_cli sign-in",
				enrollment.ID, enrollment.HarnessClient, enrollment.AuthMethod)
		}
		if enrollment.AccountBinding != s.AccountBinding {
			return fmt.Errorf(
				"client enrollment %s is bound to account %q, not %q; a different Google account is a new identity: %w",
				enrollment.ID, enrollment.AccountBinding, s.AccountBinding, domain.ErrAccountBindingMismatch)
		}
		switch last, err := tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, s.Host); {
		case err == nil:
			replaced = last.AuthStoreVolume
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		if replaced == s.Home.Locator() {
			return fmt.Errorf("home %s is already recorded on host %s; sign in again at its console for a new one",
				replaced, s.Host)
		}
		lease, err = tx.AcquireCLIHeldHomeLease(
			ctx, enrollment.ID, s.Host, s.Home.Locator(), holder, now, now.Add(antigravitySignInLease))
		return err
	}
	if s.First == nil {
		err = s.Store.WriteInternal(ctx, acquire)
	} else {
		err = s.Store.Write(ctx, func(tx *store.WriteTx) error {
			if err := s.recordFirst(ctx, tx, now); err != nil {
				return err
			}
			return acquire(&tx.InternalTx)
		})
	}
	return lease, enrollment, replaced, err
}

func (s AntigravitySignIn) recordFirst(ctx context.Context, tx *store.WriteTx, now time.Time) error {
	identity := domain.AuthIdentity{
		ID: s.First.AuthIdentityID, Provider: domain.AuthProviderGoogle, AccountBinding: s.AccountBinding,
		AuthStoreMutationLease: true, Enabled: true, CostOwner: s.First.CostOwner,
	}
	if err := credential.RecordEnrollingIdentity(ctx, tx, identity, false, now); err != nil {
		return err
	}
	return credential.RecordEnrollmentBootstrap(ctx, tx, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: s.EnrollmentID, AuthIdentityID: s.First.AuthIdentityID,
			HarnessClient: domain.HarnessClientAntigravityCLI, Route: s.First.Route,
			AuthMethod: domain.AuthMethodCLIHeld, CredentialMode: domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true, AccountBinding: s.AccountBinding,
		},
		Binding: domain.LeaseGenerationBinding{EnrollmentID: s.EnrollmentID, AuthStoreVolume: s.Home.Locator()},
	}, now)
}

func (s AntigravitySignIn) append(ctx context.Context, lease domain.CLIHeldHomeLease) (domain.EnrollmentGeneration, error) {
	var generation domain.EnrollmentGeneration
	err := s.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		now := s.Now()
		var err error
		if generation, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: s.EnrollmentID, AuthStoreVolume: lease.AuthStoreVolume, LeaseFence: lease.Fence,
			AccountBinding: s.AccountBinding, RecordedAt: now, ExecutionHostID: s.Host,
		}, now); err != nil {
			return err
		}
		if len(s.CallApproval) == 0 {
			return nil
		}
		return tx.RecordAntigravityCallApproval(ctx, domain.AntigravityCallApproval{
			EnrollmentID: s.EnrollmentID, Generation: generation.Ordinal, Kinds: s.CallApproval, ApprovedAt: now,
		})
	})
	return generation, err
}

func (s AntigravitySignIn) release(ctx context.Context, lease domain.CLIHeldHomeLease) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), antigravitySignInTeardown)
	defer cancel()
	err := s.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseCLIHeldHomeLease(ctx, lease.EnrollmentID, lease.ExecutionHostID, lease.Holder, lease.Fence, s.Now())
	})
	if errors.Is(err, store.ErrLeaseNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("release the Antigravity sign-in: %w", err)
	}
	return nil
}
