package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runSnapshotMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runSnapshotCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided snapshot:", err)
		os.Exit(1)
	}
}

func runSnapshotCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("freesided snapshot", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dbPath == "" {
		return errors.New("-db is required")
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("want one output path, got %d arguments", flags.NArg())
	}
	output, err := filepath.Abs(flags.Arg(0))
	if err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, *dbPath, store.Options{}, storeExisting)
	if err != nil {
		return err
	}
	if client != nil {
		return callCommand(ctx, client, "/snapshot", snapshotRequest{Output: output}, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	if err := writeSnapshot(ctx, handle.store, output); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, output)
	return err
}

type snapshotRequest struct {
	Output string `json:"output"`
}

func runSnapshotControl(ctx context.Context, st *store.Store, body []byte) (commandOutput, error) {
	request, err := decodeControlPayload[snapshotRequest](body)
	if err != nil {
		return commandOutput{}, err
	}
	if !filepath.IsAbs(request.Output) {
		return commandOutput{}, fmt.Errorf("snapshot output %q is not absolute", request.Output)
	}
	if err := writeSnapshot(ctx, st, request.Output); err != nil {
		return commandOutput{}, err
	}
	return commandOutput{Output: request.Output + "\n"}, nil
}

func writeSnapshot(ctx context.Context, st *store.Store, path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // operator-selected output
	if err != nil {
		return fmt.Errorf("create snapshot: %w", err)
	}
	if err := file.Close(); err != nil {
		return errors.Join(fmt.Errorf("create snapshot: %w", err), os.Remove(path))
	}
	if err := st.Checkpoint(ctx, path); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
