package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const antigravityHomeVolumeSizeMB = 512

var ErrAntigravitySignInIncomplete = errors.New(
	"the Antigravity sign-in did not complete: the CLI reports it is not signed in")

var ErrCredentialVolumeExists = errors.New("credential volume already exists")

type AntigravitySignInRecorder interface {
	AppendSignedInGeneration(
		ctx context.Context, generation domain.EnrollmentGeneration, kinds []domain.AntigravityCallKind, now time.Time,
	) (domain.EnrollmentGeneration, error)
}

type AntigravityEnrollmentStore interface {
	Begin(
		ctx context.Context,
		identity domain.AuthIdentity,
		bootstrap EnrollmentBootstrap,
		holder domain.InvocationID,
		now, expiresAt time.Time,
	) (domain.AuthStoreMutationLease, error)
	AntigravitySignInRecorder
}

type AntigravityReSignInStore interface {
	BeginReSignIn(
		ctx context.Context, enrollment domain.ClientEnrollmentID, holder domain.InvocationID, now, expiresAt time.Time,
	) (domain.AuthStoreMutationLease, domain.ClientEnrollment, domain.EnrollmentGeneration, error)
	AntigravitySignInRecorder
}

type AntigravityTerminal struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

type AntigravityEnrollmentConfig struct {
	AuthIdentityID domain.AuthIdentityID
	EnrollmentID   domain.ClientEnrollmentID
	Route          string
	CostOwner      string
	AccountBinding string
	Volume         string
	Runtime        AttachedRuntime
	AgentImage     string
	Terminal       AntigravityTerminal
	CallApproval   []domain.AntigravityCallKind

	Store           AntigravityEnrollmentStore
	AuthStoreLeaser AuthStoreLeaser
	Now             func() time.Time

	LeaseDuration   time.Duration
	TeardownTimeout time.Duration

	config Config
}

type AntigravityReSignInConfig struct {
	EnrollmentID   domain.ClientEnrollmentID
	AccountBinding string
	Runtime        AttachedRuntime
	AgentImage     string
	Terminal       AntigravityTerminal
	CallApproval   []domain.AntigravityCallKind

	Store           AntigravityReSignInStore
	AuthStoreLeaser AuthStoreLeaser
	Now             func() time.Time

	LeaseDuration   time.Duration
	TeardownTimeout time.Duration

	config Config
}

type AntigravityEnrollmentResult struct {
	AuthIdentityID  domain.AuthIdentityID     `json:"auth_identity_id"`
	EnrollmentID    domain.ClientEnrollmentID `json:"enrollment_id"`
	AuthStoreVolume string                    `json:"auth_store_volume"`
	Generation      int                       `json:"generation"`
	Tier            string                    `json:"tier,omitempty"`
}

func EnrollAntigravity(
	ctx context.Context, cfg AntigravityEnrollmentConfig,
) (_ AntigravityEnrollmentResult, retErr error) {
	if err := normalizeAntigravityEnrollmentConfig(&cfg); err != nil {
		return AntigravityEnrollmentResult{}, err
	}
	identity := domain.AuthIdentity{
		ID: cfg.AuthIdentityID, Provider: domain.AuthProviderGoogle, AccountBinding: cfg.AccountBinding,
		AuthStoreMutationLease: true, Enabled: true, CostOwner: cfg.CostOwner,
	}
	bootstrap := EnrollmentBootstrap{
		Enrollment: antigravityEnrollment(cfg.EnrollmentID, cfg.AuthIdentityID, cfg.Route, cfg.AccountBinding),
		Binding:    domain.LeaseGenerationBinding{EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.Volume},
	}
	home := AntigravityHome{Runtime: cfg.Runtime, Image: cfg.AgentImage, Volume: cfg.Volume, config: cfg.config}
	if err := refuseExistingVolume(ctx, cfg.Runtime, cfg.Volume); err != nil {
		return AntigravityEnrollmentResult{}, err
	}
	owner, err := newOwnershipLabel()
	if err != nil {
		return AntigravityEnrollmentResult{}, errors.New("mint Antigravity auth enrollment holder")
	}
	holder := domain.InvocationID("antigravity-auth-enrollment-" + owner.Value)
	now := cfg.Now()
	lease, err := cfg.Store.Begin(ctx, identity, bootstrap, holder, now, now.Add(cfg.LeaseDuration))
	if err != nil {
		return AntigravityEnrollmentResult{}, fmt.Errorf("begin Antigravity auth enrollment: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, releaseAntigravityLease(
			ctx, cfg.AuthStoreLeaser, cfg.AuthIdentityID, holder, lease.Fence, cfg.Now, cfg.TeardownTimeout))
	}()

	created, err := createAntigravityHome(ctx, cfg.Runtime, cfg.Volume)
	removeVolume := func(cause error) (AntigravityEnrollmentResult, error) {
		if !created {
			return AntigravityEnrollmentResult{}, cause
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.TeardownTimeout)
		defer cancel()
		if err := cfg.Runtime.DeleteVolume(cleanupCtx, cfg.Volume); err != nil {
			return AntigravityEnrollmentResult{}, errors.Join(cause, fmt.Errorf(
				"delete Antigravity home volume %q after failed enrollment (delete it by hand, "+
					"then rerun with the same -home-volume): %w", cfg.Volume, err))
		}
		return AntigravityEnrollmentResult{}, cause
	}
	if err != nil {
		return removeVolume(err)
	}
	tier, err := signInAntigravityHome(ctx, home, cfg.Terminal)
	if err != nil {
		return removeVolume(err)
	}
	generation, err := cfg.Store.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.Volume, LeaseFence: lease.Fence,
		AccountBinding: cfg.AccountBinding, RecordedAt: cfg.Now(),
	}, cfg.CallApproval, cfg.Now())
	if err != nil {
		return removeVolume(fmt.Errorf("record Antigravity enrollment generation: %w", err))
	}
	return AntigravityEnrollmentResult{
		AuthIdentityID: cfg.AuthIdentityID, EnrollmentID: cfg.EnrollmentID,
		AuthStoreVolume: cfg.Volume, Generation: generation.Ordinal, Tier: tier,
	}, nil
}

