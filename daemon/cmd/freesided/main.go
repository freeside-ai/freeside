package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const defaultReconcileInterval = 100 * time.Millisecond

const defaultReconcileIdleInterval = time.Second

const defaultNtfyURL = "https://ntfy.sh"

const defaultDoctorInterval = 24 * time.Hour

const defaultSchedulerInterval = time.Second

const defaultAttentionDeliveryInterval = 5 * time.Second

type repositoryIDFlag struct {
	value *int64
}

func (f *repositoryIDFlag) Set(value string) error {
	repositoryID, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fmt.Errorf("parse repository ID %q: %w", value, err)
	}
	if repositoryID <= 0 {
		return fmt.Errorf("repository ID must be positive, got %d", repositoryID)
	}
	f.value = &repositoryID
	return nil
}

func (f *repositoryIDFlag) String() string {
	if f.value == nil {
		return ""
	}
	return strconv.FormatInt(*f.value, 10)
}

func (f *repositoryIDFlag) Value() *int64 {
	if f.value == nil {
		return nil
	}
	value := *f.value
	return &value
}

func currentAccountHome() (string, error) {
	account, err := user.Current()
	if err != nil {
		return "", err
	}
	if account.HomeDir == "" {
		return "", errors.New("current account has no home directory")
	}
	return account.HomeDir, nil
}

type reviewFlagValues struct {
	Image, InputRoot, AuthMode, AuthSnapshot, Instructions string
	WorkspaceSizeMB                                        int64
	ShadowImage, ShadowAuthSnapshot                        string
	ShadowWorkspaceSizeMB                                  int64
	ShadowRate                                             float64
}

