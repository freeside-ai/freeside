package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/term"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

// authAddDeps are the side-effecting collaborators a test replaces: the Codex
// token endpoint, the container runtime, the model discoveries that run on
// it, and, for Antigravity, the runtime that attaches a terminal and the
// terminal itself.
type authAddDeps struct {
	codexRefresher      ward.CodexAuthRefresher
	runtime             func(containerBin string) ward.Runtime
	modelDiscovery      func(runtime ward.Runtime) daemoncompose.ClaudeModelDiscoverer
	codexModelDiscovery func(runtime ward.Runtime) daemoncompose.CodexModelDiscoverer
	attachedRuntime     func(containerBin string) ward.AttachedRuntime
	terminal            antigravityTerminalFunc
}

func productionAuthAddDeps() authAddDeps {
	return authAddDeps{
		codexRefresher: ward.NewCodexAuthHTTPRefresher(),
		runtime:        func(bin string) ward.Runtime { return ward.NewCLIRuntime(bin) },
		// auth add authorizes no rig resources, as its enrollment probe doesn't.
		modelDiscovery: func(runtime ward.Runtime) daemoncompose.ClaudeModelDiscoverer {
			return daemoncompose.ProductionClaudeModelDiscoverer(runtime, nil)
		},
		codexModelDiscovery: func(runtime ward.Runtime) daemoncompose.CodexModelDiscoverer {
			return daemoncompose.ProductionCodexModelDiscoverer(runtime, nil)
		},
		attachedRuntime: func(bin string) ward.AttachedRuntime { return ward.NewCLIRuntime(bin) },
		terminal:        operatorTerminal,
	}
}

type authAddConfig struct {
	DBPath          string
	ProjectID       string
	Client          domain.HarnessClientKind
	AuthIdentityID  string
	Route           string
	CostOwner       string
	ApprovedRecipes digestSetFlag

	// Codex: the enroll-codex input and live-store flags.
	InputRoot, InputFile, AuthStoreRoot, AuthStorePath string

	// Claude: the attested account, the volume to author, and the images
	// that author it and probe the token. Codex takes AgentImage and
	// ContainerBin too, optionally, for model discovery. Antigravity takes
	// Account, ContainerBin, and AgentImage (the agy image its guests run).
	Account, AuthVolume, ContainerBin, ExporterImage, AgentImage string

	// Antigravity: the home volume to create, and the standing call
	// approval the owner gives with the sign-in.
	HomeVolume   string
	CallApproval []domain.AntigravityCallKind
}