func ReSignInAntigravity(
	ctx context.Context, cfg AntigravityReSignInConfig,
) (_ AntigravityEnrollmentResult, retErr error) {
	if err := normalizeAntigravityReSignInConfig(&cfg); err != nil {
		return AntigravityEnrollmentResult{}, err
	}
	owner, err := newOwnershipLabel()
	if err != nil {
		return AntigravityEnrollmentResult{}, errors.New("mint Antigravity re-sign-in holder")
	}
	holder := domain.InvocationID("antigravity-re-sign-in-" + owner.Value)
	now := cfg.Now()
	lease, enrollment, current, err := cfg.Store.BeginReSignIn(
		ctx, cfg.EnrollmentID, holder, now, now.Add(cfg.LeaseDuration))
	if err != nil {
		return AntigravityEnrollmentResult{}, fmt.Errorf("begin Antigravity re-sign-in: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, releaseAntigravityLease(
			ctx, cfg.AuthStoreLeaser, enrollment.AuthIdentityID, holder, lease.Fence, cfg.Now, cfg.TeardownTimeout))
	}()
	if enrollment.HarnessClient != domain.HarnessClientAntigravityCLI {
		return AntigravityEnrollmentResult{}, fmt.Errorf("client enrollment %s is a %s enrollment, not antigravity_cli",
			enrollment.ID, enrollment.HarnessClient)
	}
	if enrollment.AccountBinding != cfg.AccountBinding {
		return AntigravityEnrollmentResult{}, fmt.Errorf(
			"client enrollment %s is bound to account %q, not %q; a different Google account is a new identity: %w",
			enrollment.ID, enrollment.AccountBinding, cfg.AccountBinding, domain.ErrAccountBindingMismatch)
	}
	if err := validateHomeVolumeName(current.AuthStoreVolume); err != nil {
		return AntigravityEnrollmentResult{}, err
	}
	if view, err := cfg.Runtime.InspectVolume(ctx, current.AuthStoreVolume); err != nil || view.Name != current.AuthStoreVolume {
		return AntigravityEnrollmentResult{}, errors.Join(
			fmt.Errorf("inspect Antigravity home volume %q", current.AuthStoreVolume), err)
	}
	home := AntigravityHome{Runtime: cfg.Runtime, Image: cfg.AgentImage, Volume: current.AuthStoreVolume, config: cfg.config}
	tier, err := signInAntigravityHome(ctx, home, cfg.Terminal)
	if err != nil {
		return AntigravityEnrollmentResult{}, err
	}
	generation, err := cfg.Store.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: enrollment.ID, AuthStoreVolume: current.AuthStoreVolume, LeaseFence: lease.Fence,
		AccountBinding: enrollment.AccountBinding, RecordedAt: cfg.Now(),
	}, cfg.CallApproval, cfg.Now())
	if err != nil {
		return AntigravityEnrollmentResult{}, fmt.Errorf("record Antigravity enrollment generation: %w", err)
	}
	return AntigravityEnrollmentResult{
		AuthIdentityID: enrollment.AuthIdentityID, EnrollmentID: enrollment.ID,
		AuthStoreVolume: current.AuthStoreVolume, Generation: generation.Ordinal, Tier: tier,
	}, nil
}

func antigravityEnrollment(
	id domain.ClientEnrollmentID, identity domain.AuthIdentityID, route, account string,
) domain.ClientEnrollment {
	return domain.ClientEnrollment{
		ID: id, AuthIdentityID: identity, HarnessClient: domain.HarnessClientAntigravityCLI, Route: route,
		AuthMethod: domain.AuthMethodCLIHeld, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: account,
	}
}