func reviewFlags(flags *flag.FlagSet, v *reviewFlagValues) {
	flags.StringVar(&v.Image, "review-image", "", "digest-pinned review image for the reviewer line's harness")
	flags.StringVar(&v.InputRoot, "review-input-root", "", "private root containing review auth and instruction snapshots")
	flags.StringVar(&v.AuthMode, "review-auth-mode", "", "review auth mode: subscription or api_key (Codex), setup_token (Claude)")
	flags.StringVar(&v.AuthSnapshot, "review-auth-snapshot", "", "reviewer credential snapshot under review-input-root (Codex auth.json or Claude setup token)")
	flags.StringVar(&v.Instructions, "review-instructions", "", "operator-host review instruction source snapshotted with explicit absence")
	flags.Int64Var(&v.WorkspaceSizeMB, "review-workspace-size-mb", 8192, "review workspace volume size")
	flags.StringVar(&v.ShadowImage, "shadow-review-image", "", "digest-pinned Claude shadow review image (enables the shadow arm)")
	flags.StringVar(&v.ShadowAuthSnapshot, "shadow-review-auth-snapshot", "", "Claude setup-token snapshot under review-input-root")
	flags.Int64Var(&v.ShadowWorkspaceSizeMB, "shadow-review-workspace-size-mb", 8192, "Claude shadow review workspace volume size")
	flags.Float64Var(&v.ShadowRate, "shadow-review-rate", 0.2, "fallback Claude shadow review sampling rate in [0,1]")
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "setup":
			runSetupMain(os.Args[2:])
			return
		case "onboard":
			runOnboardMain(os.Args[2:])
			return
		case "doctor":
			runDoctorMain(os.Args[2:])
			return
		case "preflight":
			runPreflightMain(os.Args[2:])
			return
		case "submit":
			runSubmitMain(os.Args[2:])
			return
		case "reattempt":
			runReattemptMain(os.Args[2:])
			return
		case "abandon":
			runAbandonMain(os.Args[2:])
			return
		case "stop":
			runStopMain(os.Args[2:])
			return
		case "message":
			runMessageMain(os.Args[2:])
			return
		case "drain":
			runDrainMain(os.Args[2:])
			return
		case "execution":
			runExecutionMain(os.Args[2:])
			return
		case "raise-item":
			runRaiseItemMain(os.Args[2:])
			return
		case "resume":
			runResumeMain(os.Args[2:])
			return
		case "follow":
			runFollowMain(os.Args[2:])
			return
		case "inspect":
			runInspectMain(os.Args[2:])
			return
		case "perf":
			runPerfMain(os.Args[2:])
			return
		case "pairing-code":
			runPairingCodeMain(os.Args[2:])
			return
		case "notify-test":
			runNotifyTestMain(os.Args[2:])
			return
		case "renew-codex":
			runRenewCodexMain(os.Args[2:])
			return
		case "enroll-codex":
			runEnrollCodexMain(os.Args[2:])
			return
		case "approve-shadow-review":
			runApproveShadowReviewMain(os.Args[2:])
			return
		case "auth":
			runAuthMain(os.Args[2:])
			return
		case "set-pool-limit":
			runSetPoolLimitMain(os.Args[2:])
			return
		case "set-memory-budget":
			runSetMemoryBudgetMain(os.Args[2:])
			return
		case "release-verification-memory":
			runReleaseVerificationMemoryMain(os.Args[2:])
			return
		case "check-host":
			runCheckHostMain(os.Args[2:])
			return
		case "release-daemon-memory":
			runReleaseDaemonMemoryMain(os.Args[2:])
			return
		case "task-line":
			runTaskLineMain(os.Args[2:])
			return
		case "task-execution-mode":
			runTaskExecutionModeMain(os.Args[2:])
			return
		case "task-slot-verification":
			runTaskSlotVerificationMain(os.Args[2:])
			return
		case "execution-host":
			runExecutionHostMain(os.Args[2:])
			return
		case "execution-host-count":
			runExecutionHostCountMain(os.Args[2:])
			return
		case "routing":
			runRoutingMain(os.Args[2:])
			return
		case "settings":
			runSettingsMain(os.Args[2:])
			return
		case "rig":
			runRigMain(os.Args[2:])
			return
		case "macverify":
			runMacverifyMain(os.Args[2:])
			return
		case "cordon":
			os.Exit(cordonhost.Main(os.Args[2:], launcherBuildName()))
		case "commit-plan":
			runCommitPlanMain(os.Args[2:])
			return
		case "deputy":
			runDeputyMain(os.Args[2:])
			return
		case "prelaunch":
			runPrelaunchMain(os.Args[2:])
			return
		case "check-submission":
			runCheckSubmissionMain(os.Args[2:])
			return
		case "probe-lineup":
			runProbeLineupMain(os.Args[2:])
			return
		case "comprehension":
			runComprehensionMain(os.Args[2:])
			return
		case "cause-counts":
			runCauseCountsMain(os.Args[2:])
			return
		case "ready-share":
			runReadyShareMain(os.Args[2:])
			return
		case "snapshot":
			runSnapshotMain(os.Args[2:])
			return
		case "check-database":
			runCheckDatabaseMain(os.Args[2:])
			return
		case "undo-update":
			runUndoUpdateMain(os.Args[2:])
			return
		case "publication-formats":
			runPublicationFormatsMain(os.Args[2:])
			return
		case "swift-cache":
			runSwiftCacheMain(os.Args[2:])
			return
		case "go-cache":
			runGoCacheMain(os.Args[2:])
			return
		case "project-image-registry":
			runProjectImageRegistryMain(os.Args[2:])
			return
		}
	}
	flags := flag.NewFlagSet("freesided", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dbPath := flags.String("db", "", "SQLite database path (required; created if absent)")
	manualSubmissionConfigPath := flags.String("manual-submission-config", "", "operator JSON project policies for new client tasks (loaded once at startup)")
	driverDir := flags.String("fake-driver-dir", "", "permanent fake StageDriver state directory (defaults beside -db)")
	listenAddr := flags.String("listen", "127.0.0.1:0", "signet listener address (loopback or Tailscale-owned address only; a Tailscale address also opens 127.0.0.1 at the same port for same-host clients)")
	ntfyURL := flags.String("ntfy-url", defaultNtfyURL, "ntfy server URL for device notifications")
	logLevel := flags.String("log-level", defaultLogLevel,
		"loop log severity: debug, info, warn, or error (debug adds a record per loop iteration)")
	interval := flags.Duration("reconcile-interval", defaultReconcileInterval, "workflow reconciliation interval")
	idleInterval := flags.Duration("reconcile-idle-interval", defaultReconcileIdleInterval, "workflow reconciliation idle fallback interval")
	publicationStateDir := flags.String("publication-state-dir", "", "GitHub App authority state directory")
	publicationCredentialsDir := flags.String("publication-credentials-dir", "", "GitHub App credential directory")
	driverMode := flags.String("driver", "disabled",
		"execution: disabled (setup only), fake (explicit demo), claude (real agents), "+
			"or scenario (a scripted run on the production pipeline; ephemeral only)")
	scenarioName := flags.String("scenario", "", "with -driver scenario: the scenario to play (see -list-scenarios)")
	listScenariosOnly := flags.Bool("list-scenarios", false, "print the scenarios -driver scenario plays, one per line, and exit")
	var judgmentsConfig daemoncompose.JudgmentConfig
	judgmentFlags(flags, &judgmentsConfig)
	flags.StringVar(&judgmentsConfig.ExpectedDigest, "judgment-configuration-digest", "", "required preflight digest when subscription judgments are enabled")
	seedWalkingSkeleton := flags.Bool("seed-walking-skeleton", false,
		"seed the 1A.0 walking-skeleton demo run under the fake driver (off by default so a production store stays empty, #1127)")
	seedFixture := flags.String("seed-fixture", "",
		"load a named development fixture into an empty ephemeral store (requires -driver disabled): representative")
	agentImage := flags.String("agent-image", "", "digest-pinned Claude agent image")
	exporterImage := flags.String("exporter-image", "", "digest-pinned export helper image")
	containerBin := flags.String("container-bin", "container", "Apple container CLI path")
	seedRoot := flags.String("seed-root", "", "daemon-owned exact-base checkout root")
	baseBuildRef := flags.String("base-build-ref", "",
		"local tag of the approved agent base image; enables rebuilding a project image "+
			"when a candidate changes its dependencies within the project's declared policy")
	buildProxy := flags.String("build-proxy", "",
		"with -base-build-ref: build-only HTTP proxy URL without credentials, overriding the managed build proxy")
	var buildDNS repeatedStringFlag
	flags.Var(&buildDNS, "build-dns", "with -base-build-ref: build DNS server; repeatable")
	writerStopTimeout := flags.Duration("writer-stop-timeout", 0,
		"max time the implementation writer container may run before it must reach stopped; 0 uses the ward default (10m)")
	writerStallInterval := flags.Duration("writer-stall-interval", 0,
		"time a running writer may go without a provider response before an advisory invocation_stalled notice is raised; "+
			"never changes -writer-stop-timeout; 0 uses the ward default (5m)")
	stateDir := flags.String("state-dir", "", "production driver state directory")
	rigTokenFile := flags.String("rig-token-file", "", "production rig acquisition file (optional)")
	providerEndpoints := flags.String("provider-endpoints", "api.anthropic.com:443", "comma-separated provider host:port allowlist")
	promptPackage := flags.String("prompt-package", "", "trusted prompt-package file (ingested into the artifact store at startup)")
	specificationPromptPackage := flags.String("specification-prompt-package", "", "trusted specifier prompt-package file (ingested into the artifact store at startup)")
	remediationPromptPackage := flags.String("remediation-prompt-package", "", "trusted remediator prompt-package file (ingested into the artifact store at startup)")
	vendorInstructions := flags.String("vendor-instructions", "", "host vendor-instruction file (CLAUDE.md)")
	repo := flags.String("repo", "", "managed owner/name repository")
	baseRef := flags.String("base-ref", "", "managed repository base branch")
	handBackLabel := flags.String("hand-back-label", "",
		"label the landing batch puts on a pull request it hands back; Freeside reworks such a pull request (empty: off)")
	allowedPaths := flags.String("allowed-paths", "", "comma-separated candidate path allowlist (required in claude driver mode)")
	var review reviewFlagValues
	reviewFlags(flags, &review)
	agentTree := flags.String("agent-tree", "",
		"local checkout holding the admitted-agent tree under policy/; its lineup selects the agent and identity every role runs under (required in claude driver mode)")
	agentTreeCommit := flags.String("agent-tree-commit", "",
		"exact commit of -agent-tree whose tree is read; the working tree is never read")
	runConformance := flags.Bool("run-conformance", false,
		"run and durably record the full ward suite for this exact Claude configuration before admission")
	hostVerification := macverifyExecutorFlags(flags)
	cordonBackend := cordon.BackendFlags(flags)
	executionHostLauncherSocket := flags.String("execution-host-launcher-socket", "",
		"with -driver claude: absolute path of the host launcher's socket on every named execution host, "+
			"where the fleet installs it; empty (default) reaches no named host")
	operatingMode := flags.String(
		"operating-mode", string(domain.ModeAttendedDev),
		"operating mode: attended_dev (default) or unattended")
	environmentFlag := flags.String("environment", string(defaultEnvironment),
		"environment tier: prod, dev, or ephemeral (default; refuses supervised roots and ports)")
	memoryBudget := flags.Int("memory-budget-mib", 0,
		"memory budget in MiB every container launch reserves against; prod defaults to half of physical memory, and dev or ephemeral requires it with -driver claude")
	prodAppAuthority := flags.Bool("prod-app-authority", false,
		"ephemeral only: use prod's own App directories as -publication-state-dir and -publication-credentials-dir while holding the production rig lease (-rig-token-file)")
	prodDaemon := flags.String("prod-daemon", "",
		"with -prod-app-authority: the installed prod freesided whose publication formats this build must match")
	doctorInterval := flags.Duration(
		"doctor-interval", defaultDoctorInterval,
		"scheduled operational-health cadence in production driver mode")
	schedulerInterval := flags.Duration(
		"scheduler-interval", defaultSchedulerInterval,
		"durable-scheduler due-scan tick in production driver mode")
	attentionDeliveryInterval := flags.Duration(
		"attention-delivery-interval", defaultAttentionDeliveryInterval,
		"fallback cadence for sending the notifications owed to paired devices; the sender also runs after each store change (0 turns the sender off)")
	approvedRecipes := digestSetFlag{}
	flags.Var(&approvedRecipes, "approved-recipe",
		"approved verification-recipe digest for persistence and doctor (repeatable)")
	var repositoryID repositoryIDFlag
	flags.Var(&repositoryID, "repository-id", "canonical numeric identity of the managed repository")
	var backupEncryptionWaiverRepositoryID repositoryIDFlag
	flags.Var(&backupEncryptionWaiverRepositoryID, "backup-encryption-waiver-repository-id",
		"retired Phase 1A.2 option; encrypted-checkpoint builds reject every supplied value")
	flightRecorderFlag := flags.Bool("flight-recorder", false,
		"enable runtime/trace.FlightRecorder (default on in dev and ephemeral, off in prod)")
	if err := flags.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	flightRecorderSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "flight-recorder" {
			flightRecorderSet = true
		}
	})
	if *listScenariosOnly {
		if err := daemoncompose.ListScenarios(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(1)
		}
		return
	}
	logger, err := newLogger(os.Stderr, *logLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(2)
	}
	env, err := parseEnvironment(*environmentFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(2)
	}
	execution := executionMode(*driverMode)
	if !execution.valid() {
		fmt.Fprintf(os.Stderr, "freesided: -driver %q is not disabled, fake, claude, or scenario\n", *driverMode)
		os.Exit(2)
	}
	memoryBudgetMiB, err := resolveMemoryBudget(env, execution == executionClaude, *memoryBudget, physicalMemoryBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(2)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(2)
	}
	paths := environmentPaths{
		DB:                        *dbPath,
		StateDir:                  *stateDir,
		PublicationStateDir:       *publicationStateDir,
		PublicationCredentialsDir: *publicationCredentialsDir,
		ReviewInputRoot:           review.InputRoot,
		ProdAppAuthority:          *prodAppAuthority,
	}
	if *prodDaemon != "" && !*prodAppAuthority {
		fmt.Fprintln(os.Stderr, "freesided: -prod-daemon requires -prod-app-authority")
		os.Exit(2)
	}
	if *prodAppAuthority {
		accountHome, err := currentAccountHome()
		if err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
		leaseRoot, err := daemonlock.DefaultRigLeaseRoot()
		if err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
		if err := checkProdAppAuthority(context.Background(), env, home, accountHome, *rigTokenFile, leaseRoot, *prodDaemon); err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
	}
	if err := checkEnvironment(env, home, paths, *listenAddr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(2)
	}
	if env == environmentEphemeral {
		accountHome, err := currentAccountHome()
		if err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
		if err := checkEnvironment(env, accountHome, paths, *listenAddr); err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
	}
	var authorityLock *publish.AuthorityWriterLock
	var prodAuthority *daemoncompose.ProdAuthorityGate
	if env == environmentProd && (execution == executionClaude || execution == executionDisabled) {
		leaseRoot, err := daemonlock.DefaultRigLeaseRoot()
		if err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
		prodAuthority = &daemoncompose.ProdAuthorityGate{LeaseRoot: leaseRoot}
	} else if execution == executionClaude && *publicationStateDir != "" {
		lock, err := acquireAppAuthority(*publicationStateDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
		authorityLock = lock
	}
	if *prodAppAuthority {
		err := checkProdDriverless(context.Background(), newProductionRigHost().ProdExecution, paths.PublicationStateDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(2)
		}
	}
	logger.Info("environment", "tier", env)

	daemonConfig := config{
		Environment:                env,
		ManualSubmissionConfigPath: *manualSubmissionConfigPath,
		DBPath:                     *dbPath, FakeDriverDir: *driverDir, StateDir: *stateDir,
		ListenAddr: *listenAddr, NtfyURL: *ntfyURL,
		ReconcileInterval: *interval, ReconcileIdleInterval: *idleInterval,
		DoctorInterval:                     *doctorInterval,
		SchedulerInterval:                  *schedulerInterval,
		AttentionDeliveryInterval:          *attentionDeliveryInterval,
		ApprovedRecipes:                    approvedRecipes,
		BackupEncryptionWaiverRepositoryID: backupEncryptionWaiverRepositoryID.Value(),
		SeedWalkingSkeleton:                *seedWalkingSkeleton,
		SeedFixture:                        *seedFixture,
		MemoryBudgetMiB:                    memoryBudgetMiB,
		Logger:                             logger,
		AuthorityLock:                      authorityLock,
		ProdAuthority:                      prodAuthority,
	}
	mode, err := parseOperatingMode(*operatingMode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "freesided: -operating-mode %q is not attended_dev or unattended\n", *operatingMode)
		os.Exit(2)
	}
	played, err := scenarioFromFlags(execution, *scenarioName)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(2)
	}
	daemonConfig.Scenario = played
	switch execution {
	case executionDisabled:
		if env == environmentProd {
			if *manualSubmissionConfigPath != "" {
				fmt.Fprintln(os.Stderr, "freesided: the installed daemon reads -manual-submission-config from "+
					"its settings; set it with freesided settings set -section manual_submission_config")
				os.Exit(2)
			}
			daemonConfig.StoredExecution = storedExecution(supervisedRoots(home)[environmentProd], *stateDir, *listenAddr, logger)
			daemonConfig.ListenWait = &daemoncompose.ListenWait{
				Wait: installedTailscaleWait, TailscaleIPs: daemonshell.ReadTailscaleIPs,
			}
		}
	case executionFake:
		daemonConfig.FakeDriverEnabled = true
	case executionScenario:
	case executionClaude:
		id := int64(0)
		if v := repositoryID.Value(); v != nil {
			id = *v
		}
		var reviewAuthMode runnerio.CodexAuthMode
		if mode == domain.ModeUnattended {
			reviewAuthMode = runnerio.CodexAuthMode(review.AuthMode)
			if !slices.Contains(daemoncompose.ReviewAuthModes, reviewAuthMode) {
				fmt.Fprintf(os.Stderr,
					"freesided: -review-auth-mode %q is not subscription, api_key, setup_token, or cli_held\n", review.AuthMode)
				os.Exit(2)
			}
		}
		daemonConfig.Claude = &daemoncompose.ClaudeDriverConfig{
			AgentImage: domain.ImageRef(*agentImage), ExporterImage: *exporterImage,
			ContainerBin: *containerBin, SeedRoot: *seedRoot,
			WriterStopTimeout: *writerStopTimeout, WriterStallInterval: *writerStallInterval,
			Rebuild: projectimage.BuildInputs{
				BaseBuildRef: *baseBuildRef, BuildProxy: *buildProxy, DNS: buildDNS,
			},
			StateDir: *stateDir, RigTokenFile: *rigTokenFile, Judgments: judgmentsConfig,
			ProviderEndpoints:              strings.Split(*providerEndpoints, ","),
			PromptPackageFile:              *promptPackage,
			SpecificationPromptPackageFile: *specificationPromptPackage,
			RemediationPromptPackageFile:   *remediationPromptPackage,
			VendorInstructions:             *vendorInstructions,
			Repo:                           *repo, RepositoryID: id,
			BaseRef: *baseRef, HandBackLabel: *handBackLabel,
			AgentTreeCheckout: *agentTree, AgentTreeCommit: *agentTreeCommit,
			AllowedPaths:   engine.SplitNonEmpty(*allowedPaths),
			RunConformance: *runConformance,
			StateRoot:      *publicationStateDir, CredentialsDir: *publicationCredentialsDir,
			OperatingMode: mode,
			ReviewImage:   review.Image, ReviewInputRoot: review.InputRoot,
			ReviewAuthMode:     reviewAuthMode,
			ReviewAuthSnapshot: review.AuthSnapshot, ReviewInstructions: review.Instructions,
			ReviewWorkspaceSizeMB:       review.WorkspaceSizeMB,
			ShadowReviewImage:           review.ShadowImage,
			ShadowReviewAuthSnapshot:    review.ShadowAuthSnapshot,
			ShadowReviewWorkspaceSizeMB: review.ShadowWorkspaceSizeMB,
			ShadowReviewRate:            review.ShadowRate,
			HostVerification:            hostVerification(*listenAddr),
			Cordon:                      cordonBackend(),
			ExecutionHosts: daemoncompose.ExecutionHostsConfig{
				LauncherSocket: *executionHostLauncherSocket, LauncherBuild: launcherBuildName(),
			},
		}
	}
	var flight *trace.FlightRecorder
	if resolveFlightRecorderEnabled(env, *flightRecorderFlag, flightRecorderSet) {
		flight = trace.NewFlightRecorder(trace.FlightRecorderConfig{
			MinAge:   defaultFlightRecorderAge,
			MaxBytes: defaultFlightRecorderMaxBytes,
		})
		if err := flight.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "freesided: start flight recorder:", err)
			os.Exit(1)
		}
		defer flight.Stop()
	}
	daemonConfig.FlightRecorder = flight
	process, stopProcess := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopProcess()
	context.AfterFunc(process, stopProcess)
	daemonConfig.startedAt = time.Now()
	daemonConfig.recoversStartFailures = true
	first, err := startServingAttempt(process, stopProcess, daemonConfig)
	if err != nil {
		_ = authorityLock.Close()
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(first.daemon.Readiness()); err != nil {
		stopProcess()
		_ = first.daemon.Close()
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}

	if err := serveRecovering(process, first, installedContainerCLIRecheck, func() (servingAttempt, error) {
		return startServingAttempt(process, stopProcess, daemonConfig)
	}); err != nil {
		if errors.Is(err, daemonshell.ErrRestartRequested) {
			fmt.Fprintln(os.Stderr, "freesided: exiting for the restart this daemon requested")
			return
		}
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
}

type executionMode string

const (
	executionDisabled executionMode = "disabled"
	executionFake     executionMode = "fake"
	executionClaude   executionMode = "claude"
	executionScenario executionMode = "scenario"
)

var AllExecutionModes = []executionMode{
	executionDisabled,
	executionFake,
	executionClaude,
	executionScenario,
}

func (mode executionMode) valid() bool {
	switch mode {
	case executionDisabled, executionFake, executionClaude, executionScenario:
		return true
	default:
		return false
	}
}

type config struct {
	Environment                        environment
	ManualSubmissionConfigPath         string
	DBPath                             string
	FakeDriverEnabled                  bool
	FakeDriverDir                      string
	StateDir                           string
	ListenAddr                         string
	NtfyURL                            string
	ReconcileInterval                  time.Duration
	ReconcileIdleInterval              time.Duration
	DoctorInterval                     time.Duration
	SchedulerInterval                  time.Duration
	ApprovedRecipes                    map[domain.Digest]bool
	BackupEncryptionWaiverRepositoryID *int64
	SeedWalkingSkeleton                bool
	SeedFixture                        string
	IntakeInitiators                   []daemoncompose.IntakeInitiator
	MemoryBudgetMiB                    int
	AttentionDeliveryInterval          time.Duration
	Logger                             *slog.Logger
	seams                              daemoncompose.StartSeams
	Claude                             *daemoncompose.ClaudeDriverConfig
	Scenario                           *daemoncompose.Scenario
	AuthorityLock                      *publish.AuthorityWriterLock
	ProdAuthority                      *daemoncompose.ProdAuthorityGate
	StoredExecution                    *daemoncompose.StoredExecution
	ListenWait                         *daemoncompose.ListenWait
	FlightRecorder                     *trace.FlightRecorder
	startedAt                          time.Time
	recoversStartFailures              bool
}

const defaultLogLevel = "info"

func newLogger(w io.Writer, level string) (*slog.Logger, error) {
	var parsed slog.Level
	if err := parsed.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("-log-level %q is not debug, info, warn, or error", level)
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: parsed})), nil
}

