package ward

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const BackendName = string(domain.BackendFreshVMReadOnlyVolumeHandoff)

const labelKey = "freeside.handoff"

const ownershipLabelKey = "freeside.handoff-owner"

var ErrInvalidHandoffSpec = errors.New("invalid handoff spec")

var (
	runIDPattern             = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	digestPinnedImagePattern = regexp.MustCompile(`^.+@sha256:[0-9a-f]{64}$`)
	commitSHAPattern         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256HexPattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

var requiredObserverTools = []string{
	"sh", "git", "env", "mkdir", "rm", "cat", "head", "find", "xargs", "sort",
	"cmp", "sha256sum", "cut", "readlink", "stat", "ls", "sync", "wc", "tr",
}

func RequiredObserverTools() []string {
	return slices.Clone(requiredObserverTools)
}

func splitImageRef(ref string) (name, digest string, ok bool) {
	name, digest, ok = strings.Cut(ref, "@")
	if !ok {
		return "", "", false
	}
	segStart := strings.LastIndex(name, "/") + 1
	if colon := strings.LastIndex(name[segStart:], ":"); colon >= 0 {
		name = name[:segStart+colon]
	}
	return name, digest, true
}

type CredentialMount struct {
	Volume   string
	Target   string
	Manifest CredentialManifestPolicy
	Writable bool
}

type CredentialManifestPolicy string

const (
	CredentialManifestOpaque     CredentialManifestPolicy = "opaque"
	CredentialManifestSetupToken CredentialManifestPolicy = "setup_token"
)

var AllCredentialManifestPolicies = []CredentialManifestPolicy{
	CredentialManifestOpaque,
	CredentialManifestSetupToken,
}

func (p CredentialManifestPolicy) valid() bool {
	switch p {
	case CredentialManifestOpaque, CredentialManifestSetupToken:
		return true
	default:
		return false
	}
}

type LaunchStatePolicy string

const (
	LaunchStateNone        LaunchStatePolicy = "none"
	LaunchStateClaudeClean LaunchStatePolicy = "claude_clean"
)

var AllLaunchStatePolicies = []LaunchStatePolicy{
	LaunchStateNone,
	LaunchStateClaudeClean,
}

func (p LaunchStatePolicy) valid() bool {
	switch p {
	case LaunchStateNone, LaunchStateClaudeClean:
		return true
	default:
		return false
	}
}

const (
	ClaudeConfigRootTarget       = "/var/lib/freeside/claude-config"
	ClaudeContinuityTarget       = ClaudeConfigRootTarget + "/projects"
	ClaudeSessionScratchTarget   = ClaudeConfigRootTarget + "/session-env"
	claudeConfigRootVolumeTarget = "/claude-config-root"
	stateObserverVolumeTarget    = "/observed-state"
	stateProofPath               = "/state-proof.txt"
)

type AgentSpec struct {
	FailureTranscript  *export.EvidenceSource `json:",omitempty"`
	PromptFile         *PromptFile            `json:",omitempty"`
	Inputs             []InputFile            `json:",omitempty"`
	Image              string
	Command            []string
	Env                []string
	EgressProfile      domain.EgressProfile
	OutcomeMarkerPath  string
	CredentialMounts   []CredentialMount
	LaunchState        LaunchStatePolicy
	VendorInstructions VendorInstructions
	InstructionPolicy  InvocationInstructionPolicy
}

type InvocationBoundary string

const (
	InvocationStartup  InvocationBoundary = "startup"
	InvocationRecovery InvocationBoundary = "recovery"
	InvocationResume   InvocationBoundary = "resume"
)

var AllInvocationBoundaries = []InvocationBoundary{
	InvocationStartup,
	InvocationRecovery,
	InvocationResume,
}

func (b InvocationBoundary) valid() bool {
	switch b {
	case InvocationStartup, InvocationRecovery, InvocationResume:
		return true
	default:
		return false
	}
}

type RepositoryInstructionSource string

const RepositoryInstructionsTrustedBase RepositoryInstructionSource = "trusted_base"

var AllRepositoryInstructionSources = []RepositoryInstructionSource{
	RepositoryInstructionsTrustedBase,
}

func (s RepositoryInstructionSource) valid() bool {
	switch s {
	case RepositoryInstructionsTrustedBase:
		return true
	default:
		return false
	}
}

type InvocationInstructionPolicy struct {
	RepositorySource RepositoryInstructionSource
	Boundaries       []InvocationBoundary
}

func ClaudeInvocationInstructionPolicy() InvocationInstructionPolicy {
	return InvocationInstructionPolicy{
		RepositorySource: RepositoryInstructionsTrustedBase,
		Boundaries:       slices.Clone(AllInvocationBoundaries),
	}
}

func (p InvocationInstructionPolicy) validate() error {
	if !p.RepositorySource.valid() {
		return fmt.Errorf("%w: unsupported repository instruction source %q",
			ErrInvalidHandoffSpec, p.RepositorySource)
	}
	if len(p.Boundaries) != len(AllInvocationBoundaries) {
		return fmt.Errorf("%w: instruction policy must cover every invocation boundary",
			ErrInvalidHandoffSpec)
	}
	seen := make(map[InvocationBoundary]struct{}, len(p.Boundaries))
	for _, boundary := range p.Boundaries {
		if !boundary.valid() {
			return fmt.Errorf("%w: unsupported instruction invocation boundary %q",
				ErrInvalidHandoffSpec, boundary)
		}
		if _, duplicate := seen[boundary]; duplicate {
			return fmt.Errorf("%w: repeated instruction invocation boundary %q",
				ErrInvalidHandoffSpec, boundary)
		}
		seen[boundary] = struct{}{}
	}
	for _, required := range AllInvocationBoundaries {
		if _, ok := seen[required]; !ok {
			return fmt.Errorf("%w: instruction policy omits invocation boundary %q",
				ErrInvalidHandoffSpec, required)
		}
	}
	return nil
}

func (s HandoffSpec) RepositoryInstructionBase(
	boundary InvocationBoundary,
) (domain.BaseRevision, error) {
	if err := s.Agent.InstructionPolicy.validate(); err != nil {
		return domain.BaseRevision{}, err
	}
	if !boundary.valid() {
		return domain.BaseRevision{}, fmt.Errorf(
			"%w: unsupported instruction invocation boundary %q",
			ErrInvalidHandoffSpec, boundary,
		)
	}
	if s.Seed.Mode != SeedBaseCheckout {
		return domain.BaseRevision{}, fmt.Errorf(
			"%w: repository instructions require an exact-base workspace seed",
			ErrInvalidHandoffSpec,
		)
	}
	if err := s.Seed.validate(); err != nil {
		return domain.BaseRevision{}, err
	}
	return s.Seed.Base, nil
}

type VendorInstructions struct {
	Vendor   domain.AgentVendor
	Delivery domain.VendorInstructionDelivery `json:",omitempty"`
	Present  bool
	Digest   domain.Digest
	Body     []byte
}

func VendorInstructionsFromStageInputs(inputs exec.StageInputs) (VendorInstructions, error) {
	materialized, ok := inputs.VendorInstructions()
	if !ok {
		return VendorInstructions{}, fmt.Errorf(
			"%w: stage inputs carry no vendor-instruction snapshot",
			ErrInvalidHandoffSpec,
		)
	}
	out := VendorInstructions{
		Vendor: materialized.Vendor(), Delivery: materialized.Delivery(),
	}
	content, present := materialized.Content()
	if !present {
		return out, nil
	}
	out.Present = true
	out.Digest = content.Digest()
	out.Body = content.Bytes()
	return out, nil
}

func (i VendorInstructions) validate() error {
	if i.Vendor == domain.AgentVendorClaude && i.Delivery == "" {
		i.Delivery = domain.VendorInstructionDeliveryAppendFile
	}
	if err := domain.ValidateVendorInstructionBinding(i.Vendor, i.Delivery); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidHandoffSpec, err)
	}
	switch i.Vendor {
	case domain.AgentVendorClaude:
	case domain.AgentVendorCodex, domain.AgentVendorAntigravity:
	}
	if !i.Present {
		if i.Digest != "" || len(i.Body) != 0 {
			return fmt.Errorf(
				"%w: absent vendor instructions carry content or a digest",
				ErrInvalidHandoffSpec,
			)
		}
		return nil
	}
	if !contentaddr.Valid(string(i.Digest)) {
		return fmt.Errorf("%w: vendor instruction digest %q is not canonical",
			ErrInvalidHandoffSpec, i.Digest)
	}
	if int64(len(i.Body)) > domain.MaxVendorInstructionBytes {
		return fmt.Errorf("%w: vendor instructions are %d bytes, limit %d",
			ErrInvalidHandoffSpec, len(i.Body), domain.MaxVendorInstructionBytes)
	}
	sum := sha256.Sum256(i.Body)
	if got := domain.Digest(contentaddr.Format(sum[:])); got != i.Digest {
		return fmt.Errorf("%w: vendor instruction body hashes to %s, not %s",
			ErrInvalidHandoffSpec, got, i.Digest)
	}
	return nil
}

