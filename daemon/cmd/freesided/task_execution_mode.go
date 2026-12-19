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

func runTaskExecutionModeMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runTaskExecutionModeCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided task-execution-mode:", err)
		os.Exit(1)
	}
}

type taskExecutionModeConfig struct {
	DBPath string
	TaskID domain.TaskID
	Mode   domain.ExecutionMode
	Clear  bool
}

type taskExecutionModeResult struct {
	TaskID        domain.TaskID             `json:"task_id"`
	ExecutionMode *domain.TaskExecutionMode `json:"execution_mode"`
	Removed       bool                      `json:"removed"`
}

func runTaskExecutionModeCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	cfg, err := parseTaskExecutionModeConfig(args, stderr)
	if err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, taskExecutionModeRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	result := taskExecutionModeResult{TaskID: cfg.TaskID}
	if cfg.Clear {
		err = handle.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			result.Removed, err = tx.ClearTaskExecutionMode(ctx, cfg.TaskID)
			return err
		})
	} else {
		setBy, setErr := settingsSetBy()
		if setErr != nil {
			return setErr
		}
		setting := domain.TaskExecutionMode{TaskID: cfg.TaskID, Mode: cfg.Mode, SetBy: setBy, SetAt: time.Now().UTC()}
		err = handle.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SetTaskExecutionMode(ctx, setting)
		})
		result.ExecutionMode = &setting
	}
	if err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write task execution mode result: %w", err)
	}
	return nil
}

const taskExecutionModeRoute = "/tasks/execution-mode"

func parseTaskExecutionModeConfig(args []string, output io.Writer) (taskExecutionModeConfig, error) {
	var (
		cfg        taskExecutionModeConfig
		task, mode string
	)
	flags := flag.NewFlagSet("freesided task-execution-mode", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&cfg.DBPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&task, "task", "", "task id (required)")
	flags.StringVar(&mode, "mode", "",
		"the execution mode to put the task in: only "+string(domain.ExecutionModeWard)+
			", which is retired and refuses each new launch of the task; or -clear")
	flags.BoolVar(&cfg.Clear, "clear", false,
		"remove the setting, so a task with no admission yet follows the project's mode; "+
			"a task already admitted in ward mode stays in it")
	if err := flags.Parse(args); err != nil {
		return taskExecutionModeConfig{}, err
	}
	if flags.NArg() != 0 {
		return taskExecutionModeConfig{}, errors.New("unexpected positional arguments")
	}
	switch {
	case cfg.DBPath == "":
		return taskExecutionModeConfig{}, errors.New("-db is required")
	case task == "":
		return taskExecutionModeConfig{}, errors.New("-task is required")
	case (mode != "") == cfg.Clear:
		return taskExecutionModeConfig{}, errors.New("exactly one of -mode and -clear is required")
	}
	cfg.TaskID, cfg.Mode = domain.TaskID(task), domain.ExecutionMode(mode)
	return cfg, nil
}