// runAuthAddCommand enrolls one harness client for a new or existing
// identity. It refuses a running daemon like enroll-codex: both paths take
// the identity's mutation lease and write a store the daemon may be reading.
func runAuthAddCommand(
	ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, deps authAddDeps,
) (err error) {
	cfg, err := parseAuthAddConfig(args, stderr)
	if err != nil {
		return err
	}
	var token ward.SetupToken
	if cfg.Client == domain.HarnessClientClaudeCode {
		// Read the token before opening anything, so a bad paste costs no
		// lock and no store write.
		if token, err = readSetupToken(stdin, stderr); err != nil {
			return err
		}
	}
	var terminal ward.AntigravityTerminal
	if cfg.Client == domain.HarnessClientAntigravityCLI {
		// Claim the terminal before opening anything, so a run without one
		// costs no lock and no store write.
		var restore func() error
		if terminal, restore, err = deps.terminal(stdin, stdout, stderr); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, restore()) }()
	}
	lock, err := requireNoDaemon("auth add", cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	st, _, err := openStoreWithTopicKey(ctx, cfg.DBPath, store.Options{ApprovedRecipes: cfg.ApprovedRecipes})
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	adapters, err := wardstore.New(st)
	if err != nil {
		return err
	}
	identityID := domain.AuthIdentityID(cfg.AuthIdentityID)
	// The shape plan §5.4's lineup example uses: one enrollment per identity
	// and client. A second route on one client for one identity would collide
	// and refuse as an existing enrollment.
	enrollmentID := domain.ClientEnrollmentID(cfg.AuthIdentityID + "/" + string(cfg.Client))
	var result any
	switch cfg.Client {
	case domain.HarnessClientCodexCLI:
		result, err = ward.EnrollCodexAuth(ctx, ward.CodexAuthEnrollmentConfig{
			InputRoot: cfg.InputRoot, InputFile: cfg.InputFile,
			AuthStoreRoot: cfg.AuthStoreRoot, AuthStorePath: cfg.AuthStorePath,
			AuthIdentityID: identityID, ProjectID: domain.ProjectID(cfg.ProjectID),
			Enrollment: &ward.CodexClientEnrollmentRequest{
				EnrollmentID: enrollmentID, Route: cfg.Route, CostOwner: cfg.CostOwner,
			},
			Journal: adapters.Enrollment, AuthStoreLeaser: adapters.Leaser,
			AuthRefresher: deps.codexRefresher,
		})
		if errors.Is(err, ward.ErrCodexAuthAlreadyEnrolled) {
			result, err = adoptEnrolledCodexStore(ctx, adapters, cfg, identityID, enrollmentID, stderr)
		}
		if err == nil {
			discoverCodexAfterAuthChange(ctx, st, deps.runtime, deps.codexModelDiscovery, cfg.ContainerBin, cfg.AgentImage,
				cfg.AuthStoreRoot, cfg.AuthStorePath, []domain.ClientEnrollmentID{enrollmentID}, stderr)
		}
	case domain.HarnessClientClaudeCode:
		runtime := deps.runtime(cfg.ContainerBin)
		result, err = ward.EnrollClaudeSetupToken(ctx, ward.ClaudeAuthEnrollmentConfig{
			Token: token, AuthIdentityID: identityID, EnrollmentID: enrollmentID,
			Route: cfg.Route, CostOwner: cfg.CostOwner, AccountBinding: cfg.Account,
			Volume: cfg.AuthVolume, Runtime: runtime,
			ExporterImage: cfg.ExporterImage, AgentImage: cfg.AgentImage,
			Store: adapters.Claude, AuthStoreLeaser: adapters.Leaser,
		})
		if err == nil {
			discoverAfterEnrollment(ctx, st, deps.modelDiscovery(runtime), cfg.AgentImage, token, enrollmentID, stderr)
		}
	case domain.HarnessClientAntigravityCLI:
		_, _ = fmt.Fprint(stderr, antigravitySignInGuidance)
		var enrolled ward.AntigravityEnrollmentResult
		enrolled, err = ward.EnrollAntigravity(ctx, ward.AntigravityEnrollmentConfig{
			AuthIdentityID: identityID, EnrollmentID: enrollmentID,
			Route: cfg.Route, CostOwner: cfg.CostOwner, AccountBinding: cfg.Account,
			Volume: cfg.HomeVolume, Runtime: deps.attachedRuntime(cfg.ContainerBin),
			AgentImage: cfg.AgentImage, Terminal: terminal, CallApproval: cfg.CallApproval,
			Store: adapters.Claude, AuthStoreLeaser: adapters.Leaser,
		})
		if err == nil {
			return reportAntigravityResult(stdout, stderr, enrolled)
		}
	}
	if err != nil {
		if errors.Is(err, domain.ErrUnapprovedRecipe) {
			return fmt.Errorf(
				"the store contains recipe-gated evidence; pass each approved "+
					"verification-recipe digest with -approved-recipe: %w", err)
		}
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write enrollment result: %w", err)
	}
	return nil
}

