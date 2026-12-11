package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func setupApprovedSpecificationFixture(
	t *testing.T,
	implementationScript *execfake.StageScript,
) (specificationFixture, *Engine) {
	t.Helper()
	f := newSpecificationFixture(t, true, 2)
	driver := f.newDriver(t)
	if err := specifyfake.Script(driver, specificationInvocationID("specification-run", 1), 0, 0, specify.Output{
		Specification: &specify.Specification{
			Summary:    "The implementation contract is ready.",
			Body:       "# Approved Specification\n\nImplement the steady-state workflow.",
			Addressals: []specify.Addressal{},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if implementationScript != nil {
		driver.Script(productionInvocationID("implementation-run"), *implementationScript)
	}
	f.submit(t)

	e := f.newEngine(t, driver)
	var approvalFound bool
	for pass := 1; pass <= 4; pass++ {
		if _, err := e.Reconcile(t.Context()); err != nil {
			t.Fatalf("prepare approval pass %d: %v", pass, err)
		}
		if _, err := f.signet.GetAttentionItem(t.Context(), "spec-approval-implementation-run-1"); err == nil {
			approvalFound = true
			break
		}
	}
	if !approvalFound {
		t.Fatal("specification approval item was not created")
	}

	item, snapshot := f.item(t, "spec-approval-implementation-run-1")
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID:             "approve-steady-state",
		DeviceID:              "device-1",
		ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID:          item.ID,
			Action:          domain.ActionApprove,
			ItemVersion:     item.ItemVersion,
			ArtifactDigests: item.ArtifactDigests,
		},
	}); err != nil {
		t.Fatal(err)
	}

	var runFound bool
	for pass := 1; pass <= 4; pass++ {
		if _, err := e.Reconcile(t.Context()); err != nil {
			t.Fatalf("start implementation pass %d: %v", pass, err)
		}
		if _, err := f.run("implementation-run"); err == nil {
			runFound = true
			break
		}
	}
	if !runFound {
		t.Fatal("implementation run was not created after approval")
	}
	return f, e
}

func TestSteadyStateApprovedSpecificationDoesNotBumpRevision(t *testing.T) {
	t.Parallel()
	f, e := setupApprovedSpecificationFixture(t, nil)

	before := f.revision(t)
	started, err := e.reconcileSpecificationGates(t.Context())
	if err != nil {
		t.Fatalf("reconcileSpecificationGates: %v", err)
	}
	if started != 0 {
		t.Fatalf("reconcileSpecificationGates started = %d, want 0", started)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("reconcileSpecificationGates bumped store revision from %d to %d", before, after)
	}
}

func TestSteadyStateSettledFailureRetryDoesNotBumpRevision(t *testing.T) {
	t.Parallel()
	f := newProductionAttemptLegacyFixture(t)
	card, snapshot := f.item(t, f.failureItemID())
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID:             "retry-implementation",
		DeviceID:              "device-1",
		ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID:      card.ID,
			Action:      domain.ActionRetry,
			ItemVersion: card.ItemVersion,
		},
	}); err != nil {
		t.Fatal(err)
	}
	made, err := f.engine.reconcileFailureRetries(t.Context())
	if err != nil || made != 1 {
		t.Fatalf("first reconcileFailureRetries = %d, %v; want 1, nil", made, err)
	}

	before := f.revision(t)
	made, err = f.engine.reconcileFailureRetries(t.Context())
	if err != nil || made != 0 {
		t.Fatalf("second reconcileFailureRetries = %d, %v; want 0, nil", made, err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("settled reconcileFailureRetries bumped store revision from %d to %d", before, after)
	}
}

