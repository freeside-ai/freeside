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
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/reviewstore"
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
		(&pairingControl{dbPath: "/state/freeside.db"}).registerUpdateReadinessRoutes(mux, attention, nil, running, runningHandoverCapabilities{})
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
			var status drainStatusResponse
			if err := daemon(tc.running).call(t.Context(), updateDrainStatusV2Route, tc.target, &status); err != nil {
				t.Fatalf("v2 call: %v", err)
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
	handover := binaryHandoverCapabilities().request()
	handover.TargetLauncherBuild = target.LauncherBuild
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
		v2Only404
		v2Only405
		launcherOnly
		launcherOnlyStarting
		withoutDetails
		withoutDetailsStarting
		failingV3
		failingV2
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
		keepOnV2 := func(_ context.Context, body json.RawMessage) (any, error) {
			if got, err := decodeControlPayload[updateStamps](body); err != nil || got != target {
				return nil, fmt.Errorf("stamps %+v: %w", got, err)
			}
			return kept, nil
		}
		fail := func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("restart readiness: the store is closed")
		}
		p.handle(mux, updateDrainReadinessRoute, keepOnLauncherAlone)
		switch shape {
		case current:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
			p.handle(mux, updateDrainStatusV2Route, keepOnV2)
			p.handle(mux, updateDrainStatusV3Route, func(_ context.Context, body json.RawMessage) (any, error) {
				if _, err := decodeControlPayloadAllowingUnknownFields[updateHandoverRequest](body); err != nil {
					return nil, err
				}
				return kept, nil
			})
		case v2Only404:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
			p.handle(mux, updateDrainStatusV2Route, keepOnV2)
		case v2Only405:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
			p.handle(mux, updateDrainStatusV2Route, keepOnV2)
			mux.HandleFunc(updateDrainStatusV3Route, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusMethodNotAllowed)
			})
		case launcherOnly, launcherOnlyStarting:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
		case launcherOnlyFailing:
			p.handle(mux, updateDrainStatusRoute, fail)
		case failingV3:
			p.handle(mux, updateDrainStatusRoute, keepOnLauncherAlone)
			p.handle(mux, updateDrainStatusV2Route, keepOnV2)
			p.handle(mux, updateDrainStatusV3Route, fail)
		case failingV2:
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
			shape: current, updateTarget: true, want: kept, wantRoutes: []string{updateDrainStatusV3Route},
		},
		"v2-only daemon 404, update target": {
			shape: v2Only404, updateTarget: true, want: kept,
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route},
		},
		"v2-only daemon 405, update target": {
			shape: v2Only405, updateTarget: true, want: kept,
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route},
		},
		"launcher-only daemon, update target": {
			shape: launcherOnly, updateTarget: true, want: blocked,
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route, updateDrainStatusRoute},
		},
		"launcher-only daemon checking, update target": {
			shape: launcherOnlyStarting, updateTarget: true, want: blocked,
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route, updateDrainStatusRoute},
		},
		"daemon without details": {
			shape: withoutDetails, want: plain, wantRoutes: []string{updateDrainStatusRoute, updateDrainRoute},
		},
		"daemon without details, update target": {
			shape: withoutDetails, updateTarget: true,
			want:       updateReadinessResponse{RestartReadinessResponse: plain},
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route, updateDrainStatusRoute, updateDrainRoute},
		},
		"daemon without details checking": {
			shape: withoutDetailsStarting, want: plain, wantRoutes: []string{updateDrainStatusRoute, updateDrainRoute},
		},
		"daemon without details checking, update target": {
			shape: withoutDetailsStarting, updateTarget: true,
			want:       updateReadinessResponse{RestartReadinessResponse: plain},
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route, updateDrainStatusRoute, updateDrainRoute},
		},
		"failing v3 read": {
			shape: failingV3, updateTarget: true, wantErr: true, wantRoutes: []string{updateDrainStatusV3Route},
		},
		"failing v2 fallback": {
			shape: failingV2, updateTarget: true, wantErr: true,
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route},
		},
		"failing status fallback": {
			shape: launcherOnlyFailing, updateTarget: true, wantErr: true,
			wantRoutes: []string{updateDrainStatusV3Route, updateDrainStatusV2Route, updateDrainStatusRoute},
		},
	} {
		client, routes := daemon(tc.shape)
		got, err := drainStatusFromDaemon(t.Context(), client, tc.updateTarget, target, handover)
		if (err != nil) != tc.wantErr || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: status = %#v, %v; want %#v, error %t", name, got, err, tc.want, tc.wantErr)
		}
		if asked := *routes; !slices.Equal(asked, tc.wantRoutes) {
			t.Errorf("%s: routes asked %v, want %v", name, asked, tc.wantRoutes)
		}
	}
}

