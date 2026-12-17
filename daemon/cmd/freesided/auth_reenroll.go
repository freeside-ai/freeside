package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errAuthReEnrollClientUnsupported = errors.New("re-enrollment is supported only for antigravity_cli")

type authReEnrollConfig struct {
	antigravitySignInRequest
	ApprovedRecipes digestSetFlag
}

func runAuthReEnrollCommand(
	ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, deps antigravityDeps,
) (err error) {
	cfg, err := parseAuthReEnrollConfig(args, stderr)
	if err != nil {
		return err
	}
	terminal, restore, err := openAntigravityTerminal(deps, cfg.antigravitySignInConfig, stdin, stdout, stderr)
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
	return signInAntigravity(ctx, st, deps, cfg.antigravitySignInRequest, terminal, stdout, stderr)
}

func parseAuthReEnrollConfig(args []string, stderr io.Writer) (authReEnrollConfig, error) {
	cfg := authReEnrollConfig{ApprovedRecipes: digestSetFlag{}}
	var (
		client, identity, agentCLI string
		signIn                     antigravitySignInFlags
	)
	flags := flag.NewFlagSet("freesided auth re-enroll", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.StringVar(&client, "client", "", "harness client: antigravity_cli (required)")
	flags.StringVar(&identity, "auth-identity", "", "enrolled auth identity id (required)")
	flags.StringVar(&cfg.Account, "account", "",
		"the Google account label the enrollment was recorded with (required)")
	flags.StringVar(&agentCLI, "agent-cli", "",
		"absolute path of the pinned Antigravity CLI that signs in on the daemon's host")
	signIn.register(flags)
	flags.Var(&cfg.ApprovedRecipes, "approved-recipe", "approved verification-recipe digest (repeatable); "+
		"a fresh store with no recipe-gated evidence needs none")
	if err := flags.Parse(args); err != nil {
		return authReEnrollConfig{}, err
	}
	if flags.NArg() != 0 {
		return authReEnrollConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	for _, flag := range []struct{ name, value string }{
		{"db", cfg.DBPath}, {"client", client}, {"auth-identity", identity}, {"account", cfg.Account},
	} {
		if flag.value == "" {
			return authReEnrollConfig{}, fmt.Errorf("-%s is required", flag.name)
		}
	}
	if domain.HarnessClientKind(client) != domain.HarnessClientAntigravityCLI {
		return authReEnrollConfig{}, fmt.Errorf("-client %s: %w", client, errAuthReEnrollClientUnsupported)
	}
	cfg.EnrollmentID = domain.ClientEnrollmentID(identity + "/" + client)
	var err error
	if cfg.antigravitySignInConfig, err = signIn.resolve(agentCLI); err != nil {
		return authReEnrollConfig{}, err
	}
	return cfg, nil
}
