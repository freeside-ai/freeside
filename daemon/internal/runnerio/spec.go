package runnerio

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const BackendName = string(domain.BackendFreshVMReadOnlyVolumeHandoff)

var ErrInvalidHandoffSpec = errors.New("invalid handoff spec")

var (
	RunIDPattern             = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	DigestPinnedImagePattern = regexp.MustCompile(`^.+@sha256:[0-9a-f]{64}$`)
	CommitSHAPattern         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	SHA256HexPattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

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

func (p CredentialManifestPolicy) Valid() bool {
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
	ClaudeConfigRootTarget     = "/var/lib/freeside/claude-config"
	ClaudeContinuityTarget     = ClaudeConfigRootTarget + "/projects"
	ClaudeSessionScratchTarget = ClaudeConfigRootTarget + "/session-env"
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
	if err := s.Seed.Validate(); err != nil {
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

func (i VendorInstructions) Validate() error {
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

func (s WorkspaceSeed) Validate() error {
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
	if !CleanAbs(s.SourceDir) {
		return fmt.Errorf("%w: Seed.SourceDir %q is not a clean absolute non-root path", ErrInvalidHandoffSpec, s.SourceDir)
	}
	if !CopyPathSafe(s.SourceDir) {
		return fmt.Errorf("%w: Seed.SourceDir %q carries a container-reference delimiter", ErrInvalidHandoffSpec, s.SourceDir)
	}
	if err := s.Base.Validate(); err != nil {
		return fmt.Errorf("%w: Seed.Base: %w", ErrInvalidHandoffSpec, err)
	}
	if !CommitSHAPattern.MatchString(s.Base.BaseSHA) {
		return fmt.Errorf("%w: Seed.Base.BaseSHA %q is not a full lowercase commit SHA", ErrInvalidHandoffSpec, s.Base.BaseSHA)
	}
	return nil
}

type AuthStoreLeaseClaim struct {
	AuthIdentityID domain.AuthIdentityID
	Holder         domain.InvocationID
}

type BuildCacheSource interface {
	Unpack(ctx context.Context, dir string) (domain.Digest, error)
}

const (
	WriterAgentUID         = "1001"
	WriterAgentGID         = "1001"
	WriterNoncePlaceholder = "{{FREESIDE_WRITER_NONCE}}"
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

func (s HandoffSpec) Validate() error {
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
		if err := ValidateInputFiles(s.Agent.Inputs); err != nil {
			return err
		}
	}
	switch {
	case !RunIDPattern.MatchString(s.RunID):
		return fmt.Errorf("%w: RunID %q does not match %s", ErrInvalidHandoffSpec, s.RunID, RunIDPattern)
	case s.WorkspaceSizeMB <= 0:
		return fmt.Errorf("%w: WorkspaceSizeMB %d is not positive", ErrInvalidHandoffSpec, s.WorkspaceSizeMB)
	case s.Agent.Image == "":
		return fmt.Errorf("%w: Agent.Image is required", ErrInvalidHandoffSpec)
	case !DigestPinnedImagePattern.MatchString(s.Agent.Image):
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
	if err := s.Size.Validate(); err != nil {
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
	if err := s.Agent.VendorInstructions.Validate(); err != nil {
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
		if !cm.Manifest.Valid() {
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
		return s.Seed.Validate()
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
	return s.Seed.Validate()
}

type HandoffResult struct {
	Admission         exec.Admission
	ExportDir         string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
	Workspace         WorkspaceObservation
	Egress            EgressObservation
	AuthStore         AuthStoreObservation
}

type AuthStoreObservation struct {
	Leased         bool
	Shared         bool
	AuthIdentityID domain.AuthIdentityID
	Holder         domain.InvocationID
	Fence          int64
	AcquiredAt     time.Time
	ExpiresAt      time.Time
	PreDigest      string
	PostDigest     string
	PostAttested   bool
	Mutated        bool
}

type EgressObservation struct {
	Profile           domain.EgressProfile
	Network           string
	HostOnly          bool
	ProxyAuthority    string
	Allowlist         []string
	RegistrySetDigest domain.Digest
}

type WorkspaceObservation struct {
	Volume          string
	Seeded          bool
	ObservedBaseSHA string
}

func CleanAbs(p string) bool {
	return strings.HasPrefix(p, "/") && p != "/" && path.Clean(p) == p
}

func CLISafe(s string) bool {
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

func CopyPathSafe(p string) bool {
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

func HandoffWorkspace(runID string) string { return "freeside-handoff-" + runID + "-ws" }
