package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func runOnboardMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runOnboardCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		// The flag package has already printed the usage for -h.
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "freesided onboard:", err)
		os.Exit(1)
	}
}

type onboardConfig struct {
	Repository            string
	DBPath                string
	StateDir              string
	RegistrationID        int64
	RepositoryID          int64
	Account               string
	AccountID             int64
	InstallationID        int64
	RecoverInstallationID int64
	Resume                bool
	ReplaceIntent         bool
	InstallWait           time.Duration
	CredentialsDir        string
	Commit                string
	BaseRef               string
	RecipePath            string
	SourceDir             string
	BaseImage             string
	BaseBuildRef          string
	ReviewConfig          string
	CommitPlan            domain.CommitPlanMode
	AutomationChanges     domain.AutomationChangePolicy
	ExternalReviewers     []domain.ExternalReviewer
	ProtectedPaths        domain.ProtectedPathConfig
	Approval              string
	Registry              string
	LocalRegistryPort     int
	ImageName             string
	RefTag                string
	GitPath               string
	ContainerPath         string
	TempDir               string
	DNS                   []string
	BuildProxy            string
	GoModuleDir           string
	SwiftPackageDir       string
	NoImage               bool
	Project               domain.ProjectID
}

// onboardImageFlags are the flags that shape or place a project image, which
// -no-image refuses rather than ignore.
var onboardImageFlags = []string{
	"base-image", "base-build-ref", "registry", "local-registry-port", "image-name", "ref-tag",
	"dns", "build-proxy", "go-module-dir", "swift-package-dir", "container", "temp-dir",
}

type stringList []string

func (v *stringList) String() string { return fmt.Sprint([]string(*v)) }

func (v *stringList) Set(value string) error {
	if value == "" {
		return errors.New("value must not be empty")
	}
	*v = append(*v, value)
	return nil
}

// externalReviewerList collects repeatable -external-reviewer values, each
// parsed and validated as it is read so a malformed entry fails before any
// store or network work.
type externalReviewerList []domain.ExternalReviewer

func (v *externalReviewerList) String() string { return fmt.Sprint([]domain.ExternalReviewer(*v)) }

func (v *externalReviewerList) Set(value string) error {
	reviewer, err := parseExternalReviewer(value)
	if err != nil {
		return err
	}
	*v = append(*v, reviewer)
	return nil
}

// protectedPathList collects repeatable -protected-path <class>=<pattern>
// values into the trust profile's widening of each protected-path class.
// Patterns keep the order given: parseOnboardConfig validates the whole
// config afterwards, so an unsorted or duplicate list is refused rather than
// silently canonicalized into a widening the operator never typed.
type protectedPathList domain.ProtectedPathConfig

func (v *protectedPathList) String() string { return fmt.Sprint(*v) }

func (v *protectedPathList) Set(value string) error {
	class, pattern, ok := strings.Cut(value, "=")
	if !ok {
		return fmt.Errorf("%q is not <class>=<pattern>", value)
	}
	if pattern == "" {
		return fmt.Errorf("%q has an empty pattern", value)
	}
	// Each class is its ProtectedPathConfig JSON field name without the
	// extra_ prefix and _patterns suffix, so the review output names it.
	var patterns *[]string
	switch class {
	case "automation_control":
		patterns = &v.ExtraAutomationControlPatterns
	case "reviewer_instruction":
		patterns = &v.ExtraReviewerInstructionPatterns
	case "git_metadata":
		patterns = &v.ExtraGitMetadataPatterns
	case "verification_control":
		patterns = &v.ExtraVerificationControlPatterns
	case "prompts_and_policy":
		patterns = &v.ExtraPromptsAndPolicyPatterns
	case "egress_and_trust":
		patterns = &v.ExtraEgressAndTrustPatterns
	case "materiality_rules":
		patterns = &v.ExtraMaterialityRulesPatterns
	default:
		return fmt.Errorf("unknown protected-path class %q; valid classes: %s", class, protectedPathClasses)
	}
	*patterns = append(*patterns, pattern)
	return nil
}

const protectedPathClasses = "automation_control, reviewer_instruction, git_metadata, " +
	"verification_control, prompts_and_policy, egress_and_trust, materiality_rules"

// parseExternalReviewer reads one <forge>:<account-id>:<login>=<authority>
// entry. The authority is split at the last "=" and the login is everything
// after the second ":", so a login the forge spells with either character
// still parses; neither can appear in a forge, an account ID, or an
// authority.
func parseExternalReviewer(value string) (domain.ExternalReviewer, error) {
	const form = "<forge>:<account-id>:<login>=<authority>"
	eq := strings.LastIndex(value, "=")
	if eq < 0 {
		return domain.ExternalReviewer{}, fmt.Errorf("%q is not %s", value, form)
	}
	parts := strings.SplitN(value[:eq], ":", 3)
	if len(parts) != 3 {
		return domain.ExternalReviewer{}, fmt.Errorf("%q is not %s", value, form)
	}
	accountID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return domain.ExternalReviewer{}, fmt.Errorf("account ID %q is not a number", parts[1])
	}
	reviewer := domain.ExternalReviewer{
		Forge:     domain.ExternalReviewForge(parts[0]),
		AccountID: accountID,
		Login:     parts[2],
		Authority: domain.ExternalReviewAuthority(value[eq+1:]),
	}
	if err := reviewer.Validate(); err != nil {
		return domain.ExternalReviewer{}, err
	}
	return reviewer, nil
}

// onboardJanitor is the janitor surface the onboarding command reads once the
// selected installation or pending grant is ready: the minter's coverage status
// and the awaiting checks onboarding's token source and operation use.
type onboardJanitor interface {
	ActiveFor(registrationID int64) bool
	AllowsRepository(registrationID, installationID, repositoryID int64) bool
	AwaitAllowsRepository(registrationID, installationID, repositoryID int64) bool
	AwaitPendingReady(publish.PendingInstallationEnvelope) (int64, bool)
}

// onboardEnv holds the resources the onboarding command operates on: the store,
// App authority, keystore, HTTP client and GitHub endpoints, durable poll
// arming and wait hooks, image builder, and output streams. The stopped-daemon
// CLI opens each of them under the database and App authority writer locks; an
// executing daemon supplies its own instead.
type onboardEnv struct {
	store       *store.Store
	authority   *publish.InstallationAuthorityStore
	keystore    *publish.Keystore
	client      *http.Client
	apiBase     string
	remoteBase  string
	armPoll     func(ctx context.Context, registrationID, activeEpoch, durableIntentRevision int64, expiresAt time.Time) error
	withTrusted func(ctx context.Context, cfg onboardConfig, installationID int64, run func(onboardJanitor) error) error
	withPending func(ctx context.Context, cfg onboardConfig, run func(onboardJanitor) error) error
	newBuilder  func(cfg onboardConfig, st *store.Store, tokens publish.TokenSource, stderr io.Writer) (operations.ProjectImageBuilder, error)
	stdout      io.Writer
	stderr      io.Writer
}

