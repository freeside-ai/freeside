package main

import (
	"context"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/commitplancheck"
)

func runCommitPlanMain(args []string) {
	os.Exit(commitplancheck.Run(context.Background(), args, os.Stdout, os.Stderr))
}