func TestUpdateDrainStatusV3NegotiatesHandoverCapabilities(t *testing.T) {
	t.Parallel()
	st := drainedStoreWithCordonedWriter(t, "writer-1")
	attention := signet.NewService(st)
	baseCaps := binaryHandoverCapabilities()
	baseCaps.LauncherBuild = "sha256:build-n"
	mux := http.NewServeMux()
	(&pairingControl{dbPath: "/state/freeside.db"}).registerUpdateReadinessRoutes(
		mux, attention, nil, updateStamps{LauncherBuild: "sha256:build-n", IntentFormat: "sha256:old"}, baseCaps)
	client := muxControlClient(mux, "/state/freeside.db", nil)

	t.Run("compatible formats with different launcher build keep local writer and accept unknown members", func(t *testing.T) {
		t.Parallel()
		req := baseCaps.request()
		req.TargetLauncherBuild = "sha256:build-n-plus-1"
		req.Formats = append(req.Formats, handoverFormatCapability{
			Name: "freeside.review.intent", Write: 1, ReadMin: 1, ReadMax: 1,
		})
		payload := map[string]any{
			"target_launcher_build": req.TargetLauncherBuild,
			"formats":               req.Formats,
			"future_capability":     map[string]any{"reviews": true},
		}
		var status drainStatusResponse
		if err := client.call(t.Context(), updateDrainStatusV3Route, payload, &status); err != nil {
			t.Fatalf("v3 call: %v", err)
		}
		if !status.Ready || status.CordonedLaunchesKept != 1 || len(status.Blockers) != 0 {
			t.Fatalf("status = %+v, want ready with 1 kept launch", status)
		}
	})

	t.Run("missing or incompatible formats keep nothing", func(t *testing.T) {
		t.Parallel()
		for name, mutate := range map[string]func(*updateHandoverRequest){
			"missing format": func(r *updateHandoverRequest) {
				r.Formats = r.Formats[1:]
			},
			"run_to_daemon drops oldest readable version": func(r *updateHandoverRequest) {
				for i := range r.Formats {
					if r.Formats[i].Name == "freeside.cordon.end" {
						r.Formats[i].ReadMin = 2
						r.Formats[i].Write = 2
						r.Formats[i].ReadMax = 2
					}
				}
			},
			"run_to_daemon cannot read running write version": func(r *updateHandoverRequest) {
				for i := range r.Formats {
					if r.Formats[i].Name == "freeside.cordon.end" {
						r.Formats[i].ReadMin = 1
						r.Formats[i].Write = 1
						r.Formats[i].ReadMax = 1
					}
				}
			},
			"daemon_to_supervisor writes different version": func(r *updateHandoverRequest) {
				for i := range r.Formats {
					if r.Formats[i].Name == "freeside.cordon.cancel" {
						r.Formats[i].Write = 2
						r.Formats[i].ReadMax = 2
					}
				}
			},
			"duplicate format name": func(r *updateHandoverRequest) {
				r.Formats = append(r.Formats, r.Formats[0])
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				req := baseCaps.request()
				mutate(&req)
				var status drainStatusResponse
				if err := client.call(t.Context(), updateDrainStatusV3Route, req, &status); err != nil {
					t.Fatalf("v3 call: %v", err)
				}
				if status.Ready || status.CordonedLaunchesKept != 0 || len(status.Blockers) != 1 {
					t.Fatalf("%s: status = %+v, want blocked with 0 kept", name, status)
				}
			})
		}
	})

	t.Run("three successive builds N -> N+1 -> N+2 keep local handover at each step and N+3 dropping v1 refuses", func(t *testing.T) {
		t.Parallel()
		build := func(launcher string, endWrite, endMin, endMax, intentWrite, intentMin, intentMax int) runningHandoverCapabilities {
			return runningHandoverCapabilities{
				LauncherBuild: launcher,
				Formats: []runningHandoverFormat{
					{handoverFormatCapability: handoverFormatCapability{Name: "freeside.cordon.end", Write: endWrite, ReadMin: endMin, ReadMax: endMax}, direction: cordon.HandoverRunToDaemon},
					{handoverFormatCapability: handoverFormatCapability{Name: "freeside.cordon.cancel", Write: 1, ReadMin: 1, ReadMax: 1}, direction: cordon.HandoverDaemonToSupervisor},
					{handoverFormatCapability: handoverFormatCapability{Name: "freeside.stage.intent", Write: intentWrite, ReadMin: intentMin, ReadMax: intentMax}, direction: cordon.HandoverRunToDaemon},
				},
			}
		}
		buildN := build("sha256:n0", 1, 1, 1, 1, 1, 1)
		buildN1 := build("sha256:n1", 2, 1, 2, 2, 1, 2)
		buildN2 := build("sha256:n2", 3, 1, 3, 3, 1, 3)
		buildN3DropsV1 := build("sha256:n3", 3, 2, 3, 3, 1, 3)

		if got := buildN.keepCordonedFor(buildN1.request()); got != domain.KeepCordonedDaemonHost {
			t.Fatalf("N -> N+1 = %q, want %q", got, domain.KeepCordonedDaemonHost)
		}
		if got := buildN1.keepCordonedFor(buildN2.request()); got != domain.KeepCordonedDaemonHost {
			t.Fatalf("N+1 -> N+2 = %q, want %q", got, domain.KeepCordonedDaemonHost)
		}
		if got := buildN1.keepCordonedFor(buildN1.request()); got != domain.KeepCordonedAllHosts {
			t.Fatalf("same launcher build = %q, want %q", got, domain.KeepCordonedAllHosts)
		}
		if got := buildN2.keepCordonedFor(buildN3DropsV1.request()); got != domain.KeepCordonedNone {
			t.Fatalf("N+2 -> N+3 (drops v1) = %q, want %q", got, domain.KeepCordonedNone)
		}
		if got := buildN2.keepCordonedFor(buildN1.request()); got != domain.KeepCordonedNone {
			t.Fatalf("downgrade N+2 -> N+1 = %q, want %q", got, domain.KeepCordonedNone)
		}
		buildReadAhead := build("sha256:ra", 1, 1, 2, 1, 1, 1)
		if got := buildReadAhead.keepCordonedFor(buildN.request()); got != domain.KeepCordonedNone {
			t.Fatalf("read-ahead [1,2] w=1 -> [1,1] w=1 = %q, want %q", got, domain.KeepCordonedNone)
		}
	})

	t.Run("review handover negotiates independently from writers", func(t *testing.T) {
		t.Parallel()
		withReview := drainedStoreWithCordonedWriter(t, "writer-with-review")
		reviewID := domain.InvocationID("review-1")
		admission := fake.ReviewAdmission(domain.RoleReviewer, "run-writer", reviewID)
		admission.RunnerClass = domain.BackendCordonedHostProcess
		admission.ExecutionHostID = domain.DaemonHostID
		admission.AuthIdentityID = "auth-writer"
		admission, err := domain.NewReviewAdmission(admission)
		if err != nil {
			t.Fatal(err)
		}
		if err := withReview.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.PutReviewAdmission(t.Context(), admission)
		}); err != nil {
			t.Fatal(err)
		}
		if err := withReview.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RecordCodexReviewRequest(t.Context(), string(reviewID), []byte(`{"invocation_id":"review-1"}`))
		}); err != nil {
			t.Fatal(err)
		}
		reviewMux := http.NewServeMux()
		runningWork := engine.NewRunningWork()
		(&pairingControl{dbPath: "/state/freeside.db"}).registerUpdateReadinessRoutes(
			reviewMux, signet.NewService(withReview), runningWork,
			updateStamps{LauncherBuild: "sha256:build-n", IntentFormat: "sha256:old"}, baseCaps)
		reviewClient := muxControlClient(reviewMux, "/state/freeside.db", nil)

		compatibleReq := baseCaps.request()
		compatibleReq.TargetLauncherBuild = "sha256:build-n-plus-1"
		var status drainStatusResponse
		if err := reviewClient.call(t.Context(), updateDrainStatusV3Route, compatibleReq, &status); err != nil {
			t.Fatalf("compatible v3 call: %v", err)
		}
		if !status.Ready || status.CordonedLaunchesKept != 1 || status.CordonedReviewsKept != 1 || len(status.Blockers) != 0 {
			t.Fatalf("compatible v3 status = %+v, want ready with 1 launch and 1 review kept", status)
		}
		if !runningWork.KeepReviews() {
			t.Fatal("compatible v3 poll under drain did not record KeepReviews")
		}

		noReviewFormatReq := baseCaps.request()
		noReviewFormatReq.TargetLauncherBuild = "sha256:build-n-plus-1"
		noReviewFormatReq.Formats = slices.DeleteFunc(noReviewFormatReq.Formats, func(f handoverFormatCapability) bool {
			return f.Name == reviewstore.JournalFormatName
		})
		status = drainStatusResponse{}
		if err := reviewClient.call(t.Context(), updateDrainStatusV3Route, noReviewFormatReq, &status); err != nil {
			t.Fatalf("5028-shaped v3 call: %v", err)
		}
		wantReviewBlocker := []domain.RestartBlocker{{Kind: domain.RestartBlockerReviewLaunch, Count: 1}}
		if status.Ready || status.CordonedLaunchesKept != 1 || status.CordonedReviewsKept != 0 ||
			!slices.Equal(status.Blockers, wantReviewBlocker) {
			t.Fatalf("5028-shaped v3 status = %+v, want 1 launch kept and blocked on review", status)
		}
		if runningWork.KeepReviews() {
			t.Fatal("incompatible v3 poll under drain left KeepReviews true")
		}

		incompatibleReviewReq := baseCaps.request()
		incompatibleReviewReq.TargetLauncherBuild = "sha256:build-n-plus-1"
		for i := range incompatibleReviewReq.Formats {
			if incompatibleReviewReq.Formats[i].Name == reviewstore.JournalFormatName {
				incompatibleReviewReq.Formats[i].Write = 2
				incompatibleReviewReq.Formats[i].ReadMin = 2
				incompatibleReviewReq.Formats[i].ReadMax = 2
			}
		}
		status = drainStatusResponse{}
		if err := reviewClient.call(t.Context(), updateDrainStatusV3Route, incompatibleReviewReq, &status); err != nil {
			t.Fatalf("incompatible review format v3 call: %v", err)
		}
		if status.Ready || status.CordonedLaunchesKept != 1 || status.CordonedReviewsKept != 0 ||
			!slices.Equal(status.Blockers, wantReviewBlocker) {
			t.Fatalf("incompatible review format v3 status = %+v, want 1 launch kept and blocked on review", status)
		}

		plainStatus := drainStatusResponse{}
		if err := reviewClient.call(t.Context(), updateDrainStatusRoute, updateReadinessRequest{}, &plainStatus); err != nil {
			t.Fatalf("plain status call: %v", err)
		}
		if plainStatus.Ready || plainStatus.CordonedLaunchesKept != 0 || plainStatus.CordonedReviewsKept != 0 ||
			len(plainStatus.Blockers) != 2 {
			t.Fatalf("plain status = %+v, want both launch and review counted as blockers", plainStatus)
		}

		drain := engine.UpdateDrain{
			Store: withReview,
			Build: domain.Digest(contentaddr.Sum([]byte("build"))),
			Now:   func() time.Time { return time.Now().UTC() },
		}
		workCtx, endWork := runningWork.BeginInterruptible(t.Context(), domain.RestartBlockerProbe, engine.OperationWork("probe"))
		defer endWork()
		runningWork.SetKeepReviews(true)
		if _, err := updateDrainInDaemon(t.Context(), drain, nil, signet.NewService(withReview), runningWork, drainRequest); err != nil {
			t.Fatalf("drainRequest: %v", err)
		}
		if !errors.Is(context.Cause(workCtx), engine.ErrWorkInterrupted) || runningWork.KeepReviews() || !runningWork.Interrupted() {
			t.Fatalf("after drainRequest: cause=%v keepReviews=%t interrupted=%t",
				context.Cause(workCtx), runningWork.KeepReviews(), runningWork.Interrupted())
		}
		runningWork.SetKeepReviews(true)
		if _, err := updateDrainInDaemon(t.Context(), drain, func(context.Context) error { return nil }, signet.NewService(withReview), runningWork, drainForce); err != nil {
			t.Fatalf("drainForce: %v", err)
		}
		if runningWork.KeepReviews() || !runningWork.Interrupted() {
			t.Fatalf("after drainForce: keepReviews=%t interrupted=%t", runningWork.KeepReviews(), runningWork.Interrupted())
		}
		runningWork.ClearInterrupt()
		runningWork.SetKeepReviews(true)
		workCtx2, endWork2 := runningWork.BeginInterruptible(t.Context(), domain.RestartBlockerProbe, engine.OperationWork("probe-force-err"))
		defer endWork2()
		if _, err := updateDrainInDaemon(t.Context(), drain, func(context.Context) error { return errors.New("cancel failed") }, signet.NewService(withReview), runningWork, drainForce); err == nil {
			t.Fatal("drainForce with failing cancelRoots succeeded")
		}
		if !errors.Is(context.Cause(workCtx2), engine.ErrWorkInterrupted) || runningWork.KeepReviews() || !runningWork.Interrupted() {
			t.Fatalf("after failed drainForce: cause=%v keepReviews=%t interrupted=%t",
				context.Cause(workCtx2), runningWork.KeepReviews(), runningWork.Interrupted())
		}
		runningWork.SetKeepReviews(true)
		if _, err := updateDrainInDaemon(t.Context(), drain, nil, signet.NewService(withReview), runningWork, drainCancel); err != nil {
			t.Fatalf("drainCancel: %v", err)
		}
		if runningWork.KeepReviews() || runningWork.Interrupted() {
			t.Fatalf("after drainCancel: keepReviews=%t interrupted=%t", runningWork.KeepReviews(), runningWork.Interrupted())
		}
	})
}
