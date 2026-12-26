package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func newDispatchLane(t *testing.T) *productionPublicationWorkflow {
	t.Helper()
	return &productionPublicationWorkflow{
		store:   storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{}),
		running: NewRunningWork(),
		now:     time.Now,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func dispatchParts(keys ...string) []keyedrun.Part[domain.RunID, pendingPublicationTask] {
	tasks := make([]pendingPublicationTask, 0, len(keys))
	for _, key := range keys {
		run, _, _ := strings.Cut(key, "/")
		runID := domain.RunID(run)
		tasks = append(tasks, pendingPublicationTask{
			entry: store.QueueEntry{IdempotencyKey: key}, runID: runID,
		})
	}
	return keyedrun.Partition(tasks, func(p pendingPublicationTask) domain.RunID { return p.runID })
}

func publicationCount(w *productionPublicationWorkflow) int {
	return w.running.Counts()[domain.RestartBlockerPublication]
}

func TestALaneRunsItsTasksInOrderBesideOtherRuns(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	synctest.Test(t, func(t *testing.T) {
		firstBlocks := make(chan struct{})
		release := sync.OnceFunc(func() { close(firstBlocks) })
		defer release()
		var (
			mu       sync.Mutex
			order    []string
			inFlight = map[domain.RunID]int{}
		)
		advance := func(_ context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			key := p.entry.IdempotencyKey
			mu.Lock()
			inFlight[p.runID]++
			if inFlight[p.runID] > 1 {
				t.Errorf("task %s started while another task of run %s ran", key, p.runID)
			}
			order = append(order, "start "+key)
			mu.Unlock()
			if key == "a/1" {
				<-firstBlocks
			}
			mu.Lock()
			inFlight[p.runID]--
			order = append(order, "end "+key)
			mu.Unlock()
			return productionPublicationResult{completed: 1}, nil
		}

		started := w.startRuns(t.Context(), dispatchParts("a/1", "b/1", "a/2"), nil, time.Now(), advance)
		if len(started) != 2 {
			t.Fatalf("started %d run goroutines, want 2", len(started))
		}
		synctest.Wait()
		mu.Lock()
		parked := slices.Clone(order)
		mu.Unlock()
		if want := []string{"start a/1", "start b/1", "end b/1"}; !slices.Equal(sortedSteps(parked), sortedSteps(want)) {
			t.Fatalf("while run a's first task works the lane ran %v, want %v", parked, want)
		}
		if got := publicationCount(w); got != 1 {
			t.Fatalf("publication work counted %d while only run a works, want 1", got)
		}
		release()
		for _, done := range started {
			<-done
		}

		mu.Lock()
		defer mu.Unlock()
		aOrder := slices.DeleteFunc(slices.Clone(order), func(step string) bool { return strings.HasSuffix(step, " b/1") })
		if want := []string{"start a/1", "end a/1", "start a/2", "end a/2"}; !slices.Equal(aOrder, want) {
			t.Fatalf("run a ran %v, want %v", aOrder, want)
		}
		if result, err := w.outcomes.collect(); err != nil || result.completed != 3 {
			t.Fatalf("collected %+v, %v; want 3 completed", result, err)
		}
		if got := publicationCount(w); got != 0 {
			t.Fatalf("publication work counted %d after the goroutines ended", got)
		}
	})
}

func sortedSteps(steps []string) []string {
	return slices.Sorted(slices.Values(steps))
}

func TestALaneSkipsARunStillRunning(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	block := make(chan struct{})
	busy := w.runs.Go("a", func() { <-block })
	defer func() { close(block); <-busy }()

	var advanced []string
	started := w.startRuns(t.Context(), dispatchParts("a/1", "a/2"), nil, time.Now(),
		func(_ context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			advanced = append(advanced, p.entry.IdempotencyKey)
			return productionPublicationResult{}, nil
		})
	if len(started) != 0 || len(advanced) != 0 {
		t.Fatalf("started %d goroutines and advanced %v for a busy run, want none", len(started), advanced)
	}
	if got := publicationCount(w); got != 0 {
		t.Fatalf("publication work counted %d for a skipped run", got)
	}
	if _, held := w.launchWaits.earliestSince(); held {
		t.Fatal("a skipped run still keeps the launch waits")
	}
}

func TestALaneStopsAtCancelAndLeavesTheRestPending(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	working := make(chan struct{})
	var advanced []string
	w.startRuns(ctx, dispatchParts("a/1", "a/2"), nil, time.Now(),
		func(ctx context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			advanced = append(advanced, p.entry.IdempotencyKey)
			close(working)
			<-ctx.Done()
			return productionPublicationResult{}, ctx.Err()
		})
	<-working
	cancel()
	w.runs.Wait()
	if !slices.Equal(advanced, []string{"a/1"}) {
		t.Fatalf("advanced %v after cancel, want only a/1", advanced)
	}
	if got := publicationCount(w); got != 0 {
		t.Fatalf("publication work counted %d after shutdown", got)
	}
}

func TestALaneTaskErrorReachesTheNextPass(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	taskErr := fmt.Errorf("task %q: %w", "a/1", domain.ErrParentKeyMismatch)
	started := w.startRuns(t.Context(), dispatchParts("a/1"), nil, time.Now(),
		func(context.Context, pendingPublicationTask) (productionPublicationResult, error) {
			return productionPublicationResult{blocked: 1}, taskErr
		})
	for _, done := range started {
		<-done
	}
	result, err := w.reconcile(t.Context(), false)
	if !errors.Is(err, domain.ErrParentKeyMismatch) || result.blocked != 1 {
		t.Fatalf("next pass = %+v, %v; want the task's error and count", result, err)
	}
	if _, err := w.reconcile(t.Context(), false); err != nil {
		t.Fatalf("the pass after = %v, want the error returned once", err)
	}
}

func TestStartupReviewRecoveryRunsOnceUnderThePassLock(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	calls := 0
	failure := errors.New("review source unreachable")
	w.reviewRecoveryPending = true
	w.reviewRecovery = func(context.Context) error {
		calls++
		if w.passMu.TryLock() {
			w.passMu.Unlock()
			t.Error("recovery ran without the pass lock")
		}
		if calls == 1 {
			return failure
		}
		return nil
	}
	if _, err := w.reconcile(t.Context(), true); !errors.Is(err, failure) {
		t.Fatalf("first pass = %v, want the recovery failure", err)
	}
	for pass := range 3 {
		if _, err := w.reconcile(t.Context(), true); err != nil {
			t.Fatalf("pass %d: %v", pass+2, err)
		}
	}
	if calls != 2 {
		t.Fatalf("recovery ran %d times, want 2: the failure and its retry", calls)
	}
}

func TestPacingStateIsSafeAcrossRuns(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{
		now: time.Now, holdRetryInterval: time.Millisecond,
	}
	var wg sync.WaitGroup
	for i := range 8 {
		runID := domain.RunID(fmt.Sprintf("run-%d", i))
		task := productionPublicationTask{RunID: runID, PublicationID: domain.InvocationID(fmt.Sprintf("publication-%d", i))}
		wg.Go(func() {
			for range 50 {
				w.deferHeldTask(task)
				w.heldTaskDue(task)
				w.countLaggingSuccessorObservation(task)
				w.endLaggingSuccessorObservation(task)
				w.setReviewRetryDeadline(runID, time.Now())
				w.reviewRetryDeadline(runID)
				w.clearReviewRetryDeadline(runID)
			}
		})
	}
	wg.Go(func() {
		for range 50 {
			w.pruneHeldTaskRetries(nil)
		}
	})
	wg.Wait()
}

func TestALaneSkipsARunBusyWhenThePassRead(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	var advanced []string
	started := w.startRuns(t.Context(), dispatchParts("a/1", "b/1"), map[domain.RunID]bool{"a": true}, time.Now(),
		func(_ context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			advanced = append(advanced, p.entry.IdempotencyKey)
			return productionPublicationResult{}, nil
		})
	for _, done := range started {
		<-done
	}
	if !slices.Equal(advanced, []string{"b/1"}) {
		t.Fatalf("advanced %v, want only b/1: run a was busy at the read", advanced)
	}
}

func TestLaneRunsTracksBusyRunsAndRefusesAfterWait(t *testing.T) {
	t.Parallel()
	var runs laneRuns
	release := make(chan struct{})
	done := runs.Go("a", func() { <-release })
	if done == nil || !runs.Busy()["a"] {
		t.Fatal("run a is not busy after Go started it")
	}
	if again := runs.Go("a", func() { t.Error("a second goroutine ran for a busy run") }); again != nil {
		t.Fatal("Go started a second goroutine for a busy run")
	}
	close(release)
	<-done
	if runs.Busy()["a"] {
		t.Fatal("run a is still busy after its goroutine ended")
	}
	runs.Wait()
	if late := runs.Go("b", func() { t.Error("a run started after Wait") }); late != nil {
		t.Fatal("Go started a run after Wait")
	}
}

func TestPublicationLoopStopsOnATaskErrorAfterJoiningItsRuns(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	e, err := New(w.store, signet.NewService(w.store), execfake.NewStageDriver())
	if err != nil {
		t.Fatal(err)
	}
	e.productionPublication = w
	w.outcomes.record(productionPublicationResult{}, fmt.Errorf("task %q: %w", "a/1", domain.ErrParentKeyMismatch))
	release := make(chan struct{})
	var ended atomic.Bool
	if w.runs.Go("b", func() { <-release; ended.Store(true) }) == nil {
		t.Fatal("run b did not start")
	}

	stopped := make(chan error, 1)
	go func() {
		stopped <- e.RunProductionPublications(t.Context(), LoopCadence{Busy: time.Hour, Idle: time.Hour})
	}()
	for !laneClosed(&w.runs) {
		select {
		case err := <-stopped:
			t.Fatalf("loop returned %v before joining run b", err)
		case <-t.Context().Done():
			t.Fatal("loop never began its shutdown")
		default:
			runtime.Gosched()
		}
	}
	close(release)
	if err := <-stopped; !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("loop returned %v, want the task's error", err)
	}
	if !ended.Load() {
		t.Fatal("loop returned before run b ended")
	}
}

