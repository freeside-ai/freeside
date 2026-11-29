package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestReleaseDaemonMemoryNeedsADaemon: the release runs inside the daemon, so
// with none running the command refuses rather than releasing from the store
// it could open.
func TestReleaseDaemonMemoryNeedsADaemon(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	err := runReleaseDaemonMemoryCommand(t.Context(), []string{"-db", dbPath}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no daemon is running") {
		t.Fatalf("release with no daemon = %v, want a refusal", err)
	}
}

// TestReleaseDaemonMemoryForwardsToHook: inside the daemon, the optional
// -reservation flag reaches the daemon's release hook and the JSON report is
// printed to stdout.
func TestReleaseDaemonMemoryForwardsToHook(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	canonical, err := canonicalDatabasePath(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var gotID domain.InvocationID
	ctx := context.WithValue(t.Context(), daemonStoreContextKey{}, daemonStoreContext{
		dbPath: canonical,
		releaseDaemonMemory: func(_ context.Context, id domain.InvocationID) (daemoncompose.DaemonMemoryRelease, error) {
			gotID = id
			return daemoncompose.DaemonMemoryRelease{
				Reservations: []daemoncompose.DaemonMemoryReservation{{
					ReservationID: id, Kind: domain.ReservationProbe, MemoryMiB: 1280, Released: true,
				}},
			}, nil
		},
	})
	var out bytes.Buffer
	if err := runReleaseDaemonMemoryCommand(ctx, []string{"-db", dbPath, "-reservation", "probe-1"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if gotID != "probe-1" {
		t.Fatalf("hook got reservation %q, want probe-1", gotID)
	}
	var report daemoncompose.DaemonMemoryRelease
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decode output %q: %v", out.String(), err)
	}
	if len(report.Reservations) != 1 || report.Reservations[0].ReservationID != "probe-1" || !report.Reservations[0].Released {
		t.Fatalf("decoded report = %+v", report)
	}
}

// TestReleaseDaemonMemoryThroughARunningDaemon: the command reaches the
// running daemon over the control socket instead of opening the store. An
// ephemeral daemon composes no container driver, so the daemon's own refusal
// comes back rather than the no-daemon one.
func TestReleaseDaemonMemoryThroughARunningDaemon(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))
	err = runReleaseDaemonMemoryCommand(ctx, []string{"-db", dbPath}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no container driver") {
		t.Fatalf("release through an ephemeral daemon = %v, want its no-driver refusal", err)
	}
}

func TestReleaseDaemonMemoryFlags(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{},
		{"-reservation", "probe-1"},
		{"-db", "freeside.db", "-reservation", ""},
		{"-db", "freeside.db", "extra"},
		{"-db", "freeside.db", "-force"},
		{"-db", "freeside.db", "-command-gone"},
	} {
		if _, err := parseReleaseDaemonMemoryConfig(args, io.Discard); err == nil {
			t.Errorf("%v parsed, want a refusal", args)
		}
	}
	cfg, err := parseReleaseDaemonMemoryConfig([]string{"-db", "freeside.db"}, io.Discard)
	if err != nil || cfg.DBPath != "freeside.db" || cfg.ReservationID != "" {
		t.Fatalf("parse without -reservation = %+v, %v", cfg, err)
	}
	cfg, err = parseReleaseDaemonMemoryConfig([]string{"-db", "freeside.db", "-reservation", "image-build-1"}, io.Discard)
	if err != nil || cfg.DBPath != "freeside.db" || cfg.ReservationID != "image-build-1" {
		t.Fatalf("parse with -reservation = %+v, %v", cfg, err)
	}
}
