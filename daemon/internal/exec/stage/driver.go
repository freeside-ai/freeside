package stage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type Config struct {
	ErrorPrefix          string
	DisplayName          string
	Provider             Provider
	Providers            map[domain.HarnessClientKind]Provider
	CredentialMount      CredentialMountPolicy
	ProviderConfigError  error
	Lifetime             context.Context
	Dir                  string
	SeedRoot             string
	ExportRoot           string
	Gate                 Gate
	Seeder               Seeder
	Exports              ExportRecorder
	ImportStarts         ImportStartRecorder
	Outcomes             OutcomeRecorder
	Authority            AdmissionAuthority
	Artifacts            Artifacts
	Cordons              map[domain.ExecutionHostID]CordonGate
	CordonRunsRoot       string
	HostLost             func(context.Context, domain.ExecutionHostID) (bool, error)
	PreJob               func(context.Context, domain.InvocationID, domain.ImageRef) error
	Stall                func(ctx context.Context, id domain.InvocationID, report runnerio.StallReport) error
	AdoptedRegistryHosts func(ctx context.Context, repositoryID int64) ([]string, error)
	BuildCache           func(ctx context.Context, base domain.BaseRevision, image domain.ImageRef, checkoutDir string) runnerio.BuildCacheSource
	Import               importer.Options
	Preparation          []string
	Now                  func() time.Time
	RecoveryGrace        time.Duration
	RecoveryStall        func(context.Context, RecoveryStall) error
	RecoveryNoticeAfter  time.Duration
	Logger               *slog.Logger
}

type Driver struct {
	recoveryLauncher    func(context.Context, domain.RunID, func(context.Context) error) error
	recoveryObserver    func(context.Context, domain.RunID, func(context.Context) error) error
	errorPrefix         string
	displayName         string
	dir                 string
	seedRoot            string
	exportRoot          string
	seedMu              sync.Mutex
	seedFS              *os.Root
	seedCleanupWarned   map[domain.InvocationID]string
	gate                Gate
	cordons             map[domain.ExecutionHostID]CordonGate
	cordonRunsRoot      string
	seeder              Seeder
	exports             ExportRecorder
	importStarts        ImportStartRecorder
	outcomes            OutcomeRecorder
	authority           AdmissionAuthority
	artifacts           Artifacts
	provider            Provider
	providers           map[domain.HarnessClientKind]Provider
	credentialMount     CredentialMountPolicy
	preJob              func(context.Context, domain.InvocationID, domain.ImageRef) error
	stall               func(context.Context, domain.InvocationID, runnerio.StallReport) error
	recoveryStall       func(context.Context, RecoveryStall) error
	adoptedHosts        func(context.Context, int64) ([]string, error)
	buildCache          func(context.Context, domain.BaseRevision, domain.ImageRef, string) runnerio.BuildCacheSource
	imports             importer.Options
	prepare             []string
	now                 func() time.Time
	lifetime            context.Context
	hostLost            func(context.Context, domain.ExecutionHostID) (bool, error)
	logger              *slog.Logger
	recoveryGrace       time.Duration
	recoveryNoticeAfter time.Duration

	mu                sync.Mutex
	running           map[domain.InvocationID]*session
	recovering        map[domain.InvocationID]struct{}
	deferred          map[domain.InvocationID]recoveryDeferral
	recoveryNotices   map[domain.InvocationID]recoveryNotice
	quarantined       map[string]struct{}
	closed            bool
	recoveryFailures  map[domain.InvocationID]error
	checkRefusals     map[domain.InvocationID]checkRefusal
	relaunchRefusals  map[domain.InvocationID]relaunchRefusal
	currentChecks     map[domain.InvocationID]currentCheck
	currentCheckHolds map[domain.InvocationID]currentCheckHold
	recoveries        sync.WaitGroup
	live              *LiveTranscripts
}

type currentCheck struct {
	state currentCheckState
	phase phase
	err   error
}

type checkRefusal struct {
	phase phase
	err   error
}

type relaunchRefusal struct {
	phase    phase
	err      error
	reported bool
}

type currentCheckHold struct {
	first     time.Time
	lastError string
	noticed   bool
	raising   bool
}

type recoveryNotice struct {
	deferral     bool
	currentCheck bool
}

type currentCheckState int

const (
	currentCheckRunning currentCheckState = iota + 1
	currentCheckPassed
	currentCheckFailed
)

type recoveryDeferral struct {
	first     time.Time
	phase     phase
	lastError string
	usage     []exec.UsageMeasurement
	noticed   bool
}

type RecoveryStall struct {
	InvocationID domain.InvocationID
	RunID        string
	Phase        string
	Elapsed      time.Duration
	Grace        time.Duration
	Error        string
	Stalled      bool
	CurrentCheck bool
}

const defaultRecoveryGrace = 30 * time.Minute

const defaultRecoveryNoticeAfter = 5 * time.Minute

type session struct {
	cancel                 context.CancelFunc
	done                   chan struct{}
	pendingIntent          *intent
	intentErr              error
	pendingResult          *exec.StageResult
	commitErr              error
	preJournalCancellation bool
}

var _ exec.MaterializedStageDriver = (*Driver)(nil)

var providerRunIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func validateRunID(runID string) error {
	if !providerRunIDPattern.MatchString(runID) {
		return fmt.Errorf(
			"%w: run ID %q does not match %s",
			ErrUnsupportedStart, runID, providerRunIDPattern,
		)
	}
	return nil
}

func (d *Driver) validatedProviderRunID(id domain.InvocationID) (string, error) {
	runID := d.provider.RunID(id)
	if err := validateRunID(runID); err != nil {
		return "", fmt.Errorf(
			"provider run ID for invocation %s: %w",
			id, err,
		)
	}
	return runID, nil
}

func (d *Driver) handoffSpec(ctx context.Context, in intent) (runnerio.HandoffSpec, error) {
	hs, err := d.handoffSpecWithoutBuildCache(ctx, in)
	if err != nil {
		return runnerio.HandoffSpec{}, err
	}
	if d.buildCache != nil && in.Spec.StageID != domain.SpecificationStageID(in.Spec.RunID) {
		hs.BuildCache = d.buildCache(ctx, in.Spec.Base, in.Spec.ImageRef, in.Seed)
	}
	return hs, nil
}