func laneClosed(l *laneRuns) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

type productionPublicationClaimsReviewSource struct {
	exec.ReviewSource
}

func TestProductionPublicationRefusesPartialShadowReviewConfiguration(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, false, 4)
	base := func() ProductionPublicationConfig {
		return ProductionPublicationConfig{
			WorkDir: t.TempDir(), VerifyScratchDir: t.TempDir(), Transport: fakeTransport{},
			Publisher: &publish.Publisher{}, Artifacts: fakeArtifacts{}, HoldOnly: true,
			NewRoom: func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error) {
				return nil, errors.New("unused")
			},
			ReviewRecovery: func(context.Context) error { return nil },
		}
	}
	failure := func(domain.RunID, int, domain.ReviewFailureClass, error) {}
	complete := func() ProductionPublicationConfig {
		cfg := base()
		cfg.ShadowReviewSource = productionPublicationClaimsReviewSource{}
		cfg.ShadowReviewConfigurationDigest = agentTestDigest("5")
		cfg.ShadowReviewDefaultRate = 0.5
		cfg.ShadowReviewFailure = failure
		return cfg
	}
	if _, err := newProductionPublicationWorkflow(f.store, f.signet, complete()); err != nil {
		t.Fatalf("complete shadow configuration: %v", err)
	}
	for name, mutate := range map[string]func(*ProductionPublicationConfig){
		"source without a digest":       func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewConfigurationDigest = "" },
		"source with a rate above one":  func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewDefaultRate = 1.5 },
		"source without a failure sink": func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewFailure = nil },
	} {
		cfg := complete()
		mutate(&cfg)
		if _, err := newProductionPublicationWorkflow(f.store, f.signet, cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, mutate := range map[string]func(*ProductionPublicationConfig){
		"digest without a source":       func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewConfigurationDigest = agentTestDigest("5") },
		"rate without a source":         func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewDefaultRate = 0.5 },
		"failure sink without a source": func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewFailure = failure },
	} {
		cfg := base()
		mutate(&cfg)
		if _, err := newProductionPublicationWorkflow(f.store, f.signet, cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestProjectRepositoryRefusalHoldsUnderTheRetryableEnvironment(t *testing.T) {
	t.Parallel()
	base := domain.BaseRevision{Repo: "owner/repo", RepositoryID: 42, BaseRef: "main"}
	w := &productionPublicationWorkflow{projectAuthority: projectsByID(map[domain.ProjectID]ProjectAuthority{
		"same":  {ProjectID: "same", Repo: "owner/repo", RepositoryID: 42, BaseRef: "main"},
		"moved": {ProjectID: "moved", Repo: "owner/repo", RepositoryID: 42, BaseRef: "release"},
	})}
	ctx := context.Background()
	if err := w.requireProjectRepository(ctx, nil, domain.Run{ID: "run-same", ProjectID: "same"}, base); err != nil {
		t.Fatalf("own repository = %v, want accepted", err)
	}
	refused := w.requireProjectRepository(ctx, nil, domain.Run{ID: "run-refused", ProjectID: "unknown"}, base)
	if !errors.Is(refused, ErrProjectSettingsRefused) || !productionPublicationRetryableFailure(refused) {
		t.Fatalf("refused project settings = %v, want a retryable refusal", refused)
	}
	moved := w.requireProjectRepository(ctx, nil, domain.Run{ID: "run-moved", ProjectID: "moved"}, base)
	if !errors.Is(moved, domain.ErrRepositoryIdentityMismatch) || !productionPublicationRetryableFailure(moved) {
		t.Fatalf("edited project repository = %v, want a retryable identity mismatch", moved)
	}
}

func TestProductionReplayPathsRequireTheAdmissionsPolicyAndAnExplicitBoundary(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-replay-paths")
	policy := func(t *testing.T, keys ...domain.PolicyKey) domain.ResolvedPolicy {
		t.Helper()
		resolved, err := domain.NewResolvedPolicy(runID, keys)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	provenance := domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: "sha256:policy-source"}
	paths := func(value string) domain.PolicyKey {
		return domain.PolicyKey{Key: "paths", Value: value, Provenance: provenance}
	}
	bind := func(resolved domain.ResolvedPolicy) productionBinding {
		return productionBinding{
			run:            domain.Run{ID: runID},
			admission:      domain.ExecutionAdmission{PolicyDigest: resolved.Digest},
			resolvedPolicy: resolved,
		}
	}
	bounded := policy(t, paths("daemon/**, docs/plan.md"))
	got, err := productionReplayAllowedPaths(bind(bounded))
	if err != nil || !slices.Equal(got, []string{"daemon/**", "docs/plan.md"}) {
		t.Fatalf("bounded policy = %v, %v", got, err)
	}
	foreignRun := bind(bounded)
	foreignRun.run.ID = "run-other"
	if _, err := productionReplayAllowedPaths(foreignRun); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("policy of another run = %v, want a parent-key mismatch", err)
	}
	foreignDigest := bind(bounded)
	foreignDigest.admission.PolicyDigest = agentTestDigest("6")
	if _, err := productionReplayAllowedPaths(foreignDigest); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("policy the admission did not pin = %v, want a parent-key mismatch", err)
	}
	for name, resolved := range map[string]domain.ResolvedPolicy{
		"no paths key":   policy(t, domain.PolicyKey{Key: "budget", Value: "1", Provenance: provenance}),
		"wildcard first": policy(t, paths("**/x.go")),
	} {
		if _, err := productionReplayAllowedPaths(bind(resolved)); !errors.Is(err, domain.ErrPathBoundaryMismatch) {
			t.Errorf("%s = %v, want a path-boundary mismatch", name, err)
		}
	}
}

