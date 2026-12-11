package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	MinSetupTokenBytes = 32
	MaxSetupTokenBytes = 4096
	setupTokenPrefix   = "sk-ant-oat" //nolint:gosec // G101: a public token-format prefix, not a credential

	defaultClaudeAuthEnrollmentLeaseDuration = 30 * time.Minute
	defaultClaudeAuthEnrollmentTeardown      = 30 * time.Second
	claudeCredentialVolumeSizeMB             = 2
	claudeCredentialVolumeTarget             = "/credential-volume" //nolint:gosec // G101: a mount path
	claudeCredentialStageDir                 = "/credential-input"  //nolint:gosec // G101: a mount path
	claudeCredentialReadyDir                 = "/credential-ready"  //nolint:gosec // G101: a mount path
)

type SetupToken struct{ value []byte }

func (t SetupToken) Reveal() []byte { return bytes.Clone(t.value) }

func NewSetupToken(value []byte) (SetupToken, error) {
	if len(value) < MinSetupTokenBytes || len(value) > MaxSetupTokenBytes {
		return SetupToken{}, fmt.Errorf("setup token must be %d to %d bytes",
			MinSetupTokenBytes, MaxSetupTokenBytes)
	}
	for _, c := range value {
		if c < 0x21 || c > 0x7e {
			return SetupToken{}, errors.New("setup token must be one line of printable ASCII")
		}
	}
	if !bytes.HasPrefix(value, []byte(setupTokenPrefix)) {
		return SetupToken{}, errors.New("input is not a Claude setup token (claude setup-token prints one)")
	}
	return SetupToken{value: bytes.Clone(value)}, nil
}

const setupTokenPlaceholder = "[setup token]"

func (SetupToken) String() string   { return setupTokenPlaceholder }
func (SetupToken) GoString() string { return setupTokenPlaceholder }

