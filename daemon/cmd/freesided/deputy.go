package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	deputyEnvironment         = environmentEphemeral
	deputyContainerBin        = "container"
	deputyPreflightItemPrefix = "system-health-deputy-preflight-"
	deputyReadinessPoll       = time.Second
)

var errDeputyUsage = errors.New("usage")

type deputyHost struct {
	now            func() time.Time
	tailscaleIPs   func() ([]netip.Addr, error)
	accountHome    func() (string, error)
	physicalMemory func() (uint64, error)
	prodExecution  func(context.Context, string) (executionMode, bool, error)
}

func productionDeputyHost() deputyHost {
	return deputyHost{
		now:            func() time.Time { return time.Now().UTC() },
		tailscaleIPs:   daemonshell.ReadTailscaleIPs,
		accountHome:    currentAccountHome,
		physicalMemory: physicalMemoryBytes,
		prodExecution:  newProductionPreflightEnvironment().ProdExecution,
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

func runDeputy(
	ctx context.Context, stop func(), args []string, stdout, stderr io.Writer, host deputyHost,
) error {
	flags := flag.NewFlagSet("freesided deputy", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "standing deputy root; execution settings come from <root>/daemon/freeside.db (required)")
	listen := flags.String("listen", "", "signet listener address (loopback or Tailscale-owned address only; required)")
	prodDaemon := flags.String("prod-daemon", "", "installed prod freesided whose publication formats this build must match (required)")
	memoryBudget := flags.Int("memory-budget-mib", 0,
		"memory budget in MiB every container launch reserves against; defaults to half of physical memory, as prod does")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errDeputyUsage, err)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%w: unexpected positional arguments: %v", errDeputyUsage, flags.Args())
	}
	if *root == "" || !filepath.IsAbs(*root) {
		return fmt.Errorf("%w: -root must name an absolute directory", errDeputyUsage)
	}
	if *listen == "" {
		return fmt.Errorf("%w: -listen is required", errDeputyUsage)
	}
	if *prodDaemon == "" || !filepath.IsAbs(*prodDaemon) {
		return fmt.Errorf("%w: -prod-daemon must name an absolute path", errDeputyUsage)
	}
	if host.now == nil {
		host.now = func() time.Time { return time.Now().UTC() }
	}
	if host.tailscaleIPs == nil {
		host.tailscaleIPs = daemonshell.ReadTailscaleIPs
	}
	if host.accountHome == nil {
		host.accountHome = currentAccountHome
	}
	if host.physicalMemory == nil {
		host.physicalMemory = physicalMemoryBytes
	}
	if host.prodExecution == nil {
		host.prodExecution = newProductionPreflightEnvironment().ProdExecution
	}
	if _, err := daemonshell.ResolveListenAddress(*listen, host.tailscaleIPs); err != nil {
		return fmt.Errorf("%w: -listen: %w", errDeputyUsage, err)
	}
	memoryBudgetMiB, err := resolveMemoryBudget(environmentProd, true, *memoryBudget, host.physicalMemory)
	if err != nil {
		return fmt.Errorf("%w: %w", errDeputyUsage, err)
	}
	_, _ = fmt.Fprintf(stderr, "freesided deputy: build %s\n", buildVersion())

	canonicalStateRoot, err := filepath.EvalSymlinks(filepath.Join(*root, "daemon"))
	if err != nil {
		return err
	}
	dbPath := filepath.Join(canonicalStateRoot, "freeside.db")
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	accountHome, err := host.accountHome()
	if err != nil {
		return err
	}
	prodRoot := supervisedRoots(home)[environmentProd]
	appStateDir := filepath.Join(prodRoot, "daemon")
	appCredentialsDir := filepath.Join(prodRoot, "credentials")
	envPaths := environmentPaths{
		DB: dbPath, StateDir: canonicalStateRoot,
		PublicationStateDir: appStateDir, PublicationCredentialsDir: appCredentialsDir,
		ProdAppAuthority: true,
	}
	for _, h := range []string{home, accountHome} {
		if err := checkEnvironment(deputyEnvironment, h, envPaths, *listen); err != nil {
			return err
		}
	}

	authority, err := acquireAppAuthority(appStateDir)
	if err != nil {
		return err
	}
	defer func() { _ = authority.Close() }()
	if err := checkDeputyProdAppAuthority(
		ctx, deputyEnvironment, home, accountHome, appStateDir, *prodDaemon, authority, host.prodExecution,
	); err != nil {
		return err
	}
	if err := prepareDeputyStore(ctx, dbPath, canonicalStateRoot, home, accountHome, *listen, host.now); err != nil {
		return err
	}

	logger, err := newLogger(stderr, defaultLogLevel)
	if err != nil {
		return err
	}
	daemonConfig := deputyDaemonConfig(dbPath, canonicalStateRoot, prodRoot, *listen, memoryBudgetMiB, authority, logger)
	daemonConfig.startedAt = time.Now()
	watch := func(attempt servingAttempt) {
		h := attempt.daemon
		if h.Workflow != nil && h.ProjectReadinessGate != nil {
			h.Go(func() {
				watchDeputyReadiness(attempt.ctx, stderr, dbPath, deputyReadinessPoll, func(ctx context.Context) error {
					return checkDeputyProjectsReady(ctx, h.Store, h.ProjectReadinessGate)
				})
			})
		}
	}
	first, err := startServingAttempt(ctx, stop, daemonConfig)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(first.daemon.Readiness()); err != nil {
		stop()
		return errors.Join(err, first.daemon.Close())
	}
	reportDeputyPairing(stderr, canonicalStateRoot, first.daemon.Readiness())
	watch(first)
	return serveRecovering(ctx, first, installedContainerCLIRecheck, func() (servingAttempt, error) {
		attempt, err := startServingAttempt(ctx, stop, daemonConfig)
		if err == nil {
			watch(attempt)
		}
		return attempt, err
	})
}