// adoptEnrolledCodexStore records the Codex client enrollment over the live
// store of an identity whose first enrollment already finished (an
// enroll-codex run, or an earlier auth add), as auth adopt does. That store is verified and its login is spent, so the input
// login is never read: writing it over the store would break the reviewer.
// Adoption binds the account the store's own tokens name, and reuses the
// enrollment when an earlier auth add already recorded it.
func adoptEnrolledCodexStore(
	ctx context.Context, adapters *wardstore.Adapters, cfg authAddConfig,
	identityID domain.AuthIdentityID, enrollmentID domain.ClientEnrollmentID, stderr io.Writer,
) (ward.CodexAuthEnrollmentResult, error) {
	stored, err := adapters.Leaser.GetIdentity(ctx, identityID)
	if err != nil {
		return ward.CodexAuthEnrollmentResult{}, err
	}
	// auth add keeps an owned identity's cost owner when none is given;
	// adoption takes it explicitly.
	costOwner := cfg.CostOwner
	if costOwner == "" {
		costOwner = stored.CostOwner
	}
	if costOwner == "" {
		return ward.CodexAuthEnrollmentResult{}, fmt.Errorf(
			"auth identity %s has no cost owner; name one with -cost-owner to enroll it", identityID)
	}
	identity, err := adoptableIdentity(ctx, adapters, identityID, costOwner)
	if err != nil {
		return ward.CodexAuthEnrollmentResult{}, err
	}
	adopted, err := ward.AdoptCodexAuth(ctx, ward.CodexAuthAdoptionConfig{
		AuthAdoptionConfig: ward.AuthAdoptionConfig{
			Identity: identity, EnrollmentID: enrollmentID, Route: cfg.Route, CostOwner: costOwner,
			Store: adapters.Adoption, AuthStoreLeaser: adapters.Leaser,
		},
		AuthStoreRoot: cfg.AuthStoreRoot,
	})
	if err != nil {
		return ward.CodexAuthEnrollmentResult{}, err
	}
	verb := "recorded"
	if adopted.Reused {
		// Reuse records nothing, so a different route would be reported as
		// enrolled without being so.
		if adopted.Enrollment.Route != cfg.Route {
			return ward.CodexAuthEnrollmentResult{}, fmt.Errorf(
				"auth identity %s is already enrolled as %s on route %q, not %q",
				identityID, adopted.Enrollment.ID, adopted.Enrollment.Route, cfg.Route)
		}
		verb = "reused"
	}
	_, _ = fmt.Fprintf(stderr, "auth identity %s's first enrollment already finished; auth add %s "+
		"client enrollment %s over its live store and did not use the login at -input-file\n",
		identityID, verb, adopted.Enrollment.ID)
	generation := adopted.Generation
	if generation.StoreManifestDigest == nil {
		return ward.CodexAuthEnrollmentResult{}, fmt.Errorf("client enrollment %s generation %d: %w",
			adopted.Enrollment.ID, generation.Ordinal, domain.ErrGenerationUndigested)
	}
	result := ward.CodexAuthEnrollmentResult{
		AuthIdentityID: identityID, AuthStorePath: generation.AuthStoreVolume,
		LeaseFence: generation.LeaseFence, AuthStoreDigest: *generation.StoreManifestDigest,
		EnrollmentID: adopted.Enrollment.ID,
	}
	if generation.TokenExpiry != nil {
		result.AccessTokenExpiresAt = *generation.TokenExpiry
	}
	return result, nil
}