func (cfg config) execution() executionMode {
	switch {
	case cfg.Claude != nil, cfg.StoredExecution != nil:
		return executionClaude
	case cfg.FakeDriverEnabled:
		return executionFake
	case cfg.Scenario != nil:
		return executionScenario
	default:
		return executionDisabled
	}
}

func (cfg config) storeOptions() (store.Options, error) {
	opts := store.Options{
		ApprovedRecipes:  maps.Clone(cfg.ApprovedRecipes),
		ExclusiveLocking: cfg.Environment.locksDatabaseExclusively(),
	}
	if cfg.BackupEncryptionWaiverRepositoryID != nil {
		return store.Options{}, fmt.Errorf(
			"-backup-encryption-waiver-repository-id: %w",
			domain.ErrBackupEncryptionWaiverUnsupported)
	}
	if cfg.Scenario != nil {
		opts.AdmissionFloors = map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: daemoncompose.AdmissionCapabilitySnapshot(domain.ModeUnattended),
		}
		opts.ApprovedCredentialModes = []domain.CredentialMode{domain.CredentialSubscriptionContained}
		if opts.ApprovedRecipes == nil {
			opts.ApprovedRecipes = map[domain.Digest]bool{}
		}
		maps.Copy(opts.ApprovedRecipes, cfg.Scenario.ApprovedRecipes())
		return opts, nil
	}
	if cfg.Claude == nil {
		if cfg.Environment == environmentEphemeral && !cfg.FakeDriverEnabled && cfg.StoredExecution == nil {
			opts.AdmissionFloors = map[domain.OperatingMode]domain.CapabilitySnapshot{
				domain.ModeAttendedDev: daemoncompose.AdmissionCapabilitySnapshot(domain.ModeAttendedDev),
			}
		}
		return opts, nil
	}
	opts.AdmissionFloors = map[domain.OperatingMode]domain.CapabilitySnapshot{
		cfg.Claude.OperatingMode: daemoncompose.AdmissionCapabilitySnapshot(cfg.Claude.OperatingMode),
	}
	opts.ApprovedCredentialModes = []domain.CredentialMode{domain.CredentialSubscriptionContained}
	if len(cfg.Claude.Served) != 0 {
		for _, project := range cfg.Claude.Served {
			if project.RepositoryID > 0 && project.BaseRef != "" {
				opts.ServedBranches = append(opts.ServedBranches, store.ServedBranch{
					RepositoryID: project.RepositoryID, Branch: project.BaseRef,
				})
			}
		}
	} else if cfg.Claude.RepositoryID > 0 && cfg.Claude.BaseRef != "" {
		opts.ServedBranches = []store.ServedBranch{{
			RepositoryID: cfg.Claude.RepositoryID, Branch: cfg.Claude.BaseRef,
		}}
	}
	return opts, nil
}

