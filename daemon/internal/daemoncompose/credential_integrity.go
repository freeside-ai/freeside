package daemoncompose

import (
	"context"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type CredentialIntegrityProbe func(context.Context) ([]operations.CredentialIntegrityOutcome, error)

func (p CredentialIntegrityProbe) runOnce(ctx context.Context) CredentialIntegrityProbe {
	if p == nil {
		return nil
	}
	outcomes, err := p(ctx)
	return func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		return outcomes, err
	}
}

type credentialIntegrityObservers struct {
	SetupToken func(ctx context.Context, volume string) (ward.SetupTokenIntegrity, error)
	codexStore func(path string) (credential.CodexStoreIntegrity, error)
	hostTokens *claudetoken.Store
}

func ProductionCredentialIntegrityObservers(
	cfg ClaudeDriverConfig, runtime ward.Runtime,
) credentialIntegrityObservers {
	return productionCredentialIntegrityObservers(cfg, runtime, "", nil)
}

func productionCredentialIntegrityObservers(
	cfg ClaudeDriverConfig, runtime ward.Runtime, scratchParent string, hostTokens *claudetoken.Store,
) credentialIntegrityObservers {
	authorize := ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile)
	return credentialIntegrityObservers{
		SetupToken: func(ctx context.Context, volume string) (ward.SetupTokenIntegrity, error) {
			if cfg.containersOff {
				return ward.SetupTokenIntegrity{}, errNoVolumeToObserve
			}
			return ward.ObserveSetupTokenIntegrityIn(ctx, runtime, cfg.ExporterImage, volume, authorize, scratchParent)
		},
		codexStore: func(path string) (credential.CodexStoreIntegrity, error) {
			seen, err := ward.ObserveCodexStoreIntegrity(cfg.ReviewInputRoot, path)
			return credential.CodexStoreIntegrity(seen), err
		},
		hostTokens: hostTokens,
	}
}

func NewCredentialIntegrityProbe(
	st *store.Store, observers credentialIntegrityObservers, now func() time.Time, logger *slog.Logger,
) CredentialIntegrityProbe {
	probe := credential.IntegrityProbe{
		Store:             st,
		ObserveSetupToken: observers.SetupToken,
		ObserveCodexStore: observers.codexStore,
		HostTokens:        observers.hostTokens,
		Now:               func() time.Time { return now().UTC() },
	}
	return func(ctx context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		results, err := probe.Run(ctx)
		if err != nil {
			return nil, err
		}
		outcomes := make([]operations.CredentialIntegrityOutcome, 0, len(results))
		for _, result := range results {
			if result.Skipped != "" && logger != nil {
				logger.Warn("credential integrity: store not checked",
					"auth_identity", result.AuthIdentityID, "enrollment", result.EnrollmentID,
					"reason", result.Skipped, "error", result.Err)
			}
			if result.CorruptionUnconfirmed && logger != nil {
				logger.Warn("credential integrity: corruption finding not reproduced, no mark recorded",
					"auth_identity", result.AuthIdentityID, "enrollment", result.EnrollmentID)
			}
			outcomes = append(outcomes, operations.CredentialIntegrityOutcome{
				EnrollmentID:          result.EnrollmentID,
				NotChecked:            string(result.Skipped),
				CorruptionChecked:     result.CorruptionChecked,
				CorruptionUnconfirmed: result.CorruptionUnconfirmed,
			})
		}
		return outcomes, nil
	}
}
