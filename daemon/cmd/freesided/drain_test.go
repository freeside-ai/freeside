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
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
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

func TestUpdateKeepsCordonedLaunchOnlyWhenBothStampsMatch(t *testing.T) {
	t.Parallel()
	const invocation = domain.InvocationID("inv-writer")
	attention := signet.NewService(drainedStoreWithCordonedWriter(t, invocation))
	held := []store.RestartBlockerDetail{
		store.InvocationBlocker(domain.RestartBlockerExecutionLaunch, invocation),
	}
	daemon := func(running updateStamps) *controlClient {
		mux := http.NewServeMux()
		(&pairingControl{dbPath: "/state/freeside.db"}).registerUpdateReadinessRoutes(mux, attention, running)
		return muxControlClient(mux, "/state/freeside.db", nil)
	}
	requireBlocked := func(t *testing.T, readiness updateReadinessResponse) {
		t.Helper()
		want := []domain.RestartBlocker{{Kind: domain.RestartBlockerExecutionLaunch, Count: 1}}
		if readiness.Ready || readiness.CordonedLaunchesKept != 0 || !slices.Equal(readiness.Blockers, want) {
			t.Errorf("readiness = %+v, want blocked by the launch with none kept", readiness)
		}
	}
	both := updateStamps{LauncherBuild: "sha256:aa", IntentFormat: "sha256:ff"}
	for name, tc := range map[string]struct {
		running, target updateStamps
		wantKept        bool
	}{
		"both match":                 {running: both, target: both, wantKept: true},
		"launcher differs":           {running: both, target: updateStamps{LauncherBuild: "sha256:bb", IntentFormat: both.IntentFormat}},
		"intent format differs":      {running: both, target: updateStamps{LauncherBuild: both.LauncherBuild, IntentFormat: "sha256:ee"}},
		"no launcher on either":      {running: updateStamps{IntentFormat: "sha256:ff"}, target: updateStamps{IntentFormat: "sha256:ff"}},
		"no intent format on either": {running: updateStamps{LauncherBuild: "sha256:aa"}, target: updateStamps{LauncherBuild: "sha256:aa"}},
		"no target stamps":           {running: both},
		"no running stamps":          {target: both},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := drainStatusFromDaemon(t.Context(), daemon(tc.running), true, tc.target)
			status, ok := got.(drainStatusResponse)
			if err != nil || !ok {
				t.Fatalf("status = %#v, %v; want the detailed status", got, err)
			}
			if tc.wantKept {
				if !status.Ready || status.CordonedLaunchesKept != 1 || len(status.Blockers) != 0 || len(status.BlockerDetails) != 0 {
					t.Fatalf("status = %+v, want ready with the launch kept once", status)
				}
				return
			}
			requireBlocked(t, status.updateReadinessResponse)
			if !slices.Equal(status.BlockerDetails, held) {
				t.Errorf("details = %+v, want %+v", status.BlockerDetails, held)
			}
		})
	}
	t.Run("older client with a matching launcher", func(t *testing.T) {
		t.Parallel()
		client := daemon(both)
		for _, route := range []string{updateDrainReadinessRoute, updateDrainStatusRoute} {
			var status drainStatusResponse
			if err := client.call(t.Context(), route,
				updateReadinessRequest{TargetLauncherBuild: both.LauncherBuild}, &status); err != nil {
				t.Fatalf("%s: %v", route, err)
			}
			requireBlocked(t, status.updateReadinessResponse)
		}
	})
}

func drainedStoreWithCordonedWriter(t *testing.T, invocation domain.InvocationID) *store.Store {
	t.Helper()
	ctx, at := t.Context(), time.Now().UTC().Add(-time.Minute)
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	st, err := store.Open(ctx, dbPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	run := domain.Run{
		ID: "run-writer", ProjectID: "project", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID: "stage-writer", RunID: "run-writer", Name: "implementation",
			Attempts: []domain.Attempt{{
				ID: "attempt-writer", StageID: "stage-writer", Number: 1, InvocationID: invocation,
			}},
		}},
	}
	identity := domain.AuthIdentity{
		ID: "auth-writer", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: invocation, RunID: run.ID, StageID: "stage-writer", AttemptID: "attempt-writer",
		Backend: string(domain.BackendCordonedHostProcess), Capabilities: domain.CordonedCapabilities(),
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressHostOpen,
		ImageRef:      new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
		SpecDigest:    run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
		Base:      domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace: "workspace", AuthIdentityID: &identity.ID, AdmittedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, identity, at); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, string(invocation),
			string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, string(invocation)); err != nil {
			return err
		}
		if _, err := tx.AcquireAuthStoreMutationLease(ctx, identity.ID, invocation, at, at.Add(time.Hour)); err != nil {
			return err
		}
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State: domain.UpdateDrainDraining, Build: domain.Digest(contentaddr.Sum([]byte("build"))), OccurredAt: at,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func muxControlClient(mux *http.ServeMux, dbPath string, asked *[]string) *controlClient {
	return &controlClient{dbPath: dbPath, http: &http.Client{Transport: roundTripFunc(
		func(r *http.Request) (*http.Response, error) {
			if asked != nil {
				*asked = append(*asked, r.URL.Path)
			}
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, r)
			return recorder.Result(), nil
		})}}
}

