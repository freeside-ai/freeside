package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runExecutionHostCountMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runExecutionHostCountCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided execution-host-count:", err)
		os.Exit(1)
	}
}

const executionHostCountRoute = "/execution-hosts/cordoned-count"

type executionHostCountConfig struct {
	DBPath string
	HostID domain.ExecutionHostID
	Count  *int
}

type executionHostCountResult struct {
	HostID      domain.ExecutionHostID `json:"host_id"`
	Override    *int                   `json:"cordoned_count_override"`
	Count       int                    `json:"cordoned_count"`
	Changed     bool                   `json:"changed"`
	TakesEffect string                 `json:"takes_effect"`
}

func runExecutionHostCountCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	cfg, err := parseExecutionHostCountConfig(args, stderr)
	if err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, executionHostCountRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	result := executionHostCountResult{HostID: cfg.HostID, TakesEffect: nextAdmissionTakeEffect}
	err = handle.store.Write(ctx, func(tx *store.WriteTx) error {
		changed, err := tx.SetExecutionHostCordonedCountOverride(ctx, cfg.HostID, cfg.Count)
		if err != nil {
			return err
		}
		host, err := tx.ExecutionHost(ctx, cfg.HostID)
		if err != nil {
			return err
		}
		result.Changed, result.Override, result.Count = changed, host.CordonedCountOverride, host.CordonedCount()
		return nil
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("no execution host %q", cfg.HostID)
	case err != nil:
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write execution host count result: %w", err)
	}
	return nil
}

func parseExecutionHostCountConfig(args []string, output io.Writer) (executionHostCountConfig, error) {
	if len(args) == 0 || (args[0] != "set" && args[0] != "clear") {
		return executionHostCountConfig{}, errors.New("usage: execution-host-count set -db <path> -host <id> -count <n> | " +
			"execution-host-count clear -db <path> -host <id>")
	}
	verb := args[0]
	var (
		cfg   executionHostCountConfig
		host  string
		count int
	)
	flags := flag.NewFlagSet("freesided execution-host-count "+verb, flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&cfg.DBPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&host, "host", "", "execution host id (required)")
	if verb == "set" {
		flags.IntVar(&count, "count", 0, fmt.Sprintf(
			"how many cordoned launches the host runs at once, at least 1; the default is %d",
			domain.DefaultCordonedCount))
	}
	if err := flags.Parse(args[1:]); err != nil {
		return executionHostCountConfig{}, err
	}
	if flags.NArg() != 0 {
		return executionHostCountConfig{}, errors.New("unexpected positional arguments")
	}
	switch {
	case cfg.DBPath == "":
		return executionHostCountConfig{}, errors.New("-db is required")
	case host == "":
		return executionHostCountConfig{}, errors.New("-host is required")
	case verb == "set" && count < 1:
		return executionHostCountConfig{}, fmt.Errorf("-count %d: a host's cordoned count is at least 1", count)
	}
	cfg.HostID = domain.ExecutionHostID(host)
	if verb == "set" {
		cfg.Count = &count
	}
	return cfg, nil
}
