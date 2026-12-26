package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ClaudeModelDiscoverer func(ctx context.Context, token runnerio.SetupToken) (runnerio.ModelReport, error)

func HostClaudeModelDiscoverer(cli claudeinference.Config) ClaudeModelDiscoverer {
	return func(ctx context.Context, token runnerio.SetupToken) (runnerio.ModelReport, error) {
		driver, err := claudeinference.New(cli)
		if err != nil {
			return runnerio.ModelReport{}, err
		}
		return credential.DiscoverClaudeModels(ctx, driver, token)
	}
}

func modelDiscoveryCLI(cfg ClaudeDriverConfig) (claudeinference.Config, bool) {
	if cfg.Cordon.AgentCLI != "" {
		return claudeinference.Config{Binary: cfg.Cordon.AgentCLI, SHA256: cfg.Cordon.AgentCLISHA256}, true
	}
	return cfg.Judgments.CLI, cfg.Judgments.CLI != claudeinference.Config{}
}

func discoverConfiguredClaudeModels(cfg ClaudeDriverConfig, cli claudeinference.Config) ClaudeModelDiscoverer {
	if cfg.Cordon.AgentCLI == "" {
		return HostClaudeModelDiscoverer(cli)
	}
	return func(ctx context.Context, token runnerio.SetupToken) (runnerio.ModelReport, error) {
		return HostClaudeModelDiscoverer(claudeinference.Config{
			Binary: cordon.RetainedClaudeCLI(cfg.StateDir, cli.Binary, cli.SHA256), SHA256: cli.SHA256,
		})(ctx, token)
	}
}

type codexHostModelDiscoverer func(
	ctx context.Context, enrollment domain.ClientEnrollmentID, generation int,
) (runnerio.ModelReport, error)

type antigravityModelDiscoverer func(
	ctx context.Context, enrollment domain.ClientEnrollmentID, identity domain.AuthIdentityID,
) (runnerio.ModelReport, error)

var errHostTokenUnusable = fmt.Errorf(
	"the host store holds no usable token, and this build reads no credential volume; enroll the client again: %w",
	runnerio.ErrCredentialStoreAbsent)

func hostTokenReader(
	st *store.Store, hostTokens *claudetoken.Store, now func() time.Time, logger *slog.Logger,
) credential.CredentialReader {
	return credential.CredentialReader{
		Store: st,
		ReadSetupToken: func(context.Context, string) (runnerio.SetupTokenRead, error) {
			return runnerio.SetupTokenRead{}, errHostTokenUnusable
		},
		HostTokens: hostTokens,
		Now:        now,
		Logger:     logger,
	}
}

type setupTokenReadFunc func(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) (runnerio.SetupToken, error)

type modelCatalogRefresh struct {
	store               *store.Store
	readHostToken       setupTokenReadFunc
	discoverClaude      ClaudeModelDiscoverer
	discoverCodexOnHost codexHostModelDiscoverer
	discoverAntigravity antigravityModelDiscoverer
	now                 func() time.Time
	logger              *slog.Logger
	running             *engine.RunningWork
	settled             func()
}

func (r modelCatalogRefresh) settle() {
	if r.settled != nil {
		r.settled()
	}
}

func newModelCatalogRefresh(
	st *store.Store, cfg ClaudeDriverConfig, hostTokens *claudetoken.Store, discoverClaude ClaudeModelDiscoverer,
	gates func() map[domain.ExecutionHostID]*cordonGate, logger *slog.Logger,
) modelCatalogRefresh {
	if cli, ok := modelDiscoveryCLI(cfg); ok && discoverClaude == nil {
		discoverClaude = discoverConfiguredClaudeModels(cfg, cli)
	}
	utcNow := func() time.Time { return time.Now().UTC() }
	refresh := modelCatalogRefresh{
		store: st, readHostToken: hostTokenReader(st, hostTokens, utcNow, logger).Read,
		discoverClaude: discoverClaude, now: utcNow, logger: logger,
	}
	if NativeCodexReviewer(cfg) {
		refresh.discoverCodexOnHost = credential.CodexModelCollector{
			Store: st, InputRoot: cfg.ReviewInputRoot, List: listRetainedCodexModels(cfg),
		}.Discover
	}
	if antigravityReviewerConfigured(cfg) {
		refresh.discoverAntigravity = newAntigravityCaller(st, gates, logger).discoverModels
	}
	return refresh
}

