package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

// errAuthReEnrollClientUnsupported refuses a client whose credential is
// renewed another way: Codex by `renew-codex`, Claude by a new setup token
// through `auth add` on a new identity.
var errAuthReEnrollClientUnsupported = errors.New("re-enrollment is supported only for antigravity_cli")

// authReEnrollDeps are the collaborators a test replaces: the runtime that
// attaches a terminal, and the terminal.
type authReEnrollDeps struct {
	attachedRuntime func(containerBin string) ward.AttachedRuntime
	terminal        antigravityTerminalFunc
}

func productionAuthReEnrollDeps() authReEnrollDeps {
	return authReEnrollDeps{
		attachedRuntime: func(bin string) ward.AttachedRuntime { return ward.NewCLIRuntime(bin) },
		terminal:        operatorTerminal,
	}
}

type authReEnrollConfig struct {
	DBPath          string
	Client          domain.HarnessClientKind
	AuthIdentityID  string
	Account         string
	AgentImage      string
	ContainerBin    string
	ApprovedRecipes digestSetFlag
	CallApproval    []domain.AntigravityCallKind
}

// runAuthReEnrollCommand signs an enrolled Antigravity CLI in again on the
// home volume it already has, and records the next generation with the
// owner's new call approval; the earlier approval ends when the re-sign-in
// begins, even if it then fails. It refuses a
// running daemon, as auth add does: it takes the identity's mutation lease
// and the sign-in guest writes the home a review may be reading.
func runAuthReEnrollCommand(
	ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, deps authReEnrollDeps,
) (err error) {
	cfg, err := parseAuthReEnrollConfig(args, stderr)
	if err != nil {
		return err
	}
	terminal, restore, err := deps.terminal(stdin, stdout, stderr)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, restore()) }()
	lock, err := requireNoDaemon("auth re-enroll", cfg.DBPath)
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
	_, _ = fmt.Fprint(stderr, antigravitySignInGuidance)
	result, err := ward.ReSignInAntigravity(ctx, ward.AntigravityReSignInConfig{
		// The id auth add derives, so the two commands name one enrollment.
		EnrollmentID:   domain.ClientEnrollmentID(cfg.AuthIdentityID + "/" + string(cfg.Client)),
		AccountBinding: cfg.Account,
		Runtime:        deps.attachedRuntime(cfg.ContainerBin), AgentImage: cfg.AgentImage, Terminal: terminal,
		CallApproval: cfg.CallApproval,
		Store:        adapters.Claude, AuthStoreLeaser: adapters.Leaser,
	})
	if err != nil {
		if errors.Is(err, domain.ErrUnapprovedRecipe) {
			return fmt.Errorf(
				"the store contains recipe-gated evidence; pass each approved "+
					"verification-recipe digest with -approved-recipe: %w", err)
		}
		return err
	}
	return reportAntigravityResult(stdout, stderr, result)
}

func parseAuthReEnrollConfig(args []string, stderr io.Writer) (authReEnrollConfig, error) {
	cfg := authReEnrollConfig{ApprovedRecipes: digestSetFlag{}}
	var client, approveCalls string
	flags := flag.NewFlagSet("freesided auth re-enroll", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.StringVar(&client, "client", "", "harness client: antigravity_cli (required)")
	flags.StringVar(&cfg.AuthIdentityID, "auth-identity", "", "enrolled auth identity id (required)")
	flags.StringVar(&cfg.Account, "account", "",
		"the Google account label the enrollment was recorded with (required)")
	flags.StringVar(&cfg.AgentImage, "agent-image", "",
		"digest-pinned agy image the sign-in and its checks run in (required)")
	flags.StringVar(&cfg.ContainerBin, "container-bin", "container", "Apple container CLI path")
	flags.StringVar(&approveCalls, "approve-calls", "", approveCallsUsage)
	flags.Var(&cfg.ApprovedRecipes, "approved-recipe", "approved verification-recipe digest (repeatable); "+
		"a fresh store with no recipe-gated evidence needs none")
	if err := flags.Parse(args); err != nil {
		return authReEnrollConfig{}, err
	}
	if flags.NArg() != 0 {
		return authReEnrollConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	for _, flag := range []struct{ name, value string }{
		{"db", cfg.DBPath},
		{"client", client},
		{"auth-identity", cfg.AuthIdentityID},
		{"account", cfg.Account},
		{"agent-image", cfg.AgentImage},
	} {
		if flag.value == "" {
			return authReEnrollConfig{}, fmt.Errorf("-%s is required", flag.name)
		}
	}
	cfg.Client = domain.HarnessClientKind(client)
	if cfg.Client != domain.HarnessClientAntigravityCLI {
		return authReEnrollConfig{}, fmt.Errorf("-client %s: %w", client, errAuthReEnrollClientUnsupported)
	}
	if domain.ImageRef(cfg.AgentImage).Validate() != nil {
		return authReEnrollConfig{}, errors.New("-agent-image must be digest-pinned")
	}
	var err error
	if cfg.CallApproval, err = parseAntigravityCallApproval(approveCalls); err != nil {
		return authReEnrollConfig{}, err
	}
	return cfg, nil
}
