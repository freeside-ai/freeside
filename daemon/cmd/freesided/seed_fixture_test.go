package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestSeedFixtureRefusedBeforeStoreOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  config
		want string
	}{
		{"prod", config{SeedFixture: "representative", Environment: environmentProd}, "-seed-fixture requires -environment ephemeral"},
		{"dev", config{SeedFixture: "representative", Environment: environmentDev}, "-seed-fixture requires -environment ephemeral"},
		{"unset tier", config{SeedFixture: "representative"}, `environment "" is not prod, dev, or ephemeral`},
		{"fake driver", config{SeedFixture: "representative", Environment: environmentEphemeral, FakeDriverEnabled: true}, "-seed-fixture requires -driver disabled"},
		{"claude driver", config{SeedFixture: "representative", Environment: environmentEphemeral, Claude: &daemoncompose.ClaudeDriverConfig{}}, "-seed-fixture requires -driver disabled"},
		{"unknown name", config{SeedFixture: "nope", Environment: environmentEphemeral}, "-seed-fixture: unknown fixture"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			tc.cfg.DBPath = dbPath
			tc.cfg.ListenAddr = "127.0.0.1:0"
			_, err := run(t.Context(), nil, tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run = %v, want an error containing %q", err, tc.want)
			}
			if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused start touched the store: %v", err)
			}
		})
	}
}

func startDaemon(t *testing.T, cfg config) *daemon {
	t.Helper()
	seedTemplateStore(t, cfg.DBPath)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	h, err := run(ctx, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestStoreOptionsEphemeralDriverlessFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  config
		want bool
	}{
		{"ephemeral disabled", config{Environment: environmentEphemeral}, true},
		{"ephemeral fake", config{Environment: environmentEphemeral, FakeDriverEnabled: true}, false},
		{"dev disabled", config{Environment: environmentDev}, false},
		{"prod disabled", config{Environment: environmentProd}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := tc.cfg.storeOptions()
			if err != nil {
				t.Fatal(err)
			}
			_, got := opts.AdmissionFloors[domain.ModeAttendedDev]
			if got != tc.want || len(opts.AdmissionFloors) > 1 {
				t.Fatalf("floors = %v, want attended_dev floor: %v", opts.AdmissionFloors, tc.want)
			}
		})
	}
}
