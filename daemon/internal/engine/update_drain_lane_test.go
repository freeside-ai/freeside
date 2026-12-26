package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestPublicationPassRunsUnderADrainOnlyForAHeldReview(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	running := NewRunningWork()
	engine, err := New(st, signet.NewService(st), execfake.NewStageDriver(), WithRunningWork(running))
	if err != nil {
		t.Fatal(err)
	}
	begin := func(label string, wantRun bool) {
		t.Helper()
		end, run, err := engine.beginPublicationPass(t.Context())
		if err != nil || run != wantRun {
			t.Fatalf("%s: pass may run = %t, %v; want %t", label, run, err, wantRun)
		}
		if !run {
			if got := running.Counts(); len(got) != 0 {
				t.Fatalf("%s: a skipped pass left counts %v", label, got)
			}
			return
		}
		if got := running.Counts(); got[domain.RestartBlockerPublication] != 1 {
			t.Fatalf("%s: counts = %v, want one publication", label, got)
		}
		end()
		if got := running.Counts(); len(got) != 0 {
			t.Fatalf("%s: counts after the pass = %v, want none", label, got)
		}
	}

	begin("no drain", true)
	now := drainEpoch
	if _, err := newDrain(st, drainOldBuild, &now).Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	begin("drained, no review held", false)
	seedHeldReviewSlot(t, st)
	begin("drained, an uncordoned review held", true)

	seedLaunchedCordonedReview := func(id domain.InvocationID) {
		t.Helper()
		digest := func(fill string) domain.Digest { return domain.Digest("sha256:" + strings.Repeat(fill, 64)) }
		admission, err := domain.NewReviewAdmission(domain.ReviewAdmission{
			InvocationID: id, RunID: "run-review", Role: domain.RoleReviewer,
			AuthIdentityID: "auth-1", LineageGroup: "openai",
			RunnerClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID,
			AgentBinding: domain.AdmissionAgentBinding{
				AgentDigest: digest("a"), LaunchDigest: digest("b"), TreatmentDigest: digest("d"),
				PricingRevision: "pricing-2026-01", LineupRevision: digest("c"),
				EnrollmentID: "enroll-1", EnrollmentGeneration: 1, StoreManifestDigest: new(digest("9")),
				EffectiveEgress: []string{"chatgpt.com:443"},
				RouteModelID:    "gpt-5.2-codex", RequestedEffort: domain.EffortHigh, NativeEffort: "high",
				SelectionSource: domain.AgentSelectionSourceLineup,
			},
			AdmittedAt: drainEpoch,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.PutReviewAdmission(t.Context(), admission)
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RecordCodexReviewRequest(t.Context(), string(id), []byte(`{"invocation_id":"`+string(id)+`"}`))
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.ReleaseReviewSlot(t.Context(), "review-1", drainEpoch)
	}); err != nil {
		t.Fatal(err)
	}
	seedLaunchedCordonedReview("review-cordoned")
	begin("drained, cordoned review held without v3 keep-reviews", true)
	running.SetKeepReviews(true)
	begin("drained, kept cordoned review skips publication pass", false)
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewOutcome(t.Context(), "review-cordoned", []byte(`{"invocation_id":"review-cordoned"}`))
	}); err != nil {
		t.Fatal(err)
	}
	begin("drained, kept cordoned review completed with unready outcome still skips pass", false)
	running.SetKeepReviews(false)
	begin("drained, v3 target stops keeping reviews resumes publication pass", true)
	running.SetKeepReviews(true)
	running.Interrupt()
	if running.KeepReviews() {
		t.Fatal("Interrupt left KeepReviews true")
	}
	begin("drained, Interrupt clears KeepReviews", true)
}

func TestRunningWorkInterruptCancelsAndDropsInterruptibleEntriesOnly(t *testing.T) {
	t.Parallel()
	running := NewRunningWork()
	sig := running.InterruptSignal()
	workCtx, endCheck := running.BeginInterruptible(t.Context(), domain.RestartBlockerVerificationJob, OperationWork("check"))
	defer endCheck()
	endPub := running.Begin(domain.RestartBlockerPublication, OperationWork("pub"))
	defer endPub()
	running.SetKeepReviews(true)

	if got := running.Counts(); got[domain.RestartBlockerVerificationJob] != 1 || got[domain.RestartBlockerPublication] != 1 {
		t.Fatalf("counts before Interrupt = %v", got)
	}

	running.Interrupt()
	select {
	case <-workCtx.Done():
	default:
		t.Fatal("interruptible context was not canceled by Interrupt")
	}
	if !errors.Is(context.Cause(workCtx), ErrWorkInterrupted) {
		t.Fatalf("context cause = %v, want ErrWorkInterrupted", context.Cause(workCtx))
	}
	select {
	case <-sig:
	default:
		t.Fatal("InterruptSignal did not close on Interrupt")
	}
	if !running.Interrupted() || running.KeepReviews() {
		t.Fatalf("after Interrupt: interrupted=%t keepReviews=%t, want true/false", running.Interrupted(), running.KeepReviews())
	}
	if got := running.Counts(); got[domain.RestartBlockerVerificationJob] != 0 || got[domain.RestartBlockerPublication] != 1 {
		t.Fatalf("counts after Interrupt = %v, want verification dropped and publication kept", got)
	}

	running.ClearInterrupt()
	if running.Interrupted() {
		t.Fatal("ClearInterrupt left Interrupted true")
	}
	select {
	case <-running.InterruptSignal():
		t.Fatal("fresh InterruptSignal after ClearInterrupt is already closed")
	default:
	}
}

