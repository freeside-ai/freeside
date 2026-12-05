package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

// ClaudeModelDiscoverer runs one model discovery through an image under a
// setup token. Production binds ward.DiscoverClaudeModels to the daemon's
// runtime and rig authorizer; tests replace it.
type ClaudeModelDiscoverer func(
	ctx context.Context, image string, token ward.SetupToken,
) (ward.ModelReport, error)

func ProductionClaudeModelDiscoverer(
	runtime ward.Runtime, authorize ward.RuntimeResourceAuthorizer,
) ClaudeModelDiscoverer {
	return func(ctx context.Context, image string, token ward.SetupToken) (ward.ModelReport, error) {
		return ward.DiscoverClaudeModels(ctx, runtime, image, token, authorize)
	}
}

// CodexModelDiscoverer runs one model discovery through an image under a
// Codex probe credential. Production binds ward.DiscoverCodexModels to the
// daemon's runtime and rig authorizer; tests replace it.
type CodexModelDiscoverer func(
	ctx context.Context, image string, credential ward.LineupProbeCredential,
) (ward.ModelReport, error)

func ProductionCodexModelDiscoverer(
	runtime ward.Runtime, authorize ward.RuntimeResourceAuthorizer,
) CodexModelDiscoverer {
	return func(ctx context.Context, image string, credential ward.LineupProbeCredential) (ward.ModelReport, error) {
		return ward.DiscoverCodexModels(ctx, runtime, image, credential, authorize)
	}
}

type AntigravityModelDiscoverer func(
	ctx context.Context, image string, home ward.ReviewHome, identity domain.AuthIdentityID,
) (ward.ModelReport, error)

func ProductionAntigravityModelDiscoverer(
	st *store.Store, runtime ward.AttachedRuntime, authorize ward.RuntimeResourceAuthorizer,
	release ward.RuntimeResourceReleaser, logger *slog.Logger,
) AntigravityModelDiscoverer {
	return func(
		ctx context.Context, image string, home ward.ReviewHome, identity domain.AuthIdentityID,
	) (ward.ModelReport, error) {
		adapters, err := wardstore.New(st)
		if err != nil {
			return ward.ModelReport{}, err
		}
		return ward.AntigravityModelDiscovery{
			Runtime: runtime, Image: image, Gate: adapters.Leaser, Authorize: authorize, Release: release,
			Now: func() time.Time { return time.Now().UTC() }, Logger: logger,
		}.Discover(ctx, home, identity)
	}
}

type modelCatalogRefresh struct {
	store *store.Store
	// readToken reads an enrollment generation's setup token under the
	// identity's read hold: wardstore.CredentialReader.Read in production.
	readToken func(ctx context.Context, id domain.ClientEnrollmentID, ordinal int) (ward.SetupToken, error)
	discover  ClaudeModelDiscoverer
	image     string
	// codexImage is the review image Codex discovery runs in; empty skips
	// Codex discovery. readCodex reads an enrollment's current probe
	// credential under the identity's read hold:
	// wardstore.CodexProbeCredentialReader.Read in production.
	codexImage          string
	readCodex           func(ctx context.Context, id domain.ClientEnrollmentID) (ward.LineupProbeCredential, error)
	discoverCodex       CodexModelDiscoverer
	antigravityImage    string
	discoverAntigravity AntigravityModelDiscoverer
	now                 func() time.Time
	logger              *slog.Logger
	// running counts each discovery container as a running probe for the
	// restart readiness read; nil counts nothing.
	running *engine.RunningWork
	// work reserves each target's memory (plan §5.4); its zero value
	// reserves nothing.
	work daemonWorkRunner
	// settled closes the engine's dispatch hold (#3447); nil closes nothing.
	// run calls it when its pass ends, or sooner when the pass first waits on
	// an update drain or an execution pause, since no launch starts then
	// either.
	settled func()
}

func (r modelCatalogRefresh) settle() {
	if r.settled != nil {
		r.settled()
	}
}

// probeSize is the size of each probe container: the token reader and the
// discovery container run at the review and conformance default, one at a
// time.
var probeSize = ward.DefaultLaunchSize(ward.LaunchConformance)