const (
	claudeInstructionMountTarget       = "/root/.claude"
	instructionVolumeTarget            = "/instructions"
	instructionStageDir                = "/instruction-seed"
	instructionReadyDir                = "/instruction-ready"
	instructionFileName                = "CLAUDE.md"
	instructionProofPath               = "/instruction-proof.txt"
	instructionVolumeSizeMB      int64 = 2
)

func vendorInstructionMountTarget(vendor domain.AgentVendor) string {
	switch vendor {
	case domain.AgentVendorClaude:
		return claudeInstructionMountTarget
	case domain.AgentVendorCodex, domain.AgentVendorAntigravity:
		return ""
	}
	return ""
}

type SeedMode string

const (
	SeedBlank        SeedMode = "blank"
	SeedBaseCheckout SeedMode = "base_checkout"
)

var AllSeedModes = []SeedMode{SeedBlank, SeedBaseCheckout}

func (m SeedMode) valid() bool {
	switch m {
	case SeedBlank, SeedBaseCheckout:
		return true
	default:
		return false
	}
}

type WorkspaceSeed struct {
	Mode      SeedMode
	SourceDir string
	Base      domain.BaseRevision
}

func (s WorkspaceSeed) validate() error {
	if !s.Mode.valid() {
		return fmt.Errorf("%w: Seed.Mode %q is not one of %v", ErrInvalidHandoffSpec, s.Mode, AllSeedModes)
	}
	if s.Mode == SeedBlank {
		if s.SourceDir != "" {
			return fmt.Errorf("%w: Seed.SourceDir is set on a %s seed", ErrInvalidHandoffSpec, SeedBlank)
		}
		if s.Base != (domain.BaseRevision{}) {
			return fmt.Errorf("%w: Seed.Base is set on a %s seed", ErrInvalidHandoffSpec, SeedBlank)
		}
		return nil
	}
	if !cleanAbs(s.SourceDir) {
		return fmt.Errorf("%w: Seed.SourceDir %q is not a clean absolute non-root path", ErrInvalidHandoffSpec, s.SourceDir)
	}
	if !copyPathSafe(s.SourceDir) {
		return fmt.Errorf("%w: Seed.SourceDir %q carries a container-reference delimiter", ErrInvalidHandoffSpec, s.SourceDir)
	}
	if err := s.Base.Validate(); err != nil {
		return fmt.Errorf("%w: Seed.Base: %w", ErrInvalidHandoffSpec, err)
	}
	if !commitSHAPattern.MatchString(s.Base.BaseSHA) {
		return fmt.Errorf("%w: Seed.Base.BaseSHA %q is not a full lowercase commit SHA", ErrInvalidHandoffSpec, s.Base.BaseSHA)
	}
	return nil
}

type AuthStoreLeaseClaim struct {
	AuthIdentityID domain.AuthIdentityID
	Holder         domain.InvocationID
}

const (
	WriterBuildCacheTarget             = "/var/lib/freeside/build-cache"
	writerBuildCacheVolumeSizeMB int64 = 16 * 1024
)

var writerBuildCacheEnv = []string{
	"GOCACHE=" + WriterBuildCacheTarget + "/" + buildcache.GoBuildDir,
	"GOLANGCI_LINT_CACHE=" + WriterBuildCacheTarget + "/" + buildcache.LintDir,
}

type BuildCacheSource interface {
	Unpack(ctx context.Context, dir string) (domain.Digest, error)
}

const (
	WriterAgentUID = "1001"
	WriterAgentGID = "1001"
)

