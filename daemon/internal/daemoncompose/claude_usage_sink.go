package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

func usageCollectorsFor(
	st *store.Store, cfg StartOptions,
) (map[domain.HarnessClientKind]ward.UsageCollector, *credential.ClaudeUsageCollector, error) {
	if cfg.UsageCollectors != nil {
		return cfg.UsageCollectors, nil, nil
	}
	claude := credential.NewClaudeUsageCollector()
	collectors := map[domain.HarnessClientKind]ward.UsageCollector{
		domain.HarnessClientClaudeCode: claude,
		domain.HarnessClientCodexCLI:   productionCodexUsage(st, cfg),
	}
	if cfg.Claude != nil && antigravityReviewerConfigured(*cfg.Claude) {
		antigravity, err := newAntigravityUsageCollector(st, *cfg.Claude, cfg.Logger)
		if err != nil {
			return nil, nil, err
		}
		collectors[domain.HarnessClientAntigravityCLI] = antigravity
	}
	return collectors, claude, nil
}

func productionCodexUsage(st *store.Store, cfg StartOptions) runnerio.UsageCollector {
	if cfg.pausedCodexUsage != nil {
		return cfg.pausedCodexUsage
	}
	if cfg.Claude != nil || cfg.StoredExecution == nil {
		return codexUsageCollector(st, cfg.Claude)
	}
	var inputs ClaudeDriverConfig
	ctx := context.Background()
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		record, err := tx.InstanceSettingsRecord(ctx)
		if err != nil {
			return err
		}
		for _, revision := range record.Sections {
			if revision.Section != domain.InstanceSectionCordon && revision.Section != domain.InstanceSectionReview {
				continue
			}
			settings, _, err := domain.DecodeInstanceSection(revision.Section, revision.Value)
			if err != nil {
				return err
			}
			if revision.Section == domain.InstanceSectionCordon {
				inputs.Cordon = newCordonBackendConfig(settings.Cordon)
			} else {
				inputs.ReviewInputRoot = settings.Review.InputRoot
			}
		}
		return nil
	})
	if err != nil {
		return invalidCodexUsageSettings{}
	}
	return codexUsageCollector(st, &inputs)
}

type invalidCodexUsageSettings struct{}

func (invalidCodexUsageSettings) CollectUsage(context.Context, runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	return runnerio.UsageCollection{}, errors.New("cannot verify the stored Codex usage settings. Check the cordon and review settings and restart the daemon")
}

func codexUsageCollector(st *store.Store, cfg *ClaudeDriverConfig) *credential.CodexUsageCollector {
	collector := &credential.CodexUsageCollector{Store: st}
	if cfg != nil && cfg.ReviewInputRoot != "" {
		reader := codex.UsageReader{CLI: cfg.Cordon.CodexCLI, SHA256: cfg.Cordon.CodexCLISHA256}
		collector.InputRoot = cfg.ReviewInputRoot
		if reader.Supported() {
			collector.Read = reader.Read
		}
	}
	return collector
}

func antigravityReviewerConfigured(cfg ClaudeDriverConfig) bool {
	return cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewImage != "" &&
		cfg.ReviewAuthMode == runnerio.CodexAuthCLIHeld
}

func newAntigravityUsageCollector(
	st *store.Store, cfg ClaudeDriverConfig, logger *slog.Logger,
) (ward.AntigravityUsageCollector, error) {
	adapters, err := wardstore.New(st)
	if err != nil {
		return ward.AntigravityUsageCollector{}, fmt.Errorf("compose the Antigravity usage collector: %w", err)
	}
	return ward.AntigravityUsageCollector{
		Runtime:    ward.NewCLIRuntime(cfg.ContainerBin),
		Image:      cfg.ReviewImage,
		Gate:       adapters.Leaser,
		Authorize:  ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile),
		Release:    ProductionRigRuntimeReleaser(cfg.StateDir, cfg.RigTokenFile),
		HomeVolume: currentHomeVolume(st),
		Now:        func() time.Time { return time.Now().UTC() },
		Logger:     logger,
	}, nil
}

func currentHomeVolume(
	st *store.Store,
) func(context.Context, domain.ClientEnrollmentID, int) (string, error) {
	return func(ctx context.Context, id domain.ClientEnrollmentID, generation int) (string, error) {
		var current domain.EnrollmentGeneration
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			current, err = tx.CurrentEnrollmentGenerationOn(ctx, id, domain.DaemonHostID)
			return err
		}); err != nil {
			return "", err
		}
		if current.Ordinal != generation {
			return "", fmt.Errorf("enrollment %s is at generation %d on this host, not %d", id, current.Ordinal, generation)
		}
		return current.AuthStoreVolume, nil
	}
}

type claudeUsageSink struct {
	collector *credential.ClaudeUsageCollector
	usage     *usagecollect.Coordinator
}

func (s claudeUsageSink) ClaudeUsageCaptured(
	ctx context.Context, pool domain.UsagePoolID, enrollment domain.ClientEnrollmentID, generation int,
	capture exec.ClaudeUsageCapture,
) error {
	if !s.collector.Record(enrollment, generation, capture) {
		return nil
	}
	return s.usage.CaptureArrived(ctx, pool, enrollment, generation)
}