func newModelCatalogRefresh(
	st *store.Store, cfg ClaudeDriverConfig, containerBin string,
	discover ClaudeModelDiscoverer, discoverCodex CodexModelDiscoverer, logger *slog.Logger,
) modelCatalogRefresh {
	runtime := ward.NewCLIRuntime(containerBin)
	authorize := ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile)
	if discover == nil {
		discover = ProductionClaudeModelDiscoverer(runtime, authorize)
	}
	if discoverCodex == nil {
		discoverCodex = ProductionCodexModelDiscoverer(runtime, authorize)
	}
	utcNow := func() time.Time { return time.Now().UTC() }
	reader := wardstore.CredentialReader{
		Store: st, ReadSetupToken: ProductionSetupTokenReader(runtime, cfg.ExporterImage, authorize), Now: utcNow,
	}
	refresh := modelCatalogRefresh{
		// The first served project's image stands for every project's: the
		// probe runs the harness build, which is common to all of them.
		store: st, readToken: reader.Read, discover: discover, image: string(cfg.wardImage()),
		discoverCodex: discoverCodex, now: utcNow, logger: logger,
	}
	if codexReviewerConfigured(cfg) {
		refresh.codexImage = cfg.ReviewImage
		refresh.readCodex = wardstore.CodexProbeCredentialReader{Store: st, InputRoot: cfg.ReviewInputRoot, Now: utcNow}.Read
	}
	if antigravityReviewerConfigured(cfg) {
		refresh.antigravityImage = cfg.ReviewImage
		refresh.discoverAntigravity = ProductionAntigravityModelDiscoverer(
			st, runtime, authorize, ProductionRigRuntimeReleaser(cfg.StateDir, cfg.RigTokenFile), logger)
	}
	return refresh
}

// codexReviewerConfigured reports whether the daemon's reviewer is a Codex
// subscription reviewer: an unattended review whose auth mode only the Codex
// provider takes. Its input root holds the OAuth stores discovery reads; an
// API-key reviewer's holds a key file, so it starts no Codex discovery.
func codexReviewerConfigured(cfg ClaudeDriverConfig) bool {
	return cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewImage != "" && cfg.ReviewInputRoot != "" &&
		cfg.ReviewAuthMode == ward.CodexAuthSubscription
}

type modelCatalogTarget struct {
	harness    domain.HarnessClientKind
	enrollment domain.ClientEnrollmentID
	generation int
	identity   domain.AuthIdentityID
	volume     string
}

