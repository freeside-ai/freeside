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