func TestSteadyStateWholeReconcilePassDoesNotWakeRevisionChanged(t *testing.T) {
	t.Parallel()
	f, e := setupApprovedSpecificationFixture(t, &stillRunning)

	stablePasses := 0
	for pass := 1; pass <= 10; pass++ {
		before := f.revision(t)
		if _, err := e.Reconcile(t.Context()); err != nil {
			t.Fatalf("settle pass %d: %v", pass, err)
		}
		if f.revision(t) == before {
			stablePasses++
			if stablePasses >= 2 {
				break
			}
		} else {
			stablePasses = 0
		}
	}
	if stablePasses < 2 {
		t.Fatalf("reconcile never settled within 10 passes (revision = %d)", f.revision(t))
	}

	before := f.revision(t)
	ch := f.store.RevisionChanged()
	if _, err := e.Reconcile(t.Context()); err != nil {
		t.Fatalf("steady-state Reconcile: %v", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("steady-state Reconcile bumped store revision from %d to %d", before, after)
	}
	select {
	case <-ch:
		t.Fatal("steady-state Reconcile closed Store.RevisionChanged()")
	default:
	}
}

func TestSteadyStateWritingReplayCommitsAndBumpsRevision(t *testing.T) {
	t.Parallel()
	f := newProductionAttemptLegacyFixture(t)
	card, snapshot := f.item(t, f.failureItemID())
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID:             "retry-implementation",
		DeviceID:              "device-1",
		ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID:      card.ID,
			Action:      domain.ActionRetry,
			ItemVersion: card.ItemVersion,
		},
	}); err != nil {
		t.Fatal(err)
	}
	retry := ProductionReattemptSpec{
		ParentRunID:         f.run.ID,
		Reason:              "operator retry retry-implementation",
		OperatorCommandID:   "retry-implementation",
		RetryOfInvocationID: f.attempt.InvocationID,
	}
	first, err := ReattemptProductionRun(t.Context(), f.store, retry)
	if err != nil || !first.Created {
		t.Fatalf("first ReattemptProductionRun = created %t, %v; want true, nil", first.Created, err)
	}

	lateCardID := domain.ExecutionFailureItemID(domain.InvocationID("late-" + string(f.attempt.InvocationID)))
	runID := f.run.ID
	lateCard, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        lateCardID,
		ProjectID: f.run.ProjectID,
		Subject:   domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:      domain.AttentionExecutionFailure,
		Priority:  domain.PriorityHigh,
		Reason:    "late earlier-attempt execution failure",
		RequestedDecision: []domain.Action{
			domain.ActionRetry,
			domain.ActionDiscuss,
			domain.ActionStop,
		},
		ExecutionFailure:  card.ExecutionFailure,
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Status:            domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(t.Context(), lateCard)
	}); err != nil {
		t.Fatal(err)
	}

	before := f.revision(t)
	ch := f.store.RevisionChanged()
	replayed, err := ReattemptProductionRun(t.Context(), f.store, retry)
	if err != nil {
		t.Fatalf("writing replay ReattemptProductionRun: %v", err)
	}
	if replayed.Created {
		t.Fatal("writing replay reported Created = true, want false")
	}
	if after := f.revision(t); after != before+1 {
		t.Fatalf("writing replay revision = %d, want %d", after, before+1)
	}
	select {
	case <-ch:
	default:
		t.Fatal("writing replay did not close Store.RevisionChanged()")
	}

	got, _ := f.item(t, lateCardID)
	if got.Status != domain.StatusSuperseded || got.Conclusion == nil ||
		got.Conclusion.Cause != domain.ConcludedBySupersession {
		t.Fatalf("earlier-attempt failure card = status %s conclusion %+v, want superseded by supersession",
			got.Status, got.Conclusion)
	}

	steadyBefore := f.revision(t)
	steadyCh := f.store.RevisionChanged()
	if _, err := ReattemptProductionRun(t.Context(), f.store, retry); err != nil {
		t.Fatalf("subsequent no-op replay: %v", err)
	}
	if after := f.revision(t); after != steadyBefore {
		t.Fatalf("subsequent no-op replay bumped revision from %d to %d", steadyBefore, after)
	}
	select {
	case <-steadyCh:
		t.Fatal("subsequent no-op replay closed Store.RevisionChanged()")
	default:
	}
}