type HandoffSpec struct {
	RunID           string
	WorkspaceSizeMB int64
	Seed            WorkspaceSeed
	Agent           AgentSpec
	AuthStoreLease  *AuthStoreLeaseClaim
	Class           LaunchClass                                         `json:",omitzero"`
	Size            ContainerSize                                       `json:",omitzero"`
	RegistryHosts   []string                                            `json:",omitempty"`
	Stall           func(ctx context.Context, report StallReport) error `json:"-"`
	BuildCache      BuildCacheSource                                    `json:"-"`
}

func (s HandoffSpec) validate() error {
	if s.Agent.PromptFile != nil {
		if s.Agent.LaunchState != LaunchStateClaudeClean {
			return fmt.Errorf("%w: prompt file requires the Claude launch topology", ErrInvalidHandoffSpec)
		}
		if err := s.Agent.PromptFile.Validate(); err != nil {
			return err
		}
	}
	if len(s.Agent.Inputs) > 0 {
		if s.Agent.LaunchState != LaunchStateClaudeClean || s.Agent.PromptFile == nil {
			return fmt.Errorf("%w: input files require the Claude launch topology and a prompt file", ErrInvalidHandoffSpec)
		}
		if err := validateInputFiles(s.Agent.Inputs); err != nil {
			return err
		}
	}
	switch {
	case !runIDPattern.MatchString(s.RunID):
		return fmt.Errorf("%w: RunID %q does not match %s", ErrInvalidHandoffSpec, s.RunID, runIDPattern)
	case s.WorkspaceSizeMB <= 0:
		return fmt.Errorf("%w: WorkspaceSizeMB %d is not positive", ErrInvalidHandoffSpec, s.WorkspaceSizeMB)
	case s.Agent.Image == "":
		return fmt.Errorf("%w: Agent.Image is required", ErrInvalidHandoffSpec)
	case !digestPinnedImagePattern.MatchString(s.Agent.Image):
		return fmt.Errorf("%w: Agent.Image must be digest-pinned", ErrInvalidHandoffSpec)
	case len(s.Agent.Command) == 0:
		return fmt.Errorf("%w: Agent.Command is required", ErrInvalidHandoffSpec)
	case s.Agent.EgressProfile != domain.EgressProviderOnly &&
		s.Agent.EgressProfile != domain.EgressProviderRegistry:
		return fmt.Errorf("%w: Agent.EgressProfile %q is not enforceable by this backend", ErrInvalidHandoffSpec, s.Agent.EgressProfile)
	case s.Agent.EgressProfile == domain.EgressProviderOnly && len(s.RegistryHosts) != 0:
		return fmt.Errorf("%w: RegistryHosts is set under provider_only", ErrInvalidHandoffSpec)
	case s.Class != LaunchWriter && s.Class != LaunchConformance:
		return fmt.Errorf("%w: Class %q is not a handoff launch class", ErrInvalidHandoffSpec, s.Class)
	case s.BuildCache != nil && (s.Class != LaunchWriter || s.Seed.Mode != SeedBaseCheckout):
		return fmt.Errorf("%w: build cache requires a base-seeded writer handoff", ErrInvalidHandoffSpec)
	}
	if err := s.Size.validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidHandoffSpec, err)
	}
	if s.Agent.EgressProfile == domain.EgressProviderRegistry {
		if _, err := domain.NewRegistrySet(s.RegistryHosts); err != nil {
			return fmt.Errorf("%w: RegistryHosts under provider_registry: %w", ErrInvalidHandoffSpec, err)
		}
	}
	if s.Agent.OutcomeMarkerPath != "" {
		if !strings.HasPrefix(s.Agent.OutcomeMarkerPath, "/") {
			return fmt.Errorf("%w: Agent.OutcomeMarkerPath must be absolute", ErrInvalidHandoffSpec)
		}
		occurrences := 0
		for _, arg := range s.Agent.Command {
			occurrences += strings.Count(arg, WriterNoncePlaceholder)
		}
		if occurrences != 1 {
			return fmt.Errorf("%w: marker-bearing Agent.Command must carry WriterNoncePlaceholder exactly once, got %d",
				ErrInvalidHandoffSpec, occurrences)
		}
	}
	if source := s.Agent.FailureTranscript; source != nil {
		if s.Agent.OutcomeMarkerPath == "" || source.Validate() != nil ||
			source.Label != "agent-transcript" || source.MediaType != "application/jsonl" ||
			source.HeadBinding != export.EvidenceHeadIndependent ||
			source.SensitivityClass != export.EvidenceSensitivitySensitive ||
			path.Dir(source.Path) != export.EvidenceWorkspaceDir {
			return fmt.Errorf("%w: invalid failure transcript binding", ErrInvalidHandoffSpec)
		}
	}
	if err := s.Agent.VendorInstructions.validate(); err != nil {
		return err
	}
	if vendor := s.Agent.VendorInstructions.Vendor; vendor == domain.AgentVendorCodex ||
		vendor == domain.AgentVendorAntigravity {
		return fmt.Errorf(
			"%w: %s review invocations use the read-only review topology, not the writable handoff path",
			ErrInvalidHandoffSpec, vendor,
		)
	}
	if err := s.Agent.InstructionPolicy.validate(); err != nil {
		return err
	}
	if !s.Agent.LaunchState.valid() {
		return fmt.Errorf("%w: unsupported launch-state policy %q",
			ErrInvalidHandoffSpec, s.Agent.LaunchState)
	}
	if s.Agent.LaunchState == LaunchStateClaudeClean &&
		s.Seed.Mode != SeedBaseCheckout {
		return fmt.Errorf(
			"%w: clean Claude launch state requires an exact-base workspace seed",
			ErrInvalidHandoffSpec,
		)
	}
	writable := 0
	for _, cm := range s.Agent.CredentialMounts {
		if !cm.Manifest.valid() {
			return fmt.Errorf("%w: unsupported credential manifest policy %q",
				ErrInvalidHandoffSpec, cm.Manifest)
		}
		if cm.Writable {
			writable++
			if cm.Manifest == CredentialManifestSetupToken {
				return fmt.Errorf("%w: setup-token credential mount must be read-only",
					ErrInvalidHandoffSpec)
			}
		}
	}
	if s.AuthStoreLease == nil {
		if writable != 0 {
			return fmt.Errorf("%w: a writable credential mount requires AuthStoreLease", ErrInvalidHandoffSpec)
		}
		return s.Seed.validate()
	}
	if s.AuthStoreLease.AuthIdentityID == "" {
		return fmt.Errorf("%w: AuthStoreLease.AuthIdentityID is required", ErrInvalidHandoffSpec)
	}
	if s.AuthStoreLease.Holder == "" {
		return fmt.Errorf("%w: AuthStoreLease.Holder is required", ErrInvalidHandoffSpec)
	}
	if len(s.Agent.CredentialMounts) == 0 || writable > 1 {
		return fmt.Errorf("%w: AuthStoreLease requires a single identity-bound credential mount",
			ErrInvalidHandoffSpec)
	}
	return s.Seed.validate()
}

