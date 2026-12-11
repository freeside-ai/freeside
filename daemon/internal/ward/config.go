package ward

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

var ErrLeaseWindowEnded = errors.New("auth store mutation lease window already ended")

type AuthStoreLeaser interface {
	GetIdentity(ctx context.Context, id domain.AuthIdentityID) (domain.AuthIdentity, error)
	AuthStoreVolume(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID) (string, error)
	Acquire(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	Get(ctx context.Context, id domain.AuthIdentityID) (domain.AuthStoreMutationLease, error)
	Renew(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		fence int64, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	Release(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		fence int64, releasedAt time.Time) error
}

type AuthStoreReadHolder interface {
	AcquireRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		now, expiresAt time.Time) (domain.AuthStoreReadHold, error)
	GetRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID) (domain.AuthStoreReadHold, error)
	ReleaseRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		acquiredAt, releasedAt time.Time) error
}

type AuthStoreLeaseMutationGuard interface {
	WithHeldLeaseMutation(
		ctx context.Context, lease domain.AuthStoreMutationLease,
		now func() time.Time, mutation func() error,
	) error
}

type OutputScanner interface {
	Scan(ctx context.Context, dir string) error
}

var ErrOutputScanRefused = errors.New("output scan refused content")

type OutputScanRefusal struct {
	Rule string
	File string
}

func (r *OutputScanRefusal) Error() string {
	return fmt.Sprintf("%v: credential rule %s matched exported %s", ErrOutputScanRefused, r.Rule, r.File)
}

func (r *OutputScanRefusal) Unwrap() error { return ErrOutputScanRefused }

var ErrInvalidConfig = errors.New("invalid ward backend config")

const DefaultWriterStopTimeout = 10 * time.Minute

const DefaultStallInterval = 5 * time.Minute

type Config struct {
	AgentImage              string
	ProviderEndpoints       []string
	EgressProxyTimeout      time.Duration
	EgressDialContext       dialContextFunc
	EgressLookupIP          lookupIPFunc
	ExporterImage           string
	ExporterCommand         []string
	WorkspaceTarget         string
	HandoffDir              string
	ProofPath               string
	SeedRoot                string
	ExportRoot              string
	ScratchParent           string
	SeedStageDir            string
	SeedReadyDir            string
	BaseProofPath           string
	CredProofPath           string
	SeedTimeout             time.Duration
	MaxSeedBytes            int64
	MaxSeedEntries          int
	WriterStopTimeout       time.Duration
	StallInterval           time.Duration
	ExporterTimeout         time.Duration
	TeardownTimeout         time.Duration
	HandoffTimeout          time.Duration
	PollInterval            time.Duration
	MaxExportBytes          int64
	MaxArchiveBytes         int64
	MaxExportEntries        int
	MaxManifestBytes        int64
	Scanner                 OutputScanner
	AuthStoreLeaser         AuthStoreLeaser
	InputBlobs              InputBlobSource
	Journal                 HandoffJournal
	Logger                  *slog.Logger
	ReleaseRuntimeResources RuntimeResourceReleaser
	Now                     func() time.Time
	Sleep                   func(context.Context, time.Duration) error
	checkSeedWorkspace      func(context.Context, string, int, string) error
	readEgressAllowlist     func(*connectProxy) (providers, registries []string)
	listenEgressProxy       func() (net.Listener, error)
}

