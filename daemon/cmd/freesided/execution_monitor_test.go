package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
)

func requireMonitorLine(t *testing.T, dbPath, want string) {
	t.Helper()
	var stdout bytes.Buffer
	if err := runExecutionMonitorCommand(t.Context(), executionMonitorCommandConfig{DBPath: dbPath}, &stdout); err != nil {
		t.Fatalf("execution monitor: %v", err)
	}
	if got := stdout.String(); got != "freeside-execution-monitor-v1 "+want+"\n" {
		t.Fatalf("execution monitor = %q, want %q", got, want)
	}
}

func TestExecutionMonitorTellsADriverlessProdFromAPausedOne(t *testing.T) {
	t.Parallel()
	p := newPausableProd(t)
	deputy := holdAppAuthority(t, p.stateDir)

	h := p.start(t)
	requireMonitorLine(t, p.dbPath, "unavailable not_checked")
	execution(t, p.dbPath, executionPauseRequest)
	requireMonitorLine(t, p.dbPath, "stopped not_checked")
	requireRestartRequested(t, h)
	closeDaemon(t, h)

	if err := deputy.Close(); err != nil {
		t.Fatal(err)
	}
	h = p.start(t)
	defer closeDaemon(t, h)
	requireMonitorLine(t, p.dbPath, "stopped not_checked")
	requireLockFree(t, p.stateDir)
}

func TestExecutionMonitorReportsStartChecks(t *testing.T) {
	t.Parallel()
	p := newPausableProd(t)
	errChecked := errors.New("checked")
	cfg := config{
		Environment: environmentProd, DBPath: p.dbPath, ListenAddr: "127.0.0.1:0",
		Claude:        &daemoncompose.ClaudeDriverConfig{StateRoot: p.stateDir},
		ProdAuthority: true,
	}
	cfg.seams.BeforeCompose = func(context.Context, *daemoncompose.Daemon) error {
		requireMonitorLine(t, p.dbPath, "starting not_checked")
		return errChecked
	}
	if h, err := run(t.Context(), nil, cfg); !errors.Is(err, errChecked) {
		if err == nil {
			closeDaemon(t, h)
		}
		t.Fatalf("start = %v, want it to end in the start checks", err)
	}
}

func TestExecutionMonitorPrintsNothingWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stopped := filepath.Join(root, "stopped.db")
	seedTemplateStore(t, stopped)
	ephemeral := filepath.Join(root, "ephemeral.db")
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: ephemeral, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeDaemon(t, h)
	missing := filepath.Join(root, "missing.db")
	for name, dbPath := range map[string]string{
		"no daemon": stopped, "no database": missing, "a daemon that isn't prod": ephemeral,
	} {
		var stdout bytes.Buffer
		if err := runExecutionMonitorCommand(t.Context(), executionMonitorCommandConfig{DBPath: dbPath}, &stdout); err == nil || stdout.Len() != 0 {
			t.Errorf("%s: printed %q, %v; want an error alone", name, stdout.String(), err)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the monitor created a database: %v", err)
	}
}

func TestExecutionMonitorRefusesAnIncompleteCommand(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"-db", ""}, {"-db", "a", "b"}, {"-dq", "a"}} {
		if _, err := parseExecutionMonitorCommand(args, io.Discard); err == nil {
			t.Errorf("monitor %s was accepted", strings.Join(args, " "))
		}
	}
}