func (s HandoffSpec) registrySetDigest() (domain.Digest, error) {
	if s.Agent.EgressProfile != domain.EgressProviderRegistry {
		return "", nil
	}
	set, err := domain.NewRegistrySet(s.RegistryHosts)
	if err != nil {
		return "", err
	}
	return set.Digest()
}

func (s HandoffSpec) writableCredentialTarget() string {
	if s.AuthStoreLease == nil {
		return ""
	}
	for _, cm := range s.Agent.CredentialMounts {
		if cm.Writable {
			return cm.Target
		}
	}
	return ""
}

func (s HandoffSpec) leasedCredentialTarget() string {
	if s.AuthStoreLease == nil {
		return ""
	}
	for _, cm := range s.Agent.CredentialMounts {
		if cm.Writable {
			return cm.Target
		}
	}
	return s.Agent.CredentialMounts[0].Target
}

func (s HandoffSpec) leasedCredentialWritable() bool {
	if s.AuthStoreLease == nil {
		return false
	}
	target := s.leasedCredentialTarget()
	for _, cm := range s.Agent.CredentialMounts {
		if cm.Target == target {
			return cm.Writable
		}
	}
	return false
}

func (s HandoffSpec) leasedCredentialVolume() string {
	if s.AuthStoreLease == nil {
		return ""
	}
	for _, cm := range s.Agent.CredentialMounts {
		if cm.Writable {
			return cm.Volume
		}
	}
	return s.Agent.CredentialMounts[0].Volume
}

func (s HandoffSpec) leasedCredentialManifest() CredentialManifestPolicy {
	if s.AuthStoreLease == nil {
		return ""
	}
	for _, cm := range s.Agent.CredentialMounts {
		if cm.Writable {
			return cm.Manifest
		}
	}
	return s.Agent.CredentialMounts[0].Manifest
}

const WriterNoncePlaceholder = "{{FREESIDE_WRITER_NONCE}}"

type handoffNames struct {
	Prompt              string
	PromptSeeder        string
	PromptObserver      string
	Inputs              string
	InputsSeeder        string
	InputsObserver      string
	Workspace           string
	BuildCache          string
	BuildCacheSeeder    string
	LiveRead            string
	LiveReadSeeder      string
	Instructions        string
	ConfigRoot          string
	Continuity          string
	SessionScratch      string
	Seeder              string
	Observer            string
	InstructionSeeder   string
	InstructionObserver string
	ConfigRootSeeder    string
	ConfigRootObserver  string
	ContinuityObserver  string
	ScratchObserver     string
	WriterObserver      string
	CredObsPre          string
	CredObsPost         string
	Agent               string
	Exporter            string
	Network             string
}

func namesFor(runID string) handoffNames {
	var names handoffNames
	for _, r := range handoffRoles {
		*r.name(&names) = wardname.Name(wardname.HandoffPrefix, runID, r.role)
	}
	return names
}

type RuntimeResourceNames struct {
	Containers []string
	Volumes    []string
	Networks   []string
}

type RuntimeResourceAuthorizer func(context.Context, RuntimeResourceNames) error

type RuntimeResourceReleaser func(context.Context, RuntimeResourceNames) error

func RuntimeResourceNamesFor(runID string) RuntimeResourceNames {
	return appendRuntimeNames(RuntimeResourceNames{}, namesFor(runID), handoffRoles)
}

func PreJobRunIDForInvocation(invocationID domain.InvocationID) string {
	digest := sha256.Sum256([]byte(invocationID))
	return hex.EncodeToString(digest[:8])
}

func PreJobContainerNameForInvocation(invocationID domain.InvocationID) string {
	return conformanceObjectName(PreJobRunIDForInvocation(invocationID), wardname.PreJob)
}

func WorkspaceRef(runID string) string { return namesFor(runID).Workspace }

func runLabels(runID string) []Label {
	return []Label{{Key: labelKey, Value: runID}}
}

func buildAgentSpec(
	cfg Config,
	hs HandoffSpec,
	names handoffNames,
	ownershipLabel Label,
	proxyURL string,
	buildCacheSeeded bool,
	writerNonces ...string,
) ContainerSpec {
	writerNonce := ""
	if len(writerNonces) == 1 {
		writerNonce = writerNonces[0]
	}
	mounts := []Mount{{
		Type:   MountVolume,
		Source: names.Workspace,
		Target: cfg.WorkspaceTarget,
	}}
	mounts = append(mounts, promptMounts(names, hs.Agent.PromptFile != nil)...)
	mounts = append(mounts, inputMounts(names, len(hs.Agent.Inputs) > 0)...)
	for _, cm := range hs.Agent.CredentialMounts {
		mounts = append(mounts, Mount{
			Type:     MountVolume,
			Source:   cm.Volume,
			Target:   cm.Target,
			ReadOnly: !cm.Writable,
		})
	}
	mounts = append(mounts, Mount{
		Type:     MountVolume,
		Source:   names.Instructions,
		Target:   vendorInstructionMountTarget(hs.Agent.VendorInstructions.Vendor),
		ReadOnly: true,
	})
	mounts = append(mounts, Mount{
		Type:     MountVolume,
		Source:   names.LiveRead,
		Target:   LiveReadMountTarget,
		ReadOnly: true,
	})
	if hs.Agent.LaunchState == LaunchStateClaudeClean {
		mounts = append(mounts,
			Mount{
				Type: MountVolume, Source: names.ConfigRoot,
				Target: ClaudeConfigRootTarget, ReadOnly: true,
			},
			Mount{
				Type: MountVolume, Source: names.Continuity,
				Target: ClaudeContinuityTarget,
			},
			Mount{
				Type: MountVolume, Source: names.SessionScratch,
				Target: ClaudeSessionScratchTarget,
			},
		)
	}
	env := append(slices.Clone(hs.Agent.Env), proxyEnvironment(proxyURL)...)
	if buildCacheSeeded {
		mounts = append(mounts, Mount{
			Type:   MountVolume,
			Source: names.BuildCache,
			Target: WriterBuildCacheTarget,
		})
		env = append(env, writerBuildCacheEnv...)
	}
	return ContainerSpec{
		Size:    hs.Size,
		Name:    names.Agent,
		Image:   hs.Agent.Image,
		Command: replaceWriterNonce(hs.Agent.Command, writerNonce),
		Env:     env,
		Mounts:  mounts,
		Labels:  append(runLabels(hs.RunID), ownershipLabel),
		Network: names.Network,
	}
}