func seedHeldReviewSlot(t *testing.T, st *store.Store) {
	t.Helper()
	digest := func(fill string) domain.Digest { return domain.Digest("sha256:" + strings.Repeat(fill, 64)) }
	admission, err := domain.NewReviewAdmission(domain.ReviewAdmission{
		InvocationID: "review-1", RunID: "run-review", Role: domain.RoleReviewer,
		AuthIdentityID: "auth-1", LineageGroup: "openai",
		AgentBinding: domain.AdmissionAgentBinding{
			AgentDigest: digest("a"), LaunchDigest: digest("b"), TreatmentDigest: digest("d"),
			PricingRevision: "pricing-2026-01", LineupRevision: digest("c"),
			EnrollmentID: "enroll-1", EnrollmentGeneration: 1, StoreManifestDigest: new(digest("9")),
			EffectiveEgress: []string{"chatgpt.com:443"},
			RouteModelID:    "gpt-5.2-codex", RequestedEffort: domain.EffortHigh, NativeEffort: "high",
			SelectionSource: domain.AgentSelectionSourceLineup,
		},
		AdmittedAt: drainEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), domain.Run{
			ID: "run-review", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(t.Context(), domain.AuthIdentity{
			ID: "auth-1", Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "volume-auth-1", RefreshStrategy: domain.RefreshOnDemand},
		}, drainEpoch); err != nil {
			return err
		}
		return tx.PutReviewAdmission(t.Context(), admission)
	}); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		held, err = tx.ReviewLaunchesHeld(t.Context())
		return err
	}); err != nil || held != 1 {
		t.Fatalf("review launches held = %d, %v; want 1", held, err)
	}
}

func TestUpdateDrainHoldsAVerificationJob(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	running := NewRunningWork()
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, now: func() time.Time { return *f.now }, running: running,
	}
	task := productionPublicationTask{RunID: runID, ProjectID: run.ProjectID, VerificationID: "inv-verification"}
	drain := UpdateDrain{Store: f.store, Build: drainOldBuild, Now: func() time.Time { return *f.now }}
	if _, err := drain.Request(ctx); err != nil {
		t.Fatal(err)
	}

	_, _, err = w.reserveVerification(ctx, task, productionBinding{})
	if !errors.Is(err, store.ErrUpdateDrainInForce) || !productionPublicationRetryableFailure(err) {
		t.Fatalf("reserve while draining = %v, want a retryable update drain refusal", err)
	}
	if got := running.Counts(); len(got) != 0 {
		t.Fatalf("counts after the refusal = %v, want none", got)
	}
	if err := w.recordRetryableHold(ctx, task, err); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil || hold.Reason != domain.HoldUpdateDrain {
		t.Fatalf("hold = %+v, want update_drain", hold)
	}

	if _, err := drain.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("hold after the lift = %+v, want none", hold)
	}
	_, end, err := w.reserveVerification(ctx, task, productionBinding{})
	if err != nil {
		t.Fatal(err)
	}
	if got := running.Counts(); got[domain.RestartBlockerVerificationJob] != 1 {
		t.Fatalf("counts = %v, want one verification job", got)
	}
	end()
	if got := running.Counts(); len(got) != 0 {
		t.Fatalf("counts after the job = %v, want none", got)
	}
}

func TestUpdateDrainHoldsAReviewAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	runID := domain.RunID("run-review-drain")
	run := domain.Run{ID: runID, ProjectID: "project-shadow", SpecDigest: shadowTestDigest("3"), PolicyDigest: shadowTestDigest("2")}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	recordFakeReviewIdentities(t, st)
	now := drainEpoch
	w := &productionPublicationWorkflow{store: st, simulatesWard: true, reviewAdmitter: execfake.AdmitReview, now: func() time.Time { return now }}
	drain := newDrain(st, drainOldBuild, &now)
	if _, err := drain.Request(ctx); err != nil {
		t.Fatal(err)
	}
	requireDrainHold := func(label string) {
		t.Helper()
		if hold := storedRunHold(t, st, runID); hold == nil || hold.Reason != domain.HoldUpdateDrain {
			t.Fatalf("%s: hold = %+v, want update_drain", label, hold)
		}
	}

	id := ProductionReviewInvocationID(runID, 1)
	_, err := w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
	if !errors.Is(err, store.ErrUpdateDrainInForce) || !reviewCapacityRefusal(err) {
		t.Fatalf("admission while draining = %v, want an update drain wait", err)
	}
	var held int
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		held, err = tx.ReviewLaunchesHeld(ctx)
		return err
	}); err != nil || held != 0 {
		t.Fatalf("review slots held = %d, %v; want none", held, err)
	}
	if err := w.holdReviewForCapacity(ctx, runID, id, err); err != nil {
		t.Fatal(err)
	}
	requireDrainHold("routed")

	shadowID := ProductionReviewInvocationID(runID, 2)
	shadowTask := productionPublicationTask{RunID: runID, ProjectID: run.ProjectID}
	routed := domain.ReviewRecord{Round: 1, CompletedAt: now}
	drained := fmt.Errorf("admit: %w", store.ErrUpdateDrainInForce)
	abandoned, err := w.refuseShadowReviewAdmission(ctx, shadowTask, routed, shadowID, drained)
	if err != nil || abandoned {
		t.Fatalf("shadow refusal = abandoned %t, %v; want a wait", abandoned, err)
	}
	requireDrainHold("shadow")

	if _, err := drain.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, st, runID); hold != nil {
		t.Fatalf("hold after the lift = %+v, want none", hold)
	}
	if _, err := w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id); err != nil {
		t.Fatalf("admission after the lift: %v", err)
	}
}
