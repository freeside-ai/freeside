package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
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
		"bare target":   {"-db", "state.db", "-update-target"},
		"force target":  {"-db", "state.db", "-force", "-update-target"},
		"cancel target": {"-db", "state.db", "-cancel", "-update-target"},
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
	cfg, err := parseDrainCommand([]string{"-db", "state.db", "-status", "-update-target"}, &bytes.Buffer{})
	if err != nil || cfg != (drainCommandConfig{DBPath: "state.db", Action: drainStatus, UpdateTarget: true}) {
		t.Fatalf("parse -status -update-target = %+v, %v", cfg, err)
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

func TestSameLauncherBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		running, target string
		want            bool
	}{
		{"sha256:aa", "sha256:aa", true},
		{"sha256:aa", "sha256:bb", false},
		{"", "", false},
		{"", "sha256:aa", false},
		{"sha256:aa", "", false},
	} {
		if got := sameLauncherBuild(tc.running, tc.target); got != tc.want {
			t.Errorf("sameLauncherBuild(%q, %q) = %v, want %v", tc.running, tc.target, got, tc.want)
		}
	}
}

func TestUpdateReadinessFallsBackWithoutTheRoute(t *testing.T) {
	t.Parallel()
	const dbPath = "/state/freeside.db"
	plain := signet.RestartReadinessResponse{Ready: true, Blockers: []domain.RestartBlocker{}}
	daemon := func(withRoute bool) (*controlClient, *[]string) {
		var routes []string
		p := &pairingControl{dbPath: dbPath}
		mux := http.NewServeMux()
		p.handle(mux, updateDrainRoute, func(_ context.Context, body json.RawMessage) (any, error) {
			cfg, err := decodeControlPayload[drainCommandConfig](body)
			if err != nil || cfg.Action != drainStatus {
				return nil, fmt.Errorf("drain payload %+v: %w", cfg, err)
			}
			return plain, nil
		})
		if withRoute {
			p.handle(mux, updateDrainReadinessRoute, func(_ context.Context, body json.RawMessage) (any, error) {
				if _, err := decodeControlPayload[updateReadinessRequest](body); err != nil {
					return nil, err
				}
				return updateReadinessResponse{RestartReadinessResponse: plain, CordonedLaunchesKept: 2}, nil
			})
		}
		client := &controlClient{dbPath: dbPath, http: &http.Client{Transport: roundTripFunc(
			func(r *http.Request) (*http.Response, error) {
				routes = append(routes, r.URL.Path)
				recorder := httptest.NewRecorder()
				mux.ServeHTTP(recorder, r)
				return recorder.Result(), nil
			})}}
		return client, &routes
	}
	for name, tc := range map[string]struct {
		withRoute  bool
		target     string
		wantKept   int
		wantRoutes []string
	}{
		"old daemon":    {target: "sha256:aa", wantRoutes: []string{updateDrainReadinessRoute, updateDrainRoute}},
		"new daemon":    {withRoute: true, target: "sha256:aa", wantKept: 2, wantRoutes: []string{updateDrainReadinessRoute}},
		"unstamped cli": {withRoute: true, wantRoutes: []string{updateDrainRoute}},
	} {
		client, routes := daemon(tc.withRoute)
		got, err := updateReadinessFromDaemon(t.Context(), client, tc.target)
		if err != nil || !got.Ready || got.CordonedLaunchesKept != tc.wantKept {
			t.Errorf("%s: readiness = %+v, %v; want ready with %d kept", name, got, err, tc.wantKept)
		}
		if asked := *routes; !slices.Equal(asked, tc.wantRoutes) {
			t.Errorf("%s: routes asked %v, want %v", name, asked, tc.wantRoutes)
		}
	}
}