func (SetupToken) Format(f fmt.State, _ rune) {
	io.WriteString(f, setupTokenPlaceholder) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (SetupToken) MarshalText() ([]byte, error) { return []byte(setupTokenPlaceholder), nil }

type ClaudeAuthEnrollmentStore interface {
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
}

type ClaudeAuthEnrollmentConfig struct {
	Token          SetupToken
	AuthIdentityID domain.AuthIdentityID
	EnrollmentID   domain.ClientEnrollmentID
	Route          string
	CostOwner      string
	AccountBinding string
	Volume         string
	Runtime        Runtime
	ExporterImage  string
	AgentImage     string
	Authorize      RuntimeResourceAuthorizer

	Store           ClaudeAuthEnrollmentStore
	AuthStoreLeaser AuthStoreLeaser
	Now             func() time.Time

	LeaseDuration   time.Duration
	TeardownTimeout time.Duration

	probe func(context.Context, Runtime, LineupProbe, RuntimeResourceAuthorizer) (LineupProbeOutput, error)
}

type ClaudeAuthEnrollmentResult struct {
	AuthIdentityID      domain.AuthIdentityID     `json:"auth_identity_id"`
	EnrollmentID        domain.ClientEnrollmentID `json:"enrollment_id"`
	AuthStoreVolume     string                    `json:"auth_store_volume"`
	StoreManifestDigest domain.Digest             `json:"store_manifest_digest"`
	Generation          int                       `json:"generation"`
}

var ErrCredentialVolumeExists = errors.New("credential volume already exists")

func EnrollClaudeSetupToken(
	ctx context.Context, cfg ClaudeAuthEnrollmentConfig,
) (_ ClaudeAuthEnrollmentResult, retErr error) {
	if err := normalizeClaudeAuthEnrollmentConfig(&cfg); err != nil {
		return ClaudeAuthEnrollmentResult{}, err
	}
	digest := domain.Digest(contentaddr.Sum(cfg.Token.value))
	identity := domain.AuthIdentity{
		ID: cfg.AuthIdentityID, Provider: domain.AuthProviderClaude, AccountBinding: cfg.AccountBinding,
		AuthStoreMutationLease: true, Enabled: true,
		CostOwner: cfg.CostOwner,
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: cfg.Volume, RefreshStrategy: domain.RefreshOnDemand,
		},
	}
	bootstrap := EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: cfg.EnrollmentID, AuthIdentityID: cfg.AuthIdentityID,
			HarnessClient: domain.HarnessClientClaudeCode, Route: cfg.Route,
			AuthMethod:      domain.AuthMethodSetupToken,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: cfg.AccountBinding,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.Volume,
			StoreManifestDigest: &digest,
		},
	}
	owner, err := newOwnershipLabel()
	if err != nil {
		return ClaudeAuthEnrollmentResult{}, errors.New("mint Claude auth enrollment holder")
	}
	holder := domain.InvocationID("claude-auth-enrollment-" + owner.Value)
	author := newCredentialVolumeAuthor(cfg, owner)
	if err := author.refuseExisting(ctx); err != nil {
		return ClaudeAuthEnrollmentResult{}, err
	}
	now := cfg.Now()
	lease, err := cfg.Store.Begin(ctx, identity, bootstrap, holder, now, now.Add(cfg.LeaseDuration))
	if err != nil {
		return ClaudeAuthEnrollmentResult{}, fmt.Errorf("begin Claude auth enrollment: %w", err)
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.TeardownTimeout)
		defer cancel()
		releaseErr := cfg.AuthStoreLeaser.Release(releaseCtx, cfg.AuthIdentityID, holder, lease.Fence, cfg.Now())
		if releaseErr != nil && !errors.Is(releaseErr, ErrLeaseWindowEnded) {
			retErr = errors.Join(retErr, fmt.Errorf("release Claude auth enrollment lease: %w", releaseErr))
		}
	}()

	created, err := author.create(ctx)
	removeVolume := func(cause error) (ClaudeAuthEnrollmentResult, error) {
		if !created {
			return ClaudeAuthEnrollmentResult{}, cause
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.TeardownTimeout)
		defer cancel()
		if err := cfg.Runtime.DeleteVolume(cleanupCtx, cfg.Volume); err != nil {
			return ClaudeAuthEnrollmentResult{}, errors.Join(cause, fmt.Errorf(
				"delete credential volume %q after failed enrollment (delete it by hand, "+
					"then rerun with the same -auth-volume): %w", cfg.Volume, err))
		}
		return ClaudeAuthEnrollmentResult{}, cause
	}
	if err != nil {
		return removeVolume(err)
	}
	if err := author.seed(ctx, cfg.Token); err != nil {
		return removeVolume(err)
	}
	if err := InspectCredentialVolumeManifest(
		ctx, cfg.Runtime, cfg.ExporterImage, cfg.Volume, CredentialManifestSetupToken, cfg.Authorize,
	); err != nil {
		return removeVolume(fmt.Errorf("authored credential volume failed its manifest proof: %w", err))
	}
	if err := probeEnrolledToken(ctx, cfg, digest); err != nil {
		return removeVolume(err)
	}
	generation, err := cfg.Store.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: cfg.EnrollmentID, AuthStoreVolume: cfg.Volume,
		StoreManifestDigest: &digest, LeaseFence: lease.Fence,
		AccountBinding: cfg.AccountBinding, RecordedAt: cfg.Now(),
	}, cfg.Now())
	if err != nil {
		return removeVolume(fmt.Errorf("record Claude enrollment generation: %w", err))
	}
	return ClaudeAuthEnrollmentResult{
		AuthIdentityID: cfg.AuthIdentityID, EnrollmentID: cfg.EnrollmentID,
		AuthStoreVolume: cfg.Volume, StoreManifestDigest: digest,
		Generation: generation.Ordinal,
	}, nil
}