const (
	unattendedProviderEndpoints     = "api.anthropic.com:443"
	unattendedReviewWorkspaceSizeMB = 8192
)

const installedTailscaleWait = time.Minute

func storedExecution(root, stateDir, listenAddr string, logger *slog.Logger) *daemoncompose.StoredExecution {
	return &daemoncompose.StoredExecution{ReadManualSubmission: func(path string) (map[domain.ProjectID]engine.ManualInitiator, error) {
		return readManualSubmissionProjects(path, logger)
	}, Launch: prodRunLaunch(stateDir, filepath.Join(root, "daemon"), filepath.Join(root, "credentials"), listenAddr)}
}

func prodRunLaunch(stateDir, appStateDir, appCredentialsDir, listenAddr string) daemoncompose.RunLaunch {
	return daemoncompose.RunLaunch{
		StateDir:    stateDir,
		AppStateDir: appStateDir, AppCredentialsDir: appCredentialsDir,
		ListenPort:            listenPort(listenAddr),
		ProviderEndpoints:     []string{unattendedProviderEndpoints},
		ReviewWorkspaceSizeMB: unattendedReviewWorkspaceSizeMB,
		RunConformance:        true,
		OperatingMode:         domain.ModeUnattended,
		Build:                 buildVersion(),
		LauncherBuild:         launcherBuildName(),
	}
}