func listRetainedCodexModels(
	cfg ClaudeDriverConfig,
) func(context.Context, runnerio.CodexAccessSnapshot, string) (runnerio.ModelReport, error) {
	return func(
		ctx context.Context, snapshot runnerio.CodexAccessSnapshot, account string,
	) (runnerio.ModelReport, error) {
		scratch, err := codexUsageScratchParent(cfg.StateDir)
		if err != nil {
			return runnerio.ModelReport{}, err
		}
		pin := cfg.Cordon.CodexCLISHA256
		return codex.ModelLister{
			CLI: cordon.RetainedCodexCLI(cfg.StateDir, cfg.Cordon.CodexCLI, pin), SHA256: pin, ScratchParent: scratch,
		}.List(ctx, snapshot, account)
	}
}

type modelCatalogTarget struct {
	harness    domain.HarnessClientKind
	enrollment domain.ClientEnrollmentID
	generation int
	identity   domain.AuthIdentityID
}

func (r modelCatalogRefresh) run(ctx context.Context) {
	defer r.settle()
	targets, err := r.targets(ctx)
	if err != nil {
		r.logger.Warn("model discovery skipped: enrollments not read", "error", err)
		return
	}
	if r.discoverClaude == nil {
		r.logger.Info("Claude model discovery skipped: no cordon or judgment CLI is configured; the last catalogs stand")
	}
	if r.discoverCodexOnHost == nil {
		r.logger.Info("Codex model discovery skipped: no Codex subscription reviewer on a pinned CLI is configured")
	}
	if r.discoverAntigravity == nil {
		r.logger.Info("Antigravity model discovery skipped: no Antigravity reviewer is configured")
	}
	for i := 0; i < len(targets); {
		target := targets[i]
		workCtx, end, ok := r.beginProbe(ctx, target)
		if !ok {
			return
		}
		catalog, err := r.discoverTarget(workCtx, target)
		end()
		if errors.Is(context.Cause(workCtx), engine.ErrWorkInterrupted) {
			r.settle()
			r.logger.Info("model discovery interrupted by update drain; the last catalog stands",
				"enrollment", target.enrollment, "generation", target.generation)
			continue
		}
		i++
		if errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			r.logger.Info("model discovery skipped; the last catalog stands",
				"enrollment", target.enrollment, "generation", target.generation, "reason", err)
			continue
		}
		if err != nil {
			r.logger.Warn("model discovery failed; the last catalog stands",
				"enrollment", target.enrollment, "generation", target.generation, "error", err)
			continue
		}
		r.logger.Info("model catalog discovered",
			"enrollment", target.enrollment, "harness_build", catalog.HarnessBuild, "models", len(catalog.Models))
	}
}

func (r modelCatalogRefresh) discoverTarget(
	ctx context.Context, target modelCatalogTarget,
) (domain.DiscoveredModelCatalog, error) {
	switch target.harness {
	case domain.HarnessClientClaudeCode:
		return r.discoverOnHost(ctx, target)
	case domain.HarnessClientAntigravityCLI:
		report, err := r.discoverAntigravity(ctx, target.enrollment, target.identity)
		if err != nil {
			return domain.DiscoveredModelCatalog{}, err
		}
		return RecordModelCatalog(ctx, r.store, report, target.enrollment, r.now)
	case domain.HarnessClientCodexCLI:
		report, err := r.discoverCodexOnHost(ctx, target.enrollment, target.generation)
		if err != nil {
			return domain.DiscoveredModelCatalog{}, err
		}
		return RecordModelCatalog(ctx, r.store, report, target.enrollment, r.now)
	}
	return domain.DiscoveredModelCatalog{}, fmt.Errorf("no model discovery for harness %q", target.harness)
}

func (r modelCatalogRefresh) discoverOnHost(
	ctx context.Context, target modelCatalogTarget,
) (domain.DiscoveredModelCatalog, error) {
	token, err := r.readHostToken(ctx, target.enrollment, target.generation)
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return RecordClaudeModelCatalog(ctx, r.store, r.discoverClaude, token, target.enrollment, r.now)
}

