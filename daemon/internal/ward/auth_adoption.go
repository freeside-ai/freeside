package ward

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrUnadoptable = errors.New("auth identity cannot be adopted")

const (
	defaultAuthEnrollmentLeaseDuration = 30 * time.Minute
	defaultAuthEnrollmentTeardown      = 30 * time.Second
)

type AuthAdoptionStore interface {
	Begin(
		ctx context.Context,
		identity domain.AuthIdentity,
		bootstrap EnrollmentBootstrap,
		holder domain.InvocationID,
		now, expiresAt time.Time,
	) (domain.AuthStoreMutationLease, error)
	AppendGeneration(
		ctx context.Context, generation domain.EnrollmentGeneration, now time.Time,
	) (domain.EnrollmentGeneration, error)
	Enrolled(
		ctx context.Context, identity domain.AuthIdentityID, client domain.HarnessClientKind,
	) (enrollment domain.ClientEnrollment, generation domain.EnrollmentGeneration, found bool, err error)
}

type AuthAdoptionConfig struct {
	Identity     domain.AuthIdentity
	EnrollmentID domain.ClientEnrollmentID
	Route        string
	CostOwner    string

	Store           AuthAdoptionStore
	AuthStoreLeaser AuthStoreLeaser
	Now             func() time.Time

	LeaseDuration   time.Duration
	TeardownTimeout time.Duration
}

type AuthAdoptionResult struct {
	Enrollment domain.ClientEnrollment     `json:"enrollment"`
	Generation domain.EnrollmentGeneration `json:"generation"`
	Reused     bool                        `json:"reused"`
}

type ClaudeAuthAdoptionConfig struct {
	AuthAdoptionConfig
	AccountBinding string

	ObserveVolume func(ctx context.Context, volume string) (domain.Digest, error)
}

func ObserveSetupTokenVolume(
	runtime Runtime, exporterImage string, authorize RuntimeResourceAuthorizer,
) func(context.Context, string) (domain.Digest, error) {
	return func(ctx context.Context, volume string) (domain.Digest, error) {
		if !digestPinnedImagePattern.MatchString(exporterImage) {
			return "", errors.New("exporter image is not digest-pinned")
		}
		hexDigest, err := observeCredentialVolume(
			ctx, runtime, exporterImage, volume, CredentialManifestSetupToken, authorize,
		)
		if err != nil {
			return "", err
		}
		digest, ok := contentaddr.FromHex(hexDigest)
		if !ok {
			return "", errors.New("credential volume proof carries no tree digest")
		}
		return domain.Digest(digest), nil
	}
}

func AdoptClaudeAuth(ctx context.Context, cfg ClaudeAuthAdoptionConfig) (AuthAdoptionResult, error) {
	if err := normalizeAuthAdoptionConfig(&cfg.AuthAdoptionConfig); err != nil {
		return AuthAdoptionResult{}, err
	}
	volume := cfg.Identity.Interim.AuthStoreVolume
	if cfg.Identity.Provider != domain.AuthProviderClaude || volume == "" || !cfg.Identity.AuthStoreMutationLease {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s is not a leased Claude identity with a credential volume", cfg.Identity.ID)
	}
	if reused, found, err := reuseEnrollment(ctx, cfg.AuthAdoptionConfig, domain.HarnessClientClaudeCode); err != nil || found {
		return reused, err
	}
	if cfg.AccountBinding == "" {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s: a setup-token store carries no account and none was attested: %w",
			cfg.Identity.ID, ErrUnadoptable)
	}
	if cfg.ObserveVolume == nil {
		return AuthAdoptionResult{}, errors.New("claude auth adoption needs a volume observer")
	}
	digest, err := cfg.ObserveVolume(ctx, volume)
	if err != nil {
		return AuthAdoptionResult{}, fmt.Errorf("credential volume %q failed its manifest proof: %w", volume, err)
	}
	if !contentaddr.Valid(string(digest)) {
		return AuthAdoptionResult{}, errors.New("credential volume observation is not a content address")
	}
	return adoptStore(ctx, cfg.AuthAdoptionConfig, domain.ClientEnrollment{
		ID: cfg.EnrollmentID, AuthIdentityID: cfg.Identity.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: cfg.Route,
		AuthMethod:      domain.AuthMethodSetupToken,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: cfg.AccountBinding,
	}, volume, &digest, nil, "claude-auth-adoption-")
}

type CodexAuthAdoptionConfig struct {
	AuthAdoptionConfig
	AuthStoreRoot string
}