func parseAuthAddConfig(args []string, stderr io.Writer) (authAddConfig, error) {
	cfg := authAddConfig{ApprovedRecipes: digestSetFlag{}}
	var client, approveCalls string
	flags := flag.NewFlagSet("freesided auth add", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.StringVar(&client, "client", "", "harness client: codex_cli, claude_code, or antigravity_cli (required)")
	flags.StringVar(&cfg.AuthIdentityID, "auth-identity", "", "auth identity id, new or existing (required)")
	flags.StringVar(&cfg.Route, "route", "", "route fragment id the credential is valid for (required)")
	flags.StringVar(&cfg.CostOwner, "cost-owner", "",
		"who pays for the identity's usage (required for a new or ownerless identity; must match an existing one)")
	flags.Var(&cfg.ApprovedRecipes, "approved-recipe", "approved verification-recipe digest (repeatable); "+
		"a fresh store with no recipe-gated evidence needs none")
	flags.StringVar(&cfg.ProjectID, "project", "", "codex_cli: project id for the re-enrollment attention item: "+
		"the deputy settings' repository.project")
	flags.StringVar(&cfg.InputRoot, "input-root", "", "codex_cli: private root containing the operator login")
	flags.StringVar(&cfg.InputFile, "input-file", "", "codex_cli: operator-generated auth.json under input-root")
	flags.StringVar(&cfg.AuthStoreRoot, "auth-store-root", "", "codex_cli: separate private root containing live Codex auth stores")
	flags.StringVar(&cfg.AuthStorePath, "auth-store", "", "codex_cli: live auth.json path under auth-store-root")
	flags.StringVar(&cfg.Account, "account", "",
		"claude_code: operator-attested subscription account the token belongs to; "+
			"antigravity_cli: operator's label for the Google account that signs in")
	flags.StringVar(&cfg.AuthVolume, "auth-volume", "", "claude_code: credential volume to create")
	flags.StringVar(&cfg.HomeVolume, "home-volume", "", "antigravity_cli: home volume to create for the CLI's sign-in")
	flags.StringVar(&approveCalls, "approve-calls", "", approveCallsUsage)
	flags.StringVar(&cfg.ContainerBin, "container-bin", "container", "Apple container CLI path")
	flags.StringVar(&cfg.ExporterImage, "exporter-image", "", "claude_code: digest-pinned exporter image")
	flags.StringVar(&cfg.AgentImage, "agent-image", "",
		"claude_code: digest-pinned Claude agent image the provider probe runs; "+
			"codex_cli: optional digest-pinned Codex image model discovery runs in; "+
			"antigravity_cli: digest-pinned agy image the sign-in and its checks run in")
	if err := flags.Parse(args); err != nil {
		return authAddConfig{}, err
	}
	if flags.NArg() != 0 {
		return authAddConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	cfg.Client = domain.HarnessClientKind(client)
	required := []struct{ name, value string }{
		{"db", cfg.DBPath}, {"client", client}, {"auth-identity", cfg.AuthIdentityID}, {"route", cfg.Route},
	}
	switch cfg.Client {
	case domain.HarnessClientCodexCLI:
		required = append(required, []struct{ name, value string }{
			{"project", cfg.ProjectID},
			{"input-root", cfg.InputRoot},
			{"input-file", cfg.InputFile},
			{"auth-store-root", cfg.AuthStoreRoot},
			{"auth-store", cfg.AuthStorePath},
		}...)
	case domain.HarnessClientClaudeCode:
		required = append(required, []struct{ name, value string }{
			{"account", cfg.Account},
			{"auth-volume", cfg.AuthVolume},
			{"exporter-image", cfg.ExporterImage},
			{"agent-image", cfg.AgentImage},
		}...)
	case domain.HarnessClientAntigravityCLI:
		required = append(required, []struct{ name, value string }{
			{"account", cfg.Account},
			{"home-volume", cfg.HomeVolume},
			{"agent-image", cfg.AgentImage},
		}...)
	default:
		if client != "" {
			return authAddConfig{}, fmt.Errorf("-client %q is not codex_cli, claude_code, or antigravity_cli", client)
		}
	}
	for _, flag := range required {
		if flag.value == "" {
			return authAddConfig{}, fmt.Errorf("-%s is required", flag.name)
		}
	}
	if cfg.AgentImage != "" && domain.ImageRef(cfg.AgentImage).Validate() != nil {
		return authAddConfig{}, errors.New("-agent-image must be digest-pinned")
	}
	if cfg.Client != domain.HarnessClientAntigravityCLI {
		if approveCalls != "" {
			return authAddConfig{}, fmt.Errorf("-approve-calls applies only to antigravity_cli, not %s", client)
		}
		return cfg, nil
	}
	var err error
	if cfg.CallApproval, err = parseAntigravityCallApproval(approveCalls); err != nil {
		return authAddConfig{}, err
	}
	return cfg, nil
}

// readSetupToken takes the Claude setup token from standard input, never
// argv, so it stays out of the process table and shell history. At a
// terminal it prompts on stderr and reads without echo; otherwise it reads
// one line, as setup -registration-code-stdin does. Errors are fixed strings:
// a reader error may carry recently read bytes.
func readSetupToken(stdin io.Reader, stderr io.Writer) (ward.SetupToken, error) {
	if stdin == nil {
		return ward.SetupToken{}, errors.New("setup token standard input is unavailable")
	}
	var payload []byte
	if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		_, _ = fmt.Fprint(stderr, "Setup token (from claude setup-token): ")
		line, err := term.ReadPassword(int(file.Fd()))
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return ward.SetupToken{}, errors.New("read setup token from the terminal")
		}
		payload = line
	} else {
		body, err := io.ReadAll(io.LimitReader(stdin, ward.MaxSetupTokenBytes+2))
		if err != nil {
			return ward.SetupToken{}, errors.New("read setup token from standard input")
		}
		payload = body
		if n := len(payload); n > 0 && payload[n-1] == '\n' {
			payload = payload[:n-1]
		}
		if n := len(payload); n > 0 && payload[n-1] == '\r' {
			payload = payload[:n-1]
		}
	}
	return ward.NewSetupToken(payload)
}