func readOnboardRecipe(ctx context.Context, cfg onboardConfig) ([]byte, error) {
	// -no-image needs the recipe the commit holds, since a binding has no
	// image to carry other bytes; parse refuses -recipe with it.
	var (
		recipe []byte
		err    error
	)
	if cfg.RecipePath == "" {
		recipe, err = detectRecipe(ctx, cfg.GitPath, cfg.SourceDir, cfg.Commit)
	} else {
		recipe, err = os.ReadFile(cfg.RecipePath)
	}
	if err != nil {
		return nil, err
	}
	if _, err := verify.ParseRecipe(recipe); err != nil {
		return nil, fmt.Errorf("detected recipe: %w", err)
	}
	return recipe, nil
}

func runOnboardCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer,
) (err error) {
	cfg, err := parseOnboardConfig(args, stderr)
	if err != nil {
		return err
	}
	lock, err := daemonlock.Acquire(cfg.DBPath)
	if errors.Is(err, daemonlock.ErrAlreadyRunning) {
		return runOnboardThroughDaemon(ctx, cfg, args, stdout, stderr)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	defer func() { err = withIntentRecovery(err, args) }()
	recipe, err := readOnboardRecipe(ctx, cfg)
	if err != nil {
		return err
	}
	st, _, err := openStoreWithTopicKey(ctx, cfg.DBPath, store.Options{})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	// A project the binding cannot join is refused before the installation
	// step asks an account to grant the App anything.
	if cfg.NoImage {
		if err := operations.CheckNoImageProject(
			ctx, st, cfg.Project, cfg.Repository, cfg.RepositoryID, cfg.BaseRef,
		); err != nil {
			return err
		}
	}
	// One App authority writer lock for every open below: a deputy run or
	// another holder refuses onboarding before anything opens the authority.
	authorityLock, err := acquireAppAuthority(cfg.StateDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, authorityLock.Close()) }()
	authority, err := publish.NewInstallationAuthorityStore(authorityLock)
	if err != nil {
		return err
	}
	if cfg.CredentialsDir == "" {
		cfg.CredentialsDir = filepath.Join(filepath.Dir(cfg.StateDir), "credentials")
	}
	keystore, err := publish.NewKeystore(authorityLock, cfg.CredentialsDir)
	if err != nil {
		return err
	}
	env := newStoppedDaemonOnboardEnv(
		st, authority, keystore,
		&http.Client{Timeout: 30 * time.Second},
		daemoncompose.DefaultGitHubAPIBase,
		daemoncompose.DefaultGitHubRemoteBase,
		stdout, stderr,
	)
	return runOnboardWithEnv(ctx, cfg, args, recipe, env)
}

func newStoppedDaemonOnboardEnv(
	st *store.Store,
	authority *publish.InstallationAuthorityStore,
	keystore *publish.Keystore,
	client *http.Client,
	apiBase, remoteBase string,
	stdout, stderr io.Writer,
) onboardEnv {
	return onboardEnv{
		store:      st,
		authority:  authority,
		keystore:   keystore,
		client:     client,
		apiBase:    apiBase,
		remoteBase: remoteBase,
		armPoll: func(ctx context.Context, registrationID, activeEpoch, durableIntentRevision int64, expiresAt time.Time) error {
			pollScheduler, err := newInstallPollScheduler(st, authority, noPendingReady{})
			if err != nil {
				return err
			}
			return armInstallationPoll(ctx, pollScheduler, registrationID, activeEpoch, durableIntentRevision, expiresAt)
		},
		withTrusted: func(ctx context.Context, cfg onboardConfig, installationID int64, run func(onboardJanitor) error) error {
			return withInstallationJanitor(
				ctx, st, authority, keystore, client, apiBase,
				cfg.RegistrationID, cfg.InstallWait, stderr,
				func(janitor *publish.InstallationJanitor) (bool, error) {
					return janitor.AllowsRepository(
						cfg.RegistrationID, installationID, cfg.RepositoryID,
					), nil
				},
				func(janitor *publish.InstallationJanitor) error { return run(janitor) },
			)
		},
		withPending: func(ctx context.Context, cfg onboardConfig, run func(onboardJanitor) error) error {
			return withDurableInstallationPoll(
				ctx, st, authority, keystore, client, apiBase,
				cfg.RegistrationID, stderr,
				func(janitor *publish.InstallationJanitor) error { return run(janitor) },
			)
		},
		newBuilder: func(cfg onboardConfig, st *store.Store, tokens publish.TokenSource, stderr io.Writer) (operations.ProjectImageBuilder, error) {
			return newOnboardBuilder(cfg, st, tokens, stderr)
		},
		stdout: stdout,
		stderr: stderr,
	}
}