func normalizeClaudeAuthEnrollmentConfig(cfg *ClaudeAuthEnrollmentConfig) error {
	if cfg == nil || len(cfg.Token.value) == 0 || cfg.AuthIdentityID == "" ||
		cfg.EnrollmentID == "" || cfg.Route == "" || cfg.AccountBinding == "" ||
		cfg.Volume == "" || cfg.Runtime == nil || cfg.ExporterImage == "" || cfg.AgentImage == "" ||
		cfg.Store == nil || cfg.AuthStoreLeaser == nil {
		return errors.New("claude auth enrollment configuration is incomplete")
	}
	if !cliSafe(cfg.Volume) {
		return errors.New("credential volume name is not CLI-safe")
	}
	if err := validateRuntimeResourceName(cfg.Volume); err != nil {
		return fmt.Errorf("credential volume name: %w", err)
	}
	if !digestPinnedImagePattern.MatchString(cfg.ExporterImage) {
		return errors.New("exporter image is not digest-pinned")
	}
	if !digestPinnedImagePattern.MatchString(cfg.AgentImage) {
		return errors.New("agent image is not digest-pinned")
	}
	if cfg.probe == nil {
		cfg.probe = ProbeLineupImage
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.LeaseDuration == 0 {
		cfg.LeaseDuration = defaultClaudeAuthEnrollmentLeaseDuration
	}
	if cfg.TeardownTimeout == 0 {
		cfg.TeardownTimeout = defaultClaudeAuthEnrollmentTeardown
	}
	if cfg.LeaseDuration <= 0 || cfg.TeardownTimeout <= 0 {
		return errors.New("claude auth enrollment durations are invalid")
	}
	if now := cfg.Now(); now.IsZero() || now.Location() != time.UTC {
		return errors.New("claude auth enrollment clock must return nonzero UTC instants")
	}
	return nil
}

func probeEnrolledToken(ctx context.Context, cfg ClaudeAuthEnrollmentConfig, digest domain.Digest) error {
	read, err := ReadSetupToken(ctx, cfg.Runtime, cfg.ExporterImage, cfg.Volume, cfg.Authorize)
	if err != nil {
		return fmt.Errorf("read the authored token back: %w", err)
	}
	if read.TokenDigest != digest {
		return errors.New("the authored credential volume holds a different token than the one entered")
	}
	out, err := cfg.probe(ctx, cfg.Runtime, LineupProbe{
		Harness: domain.HarnessClientClaudeCode, Image: cfg.AgentImage, Shape: LineupProbeWord,
		Credential: SetupTokenProbeCredential(read.Token),
	}, cfg.Authorize)
	if err != nil {
		return fmt.Errorf("run provider probe: %w", err)
	}
	return classifyEnrollmentProbe(out, read.Token)
}

type credentialVolumeAuthor struct {
	backend *Backend
	cfg     ClaudeAuthEnrollmentConfig
	owner   Label
	runID   string
	seeder  string
}

func newCredentialVolumeAuthor(cfg ClaudeAuthEnrollmentConfig, owner Label) *credentialVolumeAuthor {
	wardCfg := (Config{ExporterImage: cfg.ExporterImage}).withDefaults()
	return &credentialVolumeAuthor{
		backend: &Backend{
			rt: cfg.Runtime, cfg: wardCfg, runtimeOps: newRuntimeOps(cfg.Runtime, wardCfg), initialized: true,
		},
		cfg: cfg, owner: owner,
		runID:  "enroll-" + owner.Value[:12],
		seeder: "freeside-enroll-credential-" + owner.Value[:12],
	}
}

func (a *credentialVolumeAuthor) create(ctx context.Context) (bool, error) {
	if err := a.refuseExisting(ctx); err != nil {
		return false, err
	}
	if err := a.cfg.Runtime.CreateVolume(ctx, a.cfg.Volume, claudeCredentialVolumeSizeMB, nil); err != nil {
		return false, fmt.Errorf("create credential volume %q: %w", a.cfg.Volume, err)
	}
	view, err := a.cfg.Runtime.InspectVolume(ctx, a.cfg.Volume)
	if err != nil || view.Name != a.cfg.Volume {
		return true, errors.Join(errors.New("created credential volume failed inspection"), err)
	}
	return true, nil
}

func (a *credentialVolumeAuthor) refuseExisting(ctx context.Context) error {
	volumes, err := a.cfg.Runtime.ListVolumes(ctx)
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	for _, volume := range volumes {
		if volume.Name == a.cfg.Volume {
			return fmt.Errorf("%q: %w", a.cfg.Volume, ErrCredentialVolumeExists)
		}
	}
	return nil
}

func (a *credentialVolumeAuthor) seed(ctx context.Context, token SetupToken) (retErr error) {
	stage, err := os.MkdirTemp(a.backend.cfg.ScratchParent, "freeside-credential-")
	if err != nil {
		return errors.New("create credential staging directory")
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			retErr = errors.Join(retErr, errors.New("remove credential staging directory"))
		}
	}()
	input, ready := filepath.Join(stage, "input"), filepath.Join(stage, "ready")
	for _, dir := range []string{input, ready} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return errors.New("create credential staging directory")
		}
	}
	if err := os.WriteFile(filepath.Join(input, "token"), token.value, 0o600); err != nil {
		return errors.New("stage setup token")
	}
	if err := os.WriteFile(filepath.Join(ready, seedReadyFile), []byte("ready\n"), 0o600); err != nil {
		return errors.New("stage credential ready sentinel")
	}
	if a.cfg.Authorize != nil {
		if err := a.cfg.Authorize(ctx, RuntimeResourceNames{Containers: []string{a.seeder}}); err != nil {
			return err
		}
	}
	spec := buildCredentialSeederSpec(a.backend.cfg, a.runID, a.seeder, a.cfg.Volume, a.owner)
	var claim objectClaim
	if err := a.runSeeder(ctx, spec, input, ready, &claim); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.TeardownTimeout)
		defer cancel()
		return errors.Join(err, a.backend.runtimeOps.reapUnlistedContainer(cleanupCtx, a.seeder, claim, a.owner))
	}
	return nil
}

