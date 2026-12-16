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

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	updateDrainRoute          = "/update-drain"
	updateDrainReadinessRoute = "/update-drain/readiness"
	updateDrainStatusRoute    = "/update-drain/status"
)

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
	var readiness any
	if cfg.Action == drainStatus {
		readiness, err = runDrainStatusCommand(ctx, cfg.DBPath, cfg.UpdateTarget)
	} else {
		readiness, err = runDrainCommand(ctx, cfg)
	}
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
	updateTarget := flags.Bool("update-target", false,
		"with -status, leave out running cordoned launches when this binary's launcher build matches the daemon's")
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
	if *updateTarget && !*status {
		return drainCommandConfig{}, errors.New("-update-target requires -status")
	}
	cfg := drainCommandConfig{DBPath: *dbPath, Action: drainRequest, UpdateTarget: *updateTarget}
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
	DBPath       string      `json:"db_path"`
	Action       drainAction `json:"action"`
	UpdateTarget bool        `json:"-"`
}

type updateReadinessRequest struct {
	TargetLauncherBuild string `json:"target_launcher_build"`
}

type updateReadinessResponse struct {
	signet.RestartReadinessResponse
	CordonedLaunchesKept int `json:"cordoned_launches_kept"`
}

type drainStatusResponse struct {
	updateReadinessResponse
	BlockerDetails []store.RestartBlockerDetail `json:"blocker_details"`
}

type plainDrainStatus struct {
	signet.RestartReadinessResponse
	BlockerDetails []store.RestartBlockerDetail `json:"blocker_details"`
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
	access, err := openDrainControl(cfg.DBPath)
	if err != nil {
		return signet.RestartReadinessResponse{}, err
	}
	defer func() { _ = access.Close() }()
	cfg.DBPath = access.client.dbPath
	var readiness signet.RestartReadinessResponse
	if err := access.client.call(ctx, updateDrainRoute, cfg, &readiness); err != nil {
		return signet.RestartReadinessResponse{}, err
	}
	return readiness, nil
}

func runDrainStatusCommand(ctx context.Context, dbPath string, updateTarget bool) (any, error) {
	access, err := openDrainControl(dbPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = access.Close() }()
	return drainStatusFromDaemon(ctx, access.client, updateTarget, launcherBuild)
}

func drainStatusFromDaemon(
	ctx context.Context, client *controlClient, updateTarget bool, targetLauncherBuild string,
) (any, error) {
	request := updateReadinessRequest{}
	if updateTarget {
		request.TargetLauncherBuild = targetLauncherBuild
	}
	var status drainStatusResponse
	err := client.call(ctx, updateDrainStatusRoute, request, &status)
	switch {
	case err == nil && updateTarget:
		return status, nil
	case err == nil:
		return plainDrainStatus{RestartReadinessResponse: status.RestartReadinessResponse, BlockerDetails: status.BlockerDetails}, nil
	case !daemonLacksRoute(err):
		return nil, err
	case updateTarget:
		return updateReadinessFromDaemon(ctx, client, targetLauncherBuild)
	}
	var readiness signet.RestartReadinessResponse
	if err := client.call(ctx, updateDrainRoute,
		drainCommandConfig{DBPath: client.dbPath, Action: drainStatus}, &readiness); err != nil {
		return nil, err
	}
	return readiness, nil
}

func daemonLacksRoute(err error) bool {
	var refused controlHTTPError
	return errors.As(err, &refused) && refused.routeMissing() ||
		errors.Is(err, daemoncompose.ErrStartChecksRunning)
}

func updateReadinessFromDaemon(
	ctx context.Context, client *controlClient, targetLauncherBuild string,
) (updateReadinessResponse, error) {
	if targetLauncherBuild != "" {
		var readiness updateReadinessResponse
		err := client.call(ctx, updateDrainReadinessRoute, updateReadinessRequest{TargetLauncherBuild: targetLauncherBuild}, &readiness)
		var refused controlHTTPError
		if !errors.As(err, &refused) || !refused.routeMissing() {
			return readiness, err
		}
	}
	var readiness signet.RestartReadinessResponse
	if err := client.call(ctx, updateDrainRoute,
		drainCommandConfig{DBPath: client.dbPath, Action: drainStatus}, &readiness); err != nil {
		return updateReadinessResponse{}, err
	}
	return updateReadinessResponse{RestartReadinessResponse: readiness}, nil
}

func openDrainControl(dbPath string) (storeAccess, error) {
	access, err := openStoreOrControl(dbPath)
	if err != nil {
		return storeAccess{}, fmt.Errorf("drain: %w", err)
	}
	if access.client == nil {
		_ = access.Close()
		return storeAccess{}, fmt.Errorf("drain: no daemon is running on %s; there is nothing to drain", dbPath)
	}
	return access, nil
}

func updateReadinessInDaemon(
	ctx context.Context, attention *signet.Service, runningLauncherBuild string, request updateReadinessRequest,
) (updateReadinessResponse, error) {
	if !sameLauncherBuild(runningLauncherBuild, request.TargetLauncherBuild) {
		readiness, err := attention.RestartReadiness(ctx)
		return updateReadinessResponse{RestartReadinessResponse: readiness}, err
	}
	readiness, kept, err := attention.UpdateRestartReadiness(ctx)
	return updateReadinessResponse{RestartReadinessResponse: readiness, CordonedLaunchesKept: kept}, err
}

func drainStatusInDaemon(
	ctx context.Context, attention *signet.Service, runningLauncherBuild string, request updateReadinessRequest,
) (drainStatusResponse, error) {
	keep := sameLauncherBuild(runningLauncherBuild, request.TargetLauncherBuild)
	readiness, details, kept, err := attention.RestartReadinessReport(ctx, keep)
	return drainStatusResponse{
		updateReadinessResponse: updateReadinessResponse{RestartReadinessResponse: readiness, CordonedLaunchesKept: kept},
		BlockerDetails:          details,
	}, err
}

func sameLauncherBuild(running, target string) bool {
	return running != "" && target == running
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