func runOnboardWithEnv(
	ctx context.Context, cfg onboardConfig, args []string, recipe []byte, env onboardEnv,
) error {
	apps, err := env.keystore.ListApps()
	if err != nil {
		return err
	}
	registrationIDs := make([]int64, 0, len(apps))
	for _, app := range apps {
		registrationIDs = append(registrationIDs, app.AppID)
	}
	trusted, err := trustedInstallation(
		ctx, env.authority, registrationIDs, cfg.RegistrationID, cfg.RepositoryID,
	)
	if err != nil {
		return err
	}
	if trusted != nil && cfg.RecoverInstallationID > 0 {
		return errors.New("installation recovery: repository already has a current trusted installation")
	}
	if trusted != nil && cfg.ReplaceIntent {
		return errors.New("repository is already trusted; -replace-intent applies only while it awaits installation")
	}
	if trusted == nil {
		if cfg.Account == "" || cfg.AccountID <= 0 || cfg.InstallationID < 0 {
			return errors.New(
				"-account, positive -account-id, and non-negative -installation-id " +
					"are required until the repository is trusted")
		}
		intent := operations.InstallationIntentRequest{
			RegistrationID: cfg.RegistrationID,
			Account:        cfg.Account,
			AccountID:      cfg.AccountID,
			InstallationID: cfg.InstallationID,
			RepositoryID:   cfg.RepositoryID,
			ExpiresAt:      time.Now().UTC().Add(cfg.InstallWait),
			Replace:        cfg.ReplaceIntent,
		}
		var snapshot publish.InstallationAuthority
		if cfg.RecoverInstallationID == 0 {
			// The gate runs before -resume starts the janitor, so a refused
			// call leaves nothing running.
			snapshot, err = env.authority.InstallationAuthority(ctx, cfg.RegistrationID)
			if err != nil {
				return err
			}
			if err := pendingIntentGate(snapshot.Pending, cfg.Resume, cfg.ReplaceIntent, time.Now().UTC()); err != nil {
				return err
			}
			// A resume of an intent whose installation the janitor removed would
			// wait out the intent for an installation GitHub no longer has.
			if cfg.Resume && snapshot.Pending != nil && snapshot.Pending.InstallationID > 0 {
				if err := refuseRemovedInstallation(
					ctx, env.authority, cfg.RegistrationID, snapshot.Pending.InstallationID, 0, time.Time{},
				); err != nil {
					return err
				}
			}
		}
		if !cfg.Resume {
			installURL, err := installationURLForKeystore(
				env.keystore, env.client, env.apiBase, env.remoteBase, cfg.RegistrationID,
			)
			if err != nil {
				return err
			}
			var pending publish.PendingEnvelopeRecord
			if cfg.RecoverInstallationID > 0 {
				pending, err = operations.RecoverInstallation(ctx, env.authority, cfg.RecoverInstallationID, intent, time.Now)
			} else {
				if slices.Contains(snapshot.QuarantinedInstallationIDs, cfg.InstallationID) {
					return errors.New("installation is quarantined; use -recover-installation with -installation-id 0 for a fresh native installation")
				}
				if cfg.InstallationID > 0 {
					if err := refuseRemovedInstallation(
						ctx, env.authority, cfg.RegistrationID, cfg.InstallationID, 0, time.Time{},
					); err != nil {
						return err
					}
				}
				pending, err = operations.BeginInstallation(ctx, env.authority, intent, time.Now)
			}
			if err != nil {
				return err
			}
			// The recorded intent gets its durable §5.16 poll schedule in the
			// same session: --resume (or the daemon) drives it, and the
			// envelope's expiry bounds it across sessions.
			if err := env.armPoll(ctx, intent.RegistrationID,
				pending.ActiveEpoch, pending.DurableIntentRevision, pending.ExpiresAt); err != nil {
				return err
			}
			return json.NewEncoder(env.stdout).Encode(struct {
				Status          string                        `json:"status"`
				Pending         publish.PendingEnvelopeRecord `json:"pending"`
				InstallationURL string                        `json:"installation_url"`
				Next            string                        `json:"next"`
			}{
				Status: "installation_pending", Pending: pending,
				InstallationURL: installURL, Next: installationPendingNext(pending, cfg.RepositoryID),
			})
		}
	}
	runOnboard := func(janitor onboardJanitor) error {
		recorder, recorderErr := publish.NewStoreRecorder(env.store)
		if recorderErr != nil {
			return recorderErr
		}
		trust, trustErr := publish.NewStoreTrustSource(env.store)
		if trustErr != nil {
			return trustErr
		}
		minter := publish.NewMinterWithJanitor(
			env.keystore, env.client, env.apiBase,
			recorder, trust, time.Now, janitor,
		)
		gate := onboardingJanitorGate{janitor: janitor}
		tokens := publish.NewOnboardingTokenSource(
			minter, env.authority, gate,
			cfg.RegistrationID, cfg.RepositoryID, time.Now,
		)
		auditor, auditorErr := publish.NewGitHubWorkflowAuditor(
			tokens, env.client, env.apiBase, time.Now,
		)
		if auditorErr != nil {
			return auditorErr
		}
		onboard := operations.Onboard{
			Store: env.store, Auditor: auditor, Authority: env.authority,
			Documents: env.authority, Gate: gate, Now: time.Now,
			Recipe: onboardRecipe(cfg, recipe),
		}
		request := operations.OnboardRequest{
			Repository: cfg.Repository, RepositoryID: cfg.RepositoryID,
			RegistrationID: cfg.RegistrationID,
			BaseRef:        cfg.BaseRef,
			ApprovalDigest: domain.Digest(cfg.Approval),
			Policy:         onboardPolicy(cfg),
		}
		if cfg.NoImage {
			onboard.Bindings = writeRecipeBinding
			request.NoImage = &operations.NoImageRequest{
				ProjectID: cfg.Project, CommitSHA: cfg.Commit, Recipe: recipe,
			}
		} else {
			builder, builderErr := env.newBuilder(cfg, env.store, tokens, env.stderr)
			if builderErr != nil {
				return builderErr
			}
			onboard.Builder, onboard.BaseInputs = builder, onboardBaseInputs(cfg.GitPath, cfg.SourceDir)
			request.Image = projectimage.Request{
				Repository: cfg.Repository, RepositoryID: cfg.RepositoryID,
				CommitSHA: cfg.Commit, Recipe: recipe,
				BaseImageRef: domain.ImageRef(cfg.BaseImage), BaseBuildRef: cfg.BaseBuildRef,
				Registry: cfg.Registry, LocalRegistryPort: cfg.LocalRegistryPort,
				ImageName: cfg.ImageName, RefTag: cfg.RefTag,
				DNS: cfg.DNS, BuildProxy: cfg.BuildProxy, GoModuleDir: cfg.GoModuleDir,
				SwiftPackageDir: cfg.SwiftPackageDir,
			}
		}
		result, runErr := onboard.Run(ctx, request)
		var moved *operations.MovedTipError
		if errors.As(runErr, &moved) {
			printOnboardChanges(env.stderr, moved.Changes)
			return fmt.Errorf("%w; review the tip with: %s", runErr, movedTipCommand(args, moved.Tip))
		}
		if runErr != nil {
			return runErr
		}
		if result.Status == "review_required" && result.Installation.Pending != nil {
			_, _ = fmt.Fprintln(env.stderr, intentExpiryNotice(result.Installation.Pending.ExpiresAt, time.Now()))
		}
		printOnboardChanges(env.stderr, result.Changes)
		if err := json.NewEncoder(env.stdout).Encode(result); err != nil {
			return fmt.Errorf("write onboarding result: %w", err)
		}
		return nil
	}
	if trusted != nil {
		return env.withTrusted(ctx, cfg, trusted.InstallationID, runOnboard)
	}
	return env.withPending(ctx, cfg, runOnboard)
}

// newOnboardBuilder is the project-image builder an image onboarding builds
// with.
func newOnboardBuilder(
	cfg onboardConfig, st *store.Store, tokens publish.TokenSource, stderr io.Writer,
) (*projectimage.Builder, error) {
	return projectimage.New(projectimage.Options{
		GitPath: cfg.GitPath, ContainerPath: cfg.ContainerPath,
		TempDir: cfg.TempDir, Log: stderr, Tokens: tokens,
		DatabasePath: cfg.DBPath,
		// The clone's token header file sits in the App credentials
		// directory, which the cordon denies and checkpoints exclude.
		CredentialDir: daemoncompose.GitCredentialDir(cfg.CredentialsDir),
		// An onboarding build can run for most of an hour: narrate it and
		// keep every step's whole output for the operator (#3442).
		LogDir:    filepath.Join(cfg.StateDir, "project-image-logs"),
		Heartbeat: time.Minute,
		Record: func(recordCtx context.Context, image domain.ProjectImage) error {
			return st.WriteInternal(recordCtx, func(tx *store.InternalTx) error {
				return tx.RecordProjectImage(recordCtx, image)
			})
		},
		LookupRecordedRef: func(
			lookupCtx context.Context, ref string,
		) (bool, error) {
			recorded := false
			err := st.Read(lookupCtx, func(tx *store.ReadTx) error {
				var lookupErr error
				recorded, lookupErr = tx.ProjectImageRefRecorded(
					lookupCtx, domain.ImageRef(ref))
				return lookupErr
			})
			return recorded, err
		},
	})
}