func TestAdmittedProfileUnreadableDefersOnlyAnUnreadableRow(t *testing.T) {
	t.Parallel()
	deferred, readErr := admittedProfileUnreadable(fmt.Errorf("load profile: %w", store.ErrTrustProfileUnreadable))
	if readErr != nil || !errors.Is(deferred, errAdmittedTrustProfileUnreadable) {
		t.Fatalf("unreadable row = %v, %v; want the deferred binding error", deferred, readErr)
	}
	for _, cause := range []error{store.ErrNotFound, errors.New("scan fault")} {
		deferred, readErr := admittedProfileUnreadable(cause)
		if deferred != nil || !errors.Is(readErr, cause) {
			t.Errorf("%v = %v, %v; want the read's own error", cause, deferred, readErr)
		}
	}
}

func TestRecordReviewRequestAdoptsAPreMigrationCodexRequest(t *testing.T) {
	t.Parallel()
	e, run, attempt := usageEngineFixture(t, true)
	st := e.store
	id := attempt.InvocationID
	first := time.Date(2026, 10, 20, 15, 0, 0, 0, time.UTC)
	request := exec.ReviewRequest{
		RunID: run.ID, Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), RequestedAt: first,
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	damaged := domain.InvocationID("review-damaged-journal")
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordCodexReviewRequest(t.Context(), string(id), body); err != nil {
			return err
		}
		return tx.RecordCodexReviewRequest(t.Context(), string(damaged), []byte(`{"retained":"request"}`))
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st}
	replayed := request
	replayed.RequestedAt = first.Add(time.Hour)
	if err := w.recordReviewRequest(t.Context(), id, replayed); err != nil {
		t.Fatal(err)
	}
	var recorded domain.ReviewRequestRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetReviewRequest(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !recorded.RequestedAt.Equal(first) {
		t.Fatalf("recorded request at %v, want the journal's first attempt %v", recorded.RequestedAt, first)
	}

	broken := request
	broken.Round = 2
	if err := w.recordReviewRequest(t.Context(), damaged, broken); err == nil {
		t.Fatal("a damaged provider journal row was treated as a new request")
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetReviewRequest(t.Context(), damaged)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("damaged journal recorded a request: %v", err)
	}
}