func (r modelCatalogRefresh) beginProbe(
	ctx context.Context, target modelCatalogTarget,
) (workCtx context.Context, end func(), ok bool) {
	waiting := false
	for {
		if ctx.Err() != nil {
			return nil, nil, false
		}
		changed := r.store.RevisionChanged()
		workCtx, end, err := r.running.BeginInterruptibleUnlessDraining(
			ctx, r.store, domain.RestartBlockerProbe, engine.OperationWork("model-discovery"))
		if err == nil {
			return workCtx, end, true
		}
		if !store.NewWorkClosed(err) && !errors.Is(err, engine.ErrWorkInterrupted) {
			r.logger.Warn("model discovery stopped: the update drain or execution pause was not read", "error", err)
			return nil, nil, false
		}
		if !waiting {
			r.settle()
			r.logger.Info("model discovery waits while an update drain or an execution pause is in force",
				"enrollment", target.enrollment, "generation", target.generation)
			waiting = true
		}
		select {
		case <-ctx.Done():
			return nil, nil, false
		case <-changed:
		}
	}
}

func (r modelCatalogRefresh) targets(ctx context.Context) ([]modelCatalogTarget, error) {
	var claude, codex, antigravity []modelCatalogTarget
	err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		enrollments, err := enabledEnrollments(ctx, tx)
		if err != nil {
			return err
		}
		for _, enrollment := range enrollments {
			claudeTarget := r.discoverClaude != nil && isSetupTokenEnrollment(enrollment)
			codexTarget := r.discoverCodexOnHost != nil && enrollment.HarnessClient == domain.HarnessClientCodexCLI &&
				enrollment.AuthMethod == domain.AuthMethodOAuth
			if r.discoverAntigravity != nil && enrollment.HarnessClient == domain.HarnessClientAntigravityCLI &&
				enrollment.AuthMethod == domain.AuthMethodCLIHeld {
				antigravity = append(antigravity, modelCatalogTarget{
					harness: enrollment.HarnessClient, enrollment: enrollment.ID, identity: enrollment.AuthIdentityID,
				})
				continue
			}
			if !claudeTarget && !codexTarget {
				continue
			}
			generation, err := tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, domain.DaemonHostID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			target := modelCatalogTarget{
				harness: enrollment.HarnessClient, enrollment: enrollment.ID, generation: generation.Ordinal,
				identity: enrollment.AuthIdentityID,
			}
			if claudeTarget {
				claude = append(claude, target)
			} else {
				codex = append(codex, target)
			}
		}
		return nil
	})
	return slices.Concat(claude, codex, antigravity), err
}

func enabledEnrollments(ctx context.Context, tx *store.ReadTx) ([]domain.ClientEnrollment, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return nil, err
	}
	var enabled []domain.ClientEnrollment
	for _, identity := range identities {
		if !identity.Enabled {
			continue
		}
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return nil, err
		}
		enabled = append(enabled, enrollments...)
	}
	return enabled, nil
}

func isSetupTokenEnrollment(enrollment domain.ClientEnrollment) bool {
	return enrollment.HarnessClient == domain.HarnessClientClaudeCode &&
		enrollment.AuthMethod == domain.AuthMethodSetupToken
}

func RecordClaudeModelCatalog(
	ctx context.Context, st *store.Store, discover ClaudeModelDiscoverer, token runnerio.SetupToken,
	enrollment domain.ClientEnrollmentID, now func() time.Time,
) (domain.DiscoveredModelCatalog, error) {
	report, err := discover(ctx, token)
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return RecordModelCatalog(ctx, st, report, enrollment, now)
}

func RecordModelCatalog(
	ctx context.Context, st *store.Store, report runnerio.ModelReport, enrollment domain.ClientEnrollmentID,
	now func() time.Time,
) (domain.DiscoveredModelCatalog, error) {
	catalog, err := report.Catalog(enrollment, now())
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordDiscoveredModelCatalog(ctx, catalog)
	}); err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return catalog, nil
}
