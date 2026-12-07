package main

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRaiseItemCommandLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		list bool
		want string
	}{
		{name: "list", args: []string{"-list"}, list: true},
		{name: "list with another flag", args: []string{"-list", "-db", "x"}, want: "-list takes no other flag"},
		{name: "no database", args: []string{"-alert", "stall"}, want: "-db is required"},
		{name: "no alert", args: []string{"-db", "x"}, want: "-alert is required"},
		{name: "unknown alert", args: []string{"-db", "x", "-alert", "nope"}, want: `-alert "nope" is not one of`},
		{name: "held work without run", args: []string{"-db", "x", "-alert", "held-work"}, want: "requires -run"},
		{name: "review growth without run", args: []string{"-db", "x", "-alert", "review-growth"}, want: "requires -run"},
		{name: "stall with run", args: []string{"-db", "x", "-alert", "stall", "-run", "r"}, want: "takes no -run"},
		{name: "stall", args: []string{"-db", "x", "-alert", "stall"}},
		{name: "positional", args: []string{"-db", "x", "-alert", "stall", "extra"}, want: "unexpected positional"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, list, err := parseRaiseItemCommand(tc.args, io.Discard)
			if tc.want == "" {
				if err != nil || list != tc.list {
					t.Fatalf("parse = list %v, %v; want list %v", list, err, tc.list)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parse = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestRaiseItemRefusedOutsideEphemeral(t *testing.T) {
	t.Parallel()
	for _, env := range AllEnvironments {
		t.Run(string(env), func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			h := startDaemon(t, config{Environment: env, DBPath: dbPath, ListenAddr: "127.0.0.1:0"})
			defer func() { _ = h.Close() }()
			before := len(storedItems(t, h.Store))
			_, err := runRaiseItemCommand(t.Context(), raiseItemCommandConfig{DBPath: dbPath, Alert: raiseAlertStall})
			raised := len(storedItems(t, h.Store)) - before
			switch env {
			case environmentEphemeral:
				if err != nil || raised != 1 {
					t.Fatalf("raise on %s = %v with %d new items, want one item", env, err, raised)
				}
			case environmentDev, environmentProd:
				if err == nil || !strings.Contains(err.Error(), `not "`+string(env)+`"`) {
					t.Fatalf("raise on %s = %v, want a refusal naming the tier", env, err)
				}
				if raised != 0 {
					t.Fatalf("refused raise on %s wrote %d items", env, raised)
				}
			default:
				t.Fatalf("tier %q has no expectation here", env)
			}
		})
	}
}

func TestRaiseItemRefusedWithoutDaemon(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	cfg := config{DBPath: dbPath, ListenAddr: "127.0.0.1:0", Environment: environmentEphemeral}
	h := startDaemon(t, cfg)
	before := len(storedItems(t, h.Store))
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	_, err := runRaiseItemCommand(t.Context(), raiseItemCommandConfig{DBPath: dbPath, Alert: raiseAlertStall})
	if !errors.Is(err, errRaiseItemNoDaemon) {
		t.Fatalf("raise with no daemon = %v, want %v", err, errRaiseItemNoDaemon)
	}

	h = startDaemon(t, cfg)
	defer func() { _ = h.Close() }()
	if after := len(storedItems(t, h.Store)); after != before {
		t.Fatalf("refused raise changed the store: %d items, was %d", after, before)
	}
}

func storedItems(t *testing.T, st *store.Store) []store.Snapshotted[domain.AttentionItem] {
	t.Helper()
	var items []store.Snapshotted[domain.AttentionItem]
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		items, err = tx.ListAttentionItems(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return items
}