func AdoptCodexAuth(ctx context.Context, cfg CodexAuthAdoptionConfig) (AuthAdoptionResult, error) {
	if err := normalizeAuthAdoptionConfig(&cfg.AuthAdoptionConfig); err != nil {
		return AuthAdoptionResult{}, err
	}
	interim := cfg.Identity.Interim
	if cfg.Identity.Provider != domain.AuthProviderOpenAI || interim.AuthStoreVolume == "" || !cfg.Identity.AuthStoreMutationLease {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s is not a leased Codex identity with a live store", cfg.Identity.ID)
	}
	if reused, found, err := reuseEnrollment(ctx, cfg.AuthAdoptionConfig, domain.HarnessClientCodexCLI); err != nil || found {
		return reused, err
	}
	storeRoot, err := resolvePrivateCodexAuthRoot(cfg.AuthStoreRoot)
	if err != nil {
		return AuthAdoptionResult{}, fmt.Errorf("auth-store root: %w", err)
	}
	storePath, err := resolveCodexAuthStoreTarget(storeRoot, interim.AuthStoreVolume)
	if err != nil {
		return AuthAdoptionResult{}, err
	}
	if storePath != interim.AuthStoreVolume {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s: its recorded store path does not resolve to itself", cfg.Identity.ID)
	}
	_, body, err := readCodexReviewInput(storeRoot, storePath, maxCodexAuthSnapshotBytes)
	if err != nil {
		return AuthAdoptionResult{}, fmt.Errorf("read live auth store: %w", err)
	}
	auth, expiresAt, err := inspectCodexHostAuth(CodexAuthSubscription, body)
	if err != nil || expiresAt == nil || auth.Tokens == nil ||
		auth.Tokens.AccountID == nil || *auth.Tokens.AccountID == "" {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s: its store is not a subscription login that names its account: %w",
			cfg.Identity.ID, ErrUnadoptable)
	}
	expiry := expiresAt.UTC()
	return adoptStore(ctx, cfg.AuthAdoptionConfig, domain.ClientEnrollment{
		ID: cfg.EnrollmentID, AuthIdentityID: cfg.Identity.ID,
		HarnessClient: domain.HarnessClientCodexCLI, Route: cfg.Route,
		AuthMethod:      domain.AuthMethodOAuth,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: interim.RefreshStrategy, SupportsReadOnlyAuthSnapshot: interim.SupportsReadOnlyAuthSnapshot,
		AccountBinding: *auth.Tokens.AccountID,
	}, storePath, new(domain.Digest(contentaddr.Sum(body))), &expiry, "codex-auth-adoption-")
}

type AntigravityAuthAdoptionConfig struct {
	AuthAdoptionConfig
	AccountBinding string
	Volume         string
	Runtime        Runtime
	SignIns        AntigravityEnrollmentStore
}

func AdoptAntigravityAuth(ctx context.Context, cfg AntigravityAuthAdoptionConfig) (AuthAdoptionResult, error) {
	if err := normalizeAuthAdoptionConfig(&cfg.AuthAdoptionConfig); err != nil {
		return AuthAdoptionResult{}, err
	}
	if cfg.Runtime == nil || cfg.SignIns == nil {
		return AuthAdoptionResult{}, errors.New("antigravity auth adoption needs a runtime and a sign-in store")
	}
	if cfg.Identity.Provider != domain.AuthProviderGoogle || !cfg.Identity.AuthStoreMutationLease ||
		cfg.Identity.Interim != (domain.InterimClientFacts{}) {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s is not a leased Google identity without interim facts", cfg.Identity.ID)
	}
	if reused, found, err := reuseEnrollment(ctx, cfg.AuthAdoptionConfig, domain.HarnessClientAntigravityCLI); err != nil || found {
		return reused, err
	}
	if cfg.AccountBinding == "" {
		return AuthAdoptionResult{}, fmt.Errorf(
			"auth identity %s: an Antigravity home is never read and no account was attested: %w",
			cfg.Identity.ID, ErrUnadoptable)
	}
	if err := validateHomeVolumeName(cfg.Volume); err != nil {
		return AuthAdoptionResult{}, err
	}
	view, err := cfg.Runtime.InspectVolume(ctx, cfg.Volume)
	if err != nil {
		return AuthAdoptionResult{}, fmt.Errorf("inspect Antigravity home volume %q: %w", cfg.Volume, err)
	}
	if view.Name != cfg.Volume {
		return AuthAdoptionResult{}, fmt.Errorf("inspect Antigravity home volume %q: the runtime reported another volume", cfg.Volume)
	}
	return adoptAntigravityHome(ctx, cfg)
}

func adoptAntigravityHome(
	ctx context.Context, cfg AntigravityAuthAdoptionConfig,
) (_ AuthAdoptionResult, retErr error) {
	enrollment := antigravityEnrollment(cfg.EnrollmentID, cfg.Identity.ID, cfg.Route, cfg.AccountBinding)
	holder, err := newAdoptionHolder("antigravity-auth-adoption-")
	if err != nil {
		return AuthAdoptionResult{}, err
	}
	now := cfg.Now()
	lease, err := cfg.SignIns.Begin(ctx, adoptedIdentity(cfg.AuthAdoptionConfig, enrollment), EnrollmentBootstrap{
		Enrollment:     enrollment,
		Binding:        domain.LeaseGenerationBinding{EnrollmentID: enrollment.ID, AuthStoreVolume: cfg.Volume},
		EnableIdentity: true,
	}, holder, now, now.Add(cfg.LeaseDuration))
	if err != nil {
		return AuthAdoptionResult{}, adoptionBeginError(cfg.Identity.ID, err)
	}
	defer func() {
		retErr = errors.Join(retErr, releaseAntigravityLease(ctx, cfg.SignIns, lease, cfg.Now, cfg.TeardownTimeout))
	}()
	generation, err := cfg.SignIns.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: enrollment.ID, AuthStoreVolume: cfg.Volume, LeaseFence: lease.Fence,
		AccountBinding: enrollment.AccountBinding, RecordedAt: cfg.Now(), ExecutionHostID: lease.ExecutionHostID,
	}, nil, cfg.Now())
	if err != nil {
		return AuthAdoptionResult{}, fmt.Errorf("record adopted enrollment generation: %w", err)
	}
	return AuthAdoptionResult{Enrollment: enrollment, Generation: generation}, nil
}

