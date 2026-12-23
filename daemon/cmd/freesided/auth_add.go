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

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type authAddDeps struct {
	codexRefresher credential.CodexAuthRefresher
	antigravity    antigravityDeps
}

func productionAuthAddDeps() authAddDeps {
	return authAddDeps{
		codexRefresher: credential.NewCodexAuthHTTPRefresher(),
		antigravity:    productionAntigravityDeps(),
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

	InputRoot, InputFile, AuthStoreRoot, AuthStorePath string

	Account, AuthVolume string

	StateDir, AgentCLI, AgentCLISHA256 string

	Antigravity antigravitySignInConfig
}

func (cfg authAddConfig) enrollmentID() domain.ClientEnrollmentID {
	return domain.ClientEnrollmentID(cfg.AuthIdentityID + "/" + string(cfg.Client))
}

func runAuthAddCommand(
	ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, deps authAddDeps,
) (err error) {
	cfg, err := parseAuthAddConfig(args, stderr)
	if err != nil {
		return err
	}
	if cfg.Client == domain.HarnessClientClaudeCode {
		return runAuthAddClaude(ctx, cfg, stdin, stdout, stderr)
	}
	var terminal cordon.Terminal
	if cfg.Client == domain.HarnessClientAntigravityCLI {
		var restore func() error
		if terminal, restore, err = openAntigravityTerminal(deps.antigravity, cfg.Antigravity, stdin, stdout, stderr); err != nil {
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
	if cfg.Client == domain.HarnessClientAntigravityCLI {
		return signInAntigravity(ctx, st, deps.antigravity, antigravitySignInRequest{
			antigravitySignInConfig: cfg.Antigravity, DBPath: cfg.DBPath, EnrollmentID: cfg.enrollmentID(), Account: cfg.Account,
			First: &daemoncompose.AntigravityFirstSignIn{
				AuthIdentityID: domain.AuthIdentityID(cfg.AuthIdentityID), Route: cfg.Route, CostOwner: cfg.CostOwner,
			},
		}, terminal, stdout, stderr)
	}
	leaser := credential.NewStoreLeaser(st)
	identityID := domain.AuthIdentityID(cfg.AuthIdentityID)
	enrollmentID := cfg.enrollmentID()
	var result any
	switch cfg.Client {
	case domain.HarnessClientClaudeCode:
		return errors.New("claude_code enrolls with its own host CLI")
	case domain.HarnessClientCodexCLI:
		result, err = credential.EnrollCodexAuth(ctx, credential.CodexAuthEnrollmentConfig{
			InputRoot: cfg.InputRoot, InputFile: cfg.InputFile,
			AuthStoreRoot: cfg.AuthStoreRoot, AuthStorePath: cfg.AuthStorePath,
			AuthIdentityID: identityID, ProjectID: domain.ProjectID(cfg.ProjectID),
			Enrollment: &credential.CodexClientEnrollmentRequest{
				EnrollmentID: enrollmentID, Route: cfg.Route, CostOwner: cfg.CostOwner,
			},
			Journal:         credential.NewCodexEnrollmentJournal(st, credential.NewCodexAuthStore(st, time.Now)),
			AuthStoreLeaser: leaser,
			AuthRefresher:   deps.codexRefresher,
		})
		if errors.Is(err, credential.ErrCodexAuthAlreadyEnrolled) {
			result, err = adoptEnrolledCodexStore(ctx, st, leaser, cfg, identityID, enrollmentID, stderr)
		}
		if err == nil {
			noteCodexModelDiscovery(stderr, []domain.ClientEnrollmentID{enrollmentID})
		}
	case domain.HarnessClientAntigravityCLI:
		return errors.New("antigravity_cli signs in on an execution host")
	}
	if err != nil {
		return explainEnrollmentFailure(err)
	}
	return writeEnrollmentResult(stdout, result)
}

func explainEnrollmentFailure(err error) error {
	if errors.Is(err, domain.ErrUnapprovedRecipe) {
		return fmt.Errorf(
			"the store contains recipe-gated evidence; pass each approved "+
				"verification-recipe digest with -approved-recipe: %w", err)
	}
	return err
}

func writeEnrollmentResult(stdout io.Writer, result any) error {
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write enrollment result: %w", err)
	}
	return nil
}

func adoptEnrolledCodexStore(
	ctx context.Context, st *store.Store, leaser *credential.StoreLeaser, cfg authAddConfig,
	identityID domain.AuthIdentityID, enrollmentID domain.ClientEnrollmentID, stderr io.Writer,
) (credential.CodexAuthEnrollmentResult, error) {
	stored, err := leaser.GetIdentity(ctx, identityID)
	if err != nil {
		return credential.CodexAuthEnrollmentResult{}, err
	}
	costOwner := cfg.CostOwner
	if costOwner == "" {
		costOwner = stored.CostOwner
	}
	if costOwner == "" {
		return credential.CodexAuthEnrollmentResult{}, fmt.Errorf(
			"auth identity %s has no cost owner; name one with -cost-owner to enroll it", identityID)
	}
	identity, err := adoptableIdentity(ctx, leaser, identityID, costOwner)
	if err != nil {
		return credential.CodexAuthEnrollmentResult{}, err
	}
	adopted, err := credential.AdoptCodexAuth(ctx, credential.CodexAuthAdoptionConfig{
		AuthAdoptionConfig: credential.AuthAdoptionConfig{
			Identity: identity, EnrollmentID: enrollmentID, Route: cfg.Route, CostOwner: costOwner,
			Store: credential.NewStoreAdoption(st), AuthStoreLeaser: leaser,
		},
		AuthStoreRoot: cfg.AuthStoreRoot,
	})
	if err != nil {
		return credential.CodexAuthEnrollmentResult{}, err
	}
	verb := "recorded"
	if adopted.Reused {
		if adopted.Enrollment.Route != cfg.Route {
			return credential.CodexAuthEnrollmentResult{}, fmt.Errorf(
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
		return credential.CodexAuthEnrollmentResult{}, fmt.Errorf("client enrollment %s generation %d: %w",
			adopted.Enrollment.ID, generation.Ordinal, domain.ErrGenerationUndigested)
	}
	result := credential.CodexAuthEnrollmentResult{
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
	var client string
	var signIn antigravitySignInFlags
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
	flags.StringVar(&cfg.AuthVolume, "auth-volume", "", "claude_code: name of the host token entry to write")
	signIn.register(flags)
	flags.StringVar(&cfg.StateDir, "state-dir", "",
		"claude_code: existing daemon state directory whose host token store holds the token")
	flags.StringVar(&cfg.AgentCLI, "agent-cli", "",
		"claude_code: absolute path of the Claude CLI that probes the token on this host; "+
			"antigravity_cli: absolute path of the pinned Antigravity CLI that signs in on the daemon's host")
	flags.StringVar(&cfg.AgentCLISHA256, "agent-cli-sha256", "", "claude_code: SHA-256 digest -agent-cli must match")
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
			{"state-dir", cfg.StateDir},
			{"agent-cli", cfg.AgentCLI},
			{"agent-cli-sha256", cfg.AgentCLISHA256},
		}...)
	case domain.HarnessClientAntigravityCLI:
		required = append(required, []struct{ name, value string }{
			{"account", cfg.Account},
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
	if cfg.Client == domain.HarnessClientClaudeCode {
		if err := cfg.resolveClaudeFlags(); err != nil {
			return authAddConfig{}, err
		}
	}
	if cfg.Client != domain.HarnessClientAntigravityCLI {
		if signIn.set() {
			return authAddConfig{}, fmt.Errorf("-host, -home, -approve-calls, and -telemetry-off apply only to antigravity_cli, not %s", client)
		}
		return cfg, nil
	}
	var err error
	if cfg.Antigravity, err = signIn.resolve(cfg.AgentCLI); err != nil {
		return authAddConfig{}, err
	}
	return cfg, nil
}

func readSetupToken(stdin io.Reader, stderr io.Writer) (runnerio.SetupToken, error) {
	if stdin == nil {
		return runnerio.SetupToken{}, errors.New("setup token standard input is unavailable")
	}
	var payload []byte
	if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		_, _ = fmt.Fprint(stderr, "Setup token (from claude setup-token): ")
		line, err := term.ReadPassword(int(file.Fd()))
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return runnerio.SetupToken{}, errors.New("read setup token from the terminal")
		}
		payload = line
	} else {
		body, err := io.ReadAll(io.LimitReader(stdin, runnerio.MaxSetupTokenBytes+2))
		if err != nil {
			return runnerio.SetupToken{}, errors.New("read setup token from standard input")
		}
		payload = body
		if n := len(payload); n > 0 && payload[n-1] == '\n' {
			payload = payload[:n-1]
		}
		if n := len(payload); n > 0 && payload[n-1] == '\r' {
			payload = payload[:n-1]
		}
	}
	return runnerio.NewSetupToken(payload)
}

func noteCodexModelDiscovery(stderr io.Writer, enrollments []domain.ClientEnrollmentID) {
	if len(enrollments) == 0 {
		return
	}
	_, _ = fmt.Fprintf(stderr, "note: the next daemon start with a Codex reviewer discovers the models for %v\n",
		enrollments)
}
