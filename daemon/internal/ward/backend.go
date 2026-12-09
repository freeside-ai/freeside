package ward

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type Backend struct {
	rt              Runtime
	cfg             Config
	runtimeOps      runtimeOps
	daemonIdentity  string
	runtimeIdentity string
	initialized     bool
	proofMu         sync.Mutex
	proofs          map[string]*imageProof
	proofCounter    uint64
	leaseMu         sync.Mutex
	activeLeases    map[domain.AuthIdentityID]bool
	activeReads     map[domain.AuthIdentityID]map[domain.InvocationID]bool
	live            liveWriters
}

type imageProof struct {
	generation uint64
	restored   uint64
	published  bool
}

type conformanceConfiguration struct {
	Version           string   `json:"version"`
	Daemon            string   `json:"daemon"`
	Runtime           string   `json:"runtime"`
	AgentImage        string   `json:"agent_image"`
	ProviderEndpoints []string `json:"provider_endpoints"`
	ExporterImage     string   `json:"exporter_image"`
	ExporterCommand   []string `json:"exporter_command"`
	SeedRoot          string   `json:"seed_root"`
	ExportRoot        string   `json:"export_root"`
	WorkspaceTarget   string   `json:"workspace_target"`
	HandoffDir        string   `json:"handoff_dir"`
	ProofPath         string   `json:"proof_path"`
	SeedStageDir      string   `json:"seed_stage_dir"`
	SeedReadyDir      string   `json:"seed_ready_dir"`
	BaseProofPath     string   `json:"base_proof_path"`
	CredProofPath     string   `json:"cred_proof_path"`
}

var _ exec.ImageBoundBackend = (*Backend)(nil)

func New(rt Runtime, cfg Config) (*Backend, error) {
	if rt == nil {
		return nil, fmt.Errorf("%w: Runtime is required", ErrInvalidConfig)
	}
	var err error
	cfg, err = prepareConfig(cfg)
	if err != nil {
		return nil, err
	}
	runtimeIdentity, err := runtimeConfigurationIdentity(rt)
	if err != nil {
		return nil, fmt.Errorf("%w: Runtime executable identity: %w", ErrInvalidConfig, err)
	}
	daemonIdentity, err := daemonConfigurationIdentity()
	if err != nil {
		return nil, fmt.Errorf("%w: daemon executable identity: %w", ErrInvalidConfig, err)
	}
	rt = withReadRetry(rt, cfg)
	return &Backend{
		rt:              rt,
		cfg:             cfg,
		runtimeOps:      newRuntimeOps(rt, cfg),
		daemonIdentity:  daemonIdentity,
		runtimeIdentity: runtimeIdentity,
		initialized:     true,
		proofs:          map[string]*imageProof{},
		activeLeases:    map[domain.AuthIdentityID]bool{},
		activeReads:     map[domain.AuthIdentityID]map[domain.InvocationID]bool{},
	}, nil
}

func prepareConfig(cfg Config) (Config, error) {
	cfg = cfg.withDefaults()
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	cfg.ExporterCommand = slices.Clone(cfg.ExporterCommand)
	cfg.ProviderEndpoints = slices.Clone(cfg.ProviderEndpoints)
	return cfg, nil
}