func TestEnsureReviewAdmissionRefusesAResolverAnswerForAnotherInvocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	runID := domain.RunID("run-review-resolver")
	run := domain.Run{ID: runID, ProjectID: "project-shadow", SpecDigest: shadowTestDigest("3"), PolicyDigest: shadowTestDigest("2")}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	recordFakeReviewIdentities(t, st)
	asked := ProductionReviewInvocationID(runID, 1)
	other := ProductionReviewInvocationID(runID, 2)
	w := &productionPublicationWorkflow{
		store:         st,
		simulatesWard: true, reviewAdmitter: func(
			ctx context.Context, role domain.RoleName, runID domain.RunID, _ domain.InvocationID,
			class domain.RunnerBackendClass, at time.Time,
		) (domain.ReviewAdmission, error) {
			return execfake.AdmitReview(ctx, role, runID, other, class, at)
		},
		now: func() time.Time { return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC) },
	}
	if _, err := w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, asked); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("admission resolved for another invocation = %v, want a refused mismatch", err)
	}
	for _, id := range []domain.InvocationID{asked, other} {
		if _, found, err := w.storedReviewAdmission(ctx, domain.RoleReviewer, runID, id); err != nil || found {
			t.Fatalf("stored admission for %s = %t, %v; want none", id, found, err)
		}
	}
}

