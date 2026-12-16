package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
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

func TestDrainStatusFallsBackOnlyWithoutTheRoute(t *testing.T) {
	t.Parallel()
	const dbPath = "/state/freeside.db"
	plain := signet.RestartReadinessResponse{Blockers: []domain.RestartBlocker{{Kind: domain.RestartBlockerProbe, Count: 1}}}
	details := []store.RestartBlockerDetail{{Kind: domain.RestartBlockerProbe, ID: "model-discovery:4"}}
	type daemonShape int
	const (
		current daemonShape = iota
		older
		olderStarting
		failing
	)
	daemon := func(shape daemonShape) (*controlClient, *[]string) {
		var routes []string
		p := &pairingControl{dbPath: dbPath}
		mux := http.NewServeMux()
		if shape == olderStarting {
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				writeControlError(w, daemoncompose.ErrStartChecksRunning)
			})
		}
		p.handle(mux, updateDrainRoute, func(_ context.Context, body json.RawMessage) (any, error) {
			cfg, err := decodeControlPayload[drainCommandConfig](body)
			if err != nil || cfg.Action != drainStatus {
				return nil, fmt.Errorf("drain payload %+v: %w", cfg, err)
			}
			return plain, nil
		})
		p.handle(mux, updateDrainReadinessRoute, func(_ context.Context, body json.RawMessage) (any, error) {
			if _, err := decodeControlPayload[updateReadinessRequest](body); err != nil {
				return nil, err
			}
			return updateReadinessResponse{RestartReadinessResponse: plain, CordonedLaunchesKept: 2}, nil
		})
		switch shape {
		case current:
			p.handle(mux, updateDrainStatusRoute, func(_ context.Context, body json.RawMessage) (any, error) {
				request, err := decodeControlPayload[updateReadinessRequest](body)
				if err != nil {
					return nil, err
				}
				return drainStatusResponse{
					updateReadinessResponse: updateReadinessResponse{
						RestartReadinessResponse: plain, CordonedLaunchesKept: len(request.TargetLauncherBuild),
					},
					BlockerDetails: details,
				}, nil
			})
		case failing:
			p.handle(mux, updateDrainStatusRoute, func(context.Context, json.RawMessage) (any, error) {
				return nil, errors.New("restart readiness: the store is closed")
			})
		case older, olderStarting:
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
	const target = "sha256:aa"
	for name, tc := range map[string]struct {
		shape        daemonShape
		updateTarget bool
		want         any
		wantErr      bool
		wantRoutes   []string
	}{
		"current daemon": {
			shape: current, want: plainDrainStatus{RestartReadinessResponse: plain, BlockerDetails: details},
			wantRoutes: []string{updateDrainStatusRoute},
		},
		"current daemon, update target": {
			shape: current, updateTarget: true,
			want: drainStatusResponse{
				updateReadinessResponse: updateReadinessResponse{RestartReadinessResponse: plain, CordonedLaunchesKept: len(target)},
				BlockerDetails:          details,
			},
			wantRoutes: []string{updateDrainStatusRoute},
		},
		"older daemon": {
			shape: older, want: plain, wantRoutes: []string{updateDrainStatusRoute, updateDrainRoute},
		},
		"older daemon, update target": {
			shape: older, updateTarget: true,
			want:       updateReadinessResponse{RestartReadinessResponse: plain, CordonedLaunchesKept: 2},
			wantRoutes: []string{updateDrainStatusRoute, updateDrainReadinessRoute},
		},
		"older daemon checking": {
			shape: olderStarting, want: plain, wantRoutes: []string{updateDrainStatusRoute, updateDrainRoute},
		},
		"older daemon checking, update target": {
			shape: olderStarting, updateTarget: true,
			want:       updateReadinessResponse{RestartReadinessResponse: plain, CordonedLaunchesKept: 2},
			wantRoutes: []string{updateDrainStatusRoute, updateDrainReadinessRoute},
		},
		"failing read": {
			shape: failing, updateTarget: true, wantErr: true, wantRoutes: []string{updateDrainStatusRoute},
		},
	} {
		client, routes := daemon(tc.shape)
		got, err := drainStatusFromDaemon(t.Context(), client, tc.updateTarget, target)
		if (err != nil) != tc.wantErr || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: status = %#v, %v; want %#v, error %t", name, got, err, tc.want, tc.wantErr)
		}
		if asked := *routes; !slices.Equal(asked, tc.wantRoutes) {
			t.Errorf("%s: routes asked %v, want %v", name, asked, tc.wantRoutes)
		}
	}
}