func (d *Driver) handoffSpecWithoutBuildCache(ctx context.Context, in intent) (runnerio.HandoffSpec, error) {
	provider, err := d.providerForIntent(in)
	if err != nil {
		return runnerio.HandoffSpec{}, err
	}
	providerInput := providerHandoffInputFrom(in)
	hs, err := provider.HandoffSpec(ctx, providerInput)
	if err != nil {
		return runnerio.HandoffSpec{}, err
	}
	hs = detachProviderHandoffSpec(hs)
	if hs.Agent.PromptFile == nil ||
		!bytes.Equal(hs.Agent.PromptFile.Body, []byte(in.Prompt)) ||
		hs.Agent.PromptFile.Validate() != nil {
		return runnerio.HandoffSpec{}, fmt.Errorf("%w: provider prompt file differs from durable input", ErrUnsupportedStart)
	}
	if want := InputFilesFor(in.Spec); !slices.Equal(hs.Agent.Inputs, want) {
		return runnerio.HandoffSpec{}, fmt.Errorf("%w: provider input files differ from admitted attachments", ErrUnsupportedStart)
	}
	switch {
	case hs.RunID != providerInput.RunID:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff run ID differs from the durable input",
			ErrUnsupportedStart,
		)
	case providerInput.Spec.Workspace != ward.WorkspaceRef(hs.RunID):
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff workspace differs from the ward run identity",
			ErrUnsupportedStart,
		)
	case hs.Seed.Mode != runnerio.SeedBaseCheckout:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff seed mode differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Seed.SourceDir != providerInput.Seed:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff seed source differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Seed.Base != providerInput.Spec.Base:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff base differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Agent.Image != string(providerInput.Spec.ImageRef):
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff image differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Agent.EgressProfile != providerInput.Spec.EgressProfile:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff egress profile differs from the durable input",
			ErrUnsupportedStart,
		)
	case len(hs.RegistryHosts) != 0:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff chose a registry set; it comes from the run's policy",
			ErrUnsupportedStart,
		)
	case hs.BuildCache != nil:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff chose a build cache; it comes from the daemon",
			ErrUnsupportedStart,
		)
	case !vendorInstructionsEqual(hs.Agent.VendorInstructions, in.Instructions):
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff vendor instructions differ from the durable input",
			ErrUnsupportedStart,
		)
	case len(hs.Agent.CredentialMounts) != 1:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff must carry exactly one identity-bound credential mount",
			ErrUnsupportedStart,
		)
	case (providerInput.Spec.AuthIdentityID == "") != (hs.AuthStoreLease == nil):
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff auth-store lease presence differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.AuthStoreLease != nil &&
		hs.AuthStoreLease.AuthIdentityID != providerInput.Spec.AuthIdentityID:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff auth identity differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.AuthStoreLease != nil && hs.AuthStoreLease.Holder != providerInput.InvocationID:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff lease holder differs from the durable input",
			ErrUnsupportedStart,
		)
	}
	mount := hs.Agent.CredentialMounts[0]
	switch {
	case mount.Target != d.credentialMount.Target:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff credential target differs from the configured topology",
			ErrUnsupportedStart,
		)
	case mount.Manifest != d.credentialMount.Manifest:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff credential manifest differs from the configured topology",
			ErrUnsupportedStart,
		)
	case mount.Writable != d.credentialMount.Writable:
		return runnerio.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff credential writability differs from the configured topology",
			ErrUnsupportedStart,
		)
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(in.Inputs.Policy, &keys); err != nil {
		return runnerio.HandoffSpec{}, fmt.Errorf("%w: decode durable policy: %w", ErrUnsupportedStart, err)
	}
	sizes, err := runnerio.ResolveLaunchSizes(keys, runnerio.LaunchBound{})
	if err != nil {
		return runnerio.HandoffSpec{}, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	hs.Class, hs.Size = runnerio.LaunchWriter, sizes.Writer
	if providerInput.Spec.EgressProfile == domain.EgressProviderRegistry {
		hosts, err := d.handoffRegistryHosts(ctx, in, keys)
		if err != nil {
			return runnerio.HandoffSpec{}, err
		}
		hs.RegistryHosts = hosts
	}
	return hs, nil
}

func (d *Driver) handoffRegistryHosts(
	ctx context.Context, in intent, keys []domain.PolicyKey,
) ([]string, error) {
	declared, err := domain.DeclaredRegistrySet(domain.ResolvedPolicy{Keys: keys})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	if len(in.RegistryHosts) == 0 {
		return nil, fmt.Errorf("%w: provider_registry intent records no registry set",
			ErrUnsupportedStart)
	}
	for _, host := range declared.Hosts {
		if !slices.Contains(in.RegistryHosts, host) {
			return nil, fmt.Errorf(
				"%w: recorded registry set omits declared host %q",
				ErrUnsupportedStart, host)
		}
	}
	extra := slices.DeleteFunc(slices.Clone(in.RegistryHosts), func(host string) bool {
		return slices.Contains(declared.Hosts, host)
	})
	if len(extra) > 0 {
		if d.adoptedHosts == nil {
			return nil, fmt.Errorf(
				"%w: recorded registry set holds hosts beyond the declared set and no adoption source is configured",
				ErrUnsupportedStart)
		}
		adopted, err := d.adoptedHosts(ctx, in.Spec.Base.RepositoryID)
		if err != nil {
			return nil, fmt.Errorf("read adopted registry hosts: %w", err)
		}
		for _, host := range extra {
			if !slices.Contains(adopted, host) {
				return nil, fmt.Errorf(
					"%w: recorded registry host %q is neither declared nor adopted for repository %d",
					ErrUnsupportedStart, host, in.Spec.Base.RepositoryID)
			}
		}
	}
	return slices.Clone(in.RegistryHosts), nil
}