func runWithDriverlessRetry(newContext func() (context.Context, func()), cfg config) (*daemon, context.Context, func(), error) {
	if cfg.startedAt.IsZero() {
		cfg.startedAt = time.Now()
	}
	ctx, stop := newContext()
	h, err := run(ctx, stop, cfg)
	var composition *daemoncompose.StoredCompositionError
	if !errors.As(err, &composition) || cfg.StoredExecution == nil {
		return h, ctx, stop, err
	}
	stop()
	if cfg.Logger != nil {
		cfg.Logger.Error("starting again without execution", "error", err)
	}
	retry := *cfg.StoredExecution
	var (
		holds   *daemoncompose.JanitorMintHoldsError
		missing *daemoncompose.MissingContainerCLIError
	)
	if cfg.recoversStartFailures {
		holds = daemoncompose.JanitorMintHoldsOnly(err)
		missing = daemoncompose.MissingContainerCLIOnly(err)
	}
	switch {
	case holds != nil:
		retry.MintHolds = holds
	case missing != nil:
		retry.MissingContainerCLI = missing
	default:
		retry.CompositionFailure = composition.Err
	}
	cfg.StoredExecution = &retry
	if cfg.ListenWait != nil {
		once := *cfg.ListenWait
		once.Wait = 0
		cfg.ListenWait = &once
	}
	h, ctx, stop, err = runOnceDatabaseLockFrees(newContext, cfg)
	if err == nil && holds != nil {
		h.mintHoldRetryAt = holds.RetryAt()
	}
	if err == nil && h.ContainerCLIRecheck != nil {
		h.missingContainerCLI = missing
	}
	return h, ctx, stop, err
}

