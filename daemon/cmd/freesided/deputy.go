package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// The bindings the real-work script hard-coded. A deputy is always an
// ephemeral instance of the current build that borrows prod's App authority
// under the production rig lease (#1583) and runs unattended with the full
// conformance suite; none of these is a setting.
const (
	deputyEnvironment           = environmentEphemeral
	deputyOwnerNote             = "freesided deputy"
	deputyContainerBin          = "container"
	deputyPreflightItemPrefix   = "system-health-deputy-preflight-"
	deputyInterruptedItemPrefix = "system-health-deputy-interrupted-"
	// deputyPreflightFailedCode is the preflight card's diagnostic code;
	// prelaunch reads it to say a deputy start closes the card.
	deputyPreflightFailedCode = "deputy_preflight_failed"
	// deputyCompositionManifestName sits beside the database, where submit
	// looks for it under --require-composition.
	deputyCompositionManifestName = "composition-manifest.json"
)

var errDeputyUsage = errors.New("usage")

// deputyPaths is the fixed layout under -root. Every path is derived, so the
// operator names one directory and the settings file inside it.
type deputyPaths struct {
	StateRoot   string
	Settings    string
	DB          string
	Manifest    string
	Acquisition string
	Patch       string
	AdoptReport string
	AdoptLog    string
	TreeScratch string
	EvidenceDir string
}

func newDeputyPaths(stateRoot string) deputyPaths {
	return deputyPaths{
		StateRoot:   stateRoot,
		Settings:    filepath.Join(stateRoot, "settings.json"),
		DB:          filepath.Join(stateRoot, "freeside.db"),
		Manifest:    filepath.Join(stateRoot, deputyCompositionManifestName),
		Acquisition: filepath.Join(stateRoot, "rig-acquisition.json"),
		Patch:       filepath.Join(stateRoot, "agent-tree.patch"),
		AdoptReport: filepath.Join(stateRoot, "auth-adopt.json"),
		AdoptLog:    filepath.Join(stateRoot, "auth-adopt.log"),
		TreeScratch: filepath.Join(stateRoot, "agent-tree-scratch"),
		// Evidence sits at the standing root, beside daemon/, where the
		// script keeps it and the README names it.
		EvidenceDir: filepath.Join(filepath.Dir(stateRoot), "production-evidence", "composition"),
	}
}

// deputyHost is what a deputy start touches outside its root. Tests replace
// the rig host and the lease root; production uses the real ones.
type deputyHost struct {
	rig          rigHost
	preflight    preflightEnvironment
	adopt        authAdoptDeps
	leaseRoot    string
	now          func() time.Time
	tailscaleIPs func() ([]netip.Addr, error)
	// inspectImage checks that the local container store holds a pinned
	// reference.
	inspectImage func(ctx context.Context, ref string) error
}

func productionDeputyHost() deputyHost {
	return deputyHost{
		rig:          newProductionRigHost(),
		preflight:    newProductionPreflightEnvironment(),
		adopt:        productionAuthAdoptDeps(),
		now:          func() time.Time { return time.Now().UTC() },
		tailscaleIPs: daemonshell.ReadTailscaleIPs,
		inspectImage: func(ctx context.Context, ref string) error {
			return daemoncompose.CheckImageInStore(ctx, deputyContainerBin, ref)
		},
	}
}

func runDeputyMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runDeputy(ctx, stop, args, os.Stdout, os.Stderr, productionDeputyHost()); err != nil {
		fmt.Fprintln(os.Stderr, "freesided deputy:", err)
		if errors.Is(err, errDeputyUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// runDeputy starts one deputy: it loads the root's settings, takes the
// production rig lease in-process, checks the composition before any spend,
// and serves until its context ends. A failed check leaves execution
// disabled and says why on a system_health card; the daemon still serves
// pairing and state so the card reaches the operator's clients.
func runDeputy(
	ctx context.Context, stop func(), args []string, stdout, stderr io.Writer, host deputyHost,
) (err error) {
	flags := flag.NewFlagSet("freesided deputy", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "standing deputy root; settings are read from <root>/daemon/settings.json (required)")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errDeputyUsage, err)
	}
	if flags.NArg() != 0 || *root == "" || !filepath.IsAbs(*root) {
		return fmt.Errorf("%w: -root must name an absolute directory", errDeputyUsage)
	}
	_, _ = fmt.Fprintf(stderr, "freesided deputy: build %s\n", buildVersion())
	settings, err := loadDeputySettings(filepath.Join(*root, "daemon", "settings.json"))
	if err != nil {
		return fmt.Errorf("%w: %w", errDeputyUsage, err)
	}
	// The settings file exists, so the state root does; the lease records
	// the canonical path, and the stale-lease match compares against it.
	canonicalStateRoot, err := filepath.EvalSymlinks(filepath.Join(*root, "daemon"))
	if err != nil {
		return err
	}
	paths := newDeputyPaths(canonicalStateRoot)
	_, _ = fmt.Fprintf(stderr, "freesided deputy: settings %s; publishes to %s (repository %d), base %s\n",
		settings.Digest, settings.Repository.Repo, settings.Repository.RepositoryID, settings.Repository.BaseRef)
	homes, err := deputyPreLeaseChecks(settings, paths, host.tailscaleIPs)
	if err != nil {
		return err
	}

	lease, interrupted, err := acquireDeputyLease(ctx, host, paths, settings, stderr)
	if err != nil {
		return err
	}
	var end deputyRunEnd
	defer func() {
		// A run that may have interrupted a task run abandons the lease, so
		// the next start recovers what it left and files the interrupted
		// card (deputyRunEnd.clean). The clean release still abandons when
		// the rig can't be proved clear.
		err = errors.Join(err, releaseDeputyLease(ctx, host.rig, paths, lease, end.clean()))
	}()
	if err := writeDeputyAcquisition(paths.Acquisition, lease); err != nil {
		return err
	}
	// The run is the App authority's one writer from here until it ends. A
	// held lock means an executing prod or another holder; the deferred
	// release above frees the lease.
	authority, err := acquireAppAuthority(settings.Prod.AppStateDir)
	if err != nil {
		return err
	}
	defer func() { _ = authority.Close() }()
	if err := checkProdAppAuthority(ctx, deputyEnvironment, homes.home, homes.account, paths.Acquisition,
		lease.Manifest().Resources.LeaseRoot, settings.Prod.InstalledDaemon); err != nil {
		return err
	}
	// A manifest left by an earlier start must never bind this run's
	// submissions; only this start's preflight writes a new one.
	if err := removeIfPresent(paths.Manifest); err != nil {
		return err
	}
	if err := openDeputyTaskCoverage(ctx, paths, settings); err != nil {
		return err
	}

	if err := withDeputyStore(ctx, paths.DB, settings, func(st *store.Store) error {
		if interrupted != nil {
			if err := fileDeputyInterruptedCard(ctx, st, *interrupted, host.now); err != nil {
				return err
			}
		}
		return recordDeputyIdentities(ctx, st, settings, host.now)
	}); err != nil {
		return err
	}

	logger, err := newLogger(stderr, defaultLogLevel)
	if err != nil {
		return err
	}
	// Remove image scratch a crashed process left before the preflight's
	// seed_root check inspects the checkout; this start already holds the
	// rig lease and the App authority lock.
	seedRoot := lease.Manifest().Resources.SeedRoot
	if err := daemoncompose.SweepImageScratch(seedRoot, logger); err != nil {
		logger.Warn("sweep leftover image scratch", "seed_root", seedRoot, "error", err)
	}

	check, launch, err := deputySelfCheck(ctx, host, paths, settings, lease, authority, stderr)
	if err != nil {
		return err
	}
	if check.passed() {
		_, _ = fmt.Fprintf(stderr, "freesided deputy: composition passed; manifest %s\n", paths.Manifest)
	} else {
		_, _ = fmt.Fprintf(stderr, "freesided deputy: %s failed; execution stays disabled (%s)\n",
			strings.Join(check.Failed, ", "), check.Remediation)
	}
	if err := withDeputyStore(ctx, paths.DB, settings, func(st *store.Store) error {
		return convergeDeputyPreflightCard(ctx, st, check, host.now)
	}); err != nil {
		return err
	}

	daemonConfig := deputyDaemonConfig(settings, paths, launch, logger)
	daemonConfig.AuthorityLock = authority
	// A run that fails before it serves takes the clean release: its
	// engine loops start only in startup's last steps, and Start closes
	// the sessions they resumed and waits for its goroutines before it
	// returns the error, so the release's proof sees what they left.
	h, err := run(ctx, stop, daemonConfig)
	if err != nil {
		return err
	}
	end.served, end.driver = true, daemonConfig.Claude != nil
	if err := json.NewEncoder(stdout).Encode(h.Readiness()); err != nil {
		stop()
		return errors.Join(err, h.Close())
	}
	reportDeputyPairing(stderr, canonicalStateRoot, h.Readiness())
	// The watch only reads the gate, so nothing above or in serving waits
	// on it. Serve calls its stop before it closes the store, so stopping
	// the watch there keeps it from reading a closed store.
	watchCtx, cancelWatch := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		watchDeputyReadiness(watchCtx, stderr, check, paths.DB, deputyReadinessPoll, func(ctx context.Context) error {
			return h.Store.Read(ctx, func(tx *store.ReadTx) error {
				return h.ProjectReadinessGate(ctx, tx, settings.Repository.Project)
			})
		})
	}()
	stopServing := func() {
		stop()
		cancelWatch()
		<-watched
	}
	if err := daemonshell.Serve(ctx, stopServing, h.Shell); err != nil {
		return err
	}
	end.ok = true
	return nil
}

// deputyRunEnd is how a deputy run ended, which decides how its lease is
// released. Served is set once the daemon started and so could serve;
// driver when it ran with an execution driver, without which it runs no
// agent; ok when it served and ended without an error.
type deputyRunEnd struct {
	served, driver, ok bool
}

// clean reports whether the lease takes the clean release. Only a run that
// served with a driver can have interrupted a task run beyond startup's
// last steps, so only its failed end abandons the lease outright.
func (e deputyRunEnd) clean() bool {
	return !e.served || !e.driver || e.ok
}

// reportDeputyPairing tells the operator how to pair a client once the
// deputy serves: the startup code in the readiness line expires, and an
// attention item reaches no one until a device pairs.
func reportDeputyPairing(stderr io.Writer, stateRoot string, ready daemonshell.Readiness) {
	executable, err := os.Executable()
	if err != nil {
		executable = "freesided"
	}
	_, _ = fmt.Fprintf(stderr, "freesided deputy: startup pairing code expires %s; for a new code run: %s pairing-code -state-dir %s\n",
		ready.ExpiresAt.Format(time.RFC3339), executable, stateRoot)
}

// deputyHomes are the two homes the environment checks run against: $HOME
// and the account's own, which a launchd-started prod reads.
type deputyHomes struct {
	home, account string
}

