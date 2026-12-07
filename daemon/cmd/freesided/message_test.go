package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestParseMessageReadsTextFromFlagOrStdin(t *testing.T) {
	t.Parallel()
	base := []string{"-db", "state.db", "-run", "run-1", "-invocation", "writer-1"}
	for name, args := range map[string][]string{
		"no db":         {"-run", "run-1", "-invocation", "writer-1", "-text", "hi"},
		"no run":        {"-db", "state.db", "-invocation", "writer-1", "-text", "hi"},
		"no invocation": {"-db", "state.db", "-run", "run-1", "-text", "hi"},
		"blank text":    append(append([]string{}, base...), "-text", " \n"),
		"positional":    append(append([]string{}, base...), "-text", "hi", "extra"),
	} {
		if _, err := parseMessageCommand(args, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Errorf("%s: parse accepted %v", name, args)
		}
	}
	want := messageCommandConfig{DBPath: "state.db", RunID: "run-1", InvocationID: "writer-1", Text: "from the flag"}
	cfg, err := parseMessageCommand(append(append([]string{}, base...), "-text", "from the flag"), strings.NewReader("ignored"), &bytes.Buffer{})
	if err != nil || cfg != want {
		t.Fatalf("parse = %+v, %v; want %+v", cfg, err, want)
	}
	want.Text = "from stdin\n"
	if cfg, err = parseMessageCommand(base, strings.NewReader("from stdin\n"), &bytes.Buffer{}); err != nil || cfg != want {
		t.Fatalf("parse = %+v, %v; want %+v", cfg, err, want)
	}
	oversized := strings.NewReader(strings.Repeat("a", domain.MaxOperatorMessageBytes+1))
	if _, err := parseMessageCommand(base, oversized, &bytes.Buffer{}); !errors.Is(err, domain.ErrInvalidOperatorMessageText) {
		t.Fatalf("oversized stdin error = %v, want %v", err, domain.ErrInvalidOperatorMessageText)
	}
}

func TestMessageRefusesWithoutARunningDaemonAndReleasesTheLock(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	_, err := runMessageCommand(t.Context(), messageCommandConfig{DBPath: dbPath, RunID: "run-1", InvocationID: "writer-1", Text: "steer"})
	if err == nil || !strings.Contains(err.Error(), "no daemon is running") {
		t.Fatalf("message error = %v, want the no-daemon refusal", err)
	}
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatalf("the refused message kept the daemon lock: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}