func runOnceDatabaseLockFrees(newContext func() (context.Context, func()), cfg config) (*daemon, context.Context, func(), error) {
	ctx, stop := newContext()
	for tries := 1; ; tries++ {
		h, err := run(ctx, stop, cfg)
		if !errors.Is(err, daemonlock.ErrAlreadyRunning) || tries == restartLockTries {
			return h, ctx, stop, err
		}
		stop()
		ctx, stop = newContext()
		select {
		case <-ctx.Done():
			return h, ctx, stop, err
		case <-time.After(restartLockWait):
		}
	}
}

type daemon struct {
	*daemoncompose.Daemon
	pairing             *pairingControl
	mintHoldRetryAt     time.Time
	missingContainerCLI *daemoncompose.MissingContainerCLIError
}

func run(parent context.Context, stop func(), cfg config) (*daemon, error) {
	if err := validateRunConfig(cfg); err != nil {
		return nil, err
	}
	var fixture seedfixture.Name
	if cfg.SeedFixture != "" {
		var err error
		if fixture, err = parseSeedFixture(cfg); err != nil {
			return nil, err
		}
	}
	manualProjects, err := readManualSubmissionProjects(cfg.ManualSubmissionConfigPath, cfg.Logger)
	if err != nil {
		return nil, err
	}
	manualInitiator := daemoncompose.ManualInitiatorLookup(manualProjects)
	if cfg.StateDir == "" && cfg.Claude != nil {
		cfg.StateDir = cfg.Claude.StateDir
	}
	if cfg.FakeDriverEnabled && cfg.FakeDriverDir == "" {
		cfg.FakeDriverDir = cfg.DBPath + ".fake-stage-driver"
	}
	if cfg.ReconcileInterval == 0 {
		cfg.ReconcileInterval = defaultReconcileInterval
	}
	if cfg.ReconcileInterval < 0 {
		return nil, fmt.Errorf("negative reconcile interval %s", cfg.ReconcileInterval)
	}
	if cfg.ReconcileIdleInterval == 0 {
		cfg.ReconcileIdleInterval = defaultReconcileIdleInterval
	}
	if cfg.ReconcileIdleInterval < 0 {
		return nil, fmt.Errorf("negative reconcile idle interval %s", cfg.ReconcileIdleInterval)
	}
	if cfg.ReconcileIdleInterval < cfg.ReconcileInterval {
		return nil, fmt.Errorf("reconcile idle interval %s is less than reconcile interval %s",
			cfg.ReconcileIdleInterval, cfg.ReconcileInterval)
	}
	if cfg.DoctorInterval == 0 {
		cfg.DoctorInterval = defaultDoctorInterval
	}
	if cfg.DoctorInterval < time.Second || cfg.DoctorInterval%time.Second != 0 {
		return nil, fmt.Errorf("doctor interval %s must be a whole number of seconds", cfg.DoctorInterval)
	}
	if cfg.SchedulerInterval == 0 {
		cfg.SchedulerInterval = defaultSchedulerInterval
	}
	if cfg.SchedulerInterval < 0 {
		return nil, fmt.Errorf("negative scheduler interval %s", cfg.SchedulerInterval)
	}
	if cfg.AttentionDeliveryInterval < 0 {
		return nil, fmt.Errorf("negative attention delivery interval %s", cfg.AttentionDeliveryInterval)
	}
	if cfg.seams.Now == nil {
		cfg.seams.Now = time.Now
	}
	if cfg.NtfyURL == "" {
		cfg.NtfyURL = defaultNtfyURL
	}
	storeOptions, err := cfg.storeOptions()
	if err != nil {
		return nil, err
	}
	var repositoryIDs []int64
	if cfg.Claude != nil {
		repositoryIDs = []int64{cfg.Claude.RepositoryID}
	}
	var pairing *pairingControl
	started, err := daemoncompose.Start(parent, stop, daemoncompose.StartOptions{
		DBPath: cfg.DBPath, StateDir: cfg.StateDir, ListenAddr: cfg.ListenAddr,
		FakeDriverEnabled: cfg.FakeDriverEnabled, FakeDriverDir: cfg.FakeDriverDir, NtfyURL: cfg.NtfyURL,
		ReconcileInterval: cfg.ReconcileInterval, ReconcileIdleInterval: cfg.ReconcileIdleInterval,
		DoctorInterval:    cfg.DoctorInterval,
		SchedulerInterval: cfg.SchedulerInterval, AttentionDeliveryInterval: cfg.AttentionDeliveryInterval,
		ApprovedRecipes: cfg.ApprovedRecipes, SeedWalkingSkeleton: cfg.SeedWalkingSkeleton, SeedFixture: fixture,
		IntakeInitiators: cfg.IntakeInitiators, MemoryBudgetMiB: cfg.MemoryBudgetMiB, Logger: cfg.Logger,
		Claude: cfg.Claude, AppAuthority: daemoncompose.AppAuthority{Lock: cfg.AuthorityLock, Prod: cfg.ProdAuthority},
		StoredExecution: cfg.StoredExecution, ListenWait: cfg.ListenWait,
		Scenario:       cfg.Scenario,
		ManualProjects: manualProjects, ManualInitiator: manualInitiator, StoreOptions: storeOptions,
		ReadinessEnvironment: string(cfg.Environment), Version: buildVersion(), StartedAt: cfg.startedAt,
		IdentityLabel: credentialIdentityLabel,
		WrapFakeDriver: func(driver *fake.StageDriver) exec.StageDriver {
			return autoScriptStageDriver{StageDriver: driver}
		},
		OpenControl: func(dbPath, stateDir string) (daemoncompose.ControlSocket, error) {
			opened, err := newPairingControl(dbPath, stateDir)
			if err != nil {
				return nil, err
			}
			pairing = opened
			return pairingControlSocket{
				pairing: opened, repositoryIDs: repositoryIDs, environment: cfg.Environment,
				execution: cfg.execution(), flight: cfg.FlightRecorder,
			}, nil
		},
		StartSeams: cfg.seams,
	})
	if err != nil {
		return nil, err
	}
	return &daemon{Daemon: started, pairing: pairing}, nil
}