func TestDrainStatusFallsBackOnlyWithoutTheRoute(t *testing.T) {
	t.Parallel()
	const dbPath = "/state/freeside.db"
	target := updateStamps{LauncherBuild: "sha256:aa", IntentFormat: "sha256:ff"}
	plain := signet.RestartReadinessResponse{
		Blockers: []domain.RestartBlocker{{Kind: domain.RestartBlockerExecutionLaunch, Count: 1}},
	}
	details := []store.RestartBlockerDetail{{Kind: domain.RestartBlockerExecutionLaunch, ID: "invocation:writer"}}
	blocked := drainStatusResponse{
		updateReadinessResponse: updateReadinessResponse{RestartReadinessResponse: plain}, BlockerDetails: details,
	}
	kept := drainStatusResponse{
		updateReadinessResponse: updateReadinessResponse{
			RestartReadinessResponse: signet.RestartReadinessResponse{Ready: true, Blockers: []domain.RestartBlocker{}},
			CordonedLaunchesKept:     1,
		},
		BlockerDetails: []store.RestartBlockerDetail{},
	}
	type daemonShape int
	const (
		current daemonShape = iota
		launcherOnly
		launcherOnlyStarting
		withoutDetails
		withoutDetailsStarting
		failing
		launcherOnlyFailing
	)
	daemon := func(shape daemonShape) (*controlClient, *[]string) {
		var routes []string
		p := &pairingControl{dbPath: dbPath}
		mux := http.NewServeMux()
		if shape == launcherOnlyStarting || shape == withoutDetailsStarting {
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
		keepOnLauncherAlone := func(_ context.Context, body json.RawMessage) (any, error) {
			request, err := decodeControlPayload[updateReadinessRequest](body)
			if err != nil {
				return nil, err
			}
			if request.TargetLauncherBuild == target.LauncherBuild {
				return kept, nil
			}
			return blocked, nil
		}
		fail := func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("restart readiness: the store is closed")
		}
		p.handle(mux, updateDrainReadinessRoute, keepOnLauncherAlone)
		switch shape {
		case current:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
			p.handle(mux, updateDrainStatusV2Route, func(_ context.Context, body json.RawMessage) (any, error) {
				if got, err := decodeControlPayload[updateStamps](body); err != nil || got != target {
					return nil, fmt.Errorf("stamps %+v: %w", got, err)
				}
				return kept, nil
			})
		case launcherOnly, launcherOnlyStarting:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
		case launcherOnlyFailing:
			p.handle(mux, updateDrainStatusRoute, fail)
		case failing:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
			p.handle(mux, updateDrainStatusV2Route, fail)
		case withoutDetails, withoutDetailsStarting:
		}
		return muxControlClient(mux, dbPath, &routes), &routes
	}
	plainStatus := plainDrainStatus{RestartReadinessResponse: plain, BlockerDetails: details}
	for name, tc := range map[string]struct {
		shape        daemonShape
		updateTarget bool
		want         any
		wantErr      bool
		wantRoutes   []string
	}{
		"current daemon": {
			shape: current, want: plainStatus, wantRoutes: []string{updateDrainStatusRoute},
		},
		"current daemon, update target": {
			shape: current, updateTarget: true, want: kept, wantRoutes: []string{updateDrainStatusV2Route},
		},
		"launcher-only daemon, update target": {
			shape: launcherOnly, updateTarget: true, want: blocked,
			wantRoutes: []string{updateDrainStatusV2Route, updateDrainStatusRoute},
		},
		"launcher-only daemon checking, update target": {
			shape: launcherOnlyStarting, updateTarget: true, want: blocked,
			wantRoutes: []string{updateDrainStatusV2Route, updateDrainStatusRoute},
		},
		"daemon without details": {
			shape: withoutDetails, want: plain, wantRoutes: []string{updateDrainStatusRoute, updateDrainRoute},
		},
		"daemon without details, update target": {
			shape: withoutDetails, updateTarget: true,
			want:       updateReadinessResponse{RestartReadinessResponse: plain},
			wantRoutes: []string{updateDrainStatusV2Route, updateDrainStatusRoute, updateDrainRoute},
		},
		"daemon without details checking": {
			shape: withoutDetailsStarting, want: plain, wantRoutes: []string{updateDrainStatusRoute, updateDrainRoute},
		},
		"daemon without details checking, update target": {
			shape: withoutDetailsStarting, updateTarget: true,
			want:       updateReadinessResponse{RestartReadinessResponse: plain},
			wantRoutes: []string{updateDrainStatusV2Route, updateDrainStatusRoute, updateDrainRoute},
		},
		"failing read": {
			shape: failing, updateTarget: true, wantErr: true, wantRoutes: []string{updateDrainStatusV2Route},
		},
		"failing fallback": {
			shape: launcherOnlyFailing, updateTarget: true, wantErr: true,
			wantRoutes: []string{updateDrainStatusV2Route, updateDrainStatusRoute},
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