func (d *Driver) startRegistryHosts(ctx context.Context, spec exec.StartSpec, policy []byte) ([]string, error) {
	if spec.EgressProfile != domain.EgressProviderRegistry {
		return nil, nil
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(policy, &keys); err != nil {
		return nil, fmt.Errorf("%w: decode durable policy: %w", ErrUnsupportedStart, err)
	}
	resolved := domain.ResolvedPolicy{Keys: keys}
	if _, err := domain.DeclaredRegistrySet(resolved); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	var adopted []string
	if d.adoptedHosts != nil {
		var err error
		adopted, err = d.adoptedHosts(ctx, spec.Base.RepositoryID)
		if err != nil {
			return nil, fmt.Errorf("read adopted registry hosts: %w", err)
		}
	}
	set, _, err := domain.EffectiveRegistrySet(resolved, adopted)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	return set.Hosts, nil
}

func detachProviderHandoffSpec(hs runnerio.HandoffSpec) runnerio.HandoffSpec {
	hs.Agent.PromptFile = hs.Agent.PromptFile.Clone()
	hs.Agent.Inputs = slices.Clone(hs.Agent.Inputs)
	hs.Agent.Command = slices.Clone(hs.Agent.Command)
	hs.Agent.Env = slices.Clone(hs.Agent.Env)
	hs.Agent.CredentialMounts = slices.Clone(hs.Agent.CredentialMounts)
	hs.Agent.VendorInstructions.Body = slices.Clone(hs.Agent.VendorInstructions.Body)
	hs.Agent.InstructionPolicy.Boundaries = slices.Clone(hs.Agent.InstructionPolicy.Boundaries)
	if hs.AuthStoreLease != nil {
		lease := *hs.AuthStoreLease
		hs.AuthStoreLease = &lease
	}
	return hs
}

func vendorInstructionsEqual(a, b runnerio.VendorInstructions) bool {
	return a.Vendor == b.Vendor && a.Delivery == b.Delivery &&
		a.Present == b.Present && a.Digest == b.Digest && slices.Equal(a.Body, b.Body)
}

func New(cfg Config) (*Driver, error) {
	newError := func(message string) error {
		return errors.New("new " + cfg.ErrorPrefix + ": " + message)
	}
	switch {
	case cfg.ErrorPrefix == "":
		return nil, errors.New("new stage driver: error prefix is required")
	case cfg.DisplayName == "":
		return nil, newError("display name is required")
	case cfg.Provider == nil:
		return nil, newError("nil provider")
	case !cliSafeMountField(cfg.CredentialMount.Target):
		return nil, newError("credential mount target carries a CLI delimiter")
	case !cleanAbsoluteRoot(cfg.CredentialMount.Target):
		return nil, newError("credential mount target must be a clean absolute path")
	case !slices.Contains(runnerio.AllCredentialManifestPolicies, cfg.CredentialMount.Manifest):
		return nil, newError("credential mount manifest is invalid")
	case cfg.CredentialMount.Writable:
		return nil, newError("credential mount must be read-only under subscription_contained")
	case cfg.Lifetime == nil:
		return nil, newError("nil lifetime")
	case cfg.Dir == "":
		return nil, newError("state directory is required")
	case cfg.SeedRoot == "":
		return nil, newError("seed root is required")
	case !cleanAbsoluteRoot(cfg.ExportRoot):
		return nil, newError("clean absolute export root is required")
	case cfg.Gate == nil:
		return nil, newError("nil gate")
	case len(cfg.Cordons) > 0 && !cleanAbsoluteRoot(cfg.CordonRunsRoot):
		return nil, newError("clean absolute cordon runs root is required with a cordon")
	case cfg.Cordons[""] != nil || slices.Contains(slices.Collect(maps.Values(cfg.Cordons)), nil):
		return nil, newError("every cordon gate needs a host and a gate")
	case cfg.CordonRunsRoot != "" && !cleanAbsoluteRoot(cfg.CordonRunsRoot):
		return nil, newError("cordon runs root must be a clean absolute path")
	case cfg.Seeder == nil:
		return nil, newError("nil seeder")
	case cfg.Exports == nil:
		return nil, newError("nil export recorder")
	case cfg.ImportStarts == nil:
		return nil, newError("nil import-start recorder")
	case cfg.Outcomes == nil:
		return nil, newError("nil outcome recorder")
	case cfg.Authority == nil:
		return nil, newError("nil admission authority")
	case cfg.Artifacts == nil:
		return nil, newError("nil artifact store")
	case cfg.ProviderConfigError != nil:
		return nil, fmt.Errorf("new %s: %w", cfg.ErrorPrefix, cfg.ProviderConfigError)
	case cfg.Now == nil:
		return nil, newError("nil clock")
	case len(cfg.Preparation) > 0 &&
		!slices.Equal(cfg.Preparation, []string{projectimage.PreparationPath}):
		return nil, newError(
			"preparation must be empty or the fixed project-image helper")
	}
	for harness, provider := range cfg.Providers {
		if !slices.Contains(domain.AllHarnessClientKinds, harness) || provider == nil {
			return nil, newError("every harness provider needs a valid harness client and non-nil provider")
		}
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("new %s: %w", cfg.ErrorPrefix, err)
	}
	if err := os.MkdirAll(cfg.SeedRoot, 0o700); err != nil {
		return nil, fmt.Errorf("new %s: create seed root: %w", cfg.ErrorPrefix, err)
	}
	seedFS, err := os.OpenRoot(cfg.SeedRoot)
	if err != nil {
		return nil, fmt.Errorf("new %s: open seed root: %w", cfg.ErrorPrefix, err)
	}
	recoveryGrace := cfg.RecoveryGrace
	if recoveryGrace <= 0 {
		recoveryGrace = defaultRecoveryGrace
	}
	recoveryNoticeAfter := cfg.RecoveryNoticeAfter
	if recoveryNoticeAfter <= 0 {
		recoveryNoticeAfter = defaultRecoveryNoticeAfter
	}
	d := &Driver{
		errorPrefix: cfg.ErrorPrefix, displayName: cfg.DisplayName,
		dir: cfg.Dir, seedRoot: cfg.SeedRoot, exportRoot: cfg.ExportRoot,
		gate: cfg.Gate, seeder: cfg.Seeder,
		cordons: maps.Clone(cfg.Cordons), cordonRunsRoot: cfg.CordonRunsRoot,
		seedFS:  seedFS,
		exports: cfg.Exports, importStarts: cfg.ImportStarts,
		outcomes: cfg.Outcomes, authority: cfg.Authority,
		artifacts: cfg.Artifacts, provider: cfg.Provider, providers: maps.Clone(cfg.Providers),
		credentialMount: cfg.CredentialMount,
		preJob:          cfg.PreJob,
		stall:           cfg.Stall,
		recoveryStall:   cfg.RecoveryStall,
		adoptedHosts:    cfg.AdoptedRegistryHosts,
		buildCache:      cfg.BuildCache,
		imports:         cfg.Import, prepare: slices.Clone(cfg.Preparation),
		now: cfg.Now, lifetime: cfg.Lifetime, hostLost: cfg.HostLost,
		logger: pipelineLogger(
			cfg.Logger, strings.ReplaceAll(cfg.ErrorPrefix, " ", "-"),
		),
		recoveryGrace:       recoveryGrace,
		recoveryNoticeAfter: recoveryNoticeAfter,
		running:             map[domain.InvocationID]*session{},
		recovering:          map[domain.InvocationID]struct{}{},
		deferred:            map[domain.InvocationID]recoveryDeferral{},
		recoveryNotices:     map[domain.InvocationID]recoveryNotice{},
		recoveryFailures:    map[domain.InvocationID]error{},
		checkRefusals:       map[domain.InvocationID]checkRefusal{},
		relaunchRefusals:    map[domain.InvocationID]relaunchRefusal{},
		currentChecks:       map[domain.InvocationID]currentCheck{},
		currentCheckHolds:   map[domain.InvocationID]currentCheckHold{},
		seedCleanupWarned:   map[domain.InvocationID]string{},
	}
	d.live = NewLiveTranscripts(func() time.Time { return d.now() }, d.logger)
	return d, nil
}

func pipelineLogger(logger *slog.Logger, subsystem string) *slog.Logger {
	if logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return logger.With("subsystem", subsystem)
}

func cleanAbsoluteRoot(path string) bool {
	return path != "" && filepath.IsAbs(path) && filepath.Clean(path) == path &&
		path != string(filepath.Separator)
}

func cliSafeMountField(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r == ',' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (d *Driver) AuthenticateStart(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	d.mu.Lock()
	quarantined := d.quarantinedLocked(id)
	d.mu.Unlock()
	authenticate := d.authority.AuthenticateAdmission
	if quarantined {
		authenticate = d.authority.AuthenticateStart
	} else if _, err := d.loadIntent(ctx, id); errors.Is(err, exec.ErrUnknownInvocation) {
		authenticate = d.authority.AuthenticateStart
	} else if err != nil {
		return err
	}
	if err := authenticate(ctx, id, spec); err != nil {
		return fmt.Errorf("authenticate current intent %s: %w", id, err)
	}
	return nil
}

func (d *Driver) StartWithInputs(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, load exec.StageInputLoader,
) error {
	if lost, err := d.onLostHost(ctx, spec); err != nil {
		return err
	} else if lost {
		return d.refuseLostHostStart(ctx, id, spec, load)
	}
	if err := d.AuthenticateStart(ctx, id, spec); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrDriverClosed
	}
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return err
	}
	if _, err := d.loadIntentRegatedForRunID(ctx, id, runID, true); err == nil {
		return exec.ErrDuplicateStart
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cordoned, err := runnerClassOf(spec)
	if err != nil {
		return err
	}
	if err := d.requireStartHost(spec, cordoned); err != nil {
		return err
	}
	seedingMayExist := false
	defer func() {
		if !seedingMayExist && !cordoned {
			d.gate.ReleaseFinishedHandoffs(ctx, []string{runID})
		}
	}()
	preJob := d.preJob
	if cordoned {
		port, err := d.cordonPort(spec)
		if err != nil {
			return err
		}
		preJob = func(ctx context.Context, id domain.InvocationID, _ domain.ImageRef) error {
			return port.PreJob(ctx, id)
		}
	}
	if preJob != nil {
		if err := preJob(ctx, id, spec.ImageRef); err != nil {
			return fmt.Errorf("pre-job probe: %w",
				errors.Join(exec.ErrPreJobRefused, err))
		}
	}
	if load == nil {
		return fmt.Errorf("%w: nil input loader", ErrUnsupportedStart)
	}
	inputs, err := load(ctx)
	if err != nil {
		return err
	}
	instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
	if err != nil {
		return err
	}
	materialized := durableInputsFrom(inputs)
	materialized.ProtectedPaths, err = d.authority.ProtectedPatterns(ctx, id, spec)
	if err != nil {
		return fmt.Errorf("protected paths: %w", err)
	}
	provider, harness, err := d.providerFor(ctx, id, spec)
	if err != nil {
		return err
	}
	if provider.RunID(id) != runID {
		return fmt.Errorf("%w: provider run ID for %s differs from driver run ID %q", ErrUnsupportedStart, id, runID)
	}
	delivery := provider.PromptDelivery()
	if !delivery.valid() {
		return fmt.Errorf("%w: provider prompt delivery is invalid", ErrUnsupportedStart)
	}
	promptInputs := providerPromptInputsFrom(materialized, spec)
	promptInputs.Delivery = delivery
	prompt, err := provider.RenderPrompt(promptInputs)
	promptErr := err

	preparation := slices.Clone(d.prepare)
	switch spec.WorkspaceHydration {
	case domain.WorkspaceHydrationNone:
		preparation = nil
	}
	if cordoned {
		preparation = nil
	}
	var intentHarness domain.HarnessClientKind
	if harness != "" && harness != domain.HarnessClientClaudeCode {
		intentHarness = harness
	}
	now := d.now().UTC()
	in := intent{
		InvocationID: id, RunID: runID, Harness: intentHarness, Phase: phaseSeeding, Spec: spec,
		Seed: filepath.Join(d.seedRoot, runID), Prompt: prompt,
		PromptDelivery: delivery,
		Inputs:         materialized, Instructions: instructions,
		Preparation: preparation,
		RecordedAt:  now, CommitDate: now,
	}
	if err == nil {
		if err := d.regate(ctx, in, true); err != nil {
			return err
		}
		in.RegistryHosts, err = d.startRegistryHosts(ctx, spec, materialized.Policy)
	}
	if err != nil {
		if !errors.Is(err, ErrUnsupportedStart) {
			return err
		}
		var cause domain.FailureCause
		if promptErr == nil {
			cause = domain.FailureCauseInvalidConfiguration
		}
		in.Phase = phaseCommitted
		in.Result = &exec.StageResult{
			InvocationID: id, Status: exec.StatusFailed,
			Summary: truncateFailureSummary(err.Error()),
			Cause:   cause,
		}
		if promptErr != nil {
			if err := d.regate(ctx, in, true); err != nil {
				return err
			}
		}
		if err := d.recordOutcome(ctx, in, *in.Result); err != nil {
			return err
		}
		return d.saveIntent(in)
	}
	if cordoned {
		if _, _, err := d.cordonLaunch(ctx, in); err != nil {
			return err
		}
	} else if _, err := d.handoffSpecWithoutBuildCache(ctx, in); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	seedingMayExist = true
	if err := d.saveIntent(in); err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(d.lifetime)
	stopTaskCancellation := func() bool { return false }
	if task, ok := ctx.Value(taskCancellationKey{}).(context.Context); ok {
		stopTaskCancellation = context.AfterFunc(task, cancel)
	}
	sess := &session{cancel: cancel, done: make(chan struct{})}
	d.running[id] = sess
	go func() {
		defer close(sess.done)
		defer stopTaskCancellation()
		d.runPipeline(runCtx, in)
		d.mu.Lock()
		if sess.pendingIntent == nil && sess.pendingResult == nil {
			delete(d.running, id)
		}
		d.mu.Unlock()
	}()
	return nil
}

type taskCancellationKey struct{}

var ErrTaskCancelled = errors.New("task cancellation forbids invocation recovery")

var ErrWorkflowClosed = errors.New("workflow closure forbids invocation restart")

func (d *Driver) SetRecoveryLauncher(launch func(context.Context, domain.RunID, func(context.Context) error) error) {
	d.recoveryLauncher = launch
}

func (d *Driver) SetRecoveryObserver(observe func(context.Context, domain.RunID, func(context.Context) error) error) {
	d.recoveryObserver = observe
}

func (d *Driver) SetBuildCache(
	choose func(ctx context.Context, base domain.BaseRevision, image domain.ImageRef, checkoutDir string) runnerio.BuildCacheSource,
) {
	d.buildCache = choose
}

func WithTaskCancellation(ctx, task context.Context) context.Context {
	return context.WithValue(ctx, taskCancellationKey{}, task)
}

func (d *Driver) Close(ctx context.Context) error {
	type sessionRef struct {
		id       domain.InvocationID
		runID    string
		phase    phase
		cordoned bool
		sess     *session
	}
	d.mu.Lock()
	d.closed = true
	sessions := make([]sessionRef, 0, len(d.running))
	for id, sess := range d.running {
		sessions = append(sessions, sessionRef{id: id, sess: sess})
	}
	d.mu.Unlock()

	var closeErrs []error
	for i := range sessions {
		ref := &sessions[i]
		in, err := d.loadIntent(ctx, ref.id)
		if err != nil {
			closeErrs = append(closeErrs, fmt.Errorf(
				"close %s: load invocation %s: %w", d.errorPrefix, ref.id, err,
			))
			continue
		}
		ref.runID = in.RunID
		ref.phase = in.Phase
		ref.cordoned, _ = runnerClassOf(in.Spec)
	}
	for _, ref := range sessions {
		if ref.phase == phaseRunning && !ref.cordoned {
			if err := d.gate.RequestCancellation(ctx, ref.runID); err != nil &&
				!errors.Is(err, runnerio.ErrJournalRecordNotFound) {
				closeErrs = append(closeErrs, fmt.Errorf(
					"close %s: cancellation intent for %s: %w",
					d.errorPrefix, ref.runID, err,
				))
			}
		}
		ref.sess.cancel()
	}
	for _, ref := range sessions {
		select {
		case <-ref.sess.done:
		case <-ctx.Done():
			closeErrs = append(closeErrs, fmt.Errorf("close %s: %w", d.errorPrefix, ctx.Err()))
			return errors.Join(closeErrs...)
		}
	}
	recovered := make(chan struct{})
	go func() {
		d.recoveries.Wait()
		close(recovered)
	}()
	select {
	case <-recovered:
	case <-ctx.Done():
		closeErrs = append(closeErrs, fmt.Errorf("close %s: recoveries: %w", d.errorPrefix, ctx.Err()))
		return errors.Join(closeErrs...)
	}
	d.seedMu.Lock()
	defer d.seedMu.Unlock()
	if d.seedFS != nil {
		if err := d.seedFS.Close(); err != nil {
			closeErrs = append(closeErrs, fmt.Errorf("close %s seed root: %w", d.errorPrefix, err))
		}
		d.seedFS = nil
	}
	return errors.Join(closeErrs...)
}

func (d *Driver) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	defer d.resolveRecoveryNotices(ctx)
	d.mu.Lock()
	quarantined := d.quarantinedLocked(id)
	d.mu.Unlock()
	if quarantined {
		return exec.Inspection{Status: exec.StatusRunning}, nil
	}
	d.mu.Lock()
	recoveryErr, failed := d.recoveryFailures[id]
	delete(d.recoveryFailures, id)
	d.mu.Unlock()
	if failed {
		return exec.Inspection{}, fmt.Errorf("reconcile invocation %s: %w", id, recoveryErr)
	}
	in, live, checking, err := d.inspectIntent(ctx, id)
	if err != nil {
		if errors.Is(err, ErrRecoveryRetryable) {
			d.logger.Debug("inspect maps retryable recovery to running",
				"invocation", string(id), "error", err.Error())
			return d.runningUnlessRefused(id)
		}
		return exec.Inspection{}, err
	}
	if checking != nil {
		return checking.got, checking.err
	}
	switch in.Phase {
	case phaseCommitted:
		return exec.Inspection{Status: in.Result.Status}, nil
	case phaseLost:
		return exec.Inspection{Status: exec.StatusGone}, nil
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		if live {
			return exec.Inspection{Status: exec.StatusRunning, Live: true}, nil
		}
	}

	switch in.Phase {
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		d.resolveRecoveryNotices(ctx)
		return d.startRecovery(ctx, in)
	case phaseCommitted, phaseLost:
	}
	return exec.Inspection{}, fmt.Errorf("invocation %s: phase %q: %w", id, in.Phase, exec.ErrInvalidStatus)
}

