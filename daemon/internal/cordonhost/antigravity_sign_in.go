package cordonhost

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
)

type antigravitySignInResult struct {
	Home string `json:"home"`
	Tier string `json:"tier,omitempty"`
}

func runAntigravitySignIn(ctx context.Context, args []string, stdin, stdout, stderr *os.File) int {
	flags := flag.NewFlagSet("freesided cordon antigravity-sign-in", flag.ContinueOnError)
	flags.SetOutput(stderr)
	controlRoot := flags.String("control-root", "", "the launcher's -control-root, where the signed-in home is kept")
	cli := flags.String("agy-cli", "", "absolute path of the Antigravity CLI, which must match the build this launcher pins")
	backendConfig := cordon.BackendFlags(flags)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *controlRoot == "" || *cli == "" {
		_, _ = fmt.Fprintln(stderr, "freesided cordon antigravity-sign-in: -control-root and -agy-cli are required")
		return 2
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := antigravitySignIn(ctx, *controlRoot, *cli, backendConfig(), stdin, stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "freesided cordon antigravity-sign-in:", err)
		return 1
	}
	return 0
}

func antigravitySignIn(
	ctx context.Context, controlRoot, cli string, backendConfig cordon.BackendConfig, stdin, stdout, stderr *os.File,
) (err error) {
	terminal, restore, err := cordon.OpenTerminal(stdin, stderr, stderr)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, restore()) }()
	cfg, err := hostConfig(controlRoot, backendConfig)
	if err != nil {
		return err
	}
	backend, err := cordon.New(cfg, NoForgeSeeder{})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprint(stderr, cordon.AntigravitySignInGuidance)
	home := cordon.NewAntigravityHome()
	tier, err := backend.SignInAntigravity(ctx, home, cli, terminal)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(antigravitySignInResult{Home: home.Locator(), Tier: tier}); err != nil {
		return fmt.Errorf("write the sign-in's result: %w", err)
	}
	_, _ = fmt.Fprintf(stderr, "Record this sign-in on the daemon's host: freesided auth add or auth re-enroll "+
		"with -host and -home %s\n", home.Locator())
	return nil
}
