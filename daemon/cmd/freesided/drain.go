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

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/reviewstore"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	updateDrainRoute          = "/update-drain"
	updateDrainReadinessRoute = "/update-drain/readiness"
	updateDrainStatusRoute    = "/update-drain/status"
	updateDrainStatusV2Route  = "/update-drain/status/v2"
	updateDrainStatusV3Route  = "/update-drain/status/v3"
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
		"with -status, leave out running cordoned launches this binary's handover versions can collect")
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

type updateStamps struct {
	LauncherBuild string `json:"target_launcher_build"`
	IntentFormat  string `json:"target_intent_format"`
}

func binaryUpdateStamps() updateStamps {
	return updateStamps{LauncherBuild: launcherBuild, IntentFormat: stage.IntentFormat}
}

func (running updateStamps) collectableBy(target updateStamps) bool {
	return running.LauncherBuild != "" && running.IntentFormat != "" && running == target
}

type handoverFormatCapability struct {
	Name    string `json:"name"`
	Write   int    `json:"write"`
	ReadMin int    `json:"read_min"`
	ReadMax int    `json:"read_max"`
}

type updateHandoverRequest struct {
	TargetLauncherBuild string                     `json:"target_launcher_build"`
	Formats             []handoverFormatCapability `json:"formats"`
}

type runningHandoverFormat struct {
	handoverFormatCapability
	direction  cordon.HandoverDirection
	reviewOnly bool
}

type runningHandoverCapabilities struct {
	LauncherBuild string
	Formats       []runningHandoverFormat
}

func binaryHandoverCapabilities() runningHandoverCapabilities {
	cordonFormats := cordon.HandoverFormats()
	formats := make([]runningHandoverFormat, 0, len(cordonFormats)+2)
	for _, f := range cordonFormats {
		formats = append(formats, runningHandoverFormat{
			handoverFormatCapability: handoverFormatCapability{
				Name: f.Name, Write: f.Write, ReadMin: f.ReadMin, ReadMax: f.ReadMax,
			},
			direction: f.Direction,
		})
	}
	formats = append(formats, runningHandoverFormat{
		handoverFormatCapability: handoverFormatCapability{
			Name:    stage.IntentFormatName,
			Write:   stage.IntentFormatWrite,
			ReadMin: stage.IntentFormatReadMin,
			ReadMax: stage.IntentFormatReadMax,
		},
		direction: cordon.HandoverRunToDaemon,
	})
	formats = append(formats, runningHandoverFormat{
		handoverFormatCapability: handoverFormatCapability{
			Name:    reviewstore.JournalFormatName,
			Write:   reviewstore.JournalFormatWrite,
			ReadMin: reviewstore.JournalFormatReadMin,
			ReadMax: reviewstore.JournalFormatReadMax,
		},
		direction:  cordon.HandoverRunToDaemon,
		reviewOnly: true,
	})
	return runningHandoverCapabilities{
		LauncherBuild: launcherBuild,
		Formats:       formats,
	}
}

func (c runningHandoverCapabilities) request() updateHandoverRequest {
	formats := make([]handoverFormatCapability, len(c.Formats))
	for i, f := range c.Formats {
		formats[i] = f.handoverFormatCapability
	}
	return updateHandoverRequest{
		TargetLauncherBuild: c.LauncherBuild,
		Formats:             formats,
	}
}

func indexTargetFormats(formats []handoverFormatCapability) (map[string]handoverFormatCapability, bool) {
	targetByName := make(map[string]handoverFormatCapability, len(formats))
	for _, f := range formats {
		if f.Name == "" {
			return nil, false
		}
		if _, dup := targetByName[f.Name]; dup {
			return nil, false
		}
		targetByName[f.Name] = f
	}
	return targetByName, true
}

func formatCompatible(rf runningHandoverFormat, tf handoverFormatCapability) bool {
	if tf.ReadMin < 1 || tf.Write < tf.ReadMin || tf.Write > tf.ReadMax {
		return false
	}
	switch rf.direction {
	case cordon.HandoverRunToDaemon:
		return tf.ReadMin <= rf.ReadMin && tf.ReadMax >= rf.ReadMax
	case cordon.HandoverDaemonToSupervisor:
		return tf.Write == rf.Write
	default:
		return false
	}
}

func (running runningHandoverCapabilities) keepCordonedFor(target updateHandoverRequest) domain.KeepCordonedLaunches {
	targetByName, ok := indexTargetFormats(target.Formats)
	if !ok {
		return domain.KeepCordonedNone
	}
	checked := 0
	for _, rf := range running.Formats {
		if rf.reviewOnly {
			continue
		}
		checked++
		tf, ok := targetByName[rf.Name]
		if !ok || !formatCompatible(rf, tf) {
			return domain.KeepCordonedNone
		}
	}
	if checked == 0 {
		return domain.KeepCordonedNone
	}
	if running.LauncherBuild != "" && target.TargetLauncherBuild == running.LauncherBuild {
		return domain.KeepCordonedAllHosts
	}
	return domain.KeepCordonedDaemonHost
}

