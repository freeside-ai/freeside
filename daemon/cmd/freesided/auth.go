package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// runAuthMain is the enrollment lifecycle verb (plan §5.4, §10): `auth add`
// enrolls one harness client for an identity, `auth list` shows identities
// and their enrollments, and `auth adopt` enrolls the flag-selected identities
// over the stores they already hold and emits the tree patch selecting them.
// `auth prepare` records the identities a deputy settings file binds over
// their existing stores on a stopped daemon, adopts the tree, and prints the
// review configuration digest prod's start requires (#3711).
// `auth check-volume` checks, read-only, that a Claude credential volume
// holds a valid setup token (#3984).
// `auth migrate-tree` prints the patch that moves a committed tree off agent
// and offer documents (#2599). `auth refresh-usage` refreshes a pool's usage
// record through the running daemon, and `auth set-collector` reassigns the
// enrollment that collects it.
// `auth re-enroll` signs an enrolled Antigravity CLI in again on its home,
// and `auth withdraw-approval` ends its standing call approval (#3946).
// `auth seed-exhausted` is an exit-run fixture that marks a pool's window
// exhausted.
func runAuthMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runAuthCommand(ctx, args, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided auth:", err)
		os.Exit(1)
	}
}

func runAuthCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: freesided auth add|adopt|check-volume|list|migrate-tree|prepare|re-enroll|refresh-usage|seed-exhausted|set-collector|withdraw-approval [flags]")
	}
	switch args[0] {
	case "add":
		return runAuthAddCommand(ctx, args[1:], stdin, stdout, stderr, productionAuthAddDeps())
	case "adopt":
		return runAuthAdoptCommand(ctx, args[1:], stdout, stderr, productionAuthAdoptDeps())
	case "check-volume":
		return runAuthCheckVolumeCommand(ctx, args[1:], stdout, stderr, productionAuthCheckVolumeDeps())
	case "list":
		return runAuthListCommand(ctx, args[1:], stdout, stderr)
	case "migrate-tree":
		return runAuthMigrateTreeCommand(ctx, args[1:], stdout, stderr)
	case "prepare":
		return runAuthPrepareCommand(ctx, args[1:], stdout, stderr, productionAuthPrepareDeps())
	case "re-enroll":
		return runAuthReEnrollCommand(ctx, args[1:], stdin, stdout, stderr, productionAuthReEnrollDeps())
	case "refresh-usage":
		return runAuthRefreshUsageCommand(ctx, args[1:], stdout, stderr)
	case "seed-exhausted":
		return runAuthSeedExhaustedCommand(ctx, args[1:], stdout, stderr)
	case "set-collector":
		return runAuthSetCollectorCommand(ctx, args[1:], stdout, stderr)
	case "withdraw-approval":
		return runAuthWithdrawApprovalCommand(ctx, args[1:], stdout, stderr)
	}
	return fmt.Errorf("unknown auth command %q (want add, adopt, check-volume, list, migrate-tree, prepare, re-enroll, refresh-usage, seed-exhausted, set-collector, or withdraw-approval)", args[0])
}