func (d *Driver) runningUnlessRefused(id domain.InvocationID) (exec.Inspection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runningUnlessRefusedLocked(id)
}

func (d *Driver) runningUnlessRefusedLocked(id domain.InvocationID) (exec.Inspection, error) {
	if refusal, kept := d.checkRefusals[id]; kept {
		return exec.Inspection{}, refusal.err
	}
	if refusal, kept := d.relaunchRefusals[id]; kept {
		return exec.Inspection{}, relaunchRefusalError(id, refusal.err)
	}
	return exec.Inspection{Status: exec.StatusRunning}, nil
}

func relaunchRefusalError(id domain.InvocationID, err error) error {
	return fmt.Errorf("reconcile invocation %s: %w", id, err)
}

func (d *Driver) dropRefusalsLocked(id domain.InvocationID) {
	delete(d.checkRefusals, id)
	delete(d.relaunchRefusals, id)
}

func (d *Driver) dropMovedRefusalsLocked(id domain.InvocationID, ph phase) {
	if d.checkRefusals[id].phase != ph {
		delete(d.checkRefusals, id)
	}
	if d.relaunchRefusals[id].phase != ph {
		delete(d.relaunchRefusals, id)
	}
}

func (d *Driver) dropRelaunchRefusal(id domain.InvocationID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.relaunchRefusals, id)
}

