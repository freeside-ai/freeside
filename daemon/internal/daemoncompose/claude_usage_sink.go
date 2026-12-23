package daemoncompose

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
)

func usageCollectorsFor(
	st *store.Store, cfg StartOptions, gates func() map[domain.ExecutionHostID]*cordonGate,
) (map[domain.HarnessClientKind]runnerio.UsageCollector, *credential.ClaudeUsageCollector) {
	if cfg.UsageCollectors != nil {
		return cfg.UsageCollectors, nil
	}
	claude := credential.NewClaudeUsageCollector()
	collectors := map[domain.HarnessClientKind]runnerio.UsageCollector{
		domain.HarnessClientClaudeCode: claude,
		domain.HarnessClientCodexCLI:   productionCodexUsage(st, cfg),
	}
	if cfg.Claude != nil && antigravityReviewerConfigured(*cfg.Claude) {
		collectors[domain.HarnessClientAntigravityCLI] = antigravityUsageCollector{
			newAntigravityCaller(st, gates, cfg.Logger),
		}
	}
	return collectors, claude
}

func productionCodexUsage(st *store.Store, cfg StartOptions) runnerio.UsageCollector {
	if cfg.pausedCodexUsage != nil {
		return cfg.pausedCodexUsage
	}
	if cfg.Claude != nil || cfg.StoredExecution == nil {
		return codexUsageCollector(st, cfg.StateDir, cfg.Claude)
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
	return codexUsageCollector(st, cfg.StateDir, &inputs)
}

type invalidCodexUsageSettings struct{}

func (invalidCodexUsageSettings) CollectUsage(context.Context, runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	return runnerio.UsageCollection{}, errors.New("cannot verify the stored Codex usage settings. Check the cordon and review settings and restart the daemon")
}

func codexUsageCollector(st *store.Store, stateDir string, cfg *ClaudeDriverConfig) *credential.CodexUsageCollector {
	collector := &credential.CodexUsageCollector{Store: st}
	if cfg != nil && cfg.ReviewInputRoot != "" {
		reader := codex.UsageReader{CLI: cfg.Cordon.CodexCLI, SHA256: cfg.Cordon.CodexCLISHA256}
		collector.InputRoot = cfg.ReviewInputRoot
		if reader.Supported() {
			collector.Read = func(
				ctx context.Context, snapshot runnerio.CodexAccessSnapshot, req runnerio.UsageCollectionRequest,
			) (runnerio.UsageCollection, error) {
				scratch, err := codexUsageScratchParent(stateDir)
				if err != nil {
					return runnerio.UsageCollection{}, err
				}
				return codex.UsageReader{CLI: reader.CLI, SHA256: reader.SHA256, ScratchParent: scratch}.Read(ctx, snapshot, req)
			}
		}
	}
	return collector
}

func antigravityReviewerConfigured(cfg ClaudeDriverConfig) bool {
	return cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewAuthMode == runnerio.CodexAuthCLIHeld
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
