package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// antigravityHomeVolumeSizeMB is a new home's size. The spike's home held a
// 578-byte token, settings, a 29-byte auth state, and the CLI's logs, crash
// files, and plugin registries, which grow with use; 512 MB leaves that room
// on a sparse volume that costs only what it holds.
const antigravityHomeVolumeSizeMB = 512

// ErrAntigravitySignInIncomplete refuses an enrollment or re-sign-in whose
// sign-in guest stopped with the CLI still signed out.
var ErrAntigravitySignInIncomplete = errors.New(
	"the Antigravity sign-in did not complete: the CLI reports it is not signed in")

// AntigravitySignInRecorder records an Antigravity sign-in's generation
// under the live bound lease together with the standing call approval the
// owner gave at that sign-in (#3946), in one transaction, so a generation is
// never current with an approval it wasn't given at. Empty kinds records
// the generation with no approval. It is the only append either Antigravity
// port offers, so no sign-in records a generation without passing the
// owner's answer.
type AntigravitySignInRecorder interface {
	AppendSignedInGeneration(
		ctx context.Context, generation domain.EnrollmentGeneration, kinds []domain.AntigravityCallKind, now time.Time,
	) (domain.EnrollmentGeneration, error)
}

// AntigravityEnrollmentStore is ward's persistence port for an Antigravity
// enrollment: Begin is the Claude enrollment's, and the generation is
// appended with its approval.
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

// AntigravityReSignInStore is ward's persistence port for an Antigravity
// re-sign-in. BeginReSignIn takes the identity's mutation lease bound to the
// enrollment's current generation, with no store digest, ends the standing
// call approval the earlier sign-in gave, and returns the lease with the
// enrollment and that generation; the next generation is appended under it
// with the new sign-in's approval.
type AntigravityReSignInStore interface {
	BeginReSignIn(
		ctx context.Context, enrollment domain.ClientEnrollmentID, holder domain.InvocationID, now, expiresAt time.Time,
	) (domain.AuthStoreMutationLease, domain.ClientEnrollment, domain.EnrollmentGeneration, error)
	AntigravitySignInRecorder
}

// AntigravityTerminal is the operator's terminal the sign-in guest attaches.
// Production passes the process's own *os.File streams, which the runtime
// CLI receives as descriptors, so no Freeside code reads the code the
// operator pastes.
type AntigravityTerminal struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// AntigravityEnrollmentConfig identifies one Antigravity enrollment and the
// runtime its guests run on.
type AntigravityEnrollmentConfig struct {
	AuthIdentityID domain.AuthIdentityID
	EnrollmentID   domain.ClientEnrollmentID
	Route          string
	CostOwner      string
	// AccountBinding is the operator's attested label for the Google
	// account: no supported interface names the account (spike item 3).
	AccountBinding string
	// Volume names the home volume to create. It must not exist yet.
	Volume     string
	Runtime    AttachedRuntime
	AgentImage string
	Terminal   AntigravityTerminal
	// CallApproval lists the kinds of Antigravity call the owner approves
	// on this sign-in, with no person behind them (#3946). Empty records
	// no approval.
	CallApproval []domain.AntigravityCallKind

	Store           AntigravityEnrollmentStore
	AuthStoreLeaser AuthStoreLeaser
	Now             func() time.Time

	LeaseDuration   time.Duration
	TeardownTimeout time.Duration

	// config carries the guests' test seams; production leaves it zero.
	config Config
}

// AntigravityReSignInConfig identifies one enrollment to sign in again.
type AntigravityReSignInConfig struct {
	EnrollmentID domain.ClientEnrollmentID
	// AccountBinding is the operator's attested label, which must equal the
	// enrollment's: a different Google account is a new identity.
	AccountBinding string
	Runtime        AttachedRuntime
	AgentImage     string
	Terminal       AntigravityTerminal
	// CallApproval is the new sign-in's approval, as enrollment takes it.
	// The earlier sign-in's ends when the re-sign-in begins.
	CallApproval []domain.AntigravityCallKind

	Store           AntigravityReSignInStore
	AuthStoreLeaser AuthStoreLeaser
	Now             func() time.Time

	LeaseDuration   time.Duration
	TeardownTimeout time.Duration

	config Config
}

