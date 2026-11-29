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
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runTaskSlotVerificationMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runTaskSlotVerificationCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided task-slot-verification:", err)
		os.Exit(1)
	}
}

type taskSlotVerificationConfig struct {
	DBPath string
	TaskID domain.TaskID
	Clear  bool
}

// taskSlotVerificationResult reports the task's setting after the command:
// SlotVerification is null once it is cleared. Removed is true when -clear
// removed a setting the task had.
type taskSlotVerificationResult struct {
	TaskID           domain.TaskID                `json:"task_id"`
	SlotVerification *domain.TaskSlotVerification `json:"slot_verification"`
	Removed          bool                         `json:"removed"`
}

// runTaskSlotVerificationCommand sets or clears a task's setting that the
// host executor's slots verify its cordoned candidates (#3628). The store
// refuses a task that doesn't exist and one whose project has no project
// image. Each verification reads the setting when it picks where its commands
// run, so a running daemon needs no restart.
func runTaskSlotVerificationCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	cfg, err := parseTaskSlotVerificationConfig(args, stderr)
	if err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, taskSlotVerificationRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	result := taskSlotVerificationResult{TaskID: cfg.TaskID}
	if cfg.Clear {
		err = handle.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			result.Removed, err = tx.ClearTaskSlotVerification(ctx, cfg.TaskID)
			return err
		})
	} else {
		setBy, setErr := settingsSetBy()
		if setErr != nil {
			return setErr
		}
		setting := domain.TaskSlotVerification{TaskID: cfg.TaskID, SetBy: setBy, SetAt: time.Now().UTC()}
		err = handle.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SetTaskSlotVerification(ctx, setting)
		})
		result.SlotVerification = &setting
	}
	if err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write task slot verification result: %w", err)
	}
	return nil
}

const taskSlotVerificationRoute = "/tasks/slot-verification"

func parseTaskSlotVerificationConfig(args []string, output io.Writer) (taskSlotVerificationConfig, error) {
	var (
		cfg  taskSlotVerificationConfig
		task string
		set  bool
	)
	flags := flag.NewFlagSet("freesided task-slot-verification", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&cfg.DBPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&task, "task", "", "task id (required)")
	flags.BoolVar(&set, "set", false, "have the host executor's slots verify the task's cordoned candidates; or -clear")
	flags.BoolVar(&cfg.Clear, "clear", false, "remove the setting, so the task's candidates take the project's")
	if err := flags.Parse(args); err != nil {
		return taskSlotVerificationConfig{}, err
	}
	if flags.NArg() != 0 {
		return taskSlotVerificationConfig{}, errors.New("unexpected positional arguments")
	}
	switch {
	case cfg.DBPath == "":
		return taskSlotVerificationConfig{}, errors.New("-db is required")
	case task == "":
		return taskSlotVerificationConfig{}, errors.New("-task is required")
	case set == cfg.Clear:
		return taskSlotVerificationConfig{}, errors.New("exactly one of -set and -clear is required")
	}
	cfg.TaskID = domain.TaskID(task)
	return cfg, nil
}
