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
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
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

type CodexModelDiscoverer func(
	ctx context.Context, image string, credential ward.LineupProbeCredential,
) (ward.ModelReport, error)

func ProductionCodexModelDiscoverer(
	runtime ward.Runtime, authorize ward.RuntimeResourceAuthorizer, scratchParent string,
) CodexModelDiscoverer {
	return func(ctx context.Context, image string, credential ward.LineupProbeCredential) (ward.ModelReport, error) {
		return ward.DiscoverCodexModels(ctx, runtime, image, credential, authorize, scratchParent)
	}
}

type codexHostModelDiscoverer func(
	ctx context.Context, enrollment domain.ClientEnrollmentID, generation int,
) (runnerio.ModelReport, error)

type antigravityModelDiscoverer func(
	ctx context.Context, enrollment domain.ClientEnrollmentID, identity domain.AuthIdentityID,
) (runnerio.ModelReport, error)

var errHostTokenUnusable = errors.New("the host store holds no usable token for the enrollment")

func hostTokenReader(
	st *store.Store, hostTokens *claudetoken.Store, now func() time.Time,
) credential.CredentialReader {
	return credential.CredentialReader{
		Store: st,
		ReadSetupToken: func(context.Context, string) (runnerio.SetupTokenRead, error) {
			return runnerio.SetupTokenRead{}, errHostTokenUnusable
		},
		HostTokens: hostTokens,
		Now:        now,
	}
}

type setupTokenReadFunc func(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) (runnerio.SetupToken, error)

type modelCatalogRefresh struct {
	store               *store.Store
	readHostToken       setupTokenReadFunc
	readVolumeToken     setupTokenReadFunc
	discoverClaude      ClaudeModelDiscoverer
	codexImage          string
	readCodex           func(ctx context.Context, id domain.ClientEnrollmentID) (ward.LineupProbeCredential, error)
	discoverCodex       CodexModelDiscoverer
	discoverCodexOnHost codexHostModelDiscoverer
	discoverAntigravity antigravityModelDiscoverer
	now                 func() time.Time
	logger              *slog.Logger
	running             *engine.RunningWork
	work                daemonWorkRunner
	settled             func()
}

func (r modelCatalogRefresh) settle() {
	if r.settled != nil {
		r.settled()
	}
}

var probeSize = runnerio.DefaultLaunchSize(runnerio.LaunchConformance)

func newModelCatalogRefresh(
	st *store.Store, cfg ClaudeDriverConfig, containerBin, scratchParent string,
	hostTokens *claudetoken.Store,
	discoverClaude ClaudeModelDiscoverer, discoverCodex CodexModelDiscoverer,
	gates func() map[domain.ExecutionHostID]*cordonGate, logger *slog.Logger,
) modelCatalogRefresh {
	runtime := ward.NewCLIRuntime(containerBin)
	authorize := ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile)
	if cli, ok := modelDiscoveryCLI(cfg); ok && discoverClaude == nil {
		discoverClaude = HostClaudeModelDiscoverer(cli)
	}
	if discoverCodex == nil {
		discoverCodex = ProductionCodexModelDiscoverer(runtime, authorize, scratchParent)
	}
	utcNow := func() time.Time { return time.Now().UTC() }
	volumeReader := credential.CredentialReader{
		Store:          st,
		ReadSetupToken: cfg.setupTokenVolumeReader(runtime, scratchParent),
		HostTokens:     hostTokens,
		Now:            utcNow,
		Logger:         logger,
	}
	hostReader := hostTokenReader(st, hostTokens, utcNow)
	refresh := modelCatalogRefresh{
		store: st, readHostToken: hostReader.Read, readVolumeToken: volumeReader.Read,
		discoverClaude: discoverClaude, discoverCodex: discoverCodex, now: utcNow, logger: logger,
	}
	switch {
	case NativeCodexReviewer(cfg):
		refresh.discoverCodexOnHost = credential.CodexModelCollector{
			Store: st, InputRoot: cfg.ReviewInputRoot, List: listRetainedCodexModels(cfg),
		}.Discover
	case codexReviewerConfigured(cfg):
		refresh.codexImage = cfg.ReviewImage
		refresh.readCodex = wardstore.CodexProbeCredentialReader{Store: st, InputRoot: cfg.ReviewInputRoot, Now: utcNow}.Read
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
		pin := cfg.Cordon.CodexCLISHA256
		return codex.ModelLister{
			CLI: cordon.RetainedCodexCLI(cfg.StateDir, cfg.Cordon.CodexCLI, pin), SHA256: pin,
		}.List(ctx, snapshot, account)
	}
}

