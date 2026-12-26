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
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	undoUpdateExitRefused = 1
	undoUpdateExitUsage   = 2
	undoUpdateExitLifted  = 3
)

var errUndoUpdateUsage = errors.New("usage")

func runUndoUpdateMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := runUndoUpdateCommand(ctx, args, os.Stdout, os.Stderr)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	fmt.Fprintln(os.Stderr, "freesided undo-update:", err)
	os.Exit(undoUpdateExitCode(err))
}

func undoUpdateExitCode(err error) int {
	switch {
	case errors.Is(err, errUndoUpdateUsage):
		return undoUpdateExitUsage
	case errors.Is(err, store.ErrUpdateDrainLifted):
		return undoUpdateExitLifted
	default:
		return undoUpdateExitRefused
	}
}

func runUndoUpdateCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("freesided undo-update", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "the live SQLite database to restore (required)")
	checkpoint := flags.String("checkpoint", "", "the checkpoint the installer took before the update (required)")
	checkpointSHA256 := flags.String("sha256", "", "the checkpoint's sha256 the installer recorded, in hex (required)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("%w: %w", errUndoUpdateUsage, err)
	}
	if *dbPath == "" || *checkpoint == "" || *checkpointSHA256 == "" || flags.NArg() != 0 {
		return fmt.Errorf("%w: -db, -checkpoint, and -sha256 are required, and nothing else", errUndoUpdateUsage)
	}
	db, err := filepath.Abs(*dbPath)
	if err != nil {
		return fmt.Errorf("%w: -db: %w", errUndoUpdateUsage, err)
	}
	checkpointPath, err := filepath.Abs(*checkpoint)
	if err != nil {
		return fmt.Errorf("%w: -checkpoint: %w", errUndoUpdateUsage, err)
	}

	lock, err := requireNoDaemonForUndo("undo-update", db)
	if err != nil {
		return err
	}
	result, err := store.UndoUpdate(ctx, db, checkpointPath, *checkpointSHA256)
	err = errors.Join(err, lock.Close())
	if err != nil {
		if errors.Is(err, store.ErrUpdateDrainLifted) {
			return fmt.Errorf("nothing was restored: %w", err)
		}
		return err
	}
	if result.PreservedLive {
		_, err = fmt.Fprintf(stdout,
			"preserved %s (untouched by the replacement); schema version %d; checkpoint cleared\n",
			db, result.SchemaVersion)
		return err
	}
	resumed := ""
	if result.Resumed {
		resumed = ", finishing an interrupted undo"
	}
	_, err = fmt.Fprintf(stdout,
		"restored %s from the checkpoint taken %s%s; schema version %d; unresolved mint strikes preserved\n",
		db, result.CheckpointTime.Format(time.RFC3339), resumed, result.SchemaVersion)
	return err
}