func (r modelCatalogRefresh) run(ctx context.Context) {
	defer r.settle()
	targets, err := r.targets(ctx)
	if err != nil {
		r.logger.Warn("model discovery skipped: enrollments not read", "error", err)
		return
	}
	if r.codexImage == "" {
		r.logger.Info("Codex model discovery skipped: no Codex reviewer is configured")
	}
	if r.antigravityImage == "" {
		r.logger.Info("Antigravity model discovery skipped: no Antigravity reviewer is configured")
	}
	for _, target := range targets {
		end, ok := r.beginProbe(ctx, target)
		if !ok {
			return
		}
		var catalog domain.DiscoveredModelCatalog
		err := r.reserveProbe(ctx, func(ctx context.Context) error {
			var err error
			catalog, err = r.discoverOne(ctx, target)
			return err
		})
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

// reserveProbe runs one target's discovery under a probe reservation,
// waiting in the memory order: discovery runs in its own goroutine and holds
// nothing a release needs.
func (r modelCatalogRefresh) reserveProbe(ctx context.Context, fn func(context.Context) error) error {
	id, err := engine.NewDaemonWorkID("model-discovery")
	if err != nil {
		return err
	}
	return r.work.reserved(ctx, engine.DaemonWork{
		Kind: domain.ReservationProbe, ID: id, Size: probeSize, VMs: 1,
	}, true, fn)
}

// beginProbe counts one discovery container as a running probe and reports
// whether it may start. While an update drain or an execution pause is in
// force it waits, rather than skip, because discovery runs once per start: a
// skipped enrollment would keep a stale catalog until the next start. It
// checks again at each sync revision change, which a drain's cancel or lift
// makes, and gives up when ctx ends, as the restart that ends a pause ends
// it, or when neither can be read (issue #3104).
func (r modelCatalogRefresh) beginProbe(ctx context.Context, target modelCatalogTarget) (end func(), ok bool) {
	waiting := false
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		// Taken before the check, so a lift that commits between the two
		// still wakes the wait.
		changed := r.store.RevisionChanged()
		end, err := r.running.BeginUnlessDraining(ctx, r.store, domain.RestartBlockerProbe)
		if err == nil {
			return end, true
		}
		if !store.NewWorkClosed(err) {
			r.logger.Warn("model discovery stopped: the update drain or execution pause was not read", "error", err)
			return nil, false
		}
		if !waiting {
			// The drain or pause holds every launch too, so dispatch need
			// not wait out this one.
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
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range identities {
			if !identity.Enabled {
				continue
			}
			enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
			if err != nil {
				return err
			}
			for _, enrollment := range enrollments {
				claudeTarget := enrollment.HarnessClient == domain.HarnessClientClaudeCode &&
					enrollment.AuthMethod == domain.AuthMethodSetupToken
				codexTarget := r.codexImage != "" && enrollment.HarnessClient == domain.HarnessClientCodexCLI &&
					enrollment.AuthMethod == domain.AuthMethodOAuth
				antigravityTarget := r.antigravityImage != "" &&
					enrollment.HarnessClient == domain.HarnessClientAntigravityCLI &&
					enrollment.AuthMethod == domain.AuthMethodCLIHeld
				if !claudeTarget && !codexTarget && !antigravityTarget {
					continue
				}
				generation, err := tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				target := modelCatalogTarget{
					harness: enrollment.HarnessClient, enrollment: enrollment.ID, generation: generation.Ordinal,
					identity: identity.ID, volume: generation.AuthStoreVolume,
				}
				switch {
				case claudeTarget:
					claude = append(claude, target)
				case codexTarget:
					codex = append(codex, target)
				default:
					antigravity = append(antigravity, target)
				}
			}
		}
		return nil
	})
	return slices.Concat(claude, codex, antigravity), err
}

func (r modelCatalogRefresh) discoverOne(ctx context.Context, target modelCatalogTarget) (domain.DiscoveredModelCatalog, error) {
	if target.harness == domain.HarnessClientAntigravityCLI {
		home := ward.ReviewHome{EnrollmentID: target.enrollment, Generation: target.generation, Volume: target.volume}
		report, err := r.discoverAntigravity(ctx, r.antigravityImage, home, target.identity)
		if err != nil {
			return domain.DiscoveredModelCatalog{}, err
		}
		return RecordModelCatalog(ctx, r.store, report, target.enrollment, r.now)
	}
	if target.harness == domain.HarnessClientCodexCLI {
		// The reader resolves the current generation itself, under its hold.
		credential, err := r.readCodex(ctx, target.enrollment)
		if err != nil {
			return domain.DiscoveredModelCatalog{}, err
		}
		report, err := r.discoverCodex(ctx, r.codexImage, credential)
		if err != nil {
			return domain.DiscoveredModelCatalog{}, err
		}
		return RecordModelCatalog(ctx, r.store, report, target.enrollment, r.now)
	}
	token, err := r.readToken(ctx, target.enrollment, target.generation)
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return RecordClaudeModelCatalog(ctx, r.store, r.discover, r.image, token, target.enrollment, r.now)
}

// RecordClaudeModelCatalog discovers one enrollment's models under its token
// and stores the catalog, replacing the last one only on success.
func RecordClaudeModelCatalog(
	ctx context.Context, st *store.Store, discover ClaudeModelDiscoverer, image string, token ward.SetupToken,
	enrollment domain.ClientEnrollmentID, now func() time.Time,
) (domain.DiscoveredModelCatalog, error) {
	report, err := discover(ctx, image, token)
	if err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return RecordModelCatalog(ctx, st, report, enrollment, now)
}

// RecordModelCatalog stores one enrollment's discovered catalog, replacing
// the last one.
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