func deputyDaemonConfig(
	dbPath, stateRoot, prodRoot, listenAddr string, memoryBudgetMiB int,
	authority *publish.AuthorityWriterLock, logger *slog.Logger,
) config {
	return config{
		Environment:               deputyEnvironment,
		MemoryBudgetMiB:           memoryBudgetMiB,
		DBPath:                    dbPath,
		StateDir:                  stateRoot,
		ListenAddr:                listenAddr,
		NtfyURL:                   defaultNtfyURL,
		ReconcileInterval:         defaultReconcileInterval,
		ReconcileIdleInterval:     defaultReconcileIdleInterval,
		DoctorInterval:            defaultDoctorInterval,
		SchedulerInterval:         defaultSchedulerInterval,
		AttentionDeliveryInterval: defaultAttentionDeliveryInterval,
		Logger:                    logger,
		AuthorityLock:             authority,
		StoredExecution:           storedExecution(prodRoot, stateRoot, listenAddr, logger),
	}
}

func prepareDeputyStore(
	ctx context.Context, dbPath, stateRoot, home, accountHome, listen string, now func() time.Time,
) (err error) {
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		return fmt.Errorf("acquire database daemon lock: %w", err)
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	if err := checkStoredReviewInputRoot(ctx, st, home, accountHome, listen); err != nil {
		return err
	}
	if _, err := daemoncompose.OpenTaskRuntimeCoverage(ctx, st, stateRoot); err != nil {
		return err
	}
	return concludeDeputyPreflightCards(ctx, st, now)
}

func checkStoredReviewInputRoot(ctx context.Context, st *store.Store, home, accountHome, listen string) error {
	var reviewInputRoot string
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		record, err := tx.InstanceSettingsRecord(ctx)
		if err != nil {
			return err
		}
		for _, section := range record.Sections {
			if section.Section != domain.InstanceSectionReview {
				continue
			}
			decoded, _, err := domain.DecodeInstanceSection(domain.InstanceSectionReview, section.Value)
			if err == nil {
				reviewInputRoot = decoded.Review.InputRoot
			}
			break
		}
		return nil
	}); err != nil {
		return err
	}
	if reviewInputRoot == "" {
		return nil
	}
	paths := environmentPaths{ReviewInputRoot: reviewInputRoot}
	for _, h := range []string{home, accountHome} {
		if err := checkEnvironment(deputyEnvironment, h, paths, listen); err != nil {
			return err
		}
	}
	return nil
}

func concludeDeputyPreflightCards(ctx context.Context, st *store.Store, now func() time.Time) error {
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
				"Resolved when the deputy started on stored settings.", nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	})
}

func checkDeputyProjectsReady(
	ctx context.Context, st *store.Store, gate engine.ProjectReadinessGate,
) error {
	return st.Read(ctx, func(tx *store.ReadTx) error {
		projects, err := tx.SettingsProjects(ctx)
		if err != nil {
			return err
		}
		var enabled []domain.ProjectID
		for _, project := range slices.Sorted(slices.Values(projects)) {
			record, err := tx.ProjectSettingsRecord(ctx, project)
			if err != nil {
				return err
			}
			if on, err := record.Enabled(); err == nil && on {
				enabled = append(enabled, project)
			}
		}
		for _, project := range enabled {
			if err := gate(ctx, tx, project); err != nil {
				return err
			}
		}
		return nil
	})
}

func reportDeputyPairing(stderr io.Writer, stateRoot string, ready daemonshell.Readiness) {
	executable, err := os.Executable()
	if err != nil {
		executable = "freesided"
	}
	_, _ = fmt.Fprintf(stderr, "freesided deputy: startup pairing code expires %s; for a new code run: %s pairing-code -state-dir %s\n",
		ready.ExpiresAt.Format(time.RFC3339), executable, stateRoot)
}

func watchDeputyReadiness(
	ctx context.Context, stderr io.Writer, db string, interval time.Duration,
	gate func(context.Context) error,
) {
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