// writeRecipeBinding appends a no-image project's recipe binding with the
// write freesided settings set makes, so onboarding passes the same gate.
func writeRecipeBinding(
	ctx context.Context, tx *store.WriteTx, project domain.ProjectID, binding domain.RecipeBinding,
) error {
	value, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	write, err := settingsSetWrite(project, string(domain.ProjectSectionRecipeBinding), value)
	if err != nil {
		return err
	}
	setBy, err := settingsSetBy()
	if err != nil {
		return err
	}
	_, err = write(ctx, tx, setBy, time.Now().UTC())
	return err
}

// printOnboardChanges writes one onboard: line per change: its reason, or
// the field with its approved and proposed values.
func printOnboardChanges(stderr io.Writer, changes []operations.OnboardChange) {
	for _, change := range changes {
		if change.Reason != "" {
			_, _ = fmt.Fprintf(stderr, "onboard: %s\n", change.Reason)
			continue
		}
		_, _ = fmt.Fprintf(stderr, "onboard: changed %s: %s -> %s\n",
			change.Field, change.Approved, change.Proposed)
	}
}

// intentExpiryWarning is how close to its expiry a reviewed intent draws a
// warning: the owner still has to read the review and approve, and approval
// must promote the installation before the intent expires.
const intentExpiryWarning = 15 * time.Minute

// intentExpiryNotice is the stderr line a review of a pending intent prints:
// the expiry, and a warning when little time remains to approve.
func intentExpiryNotice(expiresAt, now time.Time) string {
	remaining := expiresAt.Sub(now).Truncate(time.Second)
	at := expiresAt.UTC().Format(time.RFC3339)
	if remaining <= 0 {
		// The intent expired during the review's own audit.
		return fmt.Sprintf(
			"onboard: warning: the pending installation intent expired at %s; "+
				"the approval will fail and needs a new intent with a new approval digest", at)
	}
	if remaining < intentExpiryWarning {
		return fmt.Sprintf(
			"onboard: warning: the pending installation intent expires in %s, at %s; "+
				"approve before then, or the approval fails and needs a new intent with a new approval digest",
			remaining, at)
	}
	return fmt.Sprintf(
		"onboard: the pending installation intent expires at %s (in %s); approve before then", at, remaining)
}

// withIntentRecovery adds the one command that recovers from an expired
// intent to an error that ends onboarding because of one: the same arguments
// without -resume, -approve, or -replace-intent, plus -replace-intent.
func withIntentRecovery(err error, args []string) error {
	var expired *operations.ExpiredIntentError
	if !errors.As(err, &expired) {
		return err
	}
	return fmt.Errorf(
		"%w; open a new intent, which changes the approval digest, with: %s",
		err, replaceIntentCommand(args))
}

// onboardBaseInputs reads a commit's project-image inputs from the -source
// checkout, the one the recipe is detected from. Without one, no admitted
// image is reused and approval builds as it always did.
func onboardBaseInputs(gitPath, sourceDir string) operations.BaseInputsReader {
	return func(
		ctx context.Context, commitSHA string, layout domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		if sourceDir == "" {
			return domain.ProjectImageBaseInputs{}, errors.New("no -source checkout to read the commit from")
		}
		return projectimage.ObserveBaseInputs(ctx, gitPath, sourceDir, commitSHA, layout)
	}
}

// onboardRecipe reads the recipe at a commit the base ref moved to after the
// review. A -recipe file is the recipe at every commit, so it returns the
// bytes read at start. Otherwise it reads .freeside/verify.json at the
// commit from the -source checkout, which must have fetched it.
func onboardRecipe(cfg onboardConfig, fileRecipe []byte) operations.RecipeReader {
	return func(ctx context.Context, commitSHA string) ([]byte, error) {
		if cfg.RecipePath != "" {
			return slices.Clone(fileRecipe), nil
		}
		recipe, err := verify.ReadRecipeAtCommit(ctx, cfg.GitPath, cfg.SourceDir, commitSHA)
		if err != nil {
			return nil, fmt.Errorf("%w; fetch %s into the -source checkout %s and approve again",
				err, cfg.BaseRef, cfg.SourceDir)
		}
		return recipe, nil
	}
}

// movedTipCommand is the review to run when the base ref's tip moved past
// -commit and onboarding can't go on at it: the same arguments with -commit
// naming the tip and no -approve. An approval reaches here only when
// something it covers differs at the tip, and its digest binds the old
// commit, so it goes. A review at the tip carries the approval forward when
// nothing it trusts changed.
func movedTipCommand(args []string, tip string) string {
	return onboardCommand(args, map[string]bool{"approve": true}, map[string]string{"commit": tip})
}

// replaceIntentCommand opens a new intent over an expired one: the same
// arguments without -resume, -approve, or -replace-intent, plus
// -replace-intent. The approval digest binds the old intent's revision, so
// -approve goes too.
func replaceIntentCommand(args []string) string {
	return onboardCommand(args,
		map[string]bool{"resume": false, "approve": true, "replace-intent": false}, nil,
		"-replace-intent")
}