func (d *Driver) startRecovery(ctx context.Context, in intent) (exec.Inspection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return d.runningUnlessRefusedLocked(in.InvocationID)
	}
	delete(d.currentChecks, in.InvocationID)
	recoverCtx, cancel := context.WithCancel(ctx)
	stopLifetime := context.AfterFunc(d.lifetime, cancel)
	d.recoveries.Go(func() {
		defer cancel()
		defer stopLifetime()
		err := d.reconcileIntent(recoverCtx, in)
		switch {
		case err == nil, recoverCtx.Err() != nil:
		case errors.Is(err, ErrRecoveryRetryable):
			d.logger.Debug("inspect maps retryable reconcile to running",
				"invocation", string(in.InvocationID), "error", err.Error())
		case errors.Is(err, errRelaunchRefused):
			d.mu.Lock()
			d.relaunchRefusals[in.InvocationID] = relaunchRefusal{phase: in.Phase, err: err}
			d.mu.Unlock()
		default:
			d.mu.Lock()
			d.recoveryFailures[in.InvocationID] = err
			d.mu.Unlock()
		}
	})
	return d.runningUnlessRefusedLocked(in.InvocationID)
}

func (d *Driver) startCurrentCheckLocked(ctx context.Context, in intent) {
	if d.closed {
		return
	}
	id, ph := in.InvocationID, in.Phase
	d.currentChecks[id] = currentCheck{state: currentCheckRunning, phase: ph}
	checkCtx, cancel := context.WithCancel(ctx)
	stopLifetime := context.AfterFunc(d.lifetime, cancel)
	d.recoveries.Go(func() {
		defer cancel()
		defer stopLifetime()
		_, err := d.loadIntent(checkCtx, id)

		var (
			retryable bool
			warnHold  bool
			notify    bool
			elapsed   time.Duration
		)
		d.mu.Lock()
		if d.currentChecks[id].state != currentCheckRunning {
			d.mu.Unlock()
			return
		}
		switch {
		case checkCtx.Err() != nil:
			delete(d.currentChecks, id)
		case err == nil:
			delete(d.currentCheckHolds, id)
			delete(d.checkRefusals, id)
			d.currentChecks[id] = currentCheck{state: currentCheckPassed, phase: ph}
		case errors.Is(err, ErrRecoveryRetryable):
			retryable = true
			now := d.now()
			hold, existed := d.currentCheckHolds[id]
			if !existed {
				hold.first = now
			}
			warnHold = !existed || hold.lastError != err.Error()
			hold.lastError = err.Error()
			elapsed = now.Sub(hold.first)
			notify = d.recoveryStall != nil && !hold.noticed && elapsed >= d.recoveryNoticeAfter
			if notify {
				hold.noticed = true
				hold.raising = true
				notice := d.recoveryNotices[id]
				notice.currentCheck = true
				d.recoveryNotices[id] = notice
			} else {
				delete(d.currentChecks, id)
			}
			d.currentCheckHolds[id] = hold
		default:
			delete(d.currentCheckHolds, id)
			d.currentChecks[id] = currentCheck{state: currentCheckFailed, phase: ph, err: err}
		}
		d.mu.Unlock()

		if warnHold {
			d.logger.Warn("stage current-policy check held",
				"invocation", string(id), "run", in.RunID,
				"phase", string(ph), "elapsed", elapsed.String(),
				"error", err.Error())
		} else if retryable {
			d.logger.Debug("inspect maps retryable current check to running",
				"invocation", string(id), "error", err.Error())
		}
		if notify {
			d.raiseCurrentCheckNotice(checkCtx, in, elapsed, err)
		}
	})
}

