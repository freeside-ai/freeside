package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestDrainRefusesWithoutDaemon(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	before := fileDigest(t, dbPath)
	for _, action := range allDrainActions {
		_, err := runDrainCommand(t.Context(), drainCommandConfig{DBPath: dbPath, Action: action})
		if err == nil || !strings.Contains(err.Error(), "no daemon is running") {
			t.Fatalf("drain %s without a daemon = %v", action, err)
		}
	}
	if after := fileDigest(t, dbPath); !bytes.Equal(before, after) {
		t.Fatal("drain without a daemon changed the database")
	}
}

func TestParseDrainCommand(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"no db":         {"-cancel"},
		"both actions":  {"-db", "state.db", "-cancel", "-status"},
		"force cancel":  {"-db", "state.db", "-force", "-cancel"},
		"force status":  {"-db", "state.db", "-force", "-status"},
		"positional":    {"-db", "state.db", "extra"},
		"unknown flags": {"-db", "state.db", "-now"},
	} {
		if _, err := parseDrainCommand(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: parse accepted %v", name, args)
		}
	}
	for args, want := range map[string]drainAction{
		"":        drainRequest,
		"-force":  drainForce,
		"-cancel": drainCancel,
		"-status": drainStatus,
	} {
		argv := []string{"-db", "state.db"}
		if args != "" {
			argv = append(argv, args)
		}
		cfg, err := parseDrainCommand(argv, &bytes.Buffer{})
		if err != nil || cfg != (drainCommandConfig{DBPath: "state.db", Action: want}) {
			t.Fatalf("parse %v = %+v, %v; want %s", argv, cfg, err, want)
		}
	}
	for _, action := range allDrainActions {
		if !action.valid() {
			t.Errorf("registered action %q is invalid", action)
		}
	}
	if drainAction("").valid() {
		t.Error("the zero drain action is valid")
	}
}