// onboardCommand renders a rerun of freesided onboard with args edited. Each
// flag in drop is removed, with the next argument too when drop maps it to
// true (a valued flag in the -flag value form). Each flag in set keeps its
// place with a new value. extra is appended.
func onboardCommand(
	args []string, drop map[string]bool, set map[string]string, extra ...string,
) string {
	command := []string{"freesided", "onboard"}
	for i := 0; i < len(args); i++ {
		name, _, hasValue := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		takesValue, dropped := drop[name]
		value, replaced := set[name]
		if !strings.HasPrefix(args[i], "-") || (!dropped && !replaced) {
			command = append(command, args[i])
			continue
		}
		if !hasValue && (replaced || takesValue) {
			// The flag package's -flag value form: the next argument is the value.
			i++
		}
		if replaced {
			command = append(command, "-"+name, value)
		}
	}
	// The extra flags go before any repository that follows the flags: the
	// flag package stops at the first positional argument, so a flag after
	// it would be refused. A repository that leads keeps its place.
	at := 2
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		at = 3
	}
	command = slices.Insert(command, min(at, len(command)), extra...)
	quoted := make([]string, len(command))
	for i, arg := range command {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// shellQuote leaves a word of only safe characters bare and single-quotes
// anything else.
func shellQuote(arg string) string {
	if arg != "" && strings.Trim(arg, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=@,+%") == "" {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// onboardPolicy is the trust policy the operator proposes for review. The
// operation binds it into the approval digest, so every field here is one
// the one-time review shows.
func onboardPolicy(cfg onboardConfig) operations.OnboardPolicy {
	return operations.OnboardPolicy{
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CommitPlan:                 cfg.CommitPlan,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		ReviewMode:                 domain.ReviewFreesideInvoked,
		ReviewConfig:               domain.Digest(cfg.ReviewConfig),
		ExternalReviewers:          cfg.ExternalReviewers,
		ProtectedPaths:             cfg.ProtectedPaths,
		CandidateAutomationChanges: cfg.AutomationChanges,
	}
}

// installationPendingNext tells the operator that the intent stays recorded
// until approval promotes it, so every call until then takes the intent path
// and must say -resume. It also explains pending.current_repository_ids:
// this path makes no GitHub call, so the list is the trusted binding's as
// recorded when the intent opened, and an operator who has just granted the
// repository would otherwise read it as the grant not having landed.
func installationPendingNext(pending publish.PendingEnvelopeRecord, repositoryID int64) string {
	current := "pending.current_repository_ids is the trusted binding's repository list " +
		"recorded when this intent opened, not GitHub's current grant, " +
		fmt.Sprintf("so it still leaves out repository %d after you grant it", repositoryID)
	if len(pending.CurrentRepositoryIDs) == 0 {
		current = "pending.current_repository_ids is empty because no trusted binding held this installation " +
			"when this intent opened, and it is not GitHub's current grant"
	}
	return "Complete GitHub's installation at installation_url with exactly the repositories in pending.expected_repository_ids selected, " +
		fmt.Sprintf("which grants repository %d, ", repositoryID) +
		"then rerun this command with the same arguments plus -resume, leaving out " +
		"-recover-installation and -replace-intent. " +
		current + "; only a -resume call observes the grant. " +
		"Every call until the status is complete, including the -approve call, needs -resume; " +
		"a call without it is refused, and -replace-intent opens a new intent with a new approval digest."
}

// pendingIntentGate decides whether a call may proceed against the
// registration's recorded intent. A call without -resume never replaces an
// intent silently: replacing bumps the durable revision and so changes the
// approval digest the operator may already have reviewed. An expired intent
// can't be resumed (its poll would expire at once), only replaced.
func pendingIntentGate(
	pending *publish.PendingInstallationEnvelope, resume, replace bool, now time.Time,
) error {
	if pending == nil {
		if replace {
			return errors.New("no pending installation intent to replace; run without -replace-intent")
		}
		return nil
	}
	expired := !pending.ExpiresAt.After(now)
	if expired && !replace {
		// runOnboardCommand adds the -replace-intent command that recovers.
		return operations.NewExpiredIntentError(*pending)
	}
	if !resume && !replace {
		return fmt.Errorf(
			"registration already has a pending installation intent "+
				"(revision %d for repositories %v, expires %s); "+
				"pass -resume to continue it, or -replace-intent to open a new one, which changes the approval digest",
			pending.DurableIntentRevision, pending.ExpectedRepositoryIDs,
			pending.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return nil
}

func configureOnboardUsage(flags *flag.FlagSet) {
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: freesided onboard <owner/name> [flags]")
		flags.PrintDefaults()
	}
}

func parseOnboardConfig(args []string, output io.Writer) (onboardConfig, error) {
	flags := flag.NewFlagSet("freesided onboard", flag.ContinueOnError)
	flags.SetOutput(output)
	configureOnboardUsage(flags)
	var cfg onboardConfig
	var commitPlan, automationChanges, project string
	var dns stringList
	var externalReviewers externalReviewerList
	var protectedPaths protectedPathList
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.StringVar(&cfg.StateDir, "state-dir", "", "GitHub App authority state directory (required)")
	flags.Int64Var(&cfg.RegistrationID, "registration-id", 0, "selected numeric GitHub App ID (required)")
	flags.Int64Var(&cfg.RepositoryID, "repository-id", 0, "canonical numeric repository ID (required)")
	flags.StringVar(&cfg.Account, "account", "", "canonical repository-owning account login")
	flags.Int64Var(&cfg.AccountID, "account-id", 0, "canonical numeric repository-owning account ID")
	flags.Int64Var(&cfg.InstallationID, "installation-id", 0, "selected installation ID; zero before GitHub assigns one")
	flags.Int64Var(&cfg.RecoverInstallationID, "recover-installation", 0, "quarantined installation ID to replace through a fresh native installation")
	flags.BoolVar(&cfg.Resume, "resume", false, "resume the existing bounded installation intent")
	flags.BoolVar(&cfg.ReplaceIntent, "replace-intent", false,
		"open a new installation intent over the recorded one; the approval digest changes")
	// One hour, not ten minutes: the personal-account round trip (sign in,
	// 2FA, select the repository, install, rerun with -resume) took longer
	// than ten minutes in the Wave 8 exit run, and an expired intent both
	// forces a new approval digest and drops the janitor's one tolerated
	// grant exception. The intent's lifetime is also how long the janitor
	// tolerates that grant, so the bound stays short; an organization
	// approval passes a longer value instead.
	flags.DurationVar(&cfg.InstallWait, "install-wait", time.Hour,
		"lifetime of the pending installation intent and maximum wait for the grant; "+
			"an organization approval needs a longer value")
	flags.StringVar(&cfg.CredentialsDir, "credentials-dir", "",
		"GitHub App credentials directory (defaults beside the state directory)")
	flags.StringVar(&cfg.Commit, "commit", "", "exact full lowercase repository commit (required)")
	flags.StringVar(&cfg.BaseRef, "base-ref", "", "branch whose live workflow authority is reviewed (required)")
	flags.StringVar(&cfg.RecipePath, "recipe", "", "detected trusted verification recipe (required without -source; refused with -no-image)")
	flags.StringVar(&cfg.SourceDir, "source", "",
		"repository checkout used to detect .freeside/verify.json when -recipe is omitted (required with -no-image)")
	flags.StringVar(&cfg.BaseImage, "base-image", "", "digest-pinned approved agent base (required without -no-image)")
	flags.StringVar(&cfg.BaseBuildRef, "base-build-ref", "", "local base tag matching -base-image (required without -no-image)")
	flags.StringVar(&cfg.ReviewConfig, "review-config-digest", "", "digest of the reviewed automated-review configuration (required)")
	flags.StringVar(&commitPlan,
		"commit-plan", string(domain.CommitPlanSingleCommit),
		"commit-plan mode: single_commit or plan_preferred")
	flags.StringVar(&automationChanges,
		"candidate-automation-changes", string(domain.AutomationChangesBlocked),
		"candidate edits to automation-control paths such as .github/workflows: "+
			"block refuses them; advisory publishes them with an advisory finding and "+
			"needs the GitHub App's workflows: write permission")
	flags.Var(&externalReviewers, "external-reviewer",
		"reviewer outside Freeside whose findings on a published pull request may start a review round, "+
			"as github:<account-id>:<login>=drive_round with the login spelled as GitHub returns it; repeatable")
	flags.Var(&protectedPaths, "protected-path",
		"<class>=<pattern> widening a protected-path class; repeatable, patterns sorted "+
			"and unique per class. Classes: "+protectedPathClasses)
	flags.StringVar(&cfg.Approval, "approve", "", "exact proposed review digest; omit for the one-time review")
	flags.StringVar(&cfg.Registry, "registry", "",
		"shared registry host/path destination; a loopback host is refused, use -local-registry-port")
	flags.IntVar(&cfg.LocalRegistryPort, "local-registry-port", 0, "managed loopback registry port")
	flags.StringVar(&cfg.ImageName, "image-name", "", "project image name")
	flags.StringVar(&cfg.RefTag, "ref-tag", "v1", "one-shot image tag prefix")
	flags.StringVar(&cfg.GitPath, "git", "", "git executable (default from PATH)")
	flags.StringVar(&cfg.ContainerPath, "container", "", "Apple container executable (default from PATH)")
	flags.StringVar(&cfg.TempDir, "temp-dir", "", "bindable scratch parent")
	flags.Var(&dns, "dns", "build DNS server; repeatable")
	flags.StringVar(&cfg.BuildProxy, "build-proxy", "",
		"build-only HTTP proxy URL without credentials, overriding the managed build proxy")
	flags.StringVar(&cfg.GoModuleDir, "go-module-dir", "",
		"repository-relative Go module directory to build a Go image for; with -swift-package-dir, "+
			"one image bakes both toolchains "+
			"(default: Go at the root when it holds go.mod and no package.json, npm otherwise)")
	flags.StringVar(&cfg.SwiftPackageDir, "swift-package-dir", "",
		"repository-relative Swift package directory to build a Swift image for; with -go-module-dir, "+
			"one image bakes both toolchains "+
			"(default: Swift at the root when it holds Package.swift and no package.json or go.mod)")
	flags.BoolVar(&cfg.NoImage, "no-image", false,
		"onboard a project with no project image: bind the recipe at -commit in -project's settings and build nothing")
	flags.StringVar(&project, "project", "", "project whose settings -no-image writes (required with -no-image)")
	// The repository may come first or after the flags. A repository name
	// never starts with "-", so a leading flag means the flags-first form.
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cfg.Repository, flagArgs = args[0], args[1:]
	}
	if err := flags.Parse(flagArgs); err != nil {
		return onboardConfig{}, err
	}
	positional := flags.Args()
	if cfg.Repository == "" && len(positional) > 0 {
		cfg.Repository, positional = positional[0], positional[1:]
	}
	if len(positional) != 0 {
		return onboardConfig{}, fmt.Errorf("unexpected positional arguments: %v", positional)
	}
	if cfg.Repository == "" {
		return onboardConfig{}, errors.New("repository owner/name is required (run freesided onboard -h for usage)")
	}
	cfg.DNS = append([]string(nil), dns...)
	cfg.Project = domain.ProjectID(project)
	cfg.ExternalReviewers = slices.Clone([]domain.ExternalReviewer(externalReviewers))
	cfg.ProtectedPaths = domain.ProtectedPathConfig(protectedPaths)
	if err := cfg.ProtectedPaths.Validate(); err != nil {
		return onboardConfig{}, fmt.Errorf("-protected-path: %w", err)
	}
	if !cfg.NoImage && project != "" {
		return onboardConfig{}, errors.New(
			"-project names the project -no-image binds; pass both, or neither to build a project image")
	}
	type requiredFlag struct{ name, value string }
	modeFlags := []requiredFlag{{"-base-image", cfg.BaseImage}, {"-base-build-ref", cfg.BaseBuildRef}}
	if cfg.NoImage {
		modeFlags = []requiredFlag{{"-project", project}, {"-source", cfg.SourceDir}}
		if cfg.RecipePath != "" {
			return onboardConfig{}, errors.New(
				"-no-image binds the recipe at -commit in the -source checkout; drop -recipe")
		}
		var refused []string
		flags.Visit(func(f *flag.Flag) {
			if slices.Contains(onboardImageFlags, f.Name) {
				refused = append(refused, "-"+f.Name)
			}
		})
		if len(refused) != 0 {
			return onboardConfig{}, fmt.Errorf("-no-image builds no project image; drop %s", strings.Join(refused, ", "))
		}
	}
	for _, required := range append([]requiredFlag{
		{"-db", cfg.DBPath},
		{"-state-dir", cfg.StateDir},
		{"-commit", cfg.Commit},
		{"-base-ref", cfg.BaseRef},
		{"-review-config-digest", cfg.ReviewConfig},
	}, modeFlags...) {
		if required.value == "" {
			return onboardConfig{}, fmt.Errorf("%s is required", required.name)
		}
	}
	if cfg.Registry != "" {
		if err := projectimage.ValidateRegistry(cfg.Registry); err != nil {
			return onboardConfig{}, fmt.Errorf("-registry: %w", err)
		}
	}
	cfg.CommitPlan = domain.CommitPlanMode(commitPlan)
	if !slices.Contains(domain.AllCommitPlanModes, cfg.CommitPlan) {
		return onboardConfig{}, fmt.Errorf(
			"-commit-plan %q is invalid; valid values: %v",
			commitPlan, domain.AllCommitPlanModes,
		)
	}
	cfg.AutomationChanges = domain.AutomationChangePolicy(automationChanges)
	if !slices.Contains(domain.AllAutomationChangePolicies, cfg.AutomationChanges) {
		return onboardConfig{}, fmt.Errorf(
			"-candidate-automation-changes %q is invalid; valid values: %v",
			automationChanges, domain.AllAutomationChangePolicies,
		)
	}
	if cfg.RegistrationID <= 0 || cfg.RepositoryID <= 0 {
		return onboardConfig{}, errors.New("-registration-id and -repository-id must be positive")
	}
	if cfg.InstallWait <= 0 {
		return onboardConfig{}, errors.New("-install-wait must be positive")
	}
	if cfg.RecoverInstallationID < 0 || (cfg.RecoverInstallationID > 0 &&
		(cfg.InstallationID != 0 || cfg.Resume || cfg.ReplaceIntent || cfg.Approval != "")) {
		return onboardConfig{}, errors.New(
			"-recover-installation requires a positive quarantined ID, -installation-id 0, and no -resume, -replace-intent, or -approve")
	}
	if cfg.ReplaceIntent && (cfg.Resume || cfg.Approval != "") {
		return onboardConfig{}, errors.New(
			"-replace-intent opens a new intent with a new approval digest; it takes no -resume or -approve")
	}
	if cfg.RecipePath == "" && cfg.SourceDir == "" {
		return onboardConfig{}, errors.New("-recipe or -source is required")
	}
	return cfg, nil
}

// refuseRemovedInstallation reads the janitor journal and returns
// removedInstallationError's verdict for the intent's installation.
func refuseRemovedInstallation(
	ctx context.Context,
	authority *publish.InstallationAuthorityStore,
	registrationID, installationID, accountID int64,
	since time.Time,
) error {
	removals, err := authority.InstallationRemovals(ctx, registrationID)
	if err != nil {
		return err
	}
	return removedInstallationError(removals, installationID, accountID, since, authority.JournalPath())
}

// removedInstallationError reports the janitor's latest removal request for
// the installation an intent waits for, or nil. An intent that names its
// installation matches that ID at any time: GitHub never reuses one. A
// zero-ID intent matches a removal on its account at or after since, the
// start of the wait, but not one of an installation the journal already
// recorded before since: that is a retried delete of an older installation
// (a quarantined one that outlived its deletion), not the one the intent
// waits for.
//
// The recovery order matters: a new intent comes first, because an
// installation made while no live intent covers it is removed again.
func removedInstallationError(
	removals []publish.InstallationRemovalRecord,
	installationID, accountID int64,
	since time.Time,
	journalPath string,
) error {
	earlier := make(map[int64]struct{})
	for _, removal := range removals {
		if removal.RequestedAt.Before(since) {
			earlier[removal.InstallationID] = struct{}{}
		}
	}
	var latest *publish.InstallationRemovalRecord
	for i, removal := range removals {
		matches := removal.InstallationID == installationID
		if installationID == 0 {
			_, retried := earlier[removal.InstallationID]
			matches = removal.AccountID == accountID && !removal.RequestedAt.Before(since) && !retried
		}
		if matches {
			latest = &removals[i]
		}
	}
	if latest == nil {
		return nil
	}
	return fmt.Errorf(
		"the installation janitor requested removal of installation %d at %s (reason %s), "+
			"so this intent can't complete; the janitor journal at %s records the request. "+
			"Rerun this command with -installation-id 0, plus -replace-intent while an intent is recorded, "+
			"install the App again at the installation_url it prints with only the repositories in "+
			"pending.expected_repository_ids selected, then rerun with -resume",
		latest.InstallationID, latest.RequestedAt.UTC().Format(time.RFC3339), latest.Reason, journalPath,
	)
}

// withDurableInstallationPoll resumes a pending install-or-expansion intent
// through its durable §5.16 poll schedule: the throwaway janitor still
// reconciles coverage on its own bounded cadence (an operational probe, not
// the daemon's job), while readiness is observed by scheduler-fired
// occurrences whose expiry is the envelope's own bound, so the wait
// survives sessions instead of restarting with each invocation.
func withDurableInstallationPoll(
	ctx context.Context,
	st *store.Store,
	authority *publish.InstallationAuthorityStore,
	keystore *publish.Keystore,
	client *http.Client,
	apiBase string,
	registrationID int64,
	stderr io.Writer,
	run func(*publish.InstallationJanitor) error,
) error {
	// Read before the janitor starts, so a removal it makes during this wait
	// is at or after it.
	started := time.Now().UTC()
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		return err
	}
	janitor, err := publish.NewInstallationJanitor(
		keystore, client, apiBase, authority, authority, recorder, recorder,
		time.Now, daemoncompose.DefaultJanitorRemovalBound,
	)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- janitor.Run(runCtx, 500*time.Millisecond) }()
	fail := func(err error) error {
		cancel()
		return errors.Join(err, <-done)
	}

	snapshot, err := authority.InstallationAuthority(ctx, registrationID)
	if err != nil {
		return fail(err)
	}
	if snapshot.Pending == nil {
		return fail(errors.New("pending installation intent disappeared"))
	}
	sched, err := newInstallPollScheduler(st, authority, janitor)
	if err != nil {
		return fail(err)
	}
	if err := armInstallationPoll(ctx, sched, registrationID,
		snapshot.Pending.ActiveEpoch, snapshot.Pending.DurableIntentRevision,
		snapshot.Pending.ExpiresAt); err != nil {
		return fail(err)
	}

	pending := *snapshot.Pending
	_, _ = fmt.Fprintf(stderr,
		"onboard: waiting for the installation grant until intent revision %d expires at %s\n",
		pending.DurableIntentRevision, pending.ExpiresAt.UTC().Format(time.RFC3339))
	removed := func(checkCtx context.Context) error {
		return refuseRemovedInstallation(
			checkCtx, authority, registrationID, pending.InstallationID, pending.ExpectedAccountID, started,
		)
	}
	waitCtx, stopWait := context.WithCancel(runCtx)
	defer stopWait()
	waited := make(chan error, 1)
	go func() {
		waited <- awaitInstallationPoll(waitCtx, st, sched, installPollScheduleID(registrationID), removed)
	}()
	select {
	case err := <-done:
		stopWait()
		<-waited //nolint:errcheck // The poll was canceled above, so its result no longer matters; the receive only joins the goroutine.
		if err == nil {
			err = errors.New("installation janitor stopped before the grant matched")
		}
		return err
	case err := <-waited:
		if errors.Is(err, errInstallationPollExpired) {
			// Read before fail stops the janitor, which clears its diagnostics.
			err = expiredWaitError(pending, registrationID,
				janitor.ObservedInstallations(registrationID), janitor.RegistrationFaults())
		}
		if err != nil {
			return fail(err)
		}
	}
	runErr := run(janitor)
	cancel()
	return errors.Join(runErr, <-done)
}

// expiredWaitError is the error of a wait the intent's expiry ended: the
// intent, and what the janitor's last pass listed for its registration.
func expiredWaitError(
	pending publish.PendingInstallationEnvelope,
	registrationID int64,
	observed []publish.JanitorObservedInstallation,
	faults []publish.JanitorRegistrationFault,
) error {
	return fmt.Errorf("%w; %s", operations.NewExpiredIntentError(pending),
		describeJanitorListing(registrationID, observed, faults))
}

// describeJanitorListing names the installations of registrationID the
// janitor's last pass listed, so an expired wait shows which account and
// repositories GitHub reported instead of the ones the intent expected, and
// any fault that stopped the pass for the registration. GitHub's text is
// quoted.
func describeJanitorListing(
	registrationID int64,
	observed []publish.JanitorObservedInstallation,
	faults []publish.JanitorRegistrationFault,
) string {
	var description string
	if len(observed) == 0 {
		description = fmt.Sprintf("the janitor's last pass listed no installation of registration %d", registrationID)
	} else {
		listed := make([]string, len(observed))
		for i, installation := range observed {
			repositories := "grants not read"
			if installation.RepositoryIDs != nil {
				repositories = fmt.Sprintf("repositories %v", installation.RepositoryIDs)
			}
			listed[i] = fmt.Sprintf("installation %d (account %q, ID %d; repository selection %q; %s)",
				installation.InstallationID, installation.AccountLogin, installation.AccountID,
				installation.RepositorySelection, repositories)
		}
		description = fmt.Sprintf("the janitor's last pass listed, for registration %d: %s",
			registrationID, strings.Join(listed, ", "))
	}
	for _, fault := range faults {
		if fault.RegistrationID == registrationID {
			description += fmt.Sprintf("; that pass could not complete the registration: %v", fault.Err)
		}
	}
	return description
}

func installationURLForKeystore(
	keystore *publish.Keystore,
	client *http.Client,
	apiBase, remoteBase string,
	registrationID int64,
) (string, error) {
	apps, err := keystore.ListApps()
	if err != nil {
		return "", err
	}
	var registration *publish.AppRegistration
	for _, app := range apps {
		if app.AppID != registrationID {
			continue
		}
		if registration != nil {
			return "", errors.New("registration ID resolves to multiple local Apps")
		}
		candidate := app.Registration()
		registration = &candidate
	}
	if registration == nil {
		return "", fmt.Errorf("registration %d has no local App credentials", registrationID)
	}
	onboarder := publish.NewCredentialOnboarder(
		keystore,
		client,
		apiBase,
		remoteBase,
		time.Now,
		nil,
	)
	return onboarder.InstallationURL(*registration)
}

func detectRecipe(ctx context.Context, gitPath, sourceDir, commit string) ([]byte, error) {
	recipe, err := verify.ReadRecipeAtCommit(ctx, gitPath, sourceDir, commit)
	if err != nil {
		return nil, fmt.Errorf("detect recipe: %w", err)
	}
	return recipe, nil
}

func trustedInstallation(
	ctx context.Context,
	authority publish.InstallationAuthoritySource,
	localRegistrationIDs []int64,
	selectedRegistrationID, repositoryID int64,
) (*publish.TrustedInstallation, error) {
	var found *publish.TrustedInstallation
	var foundRegistrationID int64
	for _, registrationID := range localRegistrationIDs {
		snapshot, err := authority.InstallationAuthority(ctx, registrationID)
		if err != nil {
			return nil, err
		}
		for _, binding := range snapshot.TrustedInstallations {
			for _, id := range binding.RepositoryIDs {
				if id == repositoryID {
					if found != nil {
						return nil, fmt.Errorf(
							"repository %d is trusted by multiple local App installations: %w",
							repositoryID, publish.ErrAmbiguousInstallation,
						)
					}
					candidate := binding
					found = &candidate
					foundRegistrationID = registrationID
				}
			}
		}
	}
	if found != nil && foundRegistrationID != selectedRegistrationID {
		return nil, fmt.Errorf(
			"repository %d is already trusted under registration %d, not selected registration %d: %w",
			repositoryID, foundRegistrationID, selectedRegistrationID,
			publish.ErrAmbiguousInstallation,
		)
	}
	return found, nil
}

type onboardingJanitorGate struct {
	janitor onboardJanitor
}

func (g onboardingJanitorGate) AllowsRepository(
	registrationID, installationID, repositoryID int64,
) bool {
	return g.janitor.AwaitAllowsRepository(
		registrationID, installationID, repositoryID,
	)
}

func (g onboardingJanitorGate) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	return g.janitor.AwaitPendingReady(envelope)
}

