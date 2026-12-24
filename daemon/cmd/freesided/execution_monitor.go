package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
)

const (
	executionMonitorAction  = "monitor"
	executionMonitorRoute   = "/execution-monitor"
	executionMonitorTimeout = 10 * time.Second
)

type executionMonitorCommandConfig struct {
	DBPath string
}

func runExecutionMonitorMain(args []string) {
	cfg, err := parseExecutionMonitorCommand(args, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided execution monitor:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runExecutionMonitorCommand(ctx, cfg, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "freesided execution monitor:", err)
		os.Exit(1)
	}
}

func parseExecutionMonitorCommand(args []string, stderr io.Writer) (executionMonitorCommandConfig, error) {
	flags := flag.NewFlagSet("freesided execution monitor", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path of prod (required)")
	if err := flags.Parse(args); err != nil {
		return executionMonitorCommandConfig{}, err
	}
	if flags.NArg() != 0 {
		return executionMonitorCommandConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if *dbPath == "" {
		return executionMonitorCommandConfig{}, errors.New("-db is required")
	}
	return executionMonitorCommandConfig{DBPath: *dbPath}, nil
}

func runExecutionMonitorCommand(ctx context.Context, cfg executionMonitorCommandConfig, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, executionMonitorTimeout)
	defer cancel()
	canonical, err := canonicalDatabasePath(cfg.DBPath)
	if err != nil {
		return err
	}
	client, err := newControlClient(canonical)
	if err != nil {
		return fmt.Errorf("read the running daemon's control address: %w", err)
	}
	defer client.Close()
	var report daemoncompose.ExecutionMonitorReport
	if err := client.get(ctx, executionMonitorRoute, nil, &report); err != nil {
		return err
	}
	if err := report.Validate(time.Now()); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, report.Version, report.Execution, report.Review)
	return err
}

func (p *pairingControl) registerExecutionMonitorRoute(mux *http.ServeMux, monitor *daemoncompose.ExecutionMonitor) {
	p.handleGet(mux, executionMonitorRoute, func(ctx context.Context, _ *http.Request) (any, error) {
		return monitor.Report(ctx), nil
	})
}