func TestReviewAdmissionWithNoBudgetRetiresAnEarlierStartsMemoryNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	recordFakeReviewIdentities(t, f.store)
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, simulatesWard: true, reviewAdmitter: execfake.AdmitReview,
		now:              func() time.Time { return *f.now },
		reviewRetryAfter: make(map[domain.RunID]time.Time),
		launchBound:      runnerio.LaunchBound{RuntimeVersion: runnerio.RuntimeNone},
	}
	id := ProductionReviewInvocationID(runID, 1)
	size := runnerio.DefaultLaunchSize(runnerio.LaunchReview).MemoryMiB
	w.launchBound.BudgetMiB = size - 1
	_, err = w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
	if !launchMemoryRefusal(err) {
		t.Fatalf("admission under a budget below the review = %v, want a refusal for good", err)
	}
	if err := noticeLaunchMemoryRefusal(ctx, f.store, f.signet, &w.holdPace, runID, id, run.ProjectID, err); err != nil {
		t.Fatal(err)
	}
	if item, found := memoryNotice(t, f.store, runID); !found || item.Status != domain.StatusOpen {
		t.Fatalf("notice = %#v, %v; want it open", item, found)
	}
	w.launchBound.BudgetMiB = 0
	_, _, _, _ = w.requestReviewRound(ctx,
		productionPublicationTask{RunID: runID, ProjectID: run.ProjectID, HeadSHA: strings.Repeat("b", 40)},
		productionBinding{}, productionVerificationCheckpoint{}, exec.ReviewInstructionBinding{}, 1)
	if item, _ := memoryNotice(t, f.store, runID); item.Status == domain.StatusOpen {
		t.Fatal("an unbudgeted start left an earlier start's memory notice open")
	}
}

