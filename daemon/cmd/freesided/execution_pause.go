package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const executionPauseRoute = "/execution-pause"

const executionPausePollInterval = 2 * time.Second

type executionPauseAction string

const (
	executionPauseRequest executionPauseAction = "pause"
	executionPauseResume  executionPauseAction = "resume"
	executionPauseStatus  executionPauseAction = "status"
)

var allExecutionPauseActions = []executionPauseAction{
	executionPauseRequest, executionPauseResume, executionPauseStatus,
}

func (a executionPauseAction) valid() bool {
	switch a {
	case executionPauseRequest, executionPauseResume, executionPauseStatus:
		return true
	default:
		return false
	}
}

type executionPauseCommandConfig struct {
	DBPath     string               `json:"db_path"`
	Action     executionPauseAction `json:"action"`
	OwnedPause *int                 `json:"owned_pause,omitempty"`
}

func runExecutionMain(args []string) {
	cfg, err := parseExecutionCommand(args, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided execution:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runExecutionCommand(ctx, cfg, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
}

func parseExecutionCommand(args []string, stderr io.Writer) (executionPauseCommandConfig, error) {
	if len(args) == 0 {
		return executionPauseCommandConfig{}, errors.New("want pause, resume, or status")
	}
	action := executionPauseAction(args[0])
	if !action.valid() {
		return executionPauseCommandConfig{}, fmt.Errorf("unknown subcommand %q; want pause, resume, or status", args[0])
	}
	flags := flag.NewFlagSet("freesided execution "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path of prod (required)")
	if err := flags.Parse(args[1:]); err != nil {
		return executionPauseCommandConfig{}, err
	}
	if flags.NArg() != 0 {
		return executionPauseCommandConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if *dbPath == "" {
		return executionPauseCommandConfig{}, errors.New("-db is required")
	}
	return executionPauseCommandConfig{DBPath: *dbPath, Action: action}, nil
}

func runExecutionCommand(ctx context.Context, cfg executionPauseCommandConfig, stdout, stderr io.Writer) error {
	if cfg.Action == executionPauseResume {
		defer noteRigLease(stderr)
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("execution %s: %w", cfg.Action, err)
	}
	if client == nil {
		defer func() { _ = handle.Close() }()
		if cfg.Action != executionPauseResume {
			return fmt.Errorf("execution %s: no daemon is running on %s", cfg.Action, cfg.DBPath)
		}
		return resumeExecutionOffline(ctx, handle.store, stdout)
	}
	defer client.Close()
	cfg.DBPath = client.dbPath
	var status daemoncompose.ExecutionPauseStatus
	if err := client.call(ctx, executionPauseRoute, cfg, &status); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(status); err != nil {
		return err
	}
	if cfg.Action != executionPauseRequest {
		return nil
	}
	return awaitExecutionPauseRelease(ctx, cfg, status, stdout, stderr)
}

func awaitExecutionPauseRelease(
	ctx context.Context, cfg executionPauseCommandConfig, last daemoncompose.ExecutionPauseStatus,
	stdout, stderr io.Writer,
) error {
	ticker := time.NewTicker(executionPausePollInterval)
	defer ticker.Stop()
	waitingForRestart := false
	for {
		if last.Pause == nil {
			return errors.New("execution pause: the pause was cleared before prod released it")
		}
		if executionPauseHandedOver(last) {
			_, err := fmt.Fprintln(stderr, "execution pause: released; prod runs without execution")
			return err
		}
		select {
		case <-ctx.Done():
			_, _ = fmt.Fprintln(stderr, "execution pause: stopped waiting; prod still finishes the pause")
			return ctx.Err()
		case <-ticker.C:
		}
		status, err := readExecutionPauseStatus(ctx, cfg.DBPath)
		if err != nil {
			if !waitingForRestart {
				_, _ = fmt.Fprintln(stderr, "execution pause: prod is not answering; waiting for it to restart:", err)
				waitingForRestart = true
			}
			continue
		}
		waitingForRestart = false
		if !reflect.DeepEqual(status.Pause, last.Pause) || status.Executes != last.Executes ||
			!reflect.DeepEqual(status.Readiness.Blockers, last.Readiness.Blockers) {
			if err := json.NewEncoder(stdout).Encode(status); err != nil {
				return err
			}
		}
		last = status
	}
}

func executionPauseHandedOver(status daemoncompose.ExecutionPauseStatus) bool {
	return status.Pause != nil && status.Pause.State == domain.ExecutionPauseReleased && !status.Executes
}

func readExecutionPauseStatus(ctx context.Context, dbPath string) (daemoncompose.ExecutionPauseStatus, error) {
	return callExecutionPause(ctx, dbPath, executionPauseCommandConfig{Action: executionPauseStatus})
}

func callExecutionPause(
	ctx context.Context, dbPath string, cfg executionPauseCommandConfig,
) (daemoncompose.ExecutionPauseStatus, error) {
	access, err := openStoreOrControl(dbPath)
	if err != nil {
		return daemoncompose.ExecutionPauseStatus{}, err
	}
	defer func() { _ = access.Close() }()
	if access.client == nil {
		return daemoncompose.ExecutionPauseStatus{}, errors.New("no daemon is running")
	}
	cfg.DBPath = access.client.dbPath
	var status daemoncompose.ExecutionPauseStatus
	err = access.client.call(ctx, executionPauseRoute, cfg, &status)
	return status, err
}

func resumeExecutionOffline(ctx context.Context, st *store.Store, stdout io.Writer) error {
	setBy, err := settingsSetBy()
	if err != nil {
		return err
	}
	cleared, err := daemoncompose.ResumeExecution(ctx, st, setBy, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("execution resume: %w", err)
	}
	if cleared {
		_, err = fmt.Fprintln(stdout, "execution resume: cleared the pause; prod runs its gated order at its next start")
	} else {
		_, err = fmt.Fprintln(stdout, "execution resume: no pause was in force")
	}
	return err
}

func noteRigLease(stderr io.Writer) {
	root, err := daemonlock.DefaultRigLeaseRoot()
	if err != nil {
		return
	}
	if present, err := daemonlock.RigManifestPresent(root); err == nil && present {
		_, _ = fmt.Fprintln(stderr, "execution resume: a production rig lease exists, so prod comes back without "+
			"execution; once the lease holder ends, or after freesided rig recover for a stale lease, resume again")
	}
}

func (p *pairingControl) registerExecutionPauseRoute(mux *http.ServeMux, control *daemoncompose.ExecutionPauseControl) {
	p.handle(mux, executionPauseRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[executionPauseCommandConfig](body)
		if err != nil {
			return nil, err
		}
		return executionPauseInDaemon(ctx, control, cfg)
	})
}

func executionPauseInDaemon(
	ctx context.Context, control *daemoncompose.ExecutionPauseControl, cfg executionPauseCommandConfig,
) (daemoncompose.ExecutionPauseStatus, error) {
	action := cfg.Action
	if !action.valid() {
		return daemoncompose.ExecutionPauseStatus{}, fmt.Errorf("execution: unknown action %q", action)
	}
	if control == nil {
		return daemoncompose.ExecutionPauseStatus{}, errors.New(
			"execution: this prod was started without -driver claude, so it has no execution to pause")
	}
	setBy, err := settingsSetBy()
	if err != nil {
		return daemoncompose.ExecutionPauseStatus{}, err
	}
	switch action {
	case executionPauseRequest:
		return control.Pause(ctx, setBy)
	case executionPauseResume:
		if cfg.OwnedPause != nil {
			return control.ResumeOwned(ctx, setBy, *cfg.OwnedPause)
		}
		return control.Resume(ctx, setBy)
	case executionPauseStatus:
		return control.Status(ctx)
	}
	return daemoncompose.ExecutionPauseStatus{}, fmt.Errorf("execution: unknown action %q", action)
}