// AntigravityEnrollmentResult carries only non-secret coordinates. Tier is
// the plan tier's display name, empty when it could not be read; nothing
// gates on it.
type AntigravityEnrollmentResult struct {
	AuthIdentityID  domain.AuthIdentityID     `json:"auth_identity_id"`
	EnrollmentID    domain.ClientEnrollmentID `json:"enrollment_id"`
	AuthStoreVolume string                    `json:"auth_store_volume"`
	Generation      int                       `json:"generation"`
	Tier            string                    `json:"tier,omitempty"`
}

// EnrollAntigravity enrolls one Antigravity CLI sign-in. It records the
// Google identity and the cli_held enrollment under the lease bound to the
// first generation, creates the home volume, has the operator sign in
// through the sign-in guest, then proves the home trusts no workspace and
// the CLI reports itself signed in, reads the tier for display, and appends
// generation one with no digest and no expiry, together with the owner's
// call approval. Any failure after the volume exists deletes it, so a failed
// enrollment leaves no home, no generation, and no approval, even when the
// operator had signed in; the recorded enrollment stays and a retry reuses
// it.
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
		// No digest: the daemon never reads a CLI-held store.
		Binding: domain.LeaseGenerationBinding{EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.Volume},
	}
	home := AntigravityHome{Runtime: cfg.Runtime, Image: cfg.AgentImage, Volume: cfg.Volume, config: cfg.config}
	// Refuse an existing volume before recording anything; it may be another
	// identity's home. The create below checks again under the lease.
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

// ReSignInAntigravity signs an enrolled Antigravity home in again, on the
// same volume. It takes the lease bound to the current generation, which
// ends the earlier sign-in's call approval, refuses a label other than the
// enrollment's, runs the same guests as enrollment, and appends the next
// generation with the new approval. A failure deletes nothing and appends
// nothing, so the previous generation stays current in the records, with no
// approval; the home may still have changed, since the sign-in guest writes
// it before the checks run, and a later sign-in check reports its real
// state.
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

// antigravityEnrollment is the one shape every Antigravity enrollment takes.
func antigravityEnrollment(
	id domain.ClientEnrollmentID, identity domain.AuthIdentityID, route, account string,
) domain.ClientEnrollment {
	return domain.ClientEnrollment{
		ID: id, AuthIdentityID: identity, HarnessClient: domain.HarnessClientAntigravityCLI, Route: route,
		AuthMethod: domain.AuthMethodCLIHeld, CredentialMode: domain.CredentialSubscriptionContained,
		// The CLI renews its own sign-in; the daemon never does.
		RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: account,
	}
}

// signInAntigravityHome refuses a home another container mounts, runs the
// sign-in guest on the operator's terminal, and proves the result: no
// trusted workspace, and the CLI signed in. It then reads the tier, whose
// failure is not the sign-in's and returns an empty tier, unless its guest
// was left behind.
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
	// The tier is display text, so a failed read leaves it empty and never
	// fails the sign-in. A tier guest left behind still mounts the home, so
	// that fails it: the operator has to remove the guest first.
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

// createAntigravityHome makes the home volume after proving none of that
// name exists, and reports whether it made one, so a failure deletes only
// what this command made. The volume carries no handoff labels: it outlives
// every run, and run-scoped recovery must never mistake it for a leftover.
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

// refuseExistingVolume fails when a volume of the name exists.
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

// releaseAntigravityLease releases the flow's lease, treating a window that
// already ended as released.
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
	// Checked before anything is recorded: Begin binds this volume to the
	// first generation, so a name no guest may mount must refuse first.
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

// normalizeAntigravityFlow checks and defaults what both flows share. The
// lease is the Claude enrollment's 30 minutes: it covers the operator's
// 20-minute sign-in and three short guests, and a flow that outlives it
// fails closed at the generation's append. A malformed approval refuses
// here, before any guest starts or anything is recorded.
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
		*lease = defaultClaudeAuthEnrollmentLeaseDuration
	}
	if *teardown == 0 {
		*teardown = defaultClaudeAuthEnrollmentTeardown
	}
	if *lease <= 0 || *teardown <= 0 {
		return errors.New("antigravity auth durations are invalid")
	}
	if at := (*now)(); at.IsZero() || at.Location() != time.UTC {
		return errors.New("antigravity auth clock must return nonzero UTC instants")
	}
	return nil
}
