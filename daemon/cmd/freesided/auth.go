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
		return errors.New("usage: freesided auth add|adopt|check-volume|host-tokens|list|migrate-tree|prepare|re-enroll|refresh-usage|seed-exhausted|set-collector|withdraw-approval [flags]")
	}
	switch args[0] {
	case "add":
		return runAuthAddCommand(ctx, args[1:], stdin, stdout, stderr, productionAuthAddDeps())
	case "adopt":
		return runAuthAdoptCommand(ctx, args[1:], stdout, stderr, productionAuthAdoptDeps())
	case "check-volume":
		return runAuthCheckVolumeCommand(ctx, args[1:], stdout, stderr, productionAuthCheckVolumeDeps())
	case "host-tokens":
		return runAuthHostTokensCommand(ctx, args[1:], stdout, stderr)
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
	return fmt.Errorf("unknown auth command %q (want add, adopt, check-volume, host-tokens, list, migrate-tree, prepare, re-enroll, refresh-usage, seed-exhausted, set-collector, or withdraw-approval)", args[0])
}
