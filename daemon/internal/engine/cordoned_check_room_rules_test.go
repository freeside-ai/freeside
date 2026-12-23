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

func TestABaseCheckRunsOnceAfterItsCommandEndedAndIsRecoveredByItsOwnName(t *testing.T) {
	t.Parallel()
	recipe, err := verify.ParseRecipe([]byte(`{"commands":[{"argv":["/usr/bin/false"],"room":"macos_host"}],"capture":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	invocation := domain.InvocationID("verification-base")
	candidate, base := cordonedCheckRunID(invocation, 0), cordonedBaseCheckRunID(invocation, 0)
	port := &fakeCheckPort{
		end:  CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 4},
		ends: map[string]CordonedCheckEnd{base: {EndedBy: stage.CordonEndedByExited}},
	}
	room, err := newCordonedCheckRoom(CordonedCheckPorts{domain.DaemonHostID: port},
		domain.CordonedCheckAdmission{
			InvocationID: invocation, IsolationClass: domain.BackendCordonedHostProcess,
			ExecutionHostID: domain.DaemonHostID, Commands: 1, Places: 1,
		},
		productionBinding{}, "candidate-sha", recipe, nil, verify.ClassMacOSHost)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, released := port.snapshot(); len(released) != 1 || released[0] != base {
		t.Fatalf("a restart released %v, want the base run left behind, %s", released, base)
	}
	onBase := func() (verify.StepResult, error) {
		return room.RunBaseCommand(t.Context(), 0, "base-sha", "/work/base", []string{"/usr/bin/false"})
	}
	if _, err := onBase(); !errors.Is(err, verify.ErrInvalidOptions) {
		t.Fatalf("a base check before the candidate's = %v, want a refusal", err)
	}
	if _, err := room.RunCommand(t.Context(), 0, "/work/step", []string{"/usr/bin/false"}); err != nil {
		t.Fatal(err)
	}
	if result, err := onBase(); err != nil || result.ExitCode != 4 {
		t.Fatalf("base check = %+v, %v; want its exit 4", result, err)
	}
	if _, err := onBase(); !errors.Is(err, verify.ErrInvalidOptions) {
		t.Fatalf("a second base check = %v, want a refusal", err)
	}
	checks, _, released := port.snapshot()
	if len(checks) != 2 || checks[0].RunID != candidate || checks[1].RunID != base ||
		checks[1].BaseSHA != "base-sha" || checks[1].Workspace != "/work/base" || checks[1].Class != checks[0].Class {
		t.Fatalf("checks = %+v, want the candidate's, then the base's on the base commit in the same class", checks)
	}
	if len(released) != 3 || released[2] != base {
		t.Fatalf("released %v, want the ended base run released", released)
	}
}

func TestABaseCheckThatNeverFinishedSaysWhy(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		end  CordonedCheckEnd
		want string
	}{
		"stalled":   {t.Context(), CordonedCheckEnd{EndedBy: stage.CordonEndedByStalled}, "stalled"},
		"timed out": {expired, CordonedCheckEnd{EndedBy: stage.CordonEndedByCanceled}, "command timeout"},
		"lost":      {t.Context(), CordonedCheckEnd{EndedBy: stage.CordonEndedByLost, Reason: "gone"}, "ended lost: gone"},
	} {
		room := &cordonedCheckRoom{
			port: &fakeCheckPort{end: tc.end}, comparable: map[int]bool{0: true},
		}
		if _, err := room.RunBaseCommand(tc.ctx, 0, "base-sha", "/work", []string{"/usr/bin/true"}); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: base check = %v, want the reason %q", name, err, tc.want)
		}
	}
}

func TestAnUnprovenBaseCheckKeepsThePlace(t *testing.T) {
	t.Parallel()
	f := newCordonedCheckRoomReleaseFixture(t)
	base := cordonedBaseCheckRunID(f.admission.InvocationID, 0)
	f.port.unproven = map[string]bool{base: true}
	if err := f.workflow.releaseCordonedChecks(t.Context(), f.admission); err != nil {
		t.Fatal(err)
	}
	if f.ended(t) {
		t.Fatal("a base check whose end is not proven gave its place back")
	}
	f.port.unproven = nil
	f.port.ends[base] = CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}
	if err := f.workflow.releaseCordonedChecks(t.Context(), f.admission); err != nil {
		t.Fatal(err)
	}
	if _, _, released := f.port.snapshot(); !f.ended(t) || len(released) != 2 || released[1] != base {
		t.Fatalf("released %v, want the proven base run released and the place given back", released)
	}
}

func TestAWaitingReevaluationKeepsOnlyItsOwnRunsPlaces(t *testing.T) {
	t.Parallel()
	f := newCordonedCheckRoomReleaseFixture(t)
	f.workflow.workDir = t.TempDir()
	entry := seedReevaluationBoundary(t, f.store, "", "run-waiting-reevaluation", "project-waiting-reevaluation",
		reevaluationBoundaryCase{action: domain.ActionRerunTrustEvaluation, resolveItem: true, seedTask: true})
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(t.Context(), entry.IdempotencyKey, entry.Kind, entry.Payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = f.workflow.reconcile(t.Context(), true)
	if !f.ended(t) {
		t.Fatal("another run's waiting re-evaluation kept an ended check's place")
	}
}
