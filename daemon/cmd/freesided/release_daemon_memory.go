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

const releaseDaemonMemoryRoute = "/daemon-memory/release"

func runReleaseDaemonMemoryMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runReleaseDaemonMemoryCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided release-daemon-memory:", err)
		os.Exit(1)
	}
}

type releaseDaemonMemoryConfig struct {
	DBPath        string
	ReservationID domain.InvocationID
}

// runReleaseDaemonMemoryCommand re-runs each kind's absence proof for held
// daemon reservations and releases each one it proves (#3227).
//
// Tier A check: the CLI offers no force flag, refuses when no daemon runs for
// the database (never opening the store directly to release), refuses when the
// running daemon composes no container driver, and forwards the optional
// reservation id to the running daemon's releaseDaemonMemory hook, which
// enforces the left-reservation and exclusive build-gate checks before any
// destructive build recovery runs.
func runReleaseDaemonMemoryCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer,
) (err error) {
	cfg, err := parseReleaseDaemonMemoryConfig(args, stderr)
	if err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, releaseDaemonMemoryRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	daemon, inDaemon := ctx.Value(daemonStoreContextKey{}).(daemonStoreContext)
	if !inDaemon {
		return errors.New("no daemon is running for this database; start the daemon, since the release runs inside it")
	}
	if daemon.releaseDaemonMemory == nil {
		return errors.New("the running daemon has no container driver to release daemon memory through")
	}
	result, err := daemon.releaseDaemonMemory(ctx, cfg.ReservationID)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write release result: %w", err)
	}
	return nil
}

func parseReleaseDaemonMemoryConfig(args []string, output io.Writer) (releaseDaemonMemoryConfig, error) {
	var cfg releaseDaemonMemoryConfig
	var reservation string
	flags := flag.NewFlagSet("freesided release-daemon-memory", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&cfg.DBPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&reservation, "reservation", "", "held daemon reservation id to re-prove (optional; omit to re-prove all releasable daemon reservations)")
	if err := flags.Parse(args); err != nil {
		return releaseDaemonMemoryConfig{}, err
	}
	if flags.NArg() != 0 {
		return releaseDaemonMemoryConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if cfg.DBPath == "" {
		return releaseDaemonMemoryConfig{}, errors.New("-db is required")
	}
	var reservationSet bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "reservation" {
			reservationSet = true
		}
	})
	if reservationSet && reservation == "" {
		return releaseDaemonMemoryConfig{}, errors.New("-reservation must not be empty when set")
	}
	cfg.ReservationID = domain.InvocationID(reservation)
	return cfg, nil
}
