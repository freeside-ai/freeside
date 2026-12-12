package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type cordonedCheckRoomReleaseFixture struct {
	store     *store.Store
	admission domain.CordonedCheckAdmission
	port      *fakeCheckPort
	workflow  *productionPublicationWorkflow
}

func newCordonedCheckRoomReleaseFixture(t *testing.T) cordonedCheckRoomReleaseFixture {
	t.Helper()
	f := newInputFilesFixture(t)
	addRunnerHost(t, f.store, "studio")
	class := domain.BackendUncordonedSimulatorHostProcess
	admission := domain.CordonedCheckAdmission{
		InvocationID: "verify-release", RunID: f.run.ID, IsolationClass: class, ExecutionHostID: "studio",
		BackendConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		OperatingMode:              domain.ModeAttendedDev, Commands: 1, Places: 1, AdmittedAt: agentTestAt,
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AdmitCordonedCheck(t.Context(), admission, domain.UncordonedCapabilities(class))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	port := &fakeCheckPort{ends: map[string]CordonedCheckEnd{
		cordonedCheckRunID(admission.InvocationID, 0): {EndedBy: stage.CordonEndedByExited},
	}}
	return cordonedCheckRoomReleaseFixture{
		store: f.store, admission: admission, port: port,
		workflow: &productionPublicationWorkflow{
			store: f.store, now: func() time.Time { return agentTestAt }, running: NewRunningWork(),
			cordonedChecks: CordonedCheckPorts{"studio": port},
		},
	}
}

func (f cordonedCheckRoomReleaseFixture) ended(t *testing.T) bool {
	t.Helper()
	var stored domain.CordonedCheckAdmission
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		stored, _, err = tx.CordonedCheckAdmission(t.Context(), f.admission.InvocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return stored.EndedAt != nil
}

func TestACanceledPassStillGivesBackAProvenChecksPlace(t *testing.T) {
	t.Parallel()
	f := newCordonedCheckRoomReleaseFixture(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.workflow.releaseCordonedChecks(canceled, f.admission); err != nil {
		t.Fatalf("release under a canceled pass = %v", err)
	}
	if !f.ended(t) {
		t.Fatal("a pass canceled at shutdown kept the place of a check whose end is proven")
	}
}

func TestAnEndedChecksReleaseNeverRunsBesideItsRunsOtherWork(t *testing.T) {
	t.Parallel()
	f := newCordonedCheckRoomReleaseFixture(t)
	verification := make(chan struct{})
	busy := f.workflow.runs.Go(f.admission.RunID, func() { <-verification })
	started, err := f.workflow.releaseEndedCordonedChecks(t.Context(), map[domain.RunID]bool{}, true)
	if err != nil || len(started) != 0 {
		t.Fatalf("release while the run's goroutine is busy started %d, %v; want none", len(started), err)
	}
	if f.ended(t) {
		t.Fatal("the release ran beside the run's busy goroutine")
	}
	close(verification)
	<-busy
	started, err = f.workflow.releaseEndedCordonedChecks(t.Context(), map[domain.RunID]bool{}, true)
	if err != nil || len(started) != 1 {
		t.Fatalf("release once the run is free started %d, %v; want one", len(started), err)
	}
	<-started[0]
	if !f.ended(t) {
		t.Fatal("the release once the run is free kept the place")
	}
}

type cordonedCheckRoomEntryPoints struct {
	calls []string
}

func (r *cordonedCheckRoomEntryPoints) Run(context.Context, string, []string) (verify.StepResult, error) {
	r.calls = append(r.calls, "run")
	return verify.StepResult{}, nil
}

func (r *cordonedCheckRoomEntryPoints) RunEnv(context.Context, string, []string, []string) (verify.StepResult, error) {
	r.calls = append(r.calls, "env")
	return verify.StepResult{}, nil
}

func (r *cordonedCheckRoomEntryPoints) RunWithBuildCache(
	context.Context, string, string, []string, []string,
) (verify.StepResult, error) {
	r.calls = append(r.calls, "cache")
	return verify.StepResult{}, nil
}

type cordonedCheckRoomEnvOnly struct {
	inner *cordonedCheckRoomEntryPoints
}

func (r cordonedCheckRoomEnvOnly) Run(ctx context.Context, workdir string, argv []string) (verify.StepResult, error) {
	return r.inner.Run(ctx, workdir, argv)
}

func (r cordonedCheckRoomEnvOnly) RunEnv(ctx context.Context, workdir string, argv, env []string) (verify.StepResult, error) {
	return r.inner.RunEnv(ctx, workdir, argv, env)
}

type cordonedCheckRoomRunOnly struct {
	inner *cordonedCheckRoomEntryPoints
}

func (r cordonedCheckRoomRunOnly) Run(ctx context.Context, workdir string, argv []string) (verify.StepResult, error) {
	return r.inner.Run(ctx, workdir, argv)
}

func TestPlacingARoomKeepsTheEnvAndBuildCacheEntryPointsItHas(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cacheRoom := &cordonedCheckRoomEntryPoints{}
	placed := placeRoom(cacheRoom, wardPlacement)
	cache, ok := placed.(verify.BuildCacheRoom)
	if !ok {
		t.Fatalf("placed build-cache room = %T, want it to keep RunWithBuildCache", placed)
	}
	if _, err := cache.RunWithBuildCache(ctx, "/w", "/cache", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.RunEnv(ctx, "/w", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cacheRoom.calls, ","); got != "cache,env" {
		t.Fatalf("placed build-cache room reached %q, want cache,env", got)
	}

	envInner := &cordonedCheckRoomEntryPoints{}
	placed = placeRoom(cordonedCheckRoomEnvOnly{inner: envInner}, wardPlacement)
	if _, ok := placed.(verify.BuildCacheRoom); ok {
		t.Fatalf("placed env room = %T, claims a build cache it lacks", placed)
	}
	env, ok := placed.(verify.EnvRoom)
	if !ok {
		t.Fatalf("placed env room = %T, want it to keep RunEnv", placed)
	}
	if _, err := env.RunEnv(ctx, "/w", nil, nil); err != nil || strings.Join(envInner.calls, ",") != "env" {
		t.Fatalf("placed env room reached %v, %v; want env", envInner.calls, err)
	}

	placed = placeRoom(cordonedCheckRoomRunOnly{inner: &cordonedCheckRoomEntryPoints{}}, wardPlacement)
	if _, ok := placed.(verify.EnvRoom); ok {
		t.Fatalf("placed plain room = %T, claims RunEnv it lacks", placed)
	}
	if got, ok := placed.(verify.PlacedRoom); !ok || got.Placement() != wardPlacement {
		t.Fatalf("placed plain room = %T, want placement %+v", placed, wardPlacement)
	}
}

func TestACheckRoomRunsOnlyTheCommandsTheChangeSetDoesNotSkip(t *testing.T) {
	t.Parallel()
	recipe, err := verify.ParseRecipe([]byte(`{"commands":[` +
		`{"argv":["/usr/bin/docs"],"room":"macos_host","paths":["docs/"]},` +
		`{"argv":["/usr/bin/true"],"room":"macos_host"}],"capture":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	invocation := domain.InvocationID("verification-skips")
	port := &fakeCheckPort{end: CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}}
	changes := []importer.Change{{Path: "src/main.go", Kind: importer.ChangeModified}}
	room, err := newCordonedCheckRoom(CordonedCheckPorts{domain.DaemonHostID: port},
		domain.CordonedCheckAdmission{InvocationID: invocation, ExecutionHostID: domain.DaemonHostID, Commands: 2, Places: 1},
		productionBinding{}, "sha", recipe, changes, verify.ClassMacOSHost)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := room.RunCommand(t.Context(), 1, "/work", []string{"/usr/bin/true"}); err != nil {
		t.Fatal(err)
	}
	checks, _, _ := port.snapshot()
	if want := cordonedCheckRunID(invocation, 1); len(checks) != 1 || checks[0].RunID != want {
		t.Fatalf("checks = %+v, want the one the change set doesn't skip, %s", checks, want)
	}
	if _, err := room.RunCommand(t.Context(), 0, "/work", []string{"/usr/bin/docs"}); !errors.Is(err, verify.ErrInvalidOptions) {
		t.Fatalf("a run of the skipped command = %v, want the room's recipe bound", err)
	}
}

func TestACheckRunIDIsOneRunDirectoryNameForALongInvocation(t *testing.T) {
	t.Parallel()
	invocation := domain.InvocationID(strings.Repeat("verify/implement-run/", 12))
	ids := CordonedCheckRunIDs(invocation, 2)
	if again := CordonedCheckRunIDs(invocation, 2); ids[0] != again[0] || ids[1] != again[1] {
		t.Fatalf("run ids %v then %v, want the same names on every pass", ids, again)
	}
	if ids[0] == ids[1] {
		t.Fatalf("both ordinals named %s", ids[0])
	}
	for _, id := range ids {
		if !cordon.ValidRunID(id) {
			t.Fatalf("run id %q for a %d-byte invocation is not a valid run directory name", id, len(invocation))
		}
	}
}