func withInstallationJanitor(
	ctx context.Context,
	st *store.Store,
	authority *publish.InstallationAuthorityStore,
	keystore *publish.Keystore,
	client *http.Client,
	apiBase string,
	registrationID int64,
	wait time.Duration,
	stderr io.Writer,
	ready func(*publish.InstallationJanitor) (bool, error),
	run func(*publish.InstallationJanitor) error,
) error {
	if wait <= 0 {
		return errors.New("-install-wait must be positive")
	}
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		return err
	}
	janitor, err := publish.NewInstallationJanitor(
		keystore,
		client,
		apiBase,
		authority,
		authority,
		recorder,
		recorder,
		time.Now,
		daemoncompose.DefaultJanitorRemovalBound,
	)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- janitor.Run(runCtx, 500*time.Millisecond) }()
	if err := awaitTrustedInstallation(
		func() (bool, error) { return ready(janitor) },
		janitor.RegistrationFaults, registrationID, wait, stderr, cancel, done,
	); err != nil {
		return err
	}
	runErr := run(janitor)
	cancel()
	return errors.Join(runErr, <-done)
}

// awaitTrustedInstallation polls ready until it holds, the wait runs out, or
// the janitor stops. done carries the janitor's Run result, and cancel stops
// it. A nil return means ready held and the janitor still runs; every error
// return has already stopped the janitor and received from done, so the
// caller receives from done only after a nil return.
//
// While it waits, it prints the janitor's fault for registrationID to stderr
// when its text first appears, changes, or clears; a fault each pass
// republishes unchanged prints once. A mint hold that ends at or after the
// wait's deadline fails the wait at once, since no pass can cover the
// registration in time. The faults are diagnostics only: ready stays the sole
// gate.
func awaitTrustedInstallation(
	ready func() (bool, error),
	faults func() []publish.JanitorRegistrationFault,
	registrationID int64,
	wait time.Duration,
	stderr io.Writer,
	cancel context.CancelFunc,
	done <-chan error,
) error {
	deadline := time.Now().Add(wait)
	stop := func(err error) error {
		cancel()
		return errors.Join(err, <-done)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	lastFault := ""
	// observe reads the registration's current faults, so it must run before
	// cancel: they are empty once the janitor stops.
	observe := func() []publish.JanitorRegistrationFault {
		current := registrationFaults(faults(), registrationID)
		text := faultText(current)
		if text != lastFault {
			if text == "" {
				_, _ = fmt.Fprintf(stderr, "onboard: janitor fault for registration %d cleared\n", registrationID)
			} else {
				_, _ = fmt.Fprintf(stderr, "onboard: janitor cannot cover registration %d yet: %s\n", registrationID, text)
			}
			lastFault = text
		}
		return current
	}
	for {
		isReady, readyErr := ready()
		if readyErr != nil {
			return stop(readyErr)
		}
		if isReady {
			return nil
		}
		for _, fault := range observe() {
			var held *publish.JanitorMintHeldError
			if errors.As(fault.Err, &held) && !held.HeldUntil.Before(deadline) {
				return stop(fmt.Errorf(
					"wait for selected installation: installation %d's mint hold ends at %s, at or after this wait's end at %s: %w",
					held.InstallationID,
					held.HeldUntil.UTC().Format(time.RFC3339),
					deadline.UTC().Format(time.RFC3339),
					fault.Err,
				))
			}
		}
		select {
		case err := <-done:
			if err == nil {
				return errors.New("installation janitor stopped before the grant matched")
			}
			return err
		case <-ticker.C:
		case <-timer.C:
			observe()
			cause := fmt.Sprintf("the janitor reported no fault for registration %d", registrationID)
			if lastFault != "" {
				cause = fmt.Sprintf("the janitor's last fault for registration %d: %s", registrationID, lastFault)
			}
			return stop(fmt.Errorf("wait for selected installation: %w; %s", context.DeadlineExceeded, cause))
		}
	}
}

// registrationFaults keeps the faults that name registrationID.
func registrationFaults(
	faults []publish.JanitorRegistrationFault, registrationID int64,
) []publish.JanitorRegistrationFault {
	var kept []publish.JanitorRegistrationFault
	for _, fault := range faults {
		if fault.RegistrationID == registrationID {
			kept = append(kept, fault)
		}
	}
	return kept
}

// faultText joins the faults' messages, or is empty when there are none.
func faultText(faults []publish.JanitorRegistrationFault) string {
	texts := make([]string, len(faults))
	for i, fault := range faults {
		texts[i] = fault.Err.Error()
	}
	return strings.Join(texts, "; ")
}