func codexReviewerConfigured(cfg ClaudeDriverConfig) bool {
	return cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewImage != "" && cfg.ReviewInputRoot != "" &&
		cfg.ReviewAuthMode == runnerio.CodexAuthSubscription
}

func (r modelCatalogRefresh) discoversCodex() bool {
	return r.discoverCodexOnHost != nil || r.codexImage != ""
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
	if !r.discoversCodex() {
		r.logger.Info("Codex model discovery skipped: no Codex reviewer is configured")
	}
	if r.discoverAntigravity == nil {
		r.logger.Info("Antigravity model discovery skipped: no Antigravity reviewer is configured")
	}
	for _, target := range targets {
		end, ok := r.beginProbe(ctx, target)
		if !ok {
			return
		}
		catalog, err := r.discoverTarget(ctx, target)
		end()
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
) (catalog domain.DiscoveredModelCatalog, err error) {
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
		if r.discoverCodexOnHost != nil {
			report, err := r.discoverCodexOnHost(ctx, target.enrollment, target.generation)
			if err != nil {
				return domain.DiscoveredModelCatalog{}, err
			}
			return RecordModelCatalog(ctx, r.store, report, target.enrollment, r.now)
		}
		err = r.reserveProbe(ctx, func(ctx context.Context) error {
			var err error
			catalog, err = r.discoverInContainer(ctx, target)
			return err
		})
		return catalog, err
	}
	return domain.DiscoveredModelCatalog{}, fmt.Errorf("no model discovery for harness %q", target.harness)
}

func (r modelCatalogRefresh) discoverOnHost(
	ctx context.Context, target modelCatalogTarget,
) (domain.DiscoveredModelCatalog, error) {
	token, err := r.readHostToken(ctx, target.enrollment, target.generation)
	if errors.Is(err, errHostTokenUnusable) {
		err = r.reserveProbe(ctx, func(ctx context.Context) error {
			var err error
			token, err = r.readVolumeToken(ctx, target.enrollment, target.generation)
			return err
		})
	}
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return RecordClaudeModelCatalog(ctx, r.store, r.discoverClaude, token, target.enrollment, r.now)
}

func (r modelCatalogRefresh) reserveProbe(ctx context.Context, fn func(context.Context) error) error {
	id, err := engine.NewDaemonWorkID("model-discovery")
	if err != nil {
		return err
	}
	return r.work.reserved(ctx, engine.DaemonWork{
		Kind: domain.ReservationProbe, ID: id, Size: probeSize, VMs: 1,
	}, true, fn)
}

func (r modelCatalogRefresh) beginProbe(ctx context.Context, target modelCatalogTarget) (end func(), ok bool) {
	waiting := false
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		changed := r.store.RevisionChanged()
		end, err := r.running.BeginUnlessDraining(ctx, r.store, domain.RestartBlockerProbe, engine.OperationWork("model-discovery"))
		if err == nil {
			return end, true
		}
		if !store.NewWorkClosed(err) {
			r.logger.Warn("model discovery stopped: the update drain or execution pause was not read", "error", err)
			return nil, false
		}
		if !waiting {
			r.settle()
			r.logger.Info("model discovery waits while an update drain or an execution pause is in force",
				"enrollment", target.enrollment, "generation", target.generation)
			waiting = true
		}
		select {
		case <-ctx.Done():
			return nil, false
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
			codexTarget := r.discoversCodex() && enrollment.HarnessClient == domain.HarnessClientCodexCLI &&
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

func (r modelCatalogRefresh) discoverInContainer(
	ctx context.Context, target modelCatalogTarget,
) (domain.DiscoveredModelCatalog, error) {
	probeCredential, err := r.readCodex(ctx, target.enrollment)
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	report, err := r.discoverCodex(ctx, r.codexImage, probeCredential)
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return RecordModelCatalog(ctx, r.store, report, target.enrollment, r.now)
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
	ctx context.Context, st *store.Store, report ward.ModelReport, enrollment domain.ClientEnrollmentID,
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