func (cfg Config) withDefaults() Config {
	if cfg.ExportRoot == "" {
		cfg.ExportRoot = filepath.Clean(os.TempDir())
	}
	if cfg.ScratchParent == "" {
		cfg.ScratchParent = filepath.Clean(os.TempDir())
	}
	if cfg.WorkspaceTarget == "" {
		cfg.WorkspaceTarget = export.HelperWorkspaceDir
	}
	if cfg.HandoffDir == "" {
		cfg.HandoffDir = export.HelperHandoffDir
	}
	if cfg.ProofPath == "" {
		cfg.ProofPath = "/handoff-proof.txt"
	}
	if cfg.SeedStageDir == "" {
		cfg.SeedStageDir = "/seed"
	}
	if cfg.SeedReadyDir == "" {
		cfg.SeedReadyDir = "/seed-ready"
	}
	if cfg.BaseProofPath == "" {
		cfg.BaseProofPath = "/handoff-base.txt"
	}
	if cfg.CredProofPath == "" {
		cfg.CredProofPath = "/handoff-cred.txt"
	}
	if cfg.SeedTimeout == 0 {
		cfg.SeedTimeout = 5 * time.Minute
	}
	if cfg.EgressProxyTimeout == 0 {
		cfg.EgressProxyTimeout = 15 * time.Second
	}
	if cfg.MaxSeedBytes == 0 {
		cfg.MaxSeedBytes = 512 << 20
	}
	if cfg.MaxSeedEntries == 0 {
		cfg.MaxSeedEntries = 100_000
	}
	if cfg.WriterStopTimeout == 0 {
		cfg.WriterStopTimeout = DefaultWriterStopTimeout
	}
	if cfg.StallInterval == 0 {
		cfg.StallInterval = DefaultStallInterval
	}
	if cfg.ExporterTimeout == 0 {
		cfg.ExporterTimeout = 5 * time.Minute
	}
	if cfg.TeardownTimeout == 0 {
		cfg.TeardownTimeout = 2 * time.Minute
	}
	if cfg.HandoffTimeout == 0 {
		cfg.HandoffTimeout = cfg.WriterStopTimeout + cfg.ExporterTimeout + 6*cfg.SeedTimeout + 15*time.Minute
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 500 * time.Millisecond
	}
	if cfg.MaxExportBytes == 0 {
		cfg.MaxExportBytes = 2 << 30
	}
	if cfg.MaxArchiveBytes == 0 {
		cfg.MaxArchiveBytes = 4 << 30
	}
	if cfg.MaxExportEntries == 0 {
		cfg.MaxExportEntries = 10_000
	}
	if cfg.MaxManifestBytes == 0 {
		cfg.MaxManifestBytes = export.DefaultMaxCommitPlanBytes
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepContext
	}
	return cfg
}