func (d *Driver) raiseCurrentCheckNotice(
	ctx context.Context, in intent, elapsed time.Duration, cause error,
) {
	id := in.InvocationID
	err := d.recoveryStall(ctx, RecoveryStall{
		InvocationID: id, RunID: in.RunID, Phase: string(in.Phase),
		Elapsed: elapsed, Error: truncateFailureSummary(cause.Error()),
		Stalled: true, CurrentCheck: true,
	})
	if err != nil {
		d.logger.Warn("stage recovery notice failed",
			"invocation", string(id), "run", in.RunID, "error", err.Error())
	}
	var resolve bool
	d.mu.Lock()
	if d.currentChecks[id].state != currentCheckRunning {
		delete(d.currentCheckHolds, id)
		resolve = true
	} else {
		delete(d.currentChecks, id)
		if hold, held := d.currentCheckHolds[id]; held {
			hold.raising = false
			if err != nil {
				hold.noticed = false
			}
			d.currentCheckHolds[id] = hold
		}
	}
	d.mu.Unlock()
	if resolve {
		d.resolveRecoveryNotices(ctx)
	}
}

func (d *Driver) inspectIntent(
	ctx context.Context, id domain.InvocationID,
) (in intent, live bool, checking *checkAnswer, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, registered := d.running[id]; registered {
		d.dropRefusalsLocked(id)
	}
	if err := d.retryPendingIntentLocked(id); err != nil {
		return intent{}, false, nil, err
	}
	if err := d.retryPendingResultLocked(id); err != nil {
		return intent{}, false, nil, fmt.Errorf("invocation %s terminal commit: %w", id, err)
	}
	_, live = d.running[id]
	var checkedPhase phase
	if !live {
		admitted, err := d.loadIntentAdmission(ctx, id)
		if err != nil {
			if recorded, readErr := d.recordedPhase(id); readErr == nil {
				d.dropMovedRefusalsLocked(id, recorded)
			}
			return intent{}, false, nil, err
		}
		d.dropMovedRefusalsLocked(id, admitted.Phase)
		if lost, err := d.lostHostEnds(ctx, admitted); lost || err != nil {
			if lost {
				d.dropRefusalsLocked(id)
			}
			return admitted, false, nil, err
		}
		switch admitted.Phase {
		case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
			if refusal, kept := d.relaunchRefusals[id]; kept && !refusal.reported {
				refusal.reported = true
				d.relaunchRefusals[id] = refusal
				return intent{}, false, nil, relaunchRefusalError(id, refusal.err)
			}
			check, found := d.currentChecks[id]
			switch {
			case !found:
				d.startCurrentCheckLocked(ctx, admitted)
				return admitted, false, d.checkAnswerLocked(id), nil
			case check.state == currentCheckRunning:
				return admitted, false, d.checkAnswerLocked(id), nil
			case check.phase != admitted.Phase:
				d.startCurrentCheckLocked(ctx, admitted)
				return admitted, false, d.checkAnswerLocked(id), nil
			case check.state == currentCheckFailed:
				delete(d.currentChecks, id)
				d.checkRefusals[id] = checkRefusal{phase: check.phase, err: check.err}
				return intent{}, false, nil, check.err
			}
			checkedPhase = admitted.Phase
		case phaseCommitted, phaseLost:
		}
	}
	in, err = d.loadIntent(ctx, id)
	if err != nil {
		if checkedPhase != "" && ctx.Err() == nil && !errors.Is(err, ErrRecoveryRetryable) {
			d.checkRefusals[id] = checkRefusal{phase: checkedPhase, err: err}
		}
		return intent{}, false, nil, err
	}
	delete(d.checkRefusals, id)
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		delete(d.deferred, in.InvocationID)
		delete(d.currentChecks, in.InvocationID)
		if !d.currentCheckHolds[in.InvocationID].raising {
			delete(d.currentCheckHolds, in.InvocationID)
		}
		d.reportTerminalSeedCleanup(in)
	}
	return in, live, nil, nil
}