// discoverAfterEnrollment records a new enrollment's model catalog. It never
// fails the enrollment: a failed discovery prints one warning and the next
// daemon start tries again.
func discoverAfterEnrollment(
	ctx context.Context, st *store.Store, discover daemoncompose.ClaudeModelDiscoverer, image string, token ward.SetupToken,
	enrollment domain.ClientEnrollmentID, stderr io.Writer,
) {
	if _, err := daemoncompose.RecordClaudeModelCatalog(ctx, st, discover, image, token, enrollment,
		func() time.Time { return time.Now().UTC() }); err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: model discovery for %s failed; the next daemon start retries it: %v\n",
			enrollment, err)
	}
}

// discoverCodexAfterAuthChange records the model catalog of each Codex
// enrollment an auth command just enrolled or renewed, under the live store
// it wrote. It never fails the command: without an image it prints how the
// catalog will be discovered, and a failed discovery prints one warning. The
// command holds the daemon lock and has released its mutation lease, so no
// mutation runs beside the read and no read hold is taken.
func discoverCodexAfterAuthChange(
	ctx context.Context, st *store.Store, runtime func(string) ward.Runtime,
	discovery func(ward.Runtime) daemoncompose.CodexModelDiscoverer, containerBin, image, storeRoot, storePath string,
	enrollments []domain.ClientEnrollmentID, stderr io.Writer,
) {
	if len(enrollments) == 0 {
		return
	}
	if image == "" {
		_, _ = fmt.Fprintf(stderr, "note: model discovery for %v skipped without -agent-image; "+
			"the next daemon start with a Codex reviewer discovers it\n", enrollments)
		return
	}
	now := func() time.Time { return time.Now().UTC() }
	err := func() error {
		credential, err := ward.ReviewSnapshotProbeCredential(
			domain.HarnessClientCodexCLI, ward.CodexAuthSubscription, storeRoot, storePath, now())
		if err != nil {
			return err
		}
		report, err := discovery(runtime(containerBin))(ctx, image, credential)
		if err != nil {
			return err
		}
		for _, enrollment := range enrollments {
			if _, err := daemoncompose.RecordModelCatalog(ctx, st, report, enrollment, now); err != nil {
				return err
			}
		}
		return nil
	}()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: model discovery for %v failed; the next daemon start "+
			"with a Codex reviewer retries it: %v\n", enrollments, err)
	}
}