func newAdoptionHolder(prefix string) (domain.InvocationID, error) {
	owner, err := newOwnershipLabel()
	if err != nil {
		return "", errors.New("mint auth adoption holder")
	}
	return domain.InvocationID(prefix + owner.Value), nil
}

func adoptedIdentity(cfg AuthAdoptionConfig, enrollment domain.ClientEnrollment) domain.AuthIdentity {
	identity := cfg.Identity
	identity.AccountBinding = enrollment.AccountBinding
	identity.CostOwner = cfg.CostOwner
	return identity
}

func adoptionBeginError(identity domain.AuthIdentityID, err error) error {
	if errors.Is(err, domain.ErrAccountBindingTaken) {
		return fmt.Errorf(
			"auth identity %s: its account is already bound to another identity: %w", identity, ErrUnadoptable)
	}
	return fmt.Errorf("begin auth adoption: %w", err)
}

func reuseEnrollment(
	ctx context.Context, cfg AuthAdoptionConfig, client domain.HarnessClientKind,
) (AuthAdoptionResult, bool, error) {
	enrollment, generation, found, err := cfg.Store.Enrolled(ctx, cfg.Identity.ID, client)
	if err != nil || !found {
		return AuthAdoptionResult{}, false, err
	}
	if cfg.Identity.CostOwner != cfg.CostOwner {
		return AuthAdoptionResult{}, false, fmt.Errorf("auth identity %s has cost owner %q, not %q",
			cfg.Identity.ID, cfg.Identity.CostOwner, cfg.CostOwner)
	}
	return AuthAdoptionResult{Enrollment: enrollment, Generation: generation, Reused: true}, true, nil
}

func adoptStore(
	ctx context.Context, cfg AuthAdoptionConfig, enrollment domain.ClientEnrollment,
	volume string, digest *domain.Digest, expiry *time.Time, holderPrefix string,
) (_ AuthAdoptionResult, retErr error) {
	holder, err := newAdoptionHolder(holderPrefix)
	if err != nil {
		return AuthAdoptionResult{}, err
	}
	now := cfg.Now()
	lease, err := cfg.Store.Begin(ctx, adoptedIdentity(cfg, enrollment), EnrollmentBootstrap{
		Enrollment: enrollment,
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollment.ID, AuthStoreVolume: volume, StoreManifestDigest: digest,
		},
		EnableIdentity: true,
	}, holder, now, now.Add(cfg.LeaseDuration))
	if err != nil {
		return AuthAdoptionResult{}, adoptionBeginError(cfg.Identity.ID, err)
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.TeardownTimeout)
		defer cancel()
		releaseErr := cfg.AuthStoreLeaser.Release(releaseCtx, cfg.Identity.ID, holder, lease.Fence, cfg.Now())
		if releaseErr != nil && !errors.Is(releaseErr, ErrLeaseWindowEnded) {
			retErr = errors.Join(retErr, fmt.Errorf("release auth adoption lease: %w", releaseErr))
		}
	}()
	generation, err := cfg.Store.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: enrollment.ID, AuthStoreVolume: volume,
		StoreManifestDigest: digest, LeaseFence: lease.Fence,
		AccountBinding: enrollment.AccountBinding, TokenExpiry: expiry, RecordedAt: cfg.Now(),
	}, cfg.Now())
	if err != nil {
		return AuthAdoptionResult{}, fmt.Errorf("record adopted enrollment generation: %w", err)
	}
	return AuthAdoptionResult{Enrollment: enrollment, Generation: generation}, nil
}

func normalizeAuthAdoptionConfig(cfg *AuthAdoptionConfig) error {
	if cfg.Identity.ID == "" || cfg.EnrollmentID == "" || cfg.Route == "" || cfg.CostOwner == "" ||
		cfg.Store == nil || cfg.AuthStoreLeaser == nil {
		return errors.New("auth adoption configuration is incomplete")
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.LeaseDuration == 0 {
		cfg.LeaseDuration = defaultAuthEnrollmentLeaseDuration
	}
	if cfg.TeardownTimeout == 0 {
		cfg.TeardownTimeout = defaultAuthEnrollmentTeardown
	}
	if cfg.LeaseDuration <= 0 || cfg.TeardownTimeout <= 0 {
		return errors.New("auth adoption durations are invalid")
	}
	if now := cfg.Now(); now.IsZero() || now.Location() != time.UTC {
		return errors.New("auth adoption clock must return nonzero UTC instants")
	}
	return nil
}