func TestUnpinnedAdmissionConfigurationFailureEscalatesInsteadOfParking(t *testing.T) {
	t.Parallel()
	f := newFindingAdjudicationFixture(t, domain.FindingSeverityP1, nil, "low", "high")
	ctx, st, w, task, record := f.ctx, f.store, f.workflow, f.task, f.record
	failure := domain.ReviewFailure{
		InvocationID: "review-configuration-failure", RunID: record.RunID, Round: record.Round + 1,
		BaseSHA: record.BaseSHA, HeadSHA: record.HeadSHA, Class: domain.ReviewFailureConfiguration,
		Reason: "configuration no longer approved", ObservedAt: time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC),
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutReviewFailure(ctx, failure) }); err != nil {
		t.Fatal(err)
	}
	state, err := w.parkReviewConfiguration(ctx, task, productionBinding{}, failure)
	if err != nil || state != productionReviewEscalated {
		t.Fatalf("unpinned configuration failure = %v, %v; want escalated", state, err)
	}
	var item domain.AttentionItem
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(ctx, productionReviewItemID(task.RunID, failure.Round))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if item.Type != domain.AttentionReviewDispute || item.ReviewConfigurationRecovery != nil {
		t.Fatalf("unpinned configuration failure item = %#v, want the terminalizing dispute with no recovery binding", item)
	}
}

func TestBlockedMilestoneInvocationIDGivesEachReevaluationItsOwnMilestone(t *testing.T) {
	t.Parallel()
	task := productionPublicationTask{RunID: "run-1", PublicationID: "publish-1"}
	first, second := task, task
	first.reevaluation = &productionReevaluation{CommandID: "command-1"}
	second.reevaluation = &productionReevaluation{CommandID: "command-2"}
	ids := map[domain.InvocationID]bool{
		task.blockedMilestoneInvocationID():   true,
		first.blockedMilestoneInvocationID():  true,
		second.blockedMilestoneInvocationID(): true,
	}
	if len(ids) != 3 {
		t.Fatalf("blocked milestone invocations = %v, want one per reevaluation and the publication's own", ids)
	}
}

func TestALaneStopsBetweenStepsOnDrainInterruptWithoutCancelingInFlightCall(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	inStep := make(chan struct{})
	releaseStep := make(chan struct{})
	var (
		mu       sync.Mutex
		advanced []string
		stepErr  error
	)
	started := w.startRuns(t.Context(), dispatchParts("a/1", "a/2"), nil, time.Now(),
		func(ctx context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			mu.Lock()
			advanced = append(advanced, p.entry.IdempotencyKey)
			mu.Unlock()
			if p.entry.IdempotencyKey == "a/1" {
				close(inStep)
				<-releaseStep
				stepErr = ctx.Err()
			}
			return productionPublicationResult{}, nil
		})
	if len(started) != 1 {
		t.Fatalf("started %d goroutines, want 1", len(started))
	}
	<-inStep
	w.running.Interrupt()
	if got := publicationCount(w); got != 1 {
		t.Fatalf("publication count while in-flight step finishes = %d, want 1", got)
	}
	close(releaseStep)
	<-started[0]

	if stepErr != nil {
		t.Fatalf("in-flight step context error = %v, want nil (never cancel in-flight GitHub call)", stepErr)
	}
	if !slices.Equal(advanced, []string{"a/1"}) {
		t.Fatalf("advanced %v after drain interrupt, want only a/1 before stopping", advanced)
	}
	if got := publicationCount(w); got != 0 {
		t.Fatalf("publication count after stopping between steps = %d, want 0", got)
	}

	w.running.ClearInterrupt()
	resumed := w.startRuns(t.Context(), dispatchParts("a/2"), nil, time.Now(),
		func(_ context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			mu.Lock()
			advanced = append(advanced, p.entry.IdempotencyKey)
			mu.Unlock()
			return productionPublicationResult{completed: 1}, nil
		})
	for _, done := range resumed {
		<-done
	}
	if !slices.Equal(advanced, []string{"a/1", "a/2"}) {
		t.Fatalf("advanced after resume = %v, want [a/1 a/2] with each step executed once", advanced)
	}
}

func TestPassSkipsStartingRunsWhenInterruptArrivesAfterCapturedEpoch(t *testing.T) {
	t.Parallel()
	w := newDispatchLane(t)
	startEpoch := w.running.InterruptEpoch()
	w.running.Interrupt()
	var advanced []string
	started := w.startRunsAtEpoch(t.Context(), dispatchParts("a/1"), nil, time.Now(), startEpoch,
		func(_ context.Context, p pendingPublicationTask) (productionPublicationResult, error) {
			advanced = append(advanced, p.entry.IdempotencyKey)
			return productionPublicationResult{}, nil
		})
	for _, done := range started {
		<-done
	}
	if len(advanced) != 0 {
		t.Fatalf("advanced %v after interrupt bumped epoch, want none", advanced)
	}
}
