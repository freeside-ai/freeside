package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

func usageCollectorsFor(
	st *store.Store, cfg StartOptions,
) (map[domain.HarnessClientKind]ward.UsageCollector, *ward.ClaudeUsageCollector, error) {
	if cfg.UsageCollectors != nil {
		return cfg.UsageCollectors, nil, nil
	}
	claude := ward.NewClaudeUsageCollector()
	collectors := map[domain.HarnessClientKind]ward.UsageCollector{domain.HarnessClientClaudeCode: claude}
	if cfg.Claude != nil && antigravityReviewerConfigured(*cfg.Claude) {
		antigravity, err := newAntigravityUsageCollector(st, *cfg.Claude, cfg.Logger)
		if err != nil {
			return nil, nil, err
		}
		collectors[domain.HarnessClientAntigravityCLI] = antigravity
	}
	return collectors, claude, nil
}

func antigravityReviewerConfigured(cfg ClaudeDriverConfig) bool {
	return cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewImage != "" &&
		cfg.ReviewAuthMode == ward.CodexAuthCLIHeld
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
			current, err = tx.CurrentEnrollmentGeneration(ctx, id)
			return err
		}); err != nil {
			return "", err
		}
		if current.Ordinal != generation {
			return "", fmt.Errorf("enrollment %s is at generation %d, not %d", id, current.Ordinal, generation)
		}
		return current.AuthStoreVolume, nil
	}
}

// claudeUsageSink is the engine's ClaudeUsageSink in production: it holds a
// writer turn's capture for the Claude usage collector, and only when the
// collector kept it, as newer than what it held, starts the pool's
// collection, so a replayed terminal starts none.
type claudeUsageSink struct {
	collector *ward.ClaudeUsageCollector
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