func (b *Backend) RestoreConformance(image string, record domain.BackendConformance) error {
	if b == nil || !b.initialized {
		return fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if err := record.Validate(); err != nil {
		return fmt.Errorf("restore backend conformance: %w", err)
	}
	if record.Backend != domain.BackendFreshVMReadOnlyVolumeHandoff {
		return fmt.Errorf("restore backend conformance for %q on %q",
			record.Backend, BackendName)
	}
	if record.Outcome != domain.ConformancePassed {
		return fmt.Errorf("restore backend conformance generation %d with outcome %q",
			record.Generation, record.Outcome)
	}
	if record.Generation == 0 {
		return fmt.Errorf("restore unpersisted backend conformance generation")
	}
	if !digestPinnedImagePattern.MatchString(image) {
		return fmt.Errorf("%w: AgentImage %q is not digest-pinned", ErrInvalidConfig, image)
	}
	if want := b.ConfigurationDigestFor(image); record.ConfigurationDigest != want {
		return fmt.Errorf(
			"restore backend conformance generation %d for configuration %s on image %s's %s",
			record.Generation, record.ConfigurationDigest, image, want)
	}

	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	if proof, ok := b.proofs[image]; ok {
		if proof.generation != 0 {
			return fmt.Errorf("restore backend conformance generation %d for image %s after live generation %d began",
				record.Generation, image, proof.generation)
		}
		return fmt.Errorf("restore backend conformance generation %d for image %s after generation %d was restored",
			record.Generation, image, proof.restored)
	}
	b.proofs[image] = &imageProof{
		restored: record.Generation,
		published: record.Capabilities.Has(domain.CapNetworklessExport) &&
			record.Capabilities.Has(domain.CapEnforcedProviderEgress),
	}
	return nil
}

func (b *Backend) HandoffTimeout() time.Duration { return b.cfg.HandoffTimeout }

const conformanceConfigurationVersion = "freeside.ward.conformance-configuration/v5"

func (b *Backend) ConfigurationDigest() domain.Digest {
	if b == nil || !b.initialized {
		return ""
	}
	return b.ConfigurationDigestFor(b.cfg.AgentImage)
}

func (b *Backend) ConfigurationDigestFor(image string) domain.Digest {
	if b == nil || !b.initialized {
		return ""
	}
	return b.configurationDigest(conformanceConfigurationVersion, image)
}

func (b *Backend) configurationDigest(version, image string) domain.Digest {
	endpoints := slices.Clone(b.cfg.ProviderEndpoints)
	slices.Sort(endpoints)
	body, err := json.Marshal(conformanceConfiguration{
		Version:           version,
		Daemon:            b.daemonIdentity,
		Runtime:           b.runtimeIdentity,
		AgentImage:        image,
		ProviderEndpoints: endpoints,
		ExporterImage:     b.cfg.ExporterImage,
		ExporterCommand:   b.cfg.ExporterCommand,
		SeedRoot:          b.cfg.SeedRoot,
		ExportRoot:        b.cfg.ExportRoot,
		WorkspaceTarget:   b.cfg.WorkspaceTarget,
		HandoffDir:        b.cfg.HandoffDir,
		ProofPath:         b.cfg.ProofPath,
		SeedStageDir:      b.cfg.SeedStageDir,
		SeedReadyDir:      b.cfg.SeedReadyDir,
		BaseProofPath:     b.cfg.BaseProofPath,
		CredProofPath:     b.cfg.CredProofPath,
	})
	if err != nil {
		panic(fmt.Sprintf("marshal ward conformance configuration: %v", err))
	}
	return domain.Digest(contentaddr.Sum(body))
}

func (b *Backend) ConformanceFor(image string) (domain.Digest, exec.CapabilitySet, bool) {
	if b == nil || !b.initialized {
		return "", exec.NewCapabilitySet(), false
	}
	caps := b.Capabilities()
	b.proofMu.Lock()
	proof := b.proofs[image]
	published := proof != nil && proof.published
	b.proofMu.Unlock()
	if published {
		caps[exec.CapNetworklessExport] = struct{}{}
		caps[exec.CapEnforcedProviderEgress] = struct{}{}
	}
	return b.ConfigurationDigestFor(image), caps, published
}

func (b *Backend) ProvenImages() []string {
	if b == nil || !b.initialized {
		return nil
	}
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	var images []string
	for image, proof := range b.proofs {
		if proof.published {
			images = append(images, image)
		}
	}
	slices.Sort(images)
	return images
}

func (b *Backend) TrackedImages() []string {
	if b == nil || !b.initialized {
		return nil
	}
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	return slices.Sorted(maps.Keys(b.proofs))
}

func (b *Backend) RetireConformance(ctx context.Context, image string, recorder ConformanceRecorder) error {
	if b == nil || !b.initialized {
		return fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if recorder == nil {
		return fmt.Errorf("retire conformance for image %s: no recorder", image)
	}
	_, err := b.beginConformanceProof(image, conformanceRecordStep(
		ctx, recorder, domain.ConformanceSuperseded, b.ConfigurationDigestFor(image)))
	if err != nil {
		return fmt.Errorf("retire conformance for image %s: %w", image, err)
	}
	b.proofMu.Lock()
	delete(b.proofs, image)
	b.proofMu.Unlock()
	return nil
}

func runtimeConfigurationIdentity(rt Runtime) (string, error) {
	if retrying, ok := rt.(retryingReadRuntime); ok {
		rt = retrying.Runtime
	}
	cli, ok := rt.(*CLIRuntime)
	if !ok {
		return fmt.Sprintf("%T", rt), nil
	}
	return executableIdentity(cli.bin)
}

func daemonConfigurationIdentity() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return executableIdentity(path)
}

func executableIdentity(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: hashes the validated runtime path or this process's executable
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return path + "@" + contentaddr.Format(h.Sum(nil)), nil
}

func (b *Backend) Name() string { return BackendName }

func (b *Backend) beginConformanceProof(image string, record func() error) (uint64, error) {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	b.proofCounter++
	proof, ok := b.proofs[image]
	if !ok {
		proof = &imageProof{}
		b.proofs[image] = proof
	}
	proof.generation = b.proofCounter
	proof.published = false
	if record != nil {
		if err := record(); err != nil {
			return 0, err
		}
	}
	return proof.generation, nil
}

func (b *Backend) concludeConformanceProof(
	image string, generation uint64, proved bool, record func() error,
) (published bool, recordErr error) {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	proof, ok := b.proofs[image]
	if !ok || generation == 0 || generation != proof.generation {
		return false, nil
	}
	if record != nil {
		recordErr = record()
	}
	proof.published = proved && recordErr == nil
	return true, recordErr
}

func (b *Backend) finishConformanceProof(image string, generation uint64, proved bool) bool {
	published, _ := b.concludeConformanceProof(image, generation, proved, nil)
	return published
}

func (b *Backend) Capabilities() exec.CapabilitySet {
	if b == nil || !b.initialized {
		return exec.NewCapabilitySet()
	}
	return exec.NewCapabilitySet(
		exec.CapDetachableWorkspace,
		exec.CapPostExitExport,
		exec.CapReadOnlyRemount,
	)
}

func provenCapabilities() []exec.Capability {
	return []exec.Capability{
		exec.CapDetachableWorkspace,
		exec.CapPostExitExport,
		exec.CapReadOnlyRemount,
		exec.CapNetworklessExport,
		exec.CapEnforcedProviderEgress,
	}
}