func signInAntigravityHome(ctx context.Context, home AntigravityHome, terminal AntigravityTerminal) (string, error) {
	if err := refuseHomeInUse(ctx, home.Runtime, home.Volume); err != nil {
		return "", err
	}
	if err := SignInAntigravity(ctx, home, terminal.Stdin, terminal.Stdout, terminal.Stderr); err != nil {
		return "", fmt.Errorf("run the Antigravity sign-in: %w", err)
	}
	if err := CheckAntigravityTrust(ctx, home); err != nil {
		return "", err
	}
	signedIn, err := CheckAntigravitySignIn(ctx, home)
	if err != nil {
		return "", fmt.Errorf("check the Antigravity sign-in: %w", err)
	}
	if signedIn != AntigravitySignedIn {
		return "", ErrAntigravitySignInIncomplete
	}
	tier, err := ReadAntigravityTier(ctx, home)
	var leftBehind guestLeftBehindError
	if errors.As(err, &leftBehind) {
		return "", err
	}
	if err != nil {
		return "", nil
	}
	return tier, nil
}

func createAntigravityHome(ctx context.Context, rt Runtime, volume string) (bool, error) {
	if err := refuseExistingVolume(ctx, rt, volume); err != nil {
		return false, err
	}
	if err := rt.CreateVolume(ctx, volume, antigravityHomeVolumeSizeMB, nil); err != nil {
		return false, fmt.Errorf("create Antigravity home volume %q: %w", volume, err)
	}
	view, err := rt.InspectVolume(ctx, volume)
	if err != nil || view.Name != volume {
		return true, errors.Join(errors.New("created Antigravity home volume failed inspection"), err)
	}
	return true, nil
}

func refuseExistingVolume(ctx context.Context, rt Runtime, volume string) error {
	volumes, err := rt.ListVolumes(ctx)
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	for _, v := range volumes {
		if v.Name == volume {
			return fmt.Errorf("%q: %w", volume, ErrCredentialVolumeExists)
		}
	}
	return nil
}

func releaseAntigravityLease(
	ctx context.Context, leaser AuthStoreLeaser, identity domain.AuthIdentityID, holder domain.InvocationID,
	fence int64, now func() time.Time, timeout time.Duration,
) error {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	err := leaser.Release(releaseCtx, identity, holder, fence, now())
	if err != nil && !errors.Is(err, ErrLeaseWindowEnded) {
		return fmt.Errorf("release Antigravity auth lease: %w", err)
	}
	return nil
}

func normalizeAntigravityEnrollmentConfig(cfg *AntigravityEnrollmentConfig) error {
	if cfg == nil || cfg.AuthIdentityID == "" || cfg.EnrollmentID == "" || cfg.Route == "" ||
		cfg.AccountBinding == "" || cfg.Store == nil || cfg.AuthStoreLeaser == nil {
		return errors.New("antigravity auth enrollment configuration is incomplete")
	}
	if err := normalizeAntigravityFlow(
		cfg.Runtime, cfg.AgentImage, cfg.Terminal, cfg.CallApproval, &cfg.Now, &cfg.LeaseDuration, &cfg.TeardownTimeout,
	); err != nil {
		return err
	}
	return validateHomeVolumeName(cfg.Volume)
}

func normalizeAntigravityReSignInConfig(cfg *AntigravityReSignInConfig) error {
	if cfg == nil || cfg.EnrollmentID == "" || cfg.AccountBinding == "" ||
		cfg.Store == nil || cfg.AuthStoreLeaser == nil {
		return errors.New("antigravity re-sign-in configuration is incomplete")
	}
	return normalizeAntigravityFlow(
		cfg.Runtime, cfg.AgentImage, cfg.Terminal, cfg.CallApproval, &cfg.Now, &cfg.LeaseDuration, &cfg.TeardownTimeout)
}

func normalizeAntigravityFlow(
	rt AttachedRuntime, image string, terminal AntigravityTerminal, approval []domain.AntigravityCallKind,
	now *func() time.Time, lease, teardown *time.Duration,
) error {
	if err := domain.ValidateAntigravityCallKinds(approval); err != nil {
		return err
	}
	if rt == nil {
		return errors.New("antigravity auth needs a container runtime that attaches a terminal")
	}
	if !digestPinnedImagePattern.MatchString(image) || !cliSafe(image) {
		return errors.New("agy image is not digest-pinned")
	}
	if terminal.Stdin == nil || terminal.Stdout == nil {
		return errors.New("antigravity sign-in needs the operator's terminal")
	}
	if *now == nil {
		*now = func() time.Time { return time.Now().UTC() }
	}
	if *lease == 0 {
		*lease = defaultAuthEnrollmentLeaseDuration
	}
	if *teardown == 0 {
		*teardown = defaultAuthEnrollmentTeardown
	}
	if *lease <= 0 || *teardown <= 0 {
		return errors.New("antigravity auth durations are invalid")
	}
	if at := (*now)(); at.IsZero() || at.Location() != time.UTC {
		return errors.New("antigravity auth clock must return nonzero UTC instants")
	}
	return nil
}
