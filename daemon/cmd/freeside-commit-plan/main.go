package main

import (
	"context"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/commitplancheck"
)

func main() {
	os.Exit(commitplancheck.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
