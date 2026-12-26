package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type CredentialIntegrityProbe func(context.Context) ([]operations.CredentialIntegrityOutcome, error)

func (p CredentialIntegrityProbe) RunOnce(ctx context.Context) CredentialIntegrityProbe {
	if p == nil {
		return nil
	}
	outcomes, err := p(ctx)
	if errors.Is(err, engine.ErrWorkInterrupted) {
		return nil
	}
	return func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		return outcomes, err
	}
}

type credentialIntegrityObservers struct {
	SetupToken func(ctx context.Context, volume string) (runnerio.SetupTokenIntegrity, error)
	codexStore func(path string) (credential.CodexStoreIntegrity, error)
	hostTokens *claudetoken.Store
}

func ProductionCredentialIntegrityObservers(
	cfg ClaudeDriverConfig, hostTokens *claudetoken.Store,
) credentialIntegrityObservers {
	return credentialIntegrityObservers{
		SetupToken: func(context.Context, string) (runnerio.SetupTokenIntegrity, error) {
			return runnerio.SetupTokenIntegrity{}, errHostTokenUnusable
		},
		codexStore: func(path string) (credential.CodexStoreIntegrity, error) {
			return credential.ObserveCodexStoreIntegrity(cfg.ReviewInputRoot, path)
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