type checkAnswer struct {
	got exec.Inspection
	err error
}

func (d *Driver) checkAnswerLocked(id domain.InvocationID) *checkAnswer {
	got, err := d.runningUnlessRefusedLocked(id)
	return &checkAnswer{got: got, err: err}
}

func (d *Driver) Stream(ctx context.Context, id domain.InvocationID) (io.ReadCloser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.loadIntent(ctx, id); err != nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader("")), nil
}

func (d *Driver) Cancel(ctx context.Context, id domain.InvocationID) error {
	return d.cancel(ctx, id, true)
}

func (d *Driver) cancel(ctx context.Context, id domain.InvocationID, commitLive bool) error {
	d.mu.Lock()
	if d.quarantinedLocked(id) {
		d.mu.Unlock()
		return fmt.Errorf("invocation %s: %w", id, errIntentQuarantined)
	}
	in, err := d.loadIntentAdmission(ctx, id)
	if err != nil {
		d.mu.Unlock()
		return err
	}
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		d.mu.Unlock()
		return nil
	}
	sess, live := d.running[id]
	if !live {
		if _, recovering := d.recovering[id]; recovering {
			d.mu.Unlock()
			return fmt.Errorf("%w: invocation %s is being recovered", ErrRecoveryRetryable, id)
		}
		d.recovering[id] = struct{}{}
	}
	d.mu.Unlock()
	if !live {
		defer func() {
			d.mu.Lock()
			delete(d.recovering, id)
			d.mu.Unlock()
		}()
		if in.Phase == phaseExported || in.Phase == phaseImportPending {
			return d.recoverIntent(ctx, in)
		}
		if lost, err := d.lostHostEnds(ctx, in); err != nil {
			return err
		} else if lost {
			return d.recoverIntent(ctx, in)
		}
	}
	cancelErr := d.requestCancellation(ctx, in)
	preJournal := errors.Is(cancelErr, runnerio.ErrJournalRecordNotFound) || errors.Is(cancelErr, ErrCordonNoRun)
	if cancelErr != nil && !preJournal {
		return fmt.Errorf("invocation %s cancellation intent: %w", id, cancelErr)
	}
	if !live {
		if preJournal {
			settled := &session{cancel: func() {}, done: make(chan struct{})}
			close(settled.done)
			return d.commitPreJournalCancellation(id, settled)
		}
		if in.Phase == phaseSeeding {
			return fmt.Errorf("%w: seeding invocation %s already has a handoff journal", ErrRecoveryRetryable, id)
		}
		return d.recoverIntent(ctx, in)
	}
	sess.cancel()
	select {
	case <-sess.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if preJournal {
		if err := d.commitPreJournalCancellation(id, sess); err != nil {
			return fmt.Errorf("invocation %s pre-journal cancellation: %w", id, err)
		}
	}
	if !commitLive {
		return nil
	}
	if cordoned, err := runnerClassOf(in.Spec); err != nil {
		return err
	} else if cordoned {
		return nil
	}
	return d.commitLiveCancellation(ctx, id)
}

func (d *Driver) commitLiveCancellation(ctx context.Context, id domain.InvocationID) error {
	in, live, err := d.cancellationIntent(ctx, id)
	if err != nil {
		return err
	}
	if !live && in.Phase != phaseCommitted && in.Phase != phaseLost {
		if err := d.reconcileIntent(ctx, in); err != nil {
			return fmt.Errorf("invocation %s canceled result recovery: %w", id, err)
		}
		in, live, err = d.cancellationIntent(ctx, id)
		if err != nil {
			return err
		}
	}
	if live || (in.Phase != phaseCommitted && in.Phase != phaseLost) {
		return fmt.Errorf("%w: invocation %s has no durable canceled result", ErrRecoveryRetryable, id)
	}
	return nil
}

