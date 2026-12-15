package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func requireUsagePoolHold(t *testing.T, hold *domain.RunHoldObservation, pool domain.UsagePoolID) {
	t.Helper()
	if hold == nil || hold.Reason != domain.HoldUsagePoolExhausted ||
		hold.UsagePool == nil || *hold.UsagePool != pool {
		t.Fatalf("hold = %#v, want usage_pool_exhausted naming %s", hold, pool)
	}
}

func TestUsagePoolParallelismEnforcesLimitsAndCompletionRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	identity := testIdentity
	f := openUnattendedFixtureWithPoolLimit(t, identity, 1)

	submit := func(runID string) engine.ProductionRun {
		spec, policy, resolved := registerSubmissionArtifacts(t, f.store, runID)
		submitted, err := engine.SubmitProductionRun(ctx, f.store, engine.ProductionRunSpec{
			RunID: domain.RunID(runID), ProjectID: "proj-parallelism",
			SpecArtifactID: spec.ID, PolicyArtifactID: policy.ID,
			ResolvedPolicy: resolved, Publication: productionPublicationMetadata(),
		})
		if err != nil {
			t.Fatalf("submit %s: %v", runID, err)
		}
		f.driver.Script(submitted.InvocationID, fake.StageScript{
			Outcome: fake.OutcomeComplete, RunningInspects: 20,
			Result: exec.StageResult{Summary: "parallelism fixture"},
		})
		return submitted
	}
	first := submit("run-parallel-1-0")
	held := submit("run-parallel-1-1")

	result, err := f.engine.Reconcile(ctx)
	if err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("initial reconcile = %+v, %v; want 1 start", result, err)
	}
	requireUsagePoolHold(t, observeProductionRun(t, f.store, held.Run.ID).Hold, identity.EffectiveUsagePool())

	setLimit := func(limit int, at time.Time) {
		t.Helper()
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			_, err := tx.SetUsagePoolLimits(ctx, identity.EffectiveUsagePool(), &limit, nil, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setLimit(domain.UnlimitedLaunches, admittedAt.Add(time.Second))
	if result, err := f.engine.Reconcile(ctx); err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("after clearing cap: %+v, %v", result, err)
	}
	review := fake.ReviewAdmission(domain.RoleReviewer, first.Run.ID, "parallel-review")
	review.AuthIdentityID = identity.ID
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RequireReviewUsagePoolCapacity(ctx, review); err != nil {
			return err
		}
		return tx.PutReviewAdmission(ctx, review)
	}); err != nil {
		t.Fatal(err)
	}
	setLimit(1, admittedAt.Add(2*time.Second))
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		active, err := tx.ActiveUsagePoolSlotCount(ctx, identity.EffectiveUsagePool())
		if err == nil && active != 3 {
			t.Fatalf("active launches = %d, want two executions and a review", active)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	third := submit("run-parallel-1-2")
	if result, err := f.engine.Reconcile(ctx); err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("after lowering cap: %+v, %v", result, err)
	}
	requireUsagePoolHold(t, observeProductionRun(t, f.store, third.Run.ID).Hold, identity.EffectiveUsagePool())
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseReviewSlot(ctx, review.InvocationID, review.AdmittedAt.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	setLimit(2, admittedAt.Add(3*time.Second))
	if result, err := f.engine.Reconcile(ctx); err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("both slots should still be held: %+v, %v", result, err)
	}
	var admission domain.ExecutionAdmission
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, first.InvocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	executionExport, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafe1234",
		ManifestDigest: submissionDigest(string(admission.RunID), "parallelism-manifest"),
		RecordedAt:     admittedAt.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionExportRecord(ctx, executionExport)
	}); err != nil {
		t.Fatal(err)
	}
	resumed, err := f.engine.Reconcile(ctx)
	if err != nil || resumed.InvocationsStarted != 1 {
		t.Fatalf("resume reconcile = %+v, %v; want 1 start", resumed, err)
	}
}
