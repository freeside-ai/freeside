package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/observe"
)

func runFollowMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := observe.Run(ctx, args, os.Stdout, os.Stderr, openObservation)
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "freesided follow:", err)
	stop()
	os.Exit(observe.ExitCode(err))
}