func (running runningHandoverCapabilities) keepReviewsFor(target updateHandoverRequest) bool {
	if running.keepCordonedFor(target) == domain.KeepCordonedNone {
		return false
	}
	targetByName, ok := indexTargetFormats(target.Formats)
	if !ok {
		return false
	}
	checked := 0
	for _, rf := range running.Formats {
		if !rf.reviewOnly {
			continue
		}
		checked++
		tf, ok := targetByName[rf.Name]
		if !ok || !formatCompatible(rf, tf) {
			return false
		}
	}
	return checked > 0
}

type updateReadinessResponse struct {
	signet.RestartReadinessResponse
	CordonedLaunchesKept int `json:"cordoned_launches_kept"`
	CordonedReviewsKept  int `json:"cordoned_reviews_kept"`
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
	return drainStatusFromDaemon(ctx, access.client, updateTarget, binaryUpdateStamps(), binaryHandoverCapabilities().request())
}

func drainStatusFromDaemon(
	ctx context.Context, client *controlClient, updateTarget bool, target updateStamps, handover updateHandoverRequest,
) (any, error) {
	var status drainStatusResponse
	if updateTarget {
		err := client.call(ctx, updateDrainStatusV3Route, handover, &status)
		if err == nil {
			return status, nil
		}
		if !daemonLacksRoute(err) {
			return nil, err
		}
		err = client.call(ctx, updateDrainStatusV2Route, target, &status)
		if err == nil {
			return status, nil
		}
		if !daemonLacksRoute(err) {
			return nil, err
		}
	}
	err := client.call(ctx, updateDrainStatusRoute, updateReadinessRequest{}, &status)
	switch {
	case err == nil && updateTarget:
		return status, nil
	case err == nil:
		return plainDrainStatus{RestartReadinessResponse: status.RestartReadinessResponse, BlockerDetails: status.BlockerDetails}, nil
	case !daemonLacksRoute(err):
		return nil, err
	}
	var readiness signet.RestartReadinessResponse
	if err := client.call(ctx, updateDrainRoute,
		drainCommandConfig{DBPath: client.dbPath, Action: drainStatus}, &readiness); err != nil {
		return nil, err
	}
	if updateTarget {
		return updateReadinessResponse{RestartReadinessResponse: readiness}, nil
	}
	return readiness, nil
}

func daemonLacksRoute(err error) bool {
	var refused controlHTTPError
	return errors.As(err, &refused) && refused.routeMissing() ||
		errors.Is(err, daemoncompose.ErrStartChecksRunning)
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

func drainStatusInDaemon(
	ctx context.Context, attention *signet.Service, keep domain.KeepCordonedLaunches, keepReviews bool,
) (drainStatusResponse, error) {
	report, err := attention.RestartReadinessReport(ctx, keep, keepReviews)
	return drainStatusResponse{
		updateReadinessResponse: updateReadinessResponse{
			RestartReadinessResponse: report.Readiness,
			CordonedLaunchesKept:     report.CordonedLaunchesKept,
			CordonedReviewsKept:      report.CordonedReviewsKept,
		},
		BlockerDetails: report.Details,
	}, err
}

func updateDrainInDaemon(
	ctx context.Context, drain engine.UpdateDrain, cancelRoots func(context.Context) error,
	attention *signet.Service, running *engine.RunningWork, action drainAction,
) (signet.RestartReadinessResponse, error) {
	if !action.valid() {
		return signet.RestartReadinessResponse{}, fmt.Errorf("drain: unknown action %q", action)
	}
	switch action {
	case drainRequest:
		if err := running.WithDrainLock(func() error {
			if _, err := drain.Request(ctx); err != nil {
				return fmt.Errorf("drain: %w", err)
			}
			running.Interrupt()
			return nil
		}); err != nil {
			return signet.RestartReadinessResponse{}, err
		}
	case drainForce:
		if err := running.WithDrainLock(func() error {
			cancelAndInterrupt := func(callCtx context.Context) error {
				running.Interrupt()
				if cancelRoots == nil {
					return nil
				}
				return cancelRoots(callCtx)
			}
			if _, err := drain.Force(ctx, cancelAndInterrupt); err != nil {
				return fmt.Errorf("drain: force: %w", err)
			}
			return nil
		}); err != nil {
			return signet.RestartReadinessResponse{}, err
		}
	case drainCancel:
		if err := running.WithDrainLock(func() error {
			if _, err := drain.Cancel(ctx); err != nil {
				return fmt.Errorf("drain: cancel: %w", err)
			}
			running.ClearInterrupt()
			return nil
		}); err != nil {
			return signet.RestartReadinessResponse{}, err
		}
	case drainStatus:
	}
	return attention.RestartReadiness(ctx)
}