// deputyPreLeaseChecks refuses settings and paths a deputy start would
// refuse before it takes the rig lease. A settings refusal wraps
// errDeputyUsage; a path refusal does not.
func deputyPreLeaseChecks(
	settings loadedDeputySettings, paths deputyPaths, tailscaleIPs func() ([]netip.Addr, error),
) (deputyHomes, error) {
	if err := checkDeputyDaemonSettings(settings, paths, tailscaleIPs); err != nil {
		return deputyHomes{}, fmt.Errorf("%w: %w", errDeputyUsage, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return deputyHomes{}, err
	}
	accountHome, err := currentAccountHome()
	if err != nil {
		return deputyHomes{}, err
	}
	// Path checks only, before the lease creates the state and seed roots:
	// the App directories are exempt only as prod's own, and the
	// authority itself is checked under the lease.
	envPaths := environmentPaths{
		DB: paths.DB, StateDir: paths.StateRoot,
		PublicationStateDir: settings.Prod.AppStateDir, PublicationCredentialsDir: settings.Prod.AppCredentialsDir,
		ReviewInputRoot: settings.Review.InputRoot, ProdAppAuthority: true,
	}
	for _, h := range []string{home, accountHome} {
		if err := checkEnvironment(deputyEnvironment, h, envPaths, settings.Listen); err != nil {
			return deputyHomes{}, err
		}
	}
	return deputyHomes{home: home, account: accountHome}, nil
}

// deputyReleaseTimeout bounds the container cleanup at the end of a run. The
// run's own context is already cancelled by then.
const deputyReleaseTimeout = 2 * time.Minute

// releaseDeputyLease ends the run's lease. A clean release is what rig hold
// and the script's `rig cleanup` did together: delete the recorded
// containers, prove every recorded resource absent, then release. The
// resources are read from the lease's own manifest on disk, where the driver
// records them as it binds them. A failed proof, or an end the caller does
// not call clean, abandons the lease instead, so the next start recovers
// what was left and files the interrupted card. Either way the composition
// manifest is removed, so it binds nothing once this run is gone.
func releaseDeputyLease(
	ctx context.Context, host rigHost, paths deputyPaths, lease *daemonlock.RigLease, clean bool,
) error {
	files := errors.Join(removeIfPresent(paths.Manifest), removeIfPresent(paths.Acquisition))
	if !clean {
		return errors.Join(files, lease.Abandon())
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deputyReleaseTimeout)
	defer cancel()
	if err := proveDeputyRigClear(cleanupCtx, host, paths.StateRoot); err != nil {
		return errors.Join(files, fmt.Errorf("left the rig lease for the next start to recover: %w", err), lease.Abandon())
	}
	return errors.Join(files, lease.Close())
}

func proveDeputyRigClear(ctx context.Context, host rigHost, stateRoot string) error {
	manifest, err := daemonlock.ReadRigManifest(stateRoot)
	if err != nil {
		return err
	}
	if err := cleanupRigContainers(ctx, host, deputyContainerBin, manifest.Resources.Containers); err != nil {
		return err
	}
	return requireRigResourcesAbsent(ctx, host, deputyContainerBin, manifest.Resources,
		clearWithRigRecover("the next deputy start on this root recovers them, or ", stateRoot))
}

// acquireDeputyLease takes the production rig lease for this root. A stale
// lease recorded for this same root is the previous deputy's: it is
// recovered (its recorded containers, volumes, and networks removed) and
// returned so the run is recorded as interrupted. A stale lease for another
// root is not this deputy's to recover, and a live holder refuses.
func acquireDeputyLease(
	ctx context.Context, host deputyHost, paths deputyPaths, settings loadedDeputySettings, stderr io.Writer,
) (*daemonlock.RigLease, *daemonlock.RigManifest, error) {
	acquire, err := deputyRigAcquireConfig(paths, settings, host.leaseRoot, deputyOwnerNote)
	if err != nil {
		return nil, nil, err
	}
	lease, err := daemonlock.AcquireRig(acquire)
	var interrupted *daemonlock.RigManifest
	if stale := (*daemonlock.RigStaleError)(nil); errors.As(err, &stale) {
		if stale.Manifest.Resources.StateRoot != paths.StateRoot {
			return nil, nil, fmt.Errorf("%w; it belongs to %s, not this root: recover it with "+
				"`freesided rig recover -state-root %s`", err,
				stale.Manifest.Resources.StateRoot, stale.Manifest.Resources.StateRoot)
		}
		_, _ = fmt.Fprintf(stderr, "freesided deputy: recovering the interrupted run's lease from %s@%s pid=%d acquired %s\n",
			stale.Manifest.Owner.User, stale.Manifest.Owner.Host, stale.Manifest.Owner.PID,
			stale.Manifest.AcquiredAt.Format(time.RFC3339))
		// Migrate: the operator is running this build on this root, whose
		// start opens the same database through store.Open and so migrates
		// it anyway. A start that fails before that open still leaves it
		// migrated, which the next start of this build would do too.
		if err := recoverStaleRig(ctx, stderr, host.rig, paths.StateRoot, deputyContainerBin, true, true); err != nil {
			return nil, nil, fmt.Errorf("recover the interrupted run's lease: %w", err)
		}
		manifest := stale.Manifest
		interrupted = &manifest
		lease, err = daemonlock.AcquireRig(acquire)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := proveRigIdle(ctx, host.rig, lease.Manifest().Resources); err != nil {
		return nil, nil, errors.Join(err, lease.Close())
	}
	return lease, interrupted, nil
}

// deputyRigAcquireConfig is the production rig lease a deputy root binds:
// its state root, database, listener, and seed root, owned by this process.
func deputyRigAcquireConfig(
	paths deputyPaths, settings loadedDeputySettings, leaseRoot, note string,
) (daemonlock.RigAcquireConfig, error) {
	currentUser, err := user.Current()
	if err != nil {
		return daemonlock.RigAcquireConfig{}, fmt.Errorf("identify rig owner user: %w", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return daemonlock.RigAcquireConfig{}, fmt.Errorf("identify rig owner host: %w", err)
	}
	return daemonlock.RigAcquireConfig{
		Owner: daemonlock.RigOwner{
			User: currentUser.Username, Host: hostname, PID: os.Getpid(), Note: note,
		},
		StateRoot: paths.StateRoot, DatabasePath: paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: leaseRoot,
	}, nil
}

// writeDeputyAcquisition writes the lease token where the driver and the
// prod-authority check read it, as rig hold's stdout did for the script.
func writeDeputyAcquisition(path string, lease *daemonlock.RigLease) error {
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(body, '\n'), 0o600)
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func withDeputyStore(
	ctx context.Context, dbPath string, settings loadedDeputySettings, fn func(*store.Store) error,
) (err error) {
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{
		ApprovedRecipes: settings.storeRecipes(),
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	return fn(st)
}

// openDeputyTaskCoverage opens the root's task runtime coverage record
// before the self-check writes this start's composition manifest. Unattended
// submission needs that manifest, so every task submitted for the run is
// saved after the record and its Stop can be proven; a task saved before a
// root's first start stays uncovered, as it would under run(). It holds the
// database daemon lock while it lists tasks and writes the record, and
// releases it, because the self-check's preflight takes the same lock. run()
// opens the same file through OpenTaskRuntimeCoverage, since the deputy
// passes it paths.StateRoot as its state directory.
func openDeputyTaskCoverage(ctx context.Context, paths deputyPaths, settings loadedDeputySettings) error {
	lock, err := daemonlock.Acquire(paths.DB)
	if err != nil {
		return fmt.Errorf("acquire database daemon lock: %w", err)
	}
	err = withDeputyStore(ctx, paths.DB, settings, func(st *store.Store) error {
		_, err := daemoncompose.OpenTaskRuntimeCoverage(ctx, st, paths.StateRoot)
		return err
	})
	return errors.Join(err, lock.Close())
}

// recordDeputyIdentities records the writer and reviewer identities a fresh
// root lacks, so auth adopt can enroll them. A recorded identity is checked,
// never rewritten: settings that disagree with the store refuse the launch.
// A Claude reviewer on its own identity is not recorded here: its
// setup-token volume and account come from auth add, so the operator enrolls
// it before the first run, and adoption reuses that enrollment (#397). A
// Claude reviewer on the writer's identity is recorded as the writer (#3173).
//
// It also refuses a root whose store holds an enabled Claude identity with a
// credential volume that the settings name as neither writer nor the
// reviewer (#2653). A writer identity the settings changed or dropped keeps
// its enrollment. No agent runs on it, since the committed tree must match
// adoption's, but the scheduled usage collection still calls the provider
// under its credential, which the operator no longer means to use.
func recordDeputyIdentities(
	ctx context.Context, st *store.Store, settings loadedDeputySettings, now func() time.Time,
) error {
	identities, err := deputyIdentities(settings)
	if err != nil {
		return err
	}
	named := map[domain.AuthIdentityID]bool{domain.AuthIdentityID(settings.AgentTree.ReviewAuthIdentity): true}
	for _, identity := range identities {
		named[identity.ID] = true
	}
	return st.Write(ctx, func(tx *store.WriteTx) error {
		recorded, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range recorded {
			if identity.Enabled && identity.Provider == domain.AuthProviderClaude && identity.Interim.AuthStoreVolume != "" &&
				!named[identity.ID] {
				return fmt.Errorf("recorded Claude auth identity %s is neither writer nor the reviewer in the settings: "+
					"name it in agent_tree, or start on a fresh root", identity.ID)
			}
		}
		for _, identity := range identities {
			stored, err := tx.GetAuthIdentity(ctx, identity.ID)
			switch {
			case err == nil:
				if !stored.SameFixedBindings(identity) {
					return fmt.Errorf("recorded auth identity %s differs from the settings", identity.ID)
				}
				continue
			case !errors.Is(err, store.ErrNotFound):
				return err
			}
			if err := tx.RecordAuthIdentity(ctx, identity, now()); err != nil {
				return err
			}
		}
		return nil
	})
}

// deputyIdentities are the writer, any second writer, and, with a Codex
// reviewer, the reviewer identities the settings bind.
func deputyIdentities(settings loadedDeputySettings) ([]domain.AuthIdentity, error) {
	writer := func(id, volume string) domain.AuthIdentity {
		return domain.AuthIdentity{
			ID: domain.AuthIdentityID(id), Provider: domain.AuthProviderClaude,
			AuthStoreMutationLease: true, Enabled: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: volume, RefreshStrategy: domain.RefreshOnDemand},
		}
	}
	identities := []domain.AuthIdentity{writer(settings.AgentTree.AuthIdentity, settings.AgentTree.AuthVolume)}
	if second := settings.AgentTree.SecondWriter; second != nil {
		identities = append(identities, writer(second.AuthIdentity, second.AuthVolume))
	}
	if settings.reviewHarness() == domain.HarnessClientCodexCLI {
		reviewSnapshot, err := filepath.EvalSymlinks(settings.Review.AuthSnapshot)
		if errors.Is(err, fs.ErrNotExist) {
			// Only enrollment creates the store: a raw login placed there would
			// be spent by the first refresh and leave the reviewer unenrolled.
			return nil, fmt.Errorf("review.auth_snapshot %s does not exist: enroll the reviewer before "+
				"the first start with freesided enroll-codex -db <root>/daemon/freeside.db -project %s "+
				"-auth-identity %s -input-root <separate login root> -input-file <login auth.json> "+
				"-auth-store-root %s -auth-store %s (docs/production-walkthrough.md, Enroll The Reviewer "+
				"Before The First Start); never put a raw codex login at that path",
				settings.Review.AuthSnapshot, settings.Repository.Project,
				settings.AgentTree.ReviewAuthIdentity, settings.Review.InputRoot, settings.Review.AuthSnapshot)
		}
		if err != nil {
			return nil, fmt.Errorf("review.auth_snapshot: %w", err)
		}
		identities = append(identities, domain.AuthIdentity{
			ID: domain.AuthIdentityID(settings.AgentTree.ReviewAuthIdentity), Provider: domain.AuthProviderOpenAI,
			AuthStoreMutationLease: true, Enabled: true,
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: reviewSnapshot, RefreshStrategy: domain.RefreshOnDemand,
				SupportsReadOnlyAuthSnapshot: true,
			},
		})
	}
	return identities, nil
}

// deputySelfCheckResult is the start-up verdict: the failed check names, in
// order, and the first one's remediation. No failed check means execution
// may be enabled.
type deputySelfCheckResult struct {
	Failed      []string
	Remediation string
}

func (r deputySelfCheckResult) passed() bool { return len(r.Failed) == 0 }

// deputyReadinessPoll is how often the deputy re-reads its project's
// readiness gate while it waits to announce it is ready for submissions.
const deputyReadinessPoll = time.Second

// watchDeputyReadiness logs the line an operator waits for before
// submitting. It means the self-check wrote the composition manifest, the
// daemon published its control address (both of which
// submit -require-composition needs), and the readiness gate admits new
// work for the deputy's project. The project's first readiness
// observation runs after the daemon serves, and until it commits the gate
// refuses new work as not yet evaluated (#3969), so the watch reads gate
// at once and then on each tick of interval. While gate refuses, it logs
// why, once for each distinct refusal; a store error is logged the same
// way and doesn't end the watch. It returns after the ready line or when
// ctx ends. A failed check logs nothing and never reads gate, since
// execution stays disabled.
func watchDeputyReadiness(
	ctx context.Context, stderr io.Writer, check deputySelfCheckResult, db string, interval time.Duration,
	gate func(context.Context) error,
) {
	if !check.passed() {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var last string
	for {
		err := gate(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			_, _ = fmt.Fprintf(stderr, "freesided deputy: ready for submissions on %s\n", db)
			return
		}
		if line := fmt.Sprintf("freesided deputy: not ready for submissions on %s yet: %v\n", db, err); line != last {
			_, _ = io.WriteString(stderr, line)
			last = line
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// deputySelfCheck adopts the agent tree and runs the composition preflight,
// in that order, as the script did. Both need the database idle and the
// listener free, so they run before the daemon opens either. An error is a
// failure to evaluate; a failed check is the result. The launch carries the
// manifest's digest only when the check passed.
func deputySelfCheck(
	ctx context.Context, host deputyHost, paths deputyPaths, settings loadedDeputySettings,
	lease *daemonlock.RigLease, authority *publish.AuthorityWriterLock, stderr io.Writer,
) (deputySelfCheckResult, deputyLaunch, error) {
	if result, ok := adoptDeputyAgentTree(ctx, host, paths, settings); !ok {
		return result, deputyLaunch{}, nil
	}
	manifest, err := composePreflight(ctx, deputyPreflightConfig(settings, paths, lease, authority), host.preflight,
		host.now(), buildVersion())
	if err != nil {
		return deputySelfCheckResult{}, deputyLaunch{}, err
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return deputySelfCheckResult{}, deputyLaunch{}, err
	}
	body = append(body, '\n')
	if err := atomicfile.WriteFile(paths.Manifest, body, 0o600); err != nil {
		return deputySelfCheckResult{}, deputyLaunch{}, err
	}
	var result deputySelfCheckResult
	for _, check := range manifest.Checks {
		if check.Status != compositionFailed {
			continue
		}
		if result.Remediation == "" {
			result.Remediation = check.Remediation
		}
		result.Failed = append(result.Failed, check.Name)
	}
	if !result.passed() {
		result.Remediation += "; the composition manifest is " + paths.Manifest
		return result, deputyLaunch{Manifest: manifest}, nil
	}
	evidence, err := publishCompositionEvidence(paths.EvidenceDir, body)
	if err != nil {
		return deputySelfCheckResult{}, deputyLaunch{}, err
	}
	_, _ = fmt.Fprintf(stderr, "freesided deputy: production composition manifest: %s\n", evidence)
	return result, deputyLaunch{ManifestDigest: submissionBytes(body).digest, Manifest: manifest}, nil
}

// adoptDeputyAgentTree runs auth adopt in-process and compares the tree it
// emits with the agent tree commit. The operator reviews and commits the
// patch; a deputy never edits the checkout. Auth adopt creates its
// credential observer from the exporter image, so an exporter the local
// container store no longer holds fails exporter_image first, naming the
// image, instead of surfacing as a failed adopt.
func adoptDeputyAgentTree(
	ctx context.Context, host deputyHost, paths deputyPaths, settings loadedDeputySettings,
) (deputySelfCheckResult, bool) {
	matches, failure := adoptAgentTree(ctx, host, paths, settings)
	switch {
	case !failure.passed():
		return failure, false
	case !matches:
		return deputySelfCheckResult{Failed: []string{"agent_tree"}, Remediation: fmt.Sprintf(
			"the agent tree at %s in %s is not the tree auth adopt emitted: "+
				"review and commit %s in that checkout, set agent_tree.commit to the new commit, and restart",
			settings.AgentTree.Commit, settings.AgentTree.Checkout, paths.Patch)}, false
	}
	return deputySelfCheckResult{}, true
}

// adoptAgentTree runs auth adopt in-process and reports whether the tree it
// emitted at paths.Patch matches agent_tree.commit. A failure is a check
// that could not run to that answer: a missing exporter, a failed adoption,
// or a comparison that did not complete. It reads only host.inspectImage
// and host.adopt, and of paths only DB, Patch, AdoptReport, AdoptLog, and
// TreeScratch, so auth prepare runs it on prod's database too.
func adoptAgentTree(
	ctx context.Context, host deputyHost, paths deputyPaths, settings loadedDeputySettings,
) (bool, deputySelfCheckResult) {
	failed := func(remediation string) (bool, deputySelfCheckResult) {
		return false, deputySelfCheckResult{Failed: []string{"agent_tree"}, Remediation: remediation}
	}
	if err := removeIfPresent(paths.Patch); err != nil {
		return failed("could not clear " + paths.Patch)
	}
	// The remediation reaches the attention card, so it carries the
	// classified evidence, not the CLI's output.
	if err := host.inspectImage(ctx, settings.Images.Exporter); err != nil {
		evidence, fix := daemoncompose.ImageStoreFailure(settings.Images.Exporter, err)
		return false, deputySelfCheckResult{
			Failed: []string{"exporter_image"}, Remediation: "images.exporter " + evidence + "; " + fix,
		}
	}
	report, err := os.OpenFile(paths.AdoptReport, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return failed("could not write " + paths.AdoptReport)
	}
	defer func() { _ = report.Close() }()
	log, err := os.OpenFile(paths.AdoptLog, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return failed("could not write " + paths.AdoptLog)
	}
	defer func() { _ = log.Close() }()
	adoptErr := runAuthAdoptCommand(ctx, deputyAdoptArgs(settings, paths), report, log, host.adopt)
	if adoptErr != nil {
		_, _ = fmt.Fprintln(log, "freesided auth adopt:", adoptErr)
	}
	if info, err := os.Stat(paths.Patch); adoptErr != nil || err != nil || info.Size() == 0 {
		return failed(fmt.Sprintf("auth adopt failed or emitted no tree patch; its report is %s and its log is %s",
			paths.AdoptReport, paths.AdoptLog))
	}
	matches, err := agentTreeMatches(ctx, paths.Patch, settings.AgentTree.Checkout, settings.AgentTree.Commit,
		paths.TreeScratch)
	if err != nil {
		_, _ = fmt.Fprintln(log, "compare agent tree:", err)
		return failed(fmt.Sprintf("could not compare %s with the agent tree checkout %s; see %s",
			paths.Patch, settings.AgentTree.Checkout, paths.AdoptLog))
	}
	return matches, deputySelfCheckResult{}
}

func deputyAdoptArgs(settings loadedDeputySettings, paths deputyPaths) []string {
	args := []string{
		"-db", paths.DB,
		"-approved-recipe", string(settings.ApprovedRecipe),
		"-auth-identity", settings.AgentTree.AuthIdentity,
		"-review-auth-identity", settings.AgentTree.ReviewAuthIdentity,
		"-cost-owner", settings.AgentTree.CostOwner,
		"-review-cost-owner", settings.AgentTree.ReviewCostOwner,
		"-claude-account", settings.AgentTree.ClaudeAccount,
		"-exporter-image", settings.Images.Exporter,
		"-review-harness", string(settings.reviewHarness()),
		"-review-model", settings.Review.Model,
		"-review-effort", string(settings.Review.Effort),
		"-terms-basis-date", settings.AgentTree.TermsBasisDate,
		"-pricing-revision", settings.AgentTree.PricingRevision,
		"-offer-not-after", settings.AgentTree.OfferNotAfter,
		"-prompt-package", settings.Prompts.PromptPackage,
		"-specification-prompt-package", settings.Prompts.SpecificationPromptPackage,
		"-remediation-prompt-package", settings.Prompts.RemediationPromptPackage,
	}
	// Adoption opens the store, so it approves what the deputy's store does.
	for _, recipe := range settings.RetainedRecipes {
		args = append(args, "-approved-recipe", string(recipe))
	}
	// A Codex reviewer's live store is under the review input root; a Claude
	// reviewer adopts its setup-token volume and takes no store root.
	if settings.reviewHarness() == domain.HarnessClientCodexCLI {
		args = append(args, "-auth-store-root", settings.Review.InputRoot)
	}
	for _, writer := range settings.writerSelections() {
		args = append(args,
			"-"+string(writer.role)+"-model", writer.selection.Model,
			"-"+string(writer.role)+"-effort", string(writer.selection.Effort))
	}
	if escalated := settings.Writers.SpecifierEscalated; escalated != nil {
		args = append(args,
			"-specifier-escalated-model", escalated.Model,
			"-specifier-escalated-effort", string(escalated.Effort))
	}
	if second := settings.AgentTree.SecondWriter; second != nil {
		args = append(args,
			"-second-auth-identity", second.AuthIdentity,
			"-second-cost-owner", second.CostOwner,
			"-second-claude-account", second.ClaudeAccount)
	}
	if settings.Judgment.Model != "" {
		args = append(args,
			"-judgment-model", settings.Judgment.Model,
			"-judgment-effort", string(settings.Judgment.Effort),
			"-judgment-publication-author-prompt", settings.Judgment.PublicationAuthorPrompt)
	}
	return append(args, "-patch", paths.Patch)
}

// deputyAgentTreePaths are the policy paths auth adopt writes.
var deputyAgentTreePaths = []string{"policy/agents", "policy/fragments", "policy/lineup", "policy/agents.lock"}

// agentTreeMatches applies patch to an empty scratch repository and compares
// the resulting tree entries under the policy paths with commit's. Git runs
// with no operator configuration, so a whitespace or line-ending setting
// cannot change the bytes compared. A commit the checkout lacks compares as
// a mismatch, not an error, because the remedy is the same: commit the tree.
func agentTreeMatches(ctx context.Context, patch, checkout, commit, scratch string) (bool, error) {
	const limit = 1 << 20
	format, err := runPreflightAuthorGit(ctx, checkout, limit, "rev-parse", "--show-object-format")
	if err != nil {
		return false, fmt.Errorf("read the checkout's object format: %w", err)
	}
	if err := os.RemoveAll(scratch); err != nil {
		return false, err
	}
	if _, err := runPreflightAuthorGit(ctx, filepath.Dir(scratch), limit,
		"init", "-q", "--object-format="+strings.TrimSpace(string(format)), scratch); err != nil {
		return false, fmt.Errorf("create the scratch repository: %w", err)
	}
	if _, err := runPreflightAuthorGit(ctx, scratch, limit, "apply", "--index", patch); err != nil {
		return false, fmt.Errorf("apply the emitted patch: %w", err)
	}
	emitted, err := runPreflightAuthorGit(ctx, scratch, limit, "write-tree")
	if err != nil {
		return false, fmt.Errorf("write the emitted tree: %w", err)
	}
	want, err := runPreflightAuthorGit(ctx, scratch, limit,
		append([]string{"ls-tree", strings.TrimSpace(string(emitted)), "--"}, deputyAgentTreePaths...)...)
	if err != nil {
		return false, fmt.Errorf("list the emitted tree: %w", err)
	}
	have, err := runPreflightAuthorGit(ctx, checkout, limit,
		append([]string{"ls-tree", commit, "--"}, deputyAgentTreePaths...)...)
	if err != nil {
		return false, nil
	}
	return bytes.Equal(want, have), nil
}

// deputyPreflightConfig composes the run, not one submission: submit binds
// each submission to this manifest.
func deputyPreflightConfig(
	settings loadedDeputySettings, paths deputyPaths, lease *daemonlock.RigLease,
	authority *publish.AuthorityWriterLock,
) preflightConfig {
	cfg := preflightConfig{
		AuthorityLock: authority,
		RigTokenFile:  paths.Acquisition,
		ServerURL:     "http://" + lease.Manifest().Resources.ListenAddress,
		ContainerBin:  deputyContainerBin,
		AgentImage:    settings.Images.Agent, ExporterImage: settings.Images.Exporter,
		ReviewImage: settings.Images.Review,
		Repo:        settings.Repository.Repo, RepositoryCheckout: settings.Repository.Checkout,
		RepositoryID: settings.Repository.RepositoryID,
		BaseRef:      settings.Repository.BaseRef, BaseSHA: settings.Repository.BaseSHA,
		ApprovedRecipe: settings.ApprovedRecipe, RetainedRecipes: slices.Clone(settings.RetainedRecipes),
		AgentTreeCheckout: settings.AgentTree.Checkout, AgentTreeCommit: settings.AgentTree.Commit,
		AuthVolume:      settings.AgentTree.AuthVolume,
		ReviewInputRoot: settings.Review.InputRoot, ReviewAuthMode: settings.Review.AuthMode,
		ReviewAuthSnapshot: settings.Review.AuthSnapshot, ReviewInstructions: settings.Review.Instructions,
		PublicationStateDir:       settings.Prod.AppStateDir,
		PublicationCredentialsDir: settings.Prod.AppCredentialsDir,
		ReviewWorkspaceSizeMB:     unattendedReviewWorkspaceSizeMB,
		ProjectID:                 settings.Repository.Project,
		BuildProxy:                settings.Build.Proxy,
		AllowedPaths:              settings.Repository.AllowedPaths,
		Launch:                    true,
		SettingsDigest:            settings.Digest,
	}
	if second := settings.AgentTree.SecondWriter; second != nil {
		cfg.SecondAuthIdentityID = domain.AuthIdentityID(second.AuthIdentity)
		cfg.SecondAuthVolume = second.AuthVolume
	}
	cfg.Judgments = deputyJudgments(settings, "")
	return cfg
}

func deputyJudgments(settings loadedDeputySettings, expectedDigest string) daemoncompose.JudgmentConfig {
	if settings.Judgment.ClaudeBin == "" {
		return daemoncompose.JudgmentConfig{}
	}
	return daemoncompose.JudgmentConfig{
		CLI:                     claudeinference.Config{Binary: settings.Judgment.ClaudeBin, SHA256: settings.Judgment.ClaudeSHA256},
		PublicationAuthorPrompt: settings.Judgment.PublicationAuthorPrompt,
		ExpectedDigest:          expectedDigest,
	}
}

// publishCompositionEvidence keeps a content-addressed, no-clobber copy of a
// passing manifest under the state root, as the script did: an exact replay
// converges on the same bytes, and different inputs can never replace
// earlier acceptance evidence.
func publishCompositionEvidence(dir string, body []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	digest := contentaddr.Hex(contentaddr.Sum(body))
	path := filepath.Join(dir, digest+".json")
	if err := atomicfile.WriteFileNoReplace(path, body, 0o600); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("publish composition evidence: %w", err)
	}
	existing, err := os.ReadFile(path) //nolint:gosec // G304: the deputy's own content-addressed evidence path
	if err != nil {
		return "", fmt.Errorf("read composition evidence: %w", err)
	}
	if !bytes.Equal(existing, body) {
		return "", fmt.Errorf("composition evidence collision at %s", path)
	}
	return path, nil
}

// deputyDaemonConfig maps the settings onto the daemon configuration the
// script's flags built. A failed self-check, a launch with no manifest
// digest, leaves the driver unset, so the daemon serves pairing and state
// and runs no agent. Either way the daemon holds the launch, so it binds
// new work to it.
func deputyDaemonConfig(
	settings loadedDeputySettings, paths deputyPaths, launch deputyLaunch, logger *slog.Logger,
) config {
	cfg := config{
		Environment:                deputyEnvironment,
		ManualSubmissionConfigPath: settings.ManualSubmissionConfig,
		MemoryBudgetMiB:            settings.MemoryBudgetMiB,
		DBPath:                     paths.DB, StateDir: paths.StateRoot,
		ListenAddr: settings.Listen, NtfyURL: defaultNtfyURL, ReconcileInterval: defaultReconcileInterval,
		DoctorInterval:            defaultDoctorInterval,
		SchedulerInterval:         defaultSchedulerInterval,
		AttentionDeliveryInterval: defaultAttentionDeliveryInterval,
		ApprovedRecipes:           settings.storeRecipes(),
		Logger:                    logger,
		DeputyLaunch:              &launch,
	}
	if launch.ManifestDigest == "" {
		return cfg
	}
	claudeConfig := deputyClaudeDriverConfig(settings, paths, launch.Manifest.JudgmentConfigurationDigest)
	cfg.Claude = &claudeConfig
	return cfg
}

func deputyClaudeDriverConfig(
	settings loadedDeputySettings, paths deputyPaths, judgmentDigest string,
) daemoncompose.ClaudeDriverConfig {
	return daemoncompose.NewClaudeDriverConfig(settings.runSettings(deputyContainerBin), daemoncompose.RunLaunch{
		StateDir: paths.StateRoot, RigTokenFile: paths.Acquisition,
		AppStateDir: settings.Prod.AppStateDir, AppCredentialsDir: settings.Prod.AppCredentialsDir,
		ListenPort: listenPort(settings.Listen), JudgmentDigest: judgmentDigest,
		ProviderEndpoints:     []string{unattendedProviderEndpoints},
		ReviewWorkspaceSizeMB: unattendedReviewWorkspaceSizeMB,
		RunConformance:        true,
		OperatingMode:         domain.ModeUnattended,
		Build:                 buildVersion(),
	})
}

// checkDeputyDaemonSettings refuses known startup failures before any lease,
// credential adoption, or passing evidence. Startup still revalidates mutable
// files and addresses when it uses them. It also refuses a configuration
// whose writers could never be admitted.
func checkDeputyDaemonSettings(
	settings loadedDeputySettings, paths deputyPaths, tailscaleIPs func() ([]netip.Addr, error),
) error {
	if _, err := loadManualSubmissionConfig(settings.ManualSubmissionConfig); err != nil {
		return fmt.Errorf("settings: manual_submission_config: %w", err)
	}
	if _, err := daemonshell.ResolveListenAddress(settings.Listen, tailscaleIPs); err != nil {
		return fmt.Errorf("settings: listen: %w", err)
	}
	if err := checkDeputyWriterBackend(settings); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	cfg := deputyClaudeDriverConfig(settings, paths, "")
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("settings: Claude configuration: %w", err)
	}
	if _, err := daemoncompose.ReadPromptPackages(cfg); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}

// checkDeputyWriterBackend refuses a project whose writer class resolves to
// the cordon when the deputy configures neither a local cordon nor a named
// host launcher. Without one, a run passes startup, spends a specification,
// and then holds every writer under backend_not_conformant. It judges the
// project's class alone: a task's own warded requirement isn't known here.
// Deputy settings always name images.agent, so hasImage is true.
func checkDeputyWriterBackend(settings loadedDeputySettings) error {
	var project *domain.RunnerBackendClass
	if settings.Repository.WriterClass != "" {
		project = &settings.Repository.WriterClass
	}
	class, err := domain.ResolveWriterClass(project, nil, true)
	if err != nil {
		return fmt.Errorf("repository.writer_class: %w", err)
	}
	if class == domain.BackendCordonedHostProcess && settings.Cordon == nil && settings.ExecutionHostLauncher == nil {
		return fmt.Errorf("repository.writer_class resolves to %s, but no cordoned backend is configured: "+
			"set repository.writer_class to %s, or configure cordon or execution_host_launcher "+
			"(a configured backend's conformance proof is still checked at start)",
			domain.BackendCordonedHostProcess, domain.BackendFreshVMReadOnlyVolumeHandoff)
	}
	return nil
}

// convergeDeputyPreflightCard keeps one open card for a failed start-up
// check: earlier deputy preflight cards are resolved, and a failure files a
// new one naming what failed now.
func convergeDeputyPreflightCard(
	ctx context.Context, st *store.Store, check deputySelfCheckResult, now func() time.Time,
) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		for _, item := range items {
			if !strings.HasPrefix(string(item.ID), deputyPreflightItemPrefix) {
				continue
			}
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, now().UTC(),
				"Resolved when the deputy's start-up checks ran again.", nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		if check.passed() {
			return nil
		}
		return putDeputyCard(ctx, tx, deputyPreflightItemPrefix, domain.HealthPostureBlocking,
			domain.HealthDiagnostic{Code: deputyPreflightFailedCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission},
			fmt.Sprintf("The deputy's start-up checks failed, so agent execution stays disabled: %s. %s. "+
				"This card closes on the next deputy start whose start-up checks pass; Acknowledge leaves it open.",
				strings.Join(check.Failed, ", "), check.Remediation), now)
	})
}

// fileDeputyInterruptedCard records a previous deputy on this root that
// ended without releasing its lease, which is how a dead deputy is noticed.
func fileDeputyInterruptedCard(
	ctx context.Context, st *store.Store, interrupted daemonlock.RigManifest, now func() time.Time,
) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		return putDeputyCard(ctx, tx, deputyInterruptedItemPrefix, domain.HealthPostureAdvisory,
			domain.HealthDiagnostic{Code: "deputy_run_interrupted", Impairs: domain.ImpairedCapabilityNone},
			fmt.Sprintf("A previous deputy run on this root (%s@%s pid %d, started %s) ended without releasing "+
				"the production rig lease. This start recovered the lease and removed the run's recorded "+
				"containers, volumes, and networks; its tasks resume or fail on their own records.",
				interrupted.Owner.User, interrupted.Owner.Host, interrupted.Owner.PID,
				interrupted.AcquiredAt.Format(time.RFC3339)), now)
	})
}

func putDeputyCard(
	ctx context.Context, tx *store.WriteTx, prefix string, posture domain.HealthPosture,
	diagnostic domain.HealthDiagnostic, reason string, now func() time.Time,
) error {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return err
	}
	createdAt := now().UTC()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%d", prefix, state.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic:  &diagnostic,
		DisplayNames:      names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}
