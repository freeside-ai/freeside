package claude

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var (
	ErrUnsupportedStart   = stage.ErrUnsupportedStart
	ErrDriverClosed       = stage.ErrDriverClosed
	ErrSeedRetryable      = stage.ErrSeedRetryable
	ErrSeedRefused        = stage.ErrSeedRefused
	ErrSeedBaseLeftBranch = stage.ErrSeedBaseLeftBranch
	ErrRecoveryRetryable  = stage.ErrRecoveryRetryable
)

type Driver = stage.Driver

type ExecutionReplay = stage.ExecutionReplay

type (
	IntentFailure   = stage.IntentFailure
	QuarantineCause = stage.QuarantineCause
)

const (
	QuarantineUnreadable      = stage.QuarantineUnreadable
	QuarantineUnauthenticated = stage.QuarantineUnauthenticated
	QuarantineExportConflict  = stage.QuarantineExportConflict
)

var AllQuarantineCauses = stage.AllQuarantineCauses

type AuthStoreVolumes interface {
	AuthStoreVolume(context.Context, domain.AuthIdentityID, domain.InvocationID) (string, error)
}

type Config struct {
	Lifetime      context.Context
	Dir           string
	SeedRoot      string
	ExportRoot    string
	Gate          stage.Gate
	Seeder        stage.Seeder
	Exports       stage.ExportRecorder
	ImportStarts  stage.ImportStartRecorder
	LaunchPrompts stage.LaunchPromptRecorder
	Outcomes      stage.OutcomeRecorder
	Authority     stage.AdmissionAuthority
	Artifacts     stage.Artifacts
	Volumes       AuthStoreVolumes
	PreJob        func(context.Context, domain.InvocationID, domain.ImageRef) error
	Stall         func(context.Context, domain.InvocationID, runnerio.StallReport) error
	RecoveryStall func(context.Context, stage.RecoveryStall) error
	Import        importer.Options
	Preparation   []string
	Now           func() time.Time
	Logger        *slog.Logger

	AdoptedRegistryHosts func(context.Context, int64) ([]string, error)

	Cordons        map[domain.ExecutionHostID]stage.CordonGate
	CordonRunsRoot string
	HostLost       func(context.Context, domain.ExecutionHostID) (bool, error)
	Providers      map[domain.HarnessClientKind]stage.Provider
}

func New(cfg Config) (*Driver, error) { return stage.New(StageConfig(cfg)) }

func StageConfig(cfg Config) stage.Config {
	var providerConfigError error
	if cfg.Volumes == nil {
		providerConfigError = errors.New("nil auth store volumes")
	}
	return stage.Config{
		ErrorPrefix: "claude driver",
		DisplayName: "Claude",
		Provider:    claudeProvider{volumes: cfg.Volumes},
		Providers:   cfg.Providers,
		CredentialMount: stage.CredentialMountPolicy{
			Target: credentialMountTarget, Manifest: runnerio.CredentialManifestSetupToken,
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
		LaunchPrompts:       cfg.LaunchPrompts,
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
	}
}