func parseOperatingMode(raw string) (domain.OperatingMode, error) {
	switch domain.OperatingMode(raw) {
	case domain.ModeAttendedDev:
		return domain.ModeAttendedDev, nil
	case domain.ModeUnattended:
		return domain.ModeUnattended, nil
	default:
		return "", fmt.Errorf("invalid operating mode %q", raw)
	}
}

type autoScriptStageDriver struct {
	*fake.StageDriver
}

func (d autoScriptStageDriver) Start(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if err := killTestCheckpoint(killCheckpointBeforeIntentDispatch); err != nil {
		return err
	}
	err := d.StageDriver.Start(ctx, id, spec)
	if err == nil {
		return killTestCheckpoint(killCheckpointAfterIntentAccepted)
	}
	if !errors.Is(err, fake.ErrUnscripted) {
		return err
	}
	d.Script(id, fake.StageScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{
			Summary: "The fake workflow invocation completed.",
		},
	})
	if err := d.StageDriver.Start(ctx, id, spec); err != nil {
		return err
	}
	return killTestCheckpoint(killCheckpointAfterIntentAccepted)
}

func (d autoScriptStageDriver) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	inspection, err := d.StageDriver.Inspect(ctx, id)
	if err != nil {
		return exec.Inspection{}, err
	}
	if inspection.Status == exec.StatusCompleted {
		if err := killTestCheckpoint(killCheckpointAfterResultCommitted); err != nil {
			return exec.Inspection{}, err
		}
	}
	return inspection, nil
}
