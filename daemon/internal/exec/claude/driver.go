package claude

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// Compatibility sentinels preserve the existing Claude driver contract while
// the durable implementation lives in the provider-neutral stage package.
var (
	ErrUnsupportedStart   = stage.ErrUnsupportedStart
	ErrDriverClosed       = stage.ErrDriverClosed
	ErrSeedRetryable      = stage.ErrSeedRetryable
	ErrSeedRefused        = stage.ErrSeedRefused
	ErrSeedBaseLeftBranch = stage.ErrSeedBaseLeftBranch
	ErrRecoveryRetryable  = stage.ErrRecoveryRetryable
)

// Driver is the Claude-configured provider-neutral stage driver.
type Driver = stage.Driver

// ExecutionReplay is the authenticated replay returned by the stage driver.
type ExecutionReplay = stage.ExecutionReplay

// IntentFailure is one intent the stage driver's restart recovery could not
// adopt, and QuarantineCause classifies why.
type (
	IntentFailure   = stage.IntentFailure
	QuarantineCause = stage.QuarantineCause
)

// The quarantine causes the stage driver reports.
const (
	QuarantineUnreadable      = stage.QuarantineUnreadable
	QuarantineUnauthenticated = stage.QuarantineUnauthenticated
	QuarantineExportConflict  = stage.QuarantineExportConflict
)

// AllQuarantineCauses registers every quarantine cause.
var AllQuarantineCauses = stage.AllQuarantineCauses

// AuthStoreVolumes resolves the trusted credential-volume binding used by
// the Claude provider's handoff specification: the store the invocation
// mounts under the identity it was admitted with.
type AuthStoreVolumes interface {
	AuthStoreVolume(context.Context, domain.AuthIdentityID, domain.InvocationID) (string, error)
}

// Config preserves the Claude driver's existing construction surface.
type Config struct {
	Lifetime     context.Context
	Dir          string
	SeedRoot     string
	ExportRoot   string
	Gate         stage.Gate
	Seeder       stage.Seeder
	Exports      stage.ExportRecorder
	ImportStarts stage.ImportStartRecorder
	Outcomes     stage.OutcomeRecorder
	Authority    stage.AdmissionAuthority
	Artifacts    stage.Artifacts
	Volumes      AuthStoreVolumes
	PreJob       func(context.Context, domain.InvocationID, domain.ImageRef) error
	Stall        func(context.Context, domain.InvocationID, bool) error
	// RecoveryStall is stage.Config.RecoveryStall.
	RecoveryStall func(context.Context, stage.RecoveryStall) error
	Import        importer.Options
	Preparation   []string
	Now           func() time.Time
	Logger        *slog.Logger

	// AdoptedRegistryHosts is stage.Config.AdoptedRegistryHosts.
	AdoptedRegistryHosts func(context.Context, int64) ([]string, error)

	// Cordons and CordonRunsRoot are stage.Config.Cordons and
	// stage.Config.CordonRunsRoot: the port a cordoned admission launches
	// through on each execution host, empty when the daemon composes no
	// cordon.
	Cordons        map[domain.ExecutionHostID]stage.CordonGate
	CordonRunsRoot string
	// HostLost is stage.Config.HostLost.
	HostLost func(context.Context, domain.ExecutionHostID) (bool, error)
}

// New constructs the Claude provider over the shared durable stage machine.
func New(cfg Config) (*Driver, error) {
	var providerConfigError error
	if cfg.Volumes == nil {
		providerConfigError = errors.New("nil auth store volumes")
	}
	return stage.New(stage.Config{
		ErrorPrefix: "claude driver",
		DisplayName: "Claude",
		Provider:    claudeProvider{volumes: cfg.Volumes},
		CredentialMount: stage.CredentialMountPolicy{
			Target: credentialMountTarget, Manifest: ward.CredentialManifestSetupToken,
		},
		ProviderConfigError: providerConfigError,
		Lifetime:            cfg.Lifetime,
		Dir:                 cfg.Dir,
		SeedRoot:            cfg.SeedRoot,
		ExportRoot:          cfg.ExportRoot,
		Gate:                cfg.Gate,
		Seeder:              cfg.Seeder,
		Exports:             cfg.Exports,
		ImportStarts:        cfg.ImportStarts,
		Outcomes:            cfg.Outcomes,
		Authority:           cfg.Authority,
		Artifacts:           cfg.Artifacts,
		PreJob:              cfg.PreJob,
		Stall:               cfg.Stall,
		RecoveryStall:       cfg.RecoveryStall,
		Import:              cfg.Import,
		Preparation:         cfg.Preparation,
		Now:                 cfg.Now,
		Logger:              cfg.Logger,

		AdoptedRegistryHosts: cfg.AdoptedRegistryHosts,

		Cordons:        cfg.Cordons,
		CordonRunsRoot: cfg.CordonRunsRoot,
		HostLost:       cfg.HostLost,
	})
}