func (cfg Config) validate() error {
	switch {
	case len(cfg.ProviderEndpoints) == 0:
		return fmt.Errorf("%w: ProviderEndpoints is required for provider_only egress", ErrInvalidConfig)
	case cfg.AgentImage != "" && !digestPinnedImagePattern.MatchString(cfg.AgentImage):
		return fmt.Errorf("%w: AgentImage %q is not digest-pinned", ErrInvalidConfig, cfg.AgentImage)
	case cfg.EgressProxyTimeout < 0:
		return fmt.Errorf("%w: EgressProxyTimeout %s is negative", ErrInvalidConfig, cfg.EgressProxyTimeout)
	case cfg.ExporterImage == "":
		return fmt.Errorf("%w: ExporterImage is required", ErrInvalidConfig)
	case !digestPinnedImagePattern.MatchString(cfg.ExporterImage):
		return fmt.Errorf("%w: ExporterImage %q is not digest-pinned", ErrInvalidConfig, cfg.ExporterImage)
	case len(cfg.ExporterCommand) == 0:
		return fmt.Errorf("%w: ExporterCommand is required", ErrInvalidConfig)
	case !cleanAbs(cfg.WorkspaceTarget):
		return fmt.Errorf("%w: WorkspaceTarget %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.WorkspaceTarget)
	case !cleanAbs(cfg.HandoffDir):
		return fmt.Errorf("%w: HandoffDir %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.HandoffDir)
	case !cleanAbs(cfg.ProofPath):
		return fmt.Errorf("%w: ProofPath %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.ProofPath)
	case !cleanAbs(cfg.SeedStageDir):
		return fmt.Errorf("%w: SeedStageDir %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.SeedStageDir)
	case !cleanAbs(cfg.SeedReadyDir):
		return fmt.Errorf("%w: SeedReadyDir %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.SeedReadyDir)
	case !cleanAbs(cfg.BaseProofPath):
		return fmt.Errorf("%w: BaseProofPath %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.BaseProofPath)
	case !cleanAbs(cfg.CredProofPath):
		return fmt.Errorf("%w: CredProofPath %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.CredProofPath)
	case !copyPathSafe(cfg.SeedStageDir):
		return fmt.Errorf("%w: SeedStageDir %q carries a container-reference delimiter", ErrInvalidConfig, cfg.SeedStageDir)
	case !copyPathSafe(cfg.SeedReadyDir):
		return fmt.Errorf("%w: SeedReadyDir %q carries a container-reference delimiter", ErrInvalidConfig, cfg.SeedReadyDir)
	case cfg.SeedRoot != "" && !cleanAbs(cfg.SeedRoot):
		return fmt.Errorf("%w: SeedRoot %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.SeedRoot)
	case !cleanAbs(cfg.ExportRoot):
		return fmt.Errorf("%w: ExportRoot %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.ExportRoot)
	case !cleanAbs(cfg.ScratchParent):
		return fmt.Errorf("%w: ScratchParent %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.ScratchParent)
	case cfg.SeedTimeout < 0:
		return fmt.Errorf("%w: SeedTimeout %s is negative", ErrInvalidConfig, cfg.SeedTimeout)
	case cfg.MaxSeedBytes < 0:
		return fmt.Errorf("%w: MaxSeedBytes %d is negative", ErrInvalidConfig, cfg.MaxSeedBytes)
	case cfg.MaxSeedEntries < 0:
		return fmt.Errorf("%w: MaxSeedEntries %d is negative", ErrInvalidConfig, cfg.MaxSeedEntries)
	case cfg.MaxExportBytes < 0:
		return fmt.Errorf("%w: MaxExportBytes %d is negative", ErrInvalidConfig, cfg.MaxExportBytes)
	case cfg.MaxArchiveBytes < 0:
		return fmt.Errorf("%w: MaxArchiveBytes %d is negative", ErrInvalidConfig, cfg.MaxArchiveBytes)
	case cfg.MaxExportEntries < 0:
		return fmt.Errorf("%w: MaxExportEntries %d is negative", ErrInvalidConfig, cfg.MaxExportEntries)
	case cfg.MaxManifestBytes < 0:
		return fmt.Errorf("%w: MaxManifestBytes %d is negative", ErrInvalidConfig, cfg.MaxManifestBytes)
	case cfg.WriterStopTimeout < 0:
		return fmt.Errorf("%w: WriterStopTimeout %s is negative", ErrInvalidConfig, cfg.WriterStopTimeout)
	case cfg.StallInterval < 0:
		return fmt.Errorf("%w: StallInterval %s is negative", ErrInvalidConfig, cfg.StallInterval)
	case cfg.ExporterTimeout < 0:
		return fmt.Errorf("%w: ExporterTimeout %s is negative", ErrInvalidConfig, cfg.ExporterTimeout)
	case cfg.PollInterval < 0:
		return fmt.Errorf("%w: PollInterval %s is negative", ErrInvalidConfig, cfg.PollInterval)
	case cfg.TeardownTimeout < 0:
		return fmt.Errorf("%w: TeardownTimeout %s is negative", ErrInvalidConfig, cfg.TeardownTimeout)
	case cfg.HandoffTimeout < 0:
		return fmt.Errorf("%w: HandoffTimeout %s is negative", ErrInvalidConfig, cfg.HandoffTimeout)
	case cfg.Scanner == nil:
		return fmt.Errorf("%w: Scanner is required (check 7 scans every export)", ErrInvalidConfig)
	}
	seenEndpoints := make(map[string]struct{}, len(cfg.ProviderEndpoints))
	for _, endpoint := range cfg.ProviderEndpoints {
		canonical, err := canonicalAuthority(endpoint)
		if err != nil || canonical != endpoint {
			return fmt.Errorf("%w: ProviderEndpoints contains a non-canonical authority", ErrInvalidConfig)
		}
		if _, duplicate := seenEndpoints[endpoint]; duplicate {
			return fmt.Errorf("%w: ProviderEndpoints contains a duplicate authority", ErrInvalidConfig)
		}
		seenEndpoints[endpoint] = struct{}{}
	}
	if err := disjointPaths(cfg.WorkspaceTarget, cfg.HandoffDir, cfg.ProofPath,
		cfg.SeedStageDir, cfg.SeedReadyDir, cfg.BaseProofPath, cfg.CredProofPath); err != nil {
		return err
	}
	if !cliSafe(cfg.WorkspaceTarget) {
		return fmt.Errorf("%w: WorkspaceTarget %q carries a CLI mount-option delimiter", ErrInvalidConfig, cfg.WorkspaceTarget)
	}
	return nil
}

func disjointPaths(paths ...string) error {
	for i := range paths {
		for j := range paths {
			if i == j {
				continue
			}
			if paths[i] == paths[j] || strings.HasPrefix(paths[j], paths[i]+"/") {
				return fmt.Errorf("%w: path %q nests under %q; workspace, handoff, proof, and seed paths must be disjoint",
					ErrInvalidConfig, paths[j], paths[i])
			}
		}
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