func (d *Driver) CancelAndConfirm(ctx context.Context, id domain.InvocationID) error {
	if err := d.cancel(ctx, id, false); err != nil {
		return err
	}
	d.mu.Lock()
	in, err := d.loadIntentAdmission(ctx, id)
	sess := d.running[id]
	_, recovering := d.recovering[id]
	d.mu.Unlock()
	if err != nil {
		return err
	}
	if recovering {
		return fmt.Errorf("%w: recovery is still active", ErrRecoveryRetryable)
	}
	if sess != nil {
		select {
		case <-sess.done:
		default:
			return fmt.Errorf("%w: pipeline is still active", ErrRecoveryRetryable)
		}
	}
	if cordoned, err := runnerClassOf(in.Spec); err != nil {
		return err
	} else if !cordoned {
		if err := d.confirmWardQuiescence(ctx, id, in.RunID); err != nil {
			return err
		}
	}
	in, live, err := d.cancellationIntent(ctx, id)
	if err != nil {
		return err
	}
	if live {
		return fmt.Errorf("%w: invocation %s still has a registered session", ErrRecoveryRetryable, id)
	}
	if in.Phase != phaseCommitted && in.Phase != phaseLost {
		if err := d.reconcileIntent(ctx, in); err != nil {
			return fmt.Errorf("invocation %s terminal cancellation recovery: %w", id, err)
		}
		in, live, err = d.cancellationIntent(ctx, id)
		if err != nil {
			return err
		}
	}
	if live || (in.Phase != phaseCommitted && in.Phase != phaseLost) {
		return fmt.Errorf("%w: invocation %s has no durable terminal disposition", ErrRecoveryRetryable, id)
	}
	return nil
}

func (d *Driver) ProveNeverLaunched(ctx context.Context, id domain.InvocationID) error {
	runID, err := d.requireNoIntent(ctx, id)
	if err != nil {
		return fmt.Errorf("invocation %s never-launched proof: %w", id, err)
	}
	proof, ok := d.gate.(interface {
		NeverLaunched(context.Context, string, domain.InvocationID) error
	})
	if !ok {
		return fmt.Errorf("invocation %s: handoff runtime cannot prove it never launched", id)
	}
	if err := proof.NeverLaunched(ctx, runID, id); err != nil {
		return fmt.Errorf("invocation %s never-launched proof: %w", id, err)
	}
	return nil
}

func (d *Driver) requireNoIntent(ctx context.Context, id domain.InvocationID) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return "", err
	}
	if d.quarantinedLocked(id) {
		return "", errIntentQuarantined
	}
	if _, running := d.running[id]; running {
		return "", fmt.Errorf("%w: pipeline is still registered", ErrRecoveryRetryable)
	}
	if _, recovering := d.recovering[id]; recovering {
		return "", fmt.Errorf("%w: recovery is still active", ErrRecoveryRetryable)
	}
	switch _, err := d.loadIntentAdmission(ctx, id); {
	case errors.Is(err, exec.ErrUnknownInvocation):
		return runID, nil
	case err != nil:
		return "", err
	}
	return "", errors.New("the invocation has a stage intent")
}

func (d *Driver) confirmWardQuiescence(ctx context.Context, id domain.InvocationID, runID string) error {
	started, err := d.gate.HandoffStarted(ctx, runID)
	if err != nil {
		return err
	}
	if !started {
		return fmt.Errorf("%w: pre-journal host-process quiescence is unproven", ErrRecoveryRetryable)
	}
	proof, ok := d.gate.(interface {
		HandoffQuiescent(context.Context, string) error
	})
	if !ok {
		return errors.New("handoff runtime cannot prove task cancellation quiescence")
	}
	if err := proof.HandoffQuiescent(ctx, runID); err != nil {
		return fmt.Errorf("invocation %s owned-runtime absence: %w", id, err)
	}
	return nil
}

func (d *Driver) cancellationIntent(ctx context.Context, id domain.InvocationID) (intent, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.retryPendingIntentLocked(id); err != nil {
		return intent{}, false, err
	}
	if err := d.retryPendingResultLocked(id); err != nil {
		return intent{}, false, err
	}
	in, err := d.loadIntentAdmission(ctx, id)
	_, live := d.running[id]
	return in, live, err
}

func (d *Driver) commitPreJournalCancellation(
	id domain.InvocationID,
	sess *session,
) error {
	result := exec.StageResult{
		InvocationID: id,
		Status:       exec.StatusCanceled,
	}
	d.mu.Lock()
	committed, err := d.commitPreJournalCancellationLocked(id, result)
	if err != nil {
		pending := result
		sess.pendingResult = &pending
		sess.commitErr = err
		sess.preJournalCancellation = true
		d.running[id] = sess
	}
	d.mu.Unlock()
	if committed {
		d.releaseTerminalHandoff(id)
	}
	return err
}

func (d *Driver) commitPreJournalCancellationLocked(
	id domain.InvocationID,
	result exec.StageResult,
) (bool, error) {
	in, err := d.loadIntentAdmission(context.Background(), id)
	if err != nil {
		return false, err
	}
	if result.Summary == "" {
		result.Summary = d.providerDisplayName(in) + " invocation canceled by daemon request."
	}
	switch in.Phase {
	case phaseCommitted, phaseLost:
		return true, nil
	case phaseExported, phaseImportPending:
		return false, nil
	case phaseRunning:
		started, err := d.handoffStarted(context.Background(), in)
		if err != nil {
			return false, fmt.Errorf("confirm absent handoff journal: %w", err)
		}
		if started {
			return false, nil
		}
	case phaseSeeding:
	}
	if err := d.recordOutcome(context.Background(), in, result); err != nil {
		return false, err
	}
	in.Phase = phaseCommitted
	in.Result = &result
	if err := d.saveIntent(in); err != nil {
		return false, err
	}
	d.reportTerminalSeedCleanup(in)
	return true, nil
}

func (d *Driver) Collect(ctx context.Context, id domain.InvocationID) (exec.StageResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.retryPendingResultLocked(id); err != nil {
		return exec.StageResult{}, fmt.Errorf("invocation %s terminal commit: %w", id, err)
	}
	in, err := d.loadIntent(ctx, id)
	if err != nil {
		return exec.StageResult{}, err
	}
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		d.reportTerminalSeedCleanup(in)
	}
	switch in.Phase {
	case phaseCommitted:
		return *in.Result, nil
	case phaseLost:
		return exec.StageResult{}, fmt.Errorf("invocation %s: %w", id, exec.ErrNoResult)
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		return exec.StageResult{}, fmt.Errorf("invocation %s: %w", id, exec.ErrResultNotReady)
	}
	return exec.StageResult{}, fmt.Errorf("invocation %s: phase %q: %w", id, in.Phase, exec.ErrInvalidStatus)
}