func replaceWriterNonce(command []string, nonce string) []string {
	replaced := slices.Clone(command)
	if nonce == "" {
		return replaced
	}
	for i := range replaced {
		replaced[i] = strings.ReplaceAll(replaced[i], WriterNoncePlaceholder, nonce)
	}
	return replaced
}

const writerOutcomeProofPath = "/freeside-writer-outcome.txt"

func buildWriterOutcomeObserverSpec(
	cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label,
) ContainerSpec {
	return ContainerSpec{
		Size:  hs.Size,
		Name:  names.WriterObserver,
		Image: cfg.ExporterImage,
		Command: []string{
			"sh", "-c",
			writerOutcomeObserverCommand(cfg.WorkspaceTarget, hs),
		},
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   names.Workspace,
			Target:   cfg.WorkspaceTarget,
			ReadOnly: true,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func buildInstructionSeederSpec(
	cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label,
) ContainerSpec {
	return ContainerSpec{
		Size:            hs.Size,
		Name:            names.InstructionSeeder,
		Image:           cfg.ExporterImage,
		Command:         instructionSeederCommand(cfg),
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:   MountVolume,
			Source: names.Instructions,
			Target: instructionVolumeTarget,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func instructionSeederCommand(cfg Config) []string {
	ticks := seederScriptTicks(cfg)
	instructionFile := instructionVolumeTarget + "/" + instructionFileName
	script := "set -eu; n=0; while [ ! -f " + shellQuote(
		instructionReadyDir+"/"+seedReadyFile,
	) + " ]; do n=$((n+1)); [ \"$n\" -le " + strconv.Itoa(ticks) +
		" ] || exit 1; sleep 1; done; " +
		"find " + shellQuote(instructionVolumeTarget) +
		" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +; " +
		"cp -a " + shellQuote(instructionStageDir) + "/. " +
		shellQuote(instructionVolumeTarget) + "/; " +
		"chown 0:0 " + shellQuote(instructionVolumeTarget) + "; " +
		"chmod 0755 " + shellQuote(instructionVolumeTarget) + "; " +
		"if [ -f " + shellQuote(instructionFile) + " ]; then " +
		"chmod 0644 " + shellQuote(instructionFile) + "; fi; sync"
	return []string{"sh", "-c", script}
}

func buildInstructionObserverSpec(
	cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label,
) ContainerSpec {
	return ContainerSpec{
		Size:  hs.Size,
		Name:  names.InstructionObserver,
		Image: cfg.ExporterImage,
		Command: []string{"sh", "-c", instructionObserverScript(
			ownershipLabel.Value,
		)},
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   names.Instructions,
			Target:   instructionVolumeTarget,
			ReadOnly: true,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func instructionObserverScript(nonce string) string {
	root := shellQuote(instructionVolumeTarget)
	file := shellQuote(instructionVolumeTarget + "/" + instructionFileName)
	proof := shellQuote(instructionProofPath)
	return "LC_ALL=C; export LC_ALL; p=no; d=none; c=dirty; " +
		"if [ -f " + file + " ] && [ ! -L " + file + " ]; then " +
		"p=yes; d=\"$(sha256sum " + file + " | cut -d' ' -f1)\"; fi; " +
		"n=\"$(find " + root + " -mindepth 1 -maxdepth 1 -print 2>/dev/null | wc -l | tr -d ' ')\"; " +
		"r=\"$(stat -c '%a:%u:%g' " + root + " 2>/dev/null || true)\"; " +
		"if [ \"$r\" = '755:0:0' ] && " +
		"{ { [ \"$p\" = yes ] && [ \"$n\" = 1 ]; } || { [ \"$p\" = no ] && [ \"$n\" = 0 ]; }; }; " +
		"then c=clean; fi; " +
		"printf 'nonce=%s\\npresent=%s\\ndigest=%s\\ncontents=%s\\n' " +
		shellQuote(nonce) + " \"$p\" \"$d\" \"$c\" > " + proof + "; sync"
}

func buildExporterSpec(cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label) ContainerSpec {
	return ContainerSpec{
		Size:            hs.Size,
		Name:            names.Exporter,
		Image:           cfg.ExporterImage,
		Command:         cfg.ExporterCommand,
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   names.Workspace,
			Target:   cfg.WorkspaceTarget,
			ReadOnly: true,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

const seedReadyFile = "ready"

func buildSeederSpec(cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label) ContainerSpec {
	return ContainerSpec{
		Size:            hs.Size,
		Name:            names.Seeder,
		Image:           cfg.ExporterImage,
		Command:         seederCommand(cfg),
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:   MountVolume,
			Source: names.Workspace,
			Target: cfg.WorkspaceTarget,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func seederCommand(cfg Config) []string {
	return []string{"sh", "-c", seederScript(cfg)}
}

func seederGuestBudget(seedTimeout time.Duration) time.Duration {
	return 3 * seedTimeout
}

func seederScriptTicks(cfg Config) int {
	ticks := int((seederGuestBudget(cfg.SeedTimeout) + time.Second - 1) / time.Second)
	if ticks < 1 {
		ticks = 1
	}
	return ticks
}

func seederScript(cfg Config) string {
	ready := shellQuote(path.Join(cfg.SeedReadyDir, seedReadyFile))
	stage := shellQuote(cfg.SeedStageDir)
	ws := shellQuote(cfg.WorkspaceTarget)
	ticks := seederScriptTicks(cfg)
	return "set -eu; i=0; " +
		"while [ ! -f " + ready + " ]; do " +
		"i=$((i+1)); if [ \"$i\" -gt " + strconv.Itoa(ticks) + " ]; then exit 91; fi; " +
		"sleep 1; done; " +
		"if [ ! -d " + stage + "/.git ]; then exit 92; fi; " +
		"rm -rf " + ws + "/" + lostFoundDir + "; " +
		"cp -a " + stage + "/. " + ws + "/; sync"
}

func buildBuildCacheSeederSpec(cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label) ContainerSpec {
	return ContainerSpec{
		Size:            hs.Size,
		Name:            names.BuildCacheSeeder,
		Image:           cfg.ExporterImage,
		Command:         buildCacheSeederCommand(cfg),
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:   MountVolume,
			Source: names.BuildCache,
			Target: WriterBuildCacheTarget,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func buildCacheSeederCommand(cfg Config) []string {
	return []string{"sh", "-c", buildCacheSeederScript(cfg)}
}

func buildCacheSeederScript(cfg Config) string {
	ready := shellQuote(path.Join(cfg.SeedReadyDir, seedReadyFile))
	stage := shellQuote(cfg.SeedStageDir)
	target := shellQuote(WriterBuildCacheTarget)
	ticks := seederScriptTicks(cfg)
	return "set -eu; i=0; " +
		"while [ ! -f " + ready + " ]; do " +
		"i=$((i+1)); if [ \"$i\" -gt " + strconv.Itoa(ticks) + " ]; then exit 91; fi; " +
		"sleep 1; done; " +
		"rm -rf " + target + "/" + lostFoundDir + "; " +
		"cp -a " + stage + "/. " + target + "/; " +
		"find " + target + " -type d -exec chmod 0777 {} +; " +
		"find " + target + " -type f -exec chmod a+rw {} +; sync"
}

func buildObserverSpec(cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label) ContainerSpec {
	return ContainerSpec{
		Size:            hs.Size,
		Name:            names.Observer,
		Image:           cfg.ExporterImage,
		Command:         observerCommand(cfg, ownershipLabel.Value),
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   names.Workspace,
			Target:   cfg.WorkspaceTarget,
			ReadOnly: true,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func observerCommand(cfg Config, nonce string) []string {
	return []string{"sh", "-c", observerScript(cfg, nonce)}
}

const (
	baseProofNonceKey        = "nonce"
	baseProofGitDirKey       = "git_dir"
	baseProofDetachedKey     = "head_detached"
	baseProofSHAKey          = "base_sha"
	baseProofTreeKey         = "tree_sha256"
	baseProofWorktreeKey     = "worktree"
	baseProofReplacementsKey = "git_replacements"
	baseProofIrregularKey    = "irregular"
)

const lostFoundDir = "lost+found"

func observerScript(cfg Config, nonce string) string {
	return observerScriptWith(cfg, nonce, false)
}

func observerScriptWith(cfg Config, nonce string, removalArgs bool) string {
	ws := shellQuote(cfg.WorkspaceTarget)
	proof := shellQuote(cfg.BaseProofPath)
	mkProofDir := ""
	if parent := path.Dir(cfg.BaseProofPath); parent != "/" && parent != "." {
		mkProofDir = "mkdir -p " + shellQuote(parent) + "; "
	}
	return "LC_ALL=C; export LC_ALL; " + mkProofDir +
		"g=absent; if [ -d " + ws + "/.git ]; then g=present; fi; " +
		"d=no; s=none; w=error; r=error; " +
		"if [ -f " + ws + "/.git/HEAD ]; then " +
		"h=\"$(cat " + ws + "/.git/HEAD 2>/dev/null || true)\"; " +
		"case \"$h\" in " +
		"*[!0-9a-f]*) ;; " +
		"????????????????????????????????????????) d=yes;; " +
		"esac; fi; " +
		observerGitScript(cfg.WorkspaceTarget, cfg.BaseProofPath+".git", removalArgs) +
		"n=present; if [ -z \"$(cd " + ws + " 2>/dev/null && " +
		"find . ! -type f ! -type d -print 2>/dev/null | head -n 1)\" ]; then n=absent; fi; " +
		"t=none; if [ \"$g\" = present ]; then " +
		"tc=\"$(cd " + ws + " && find . -type f -exec sha256sum {} + 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"tx=\"$(cd " + ws + " && find . -type f -perm -u+x -print 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"td=\"$(cd " + ws + " && find . -type d -print 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"t=\"$(printf '%s\\n%s\\n%s\\n' \"$tc\" \"$tx\" \"$td\" | sha256sum | cut -d' ' -f1)\"; fi; " +
		"printf '" + baseProofNonceKey + "=%s\\n" +
		baseProofGitDirKey + "=%s\\n" +
		baseProofDetachedKey + "=%s\\n" +
		baseProofSHAKey + "=%s\\n" +
		baseProofWorktreeKey + "=%s\\n" +
		baseProofReplacementsKey + "=%s\\n" +
		baseProofIrregularKey + "=%s\\n" +
		baseProofTreeKey + "=%s\\n' " +
		shellQuote(nonce) + " \"$g\" \"$d\" \"$s\" \"$w\" \"$r\" \"$n\" \"$t\" > " + proof + "; sync"
}

func observerGitScript(workspace, scratchPrefix string, removalArgs bool) string {
	ws := shellQuote(workspace)
	commitFile := shellQuote(scratchPrefix + ".commit")
	treeFile := shellQuote(scratchPrefix + ".tree")
	expectedFile := shellQuote(scratchPrefix + ".expected")
	actualFile := shellQuote(scratchPrefix + ".actual")
	pathFile := shellQuote(scratchPrefix + ".paths")
	expectedHashFile := shellQuote(scratchPrefix + ".expected-hashes")
	actualHashFile := shellQuote(scratchPrefix + ".actual-hashes")
	expectedExecFile := shellQuote(scratchPrefix + ".expected-exec")
	actualExecFile := shellQuote(scratchPrefix + ".actual-exec")
	replacementsFile := shellQuote(scratchPrefix + ".replacements")
	dirtyFile := shellQuote(scratchPrefix + ".dirty")
	gitEnv := "GIT_CONFIG_NOSYSTEM=1 HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent "
	git := gitEnv + "git -c safe.directory=" + ws + " -C " + ws + " "
	rawGit := "GIT_NO_REPLACE_OBJECTS=1 " + git
	batchHash := "env GIT_NO_REPLACE_OBJECTS=1 GIT_CONFIG_NOSYSTEM=1 HOME=/nonexistent " +
		"XDG_CONFIG_HOME=/nonexistent git -c safe.directory=" + ws + " -C " + ws +
		" hash-object --no-filters -- "
	cleanup := "rm -f " + commitFile + " " + treeFile + " " + expectedFile + " " +
		actualFile + " " + pathFile + " " + expectedHashFile + " " + actualHashFile + " " +
		expectedExecFile + " " + actualExecFile + " " + replacementsFile + " " + dirtyFile + "; "
	processEntries := "tab=\"$(printf '\\t')\"; for entry do " +
		"meta=\"${entry%%\"$tab\"*}\"; p=\"${entry#*\"$tab\"}\"; " +
		"mode=\"${meta%% *}\"; rest=\"${meta#* }\"; type=\"${rest%% *}\"; oid=\"${rest#* }\"; " +
		"case \"$mode $type\" in '100644 blob'|'100755 blob') ;; " +
		"*) : > " + dirtyFile + "; continue;; esac; " +
		"file=" + ws + "/\"$p\"; if [ ! -f \"$file\" ] || [ -L \"$file\" ]; " +
		"then : > " + dirtyFile + "; continue; fi; " +
		"printf '%s\\000' \"$p\" >> " + pathFile + "; printf '%s\\n' \"$oid\" >> " + expectedHashFile + "; " +
		"printf './%s\\n' \"$p\" >> " + expectedFile + "; " +
		"if [ \"$mode\" = 100755 ]; then printf './%s\\n' \"$p\" >> " + expectedExecFile + "; fi; done"
	listTree := rawGit + "ls-tree -rz --full-tree HEAD > " + treeFile + " 2>/dev/null"
	removalCheck, removalMark := "", ""
	if removalArgs {
		indexFile := shellQuote(scratchPrefix + ".index")
		cleanup += "rm -f " + indexFile + " " + shellQuote(scratchPrefix+".index.lock") + "; "
		listTree = "GIT_INDEX_FILE=" + indexFile + " " + rawGit + "read-tree HEAD 2>/dev/null && " +
			"GIT_INDEX_FILE=" + indexFile + " " + rawGit + "ls-files -z " +
			"--format='%(objectmode) %(objecttype) %(objectname)%x09%(path)' -- \"$@\" > " +
			treeFile + " 2>/dev/null"
		removalCheck = "a=absent; for x do if [ -e " + ws + "/\"$x\" ] || [ -L " + ws + "/\"$x\" ]; " +
			"then a=present; fi; done; " +
			"x=$#; while [ \"$x\" -gt 0 ]; do set -- \"$@\" \":(top,literal,exclude)$1\"; shift; x=$((x-1)); done; "
		removalMark = "if [ \"$a\" != absent ]; then : > " + dirtyFile + "; fi; "
	}
	return cleanup + removalCheck +
		"if [ \"$d\" = yes ] && " +
		rawGit + "rev-parse --verify 'HEAD^{commit}' > " + commitFile + " 2>/dev/null; then " +
		"s=\"$(cat " + commitFile + " 2>/dev/null || true)\"; " +
		"if [ \"$s\" = \"$h\" ] && " + git + "replace -l > " + replacementsFile + " 2>/dev/null; then " +
		"if [ -s " + replacementsFile + " ] || [ -e " + ws + "/.git/info/grafts ]; " +
		"then r=present; else r=absent; fi; fi; " +
		"if [ \"$r\" = absent ] && " + listTree + "; then " +
		"w=clean; : > " + expectedFile + "; : > " + pathFile + "; : > " + expectedHashFile +
		"; : > " + expectedExecFile + "; " + removalMark +
		"if ! xargs -0 -n 100 sh -c " + shellQuote(processEntries) + " sh < " + treeFile +
		"; then w=error; elif [ -e " + dirtyFile + " ]; then w=dirty; fi; " +
		"if [ \"$w\" = clean ]; then " +
		"if [ -s " + pathFile + " ]; then xargs -0 -n 100 " + batchHash + "< " + pathFile +
		" > " + actualHashFile + " 2>/dev/null || w=dirty; else : > " + actualHashFile + "; fi; " +
		"fi; if [ \"$w\" = clean ]; then " +
		"(cd " + ws + " && find . -path ./.git -prune -o -type f -print | LC_ALL=C sort) > " +
		actualFile + " 2>/dev/null || w=error; " +
		"(cd " + ws + " && find . -path ./.git -prune -o -type f -perm -u+x -print | LC_ALL=C sort) > " +
		actualExecFile + " 2>/dev/null || w=error; " +
		"fi; if [ \"$w\" = clean ]; then " +
		"LC_ALL=C sort -o " + expectedFile + " " + expectedFile + " 2>/dev/null && " +
		"LC_ALL=C sort -o " + expectedExecFile + " " + expectedExecFile + " 2>/dev/null || w=error; fi; " +
		"if [ \"$w\" = clean ] && { ! cmp -s " + expectedFile + " " + actualFile +
		" || ! cmp -s " + expectedHashFile + " " + actualHashFile +
		" || ! cmp -s " + expectedExecFile + " " + actualExecFile + "; }; then w=dirty; fi; " +
		"fi; fi; " + cleanup
}

const (
	credProofNonceKey       = "nonce"
	credProofTreeKey        = "cred_tree"
	credProofManifestKey    = "cred_manifest"
	credProofTokenDigestKey = "cred_token_sha256" //nolint:gosec // G101: a proof key name, not a credential
	credProofTokenLengthKey = "cred_token_length" //nolint:gosec // G101: a proof key name, not a credential
)

const (
	credProofTokenAbsent      = "absent"
	credProofTokenLengthOK    = "ok"
	credProofTokenLengthShort = "short"
)

func buildCredentialObserverSpec(cfg Config, hs HandoffSpec, name string, ownershipLabel Label) ContainerSpec {
	volume := hs.leasedCredentialVolume()
	target := hs.leasedCredentialTarget()
	return ContainerSpec{
		Size:  hs.Size,
		Name:  name,
		Image: cfg.ExporterImage,
		Command: credObserverCommand(
			cfg, ownershipLabel.Value, target, hs.leasedCredentialManifest(),
		),
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   volume,
			Target:   target,
			ReadOnly: true,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func credObserverCommand(
	cfg Config,
	nonce, target string,
	manifest CredentialManifestPolicy,
) []string {
	return []string{"sh", "-c", credObserverScript(cfg, nonce, target, manifest)}
}

func credObserverScript(
	cfg Config,
	nonce, target string,
	manifest CredentialManifestPolicy,
) string {
	tgt := shellQuote(target)
	proof := shellQuote(cfg.CredProofPath)
	mkProofDir := ""
	if parent := path.Dir(cfg.CredProofPath); parent != "/" && parent != "." {
		mkProofDir = "mkdir -p " + shellQuote(parent) + "; "
	}
	manifestCheck := ""
	manifestFormat := ""
	manifestArgument := ""
	if manifest == CredentialManifestSetupToken {
		manifestCheck = "m=invalid; if entries=\"$(cd " + tgt +
			" 2>/dev/null && find . ! -name . -print 2>/dev/null | sort)\" && " +
			"[ \"$entries\" = './token' ] && [ -f " + tgt +
			"/token ] && [ ! -L " + tgt + "/token ] && [ -s " + tgt +
			"/token ] && [ \"$(stat -c '%a:%u:%g' " + tgt +
			"/token 2>/dev/null)\" = '400:0:0' ]; then m=setup_token; fi; "
		manifestFormat = credProofManifestKey + "=%s\\n"
		manifestArgument = " \"$m\""
	}
	return "LC_ALL=C; export LC_ALL; " + mkProofDir +
		manifestCheck +
		"tc=\"$(cd " + tgt + " 2>/dev/null && find . -type f -exec sha256sum {} + 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"tx=\"$(cd " + tgt + " 2>/dev/null && find . -type f -perm -u+x -print 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"td=\"$(cd " + tgt + " 2>/dev/null && find . -type d -print 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"tl=\"$(cd " + tgt + " 2>/dev/null && find . -type l -exec sh -c " +
		"'for p; do printf \"%s %s\\n\" \"$(printf \"%s\" \"$p\" | sha256sum | cut -d\" \" -f1)\" " +
		"\"$(readlink \"$p\" | sha256sum | cut -d\" \" -f1)\"; done' sh {} + 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"tn=\"$(cd " + tgt + " 2>/dev/null && find . ! -type f ! -type d ! -type l -exec sh -c " +
		"'for p; do k=other; [ -p \"$p\" ] && k=fifo; [ -S \"$p\" ] && k=socket; [ -b \"$p\" ] && k=block; [ -c \"$p\" ] && k=char; " +
		"printf \"%s %s\\n\" \"$k\" \"$(printf \"%s\" \"$p\" | sha256sum | cut -d\" \" -f1)\"; done' sh {} + 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"tm=\"$(cd " + tgt + " 2>/dev/null && find . -exec sh -c " +
		"'for p; do set -- $(ls -ldi \"$p\" 2>/dev/null) _ _ _ _ _; " +
		"printf \"%s:%s:%s:%s:%s %s\\n\" \"$1\" \"$2\" \"$3\" \"$4\" \"$5\" \"$(printf \"%s\" \"$p\" | sha256sum | cut -d\" \" -f1)\"; done' sh {} + 2>/dev/null " +
		"| sort | sha256sum | cut -d' ' -f1)\"; " +
		"t=\"$(printf '%s\\n%s\\n%s\\n%s\\n%s\\n%s\\n' \"$tc\" \"$tx\" \"$td\" \"$tl\" \"$tn\" \"$tm\" | sha256sum | cut -d' ' -f1)\"; " +
		"printf '" + credProofNonceKey + "=%s\\n" + credProofTreeKey + "=%s\\n" +
		manifestFormat + "' " + shellQuote(nonce) + " \"$t\"" + manifestArgument +
		" > " + proof + "; sync"
}

func credIntegrityObserverCommand(cfg Config, nonce, target string) []string {
	return []string{"sh", "-c", credIntegrityObserverScript(cfg, nonce, target)}
}

func credIntegrityObserverScript(cfg Config, nonce, target string) string {
	token := shellQuote(target + "/token")
	proof := shellQuote(cfg.CredProofPath)
	return credObserverScript(cfg, nonce, target, CredentialManifestOpaque) + "; " +
		"ts=" + credProofTokenAbsent + "; tb=" + credProofTokenAbsent + "; " +
		"if [ -f " + token + " ] && [ ! -L " + token + " ]; then " +
		"ts=\"$(sha256sum < " + token + " 2>/dev/null | cut -d' ' -f1)\"; " +
		"tb=unknown; n=\"$(wc -c < " + token + " 2>/dev/null | tr -d ' ')\"; " +
		"case \"$n\" in ''|*[!0-9]*) ;; *) " +
		"if [ \"$n\" -ge " + strconv.Itoa(MinSetupTokenBytes) + " ]; then tb=" + credProofTokenLengthOK +
		"; else tb=" + credProofTokenLengthShort + "; fi ;; esac; fi; " +
		"printf '" + credProofTokenDigestKey + "=%s\\n" + credProofTokenLengthKey + "=%s\\n' " +
		"\"$ts\" \"$tb\" >> " + proof + "; sync"
}

type credObserver string

const (
	credObserverGate      credObserver = "gate"
	credObserverIntegrity credObserver = "integrity"
	credObserverTokenRead credObserver = "token_read"
)

var allCredObservers = []credObserver{credObserverGate, credObserverIntegrity, credObserverTokenRead}

func (o credObserver) valid() bool {
	switch o {
	case credObserverGate, credObserverIntegrity, credObserverTokenRead:
		return true
	default:
		return false
	}
}

const credTokenExportTimeout = time.Minute

func credTokenCopyPath(cfg Config) string { return cfg.CredProofPath + ".token" }

const maxStoredSetupTokenBytes = MaxSetupTokenBytes + 1

func credTokenReadObserverCommand(cfg Config, nonce, target string) []string {
	return []string{"sh", "-c", credTokenReadObserverScript(cfg, nonce, target)}
}

func credTokenReadObserverScript(cfg Config, nonce, target string) string {
	token := shellQuote(target + "/token")
	return credIntegrityObserverScript(cfg, nonce, target) + "; " +
		"if [ -f " + token + " ] && [ ! -L " + token + " ]; then " +
		"(umask 077; head -c " + strconv.Itoa(maxStoredSetupTokenBytes+1) + " " + token +
		" > " + shellQuote(credTokenCopyPath(cfg)) + "); fi; sync"
}

func cloneContainerSpec(spec ContainerSpec) ContainerSpec {
	spec.Command = slices.Clone(spec.Command)
	spec.Env = slices.Clone(spec.Env)
	spec.Mounts = slices.Clone(spec.Mounts)
	spec.Labels = slices.Clone(spec.Labels)
	return spec
}

func cleanAbs(p string) bool {
	return strings.HasPrefix(p, "/") && p != "/" && path.Clean(p) == p
}

func cliSafe(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r == ',' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func copyPathSafe(p string) bool {
	if p == "" {
		return false
	}
	for _, r := range p {
		if r == ':' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func envInherits(entry string) bool {
	k, _, ok := strings.Cut(entry, "=")
	return !ok || k == ""
}
