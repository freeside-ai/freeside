package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/macverify"
)

func runGoCacheMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runCacheCommand(ctx, "go-cache", args, os.Stdout, os.Stderr, macverify.PopulateGoCache); err != nil {
		fmt.Fprintln(os.Stderr, "freesided go-cache:", err)
		os.Exit(1)
	}
}