func (a *credentialVolumeAuthor) runSeeder(
	ctx context.Context, spec ContainerSpec, input, ready string, claim *objectClaim,
) error {
	b := a.backend
	return b.runtimeOps.runHelperRole(ctx, helperRole{
		spec: spec, label: "credential seeder", claim: claim, owner: a.owner,
		check: CheckControlPlaneIsolation, class: LaunchConformance, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(rep, spec, a.cfg.Volume, claudeCredentialVolumeTarget,
				CheckControlPlaneIsolation)
		},
		afterStart: func(ctx context.Context) error {
			for _, copy := range []struct{ source, target string }{
				{input, claudeCredentialStageDir}, {ready, claudeCredentialReadyDir},
			} {
				copyCtx, cancel := context.WithTimeout(ctx, b.cfg.SeedTimeout)
				err := b.rt.CopyIntoContainer(copyCtx, spec.Name, copy.source, copy.target)
				cancel()
				if err != nil {
					return failw(CheckControlPlaneIsolation, err, "copy credential input: %v", err)
				}
			}
			return nil
		},
	})
}

func buildCredentialSeederSpec(cfg Config, runID, name, volume string, owner Label) ContainerSpec {
	root := shellQuote(claudeCredentialVolumeTarget)
	token := shellQuote(claudeCredentialVolumeTarget + "/token")
	script := stateSeederScript(claudeCredentialVolumeTarget, stateManifestEmpty) +
		"; n=0; while [ ! -f " + shellQuote(claudeCredentialReadyDir+"/"+seedReadyFile) +
		" ]; do n=$((n+1)); [ \"$n\" -le " + strconv.Itoa(seederScriptTicks(cfg)) + " ] || exit 1; sleep 1; done; " +
		"cp " + shellQuote(claudeCredentialStageDir+"/token") + " " + token + "; " +
		"chown 0:0 " + root + " " + token + "; chmod 0755 " + root + "; chmod 0400 " + token + "; sync"
	return ContainerSpec{
		Size: DefaultLaunchSize(LaunchConformance),
		Name: name, Image: cfg.ExporterImage, Command: []string{"sh", "-c", script},
		NetworkDisabled: true,
		Mounts:          []Mount{{Type: MountVolume, Source: volume, Target: claudeCredentialVolumeTarget}},
		Labels:          append(runLabels(runID), owner),
	}
}
