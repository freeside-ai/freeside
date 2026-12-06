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

	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

const updateDrainRoute = "/update-drain"

type drainAction string

const (
	drainRequest drainAction = "request"
	drainForce   drainAction = "force"
	drainCancel  drainAction = "cancel"
	drainStatus  drainAction = "status"
)

var allDrainActions = []drainAction{drainRequest, drainForce, drainCancel, drainStatus}

func (a drainAction) valid() bool {
	switch a {
	case drainRequest, drainForce, drainCancel, drainStatus:
		return true
	default:
		return false
	}
}

func runDrainMain(args []string) {
	cfg, err := parseDrainCommand(args, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided drain:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	readiness, err := runDrainCommand(ctx, cfg)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(readiness)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
}

func parseDrainCommand(args []string, stderr io.Writer) (drainCommandConfig, error) {
	flags := flag.NewFlagSet("freesided drain", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path of the running daemon (required)")
	force := flags.Bool("force", false,
		"drain and cancel every running implementation, which re-runs once the drain lifts")
	cancel := flags.Bool("cancel", false, "lift the update drain in force")
	status := flags.Bool("status", false, "print restart readiness without changing anything")
	if err := flags.Parse(args); err != nil {
		return drainCommandConfig{}, err
	}
	if flags.NArg() != 0 {
		return drainCommandConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	chosen := 0
	for _, set := range []bool{*force, *cancel, *status} {
		if set {
			chosen++
		}
	}
	if chosen > 1 {
		return drainCommandConfig{}, errors.New("-force, -cancel, and -status are exclusive")
	}
	cfg := drainCommandConfig{DBPath: *dbPath, Action: drainRequest}
	if *force {
		cfg.Action = drainForce
	}
	if *cancel {
		cfg.Action = drainCancel
	}
	if *status {
		cfg.Action = drainStatus
	}
	if err := validateDrainConfig(cfg); err != nil {
		return drainCommandConfig{}, err
	}
	return cfg, nil
}

type drainCommandConfig struct {
	DBPath string      `json:"db_path"`
	Action drainAction `json:"action"`
}

func validateDrainConfig(cfg drainCommandConfig) error {
	switch {
	case cfg.DBPath == "":
		return errors.New("-db is required")
	case !cfg.Action.valid():
		return fmt.Errorf("unknown drain action %q", cfg.Action)
	default:
		return nil
	}
}

func runDrainCommand(ctx context.Context, cfg drainCommandConfig) (signet.RestartReadinessResponse, error) {
	if err := validateDrainConfig(cfg); err != nil {
		return signet.RestartReadinessResponse{}, fmt.Errorf("drain: %w", err)
	}
	access, err := openStoreOrControl(cfg.DBPath)
	if err != nil {
		return signet.RestartReadinessResponse{}, fmt.Errorf("drain: %w", err)
	}
	defer func() { _ = access.Close() }()
	if access.client == nil {
		return signet.RestartReadinessResponse{}, fmt.Errorf(
			"drain: no daemon is running on %s; there is nothing to drain", cfg.DBPath)
	}
	cfg.DBPath = access.client.dbPath
	var readiness signet.RestartReadinessResponse
	if err := access.client.call(ctx, updateDrainRoute, cfg, &readiness); err != nil {
		return signet.RestartReadinessResponse{}, err
	}
	return readiness, nil
}

func updateDrainInDaemon(
	ctx context.Context, drain engine.UpdateDrain, cancelRoots func(context.Context) error,
	attention *signet.Service, action drainAction,
) (signet.RestartReadinessResponse, error) {
	if !action.valid() {
		return signet.RestartReadinessResponse{}, fmt.Errorf("drain: unknown action %q", action)
	}
	switch action {
	case drainRequest:
		if _, err := drain.Request(ctx); err != nil {
			return signet.RestartReadinessResponse{}, fmt.Errorf("drain: %w", err)
		}
	case drainForce:
		if _, err := drain.Force(ctx, cancelRoots); err != nil {
			return signet.RestartReadinessResponse{}, fmt.Errorf("drain: force: %w", err)
		}
	case drainCancel:
		if _, err := drain.Cancel(ctx); err != nil {
			return signet.RestartReadinessResponse{}, fmt.Errorf("drain: cancel: %w", err)
		}
	case drainStatus:
	}
	return attention.RestartReadiness(ctx)
}
