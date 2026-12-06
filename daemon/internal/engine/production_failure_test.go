package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type failedImplementationFixture struct {
	specificationFixture
	engine  *Engine
	driver  *execfake.StageDriver
	run     domain.Run
	attempt domain.Attempt
}

func newFailedImplementationFixture(t *testing.T, outcome execfake.Outcome, summary string) failedImplementationFixture {
	t.Helper()
	return newFailedImplementationFixtureScript(t, execfake.StageScript{
		Outcome: outcome,
		Result:  exec.StageResult{Summary: summary},
	})
}

func newFailedImplementationFixtureScript(t *testing.T, script execfake.StageScript) failedImplementationFixture {
	t.Helper()
	return newFailedImplementationFixtureCore(t, script, false, failedImplementationSpecification)
}

func newUntitledFailedImplementationFixture(t *testing.T, outcome execfake.Outcome, summary string) failedImplementationFixture {
	t.Helper()
	return newFailedImplementationFixtureCore(t, execfake.StageScript{
		Outcome: outcome,
		Result:  exec.StageResult{Summary: summary},
	}, false, "Implement the bounded workflow.")
}

func newFailedImplementationCampaignFixtureScript(t *testing.T, script execfake.StageScript) failedImplementationFixture {
	t.Helper()
	return newFailedImplementationFixtureCore(t, script, true, failedImplementationSpecification)
}

const failedImplementationSpecification = "# Specification\n\nImplement the bounded workflow."

func newFailedImplementationFixtureCore(
	t *testing.T, script execfake.StageScript, campaign bool, specification string,
	beforeAdmission ...func(specificationFixture, *Engine),
) failedImplementationFixture {
	t.Helper()
	f := newSpecificationFixture(t, false, 4)
	driver := f.newDriver(t)
	specRunID := domain.RunID("specification-run")
	if campaign {
		var err error
		if specRunID, err = SpecificationRunIDForImplementation("implementation-run"); err != nil {
			t.Fatal(err)
		}
	}
	if err := specifyfake.Script(driver, specificationInvocationID(specRunID, 1), 0, 0,
		specify.Output{Specification: &specify.Specification{
			Summary: "The implementation plan is ready.", Body: specification,
			Addressals: []specify.Addressal{},
		}}); err != nil {
		t.Fatal(err)
	}
	implementationID := productionInvocationID("implementation-run")
	driver.Script(implementationID, script)
	if campaign {
		submitBlockedCampaign(t, f, specRunID)
	} else {
		f.submit(t)
	}
	engine := f.newEngine(t, driver)
	if result, err := engine.Reconcile(t.Context()); err != nil || result.ResultsAccepted != 1 {
		t.Fatalf("specification reconcile = %+v, %v", result, err)
	}
	for _, prepare := range beforeAdmission {
		prepare(f, engine)
	}
	var entry store.QueueEntry
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(t.Context(), string(implementationID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	request, err := decodeProductionRequest(entry)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := engine.loadProductionBinding(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok := findProductionStage(binding.run)
	if !ok {
		t.Fatal("approved implementation has no production stage")
	}
	admission, base, admitted, err := engine.admitAttempt(t.Context(), binding, stage, implementationID)
	if err != nil || !admitted {
		t.Fatalf("admit implementation = admitted %t, %v", admitted, err)
	}
	_, effective, bound, err := engine.recordAttempt(
		t.Context(), binding.run.ID, stage.ID, implementationID, binding.purpose, entry.Status, new(store.OfferAdmission(admission)), base,
	)
	if err != nil || !bound {
		t.Fatalf("record implementation attempt = bound %t, %v", bound, err)
	}
	if err := driver.Start(t.Context(), implementationID, exec.StartSpecFromAdmission(effective)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.MarkOutboxDispatched(t.Context(), string(implementationID)); err != nil {
			return err
		}
		invocation := implementationID
		return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
			RunID: binding.run.ID, Kind: domain.MilestoneInvocationStarted,
			InvocationID: &invocation, RecordedAt: f.now.UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	run, err := f.run("implementation-run")
	if err != nil {
		t.Fatal(err)
	}
	stage, ok = findProductionStage(run)
	if !ok {
		t.Fatal("started implementation has no production stage")
	}
	if len(stage.Attempts) != 1 {
		t.Fatalf("implementation run stages = %+v", run.Stages)
	}
	return failedImplementationFixture{
		specificationFixture: f, engine: engine, driver: driver,
		run: run, attempt: stage.Attempts[0],
	}
}

func (f failedImplementationFixture) failureItemID() domain.ItemID {
	return domain.ItemID("execution-failure-" + string(f.attempt.InvocationID))
}

func (f failedImplementationFixture) preRecordOutcome(
	t *testing.T, status domain.ExecutionOutcomeStatus, summary string,
) domain.ExecutionOutcome {
	t.Helper()
	var outcome domain.ExecutionOutcome
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(t.Context(), f.attempt.InvocationID)
		if err != nil {
			return err
		}
		outcome = domain.ExecutionOutcome{
			InvocationID: f.attempt.InvocationID, AdmissionID: admission.ID,
			Status: status, Summary: summary, Cause: domain.CanonicalFailureCause(status, ""),
			RecordedAt: f.now.Add(time.Minute).UTC(),
		}
		return tx.RecordExecutionOutcome(t.Context(), outcome)
	}); err != nil {
		t.Fatal(err)
	}
	return outcome
}

func (f failedImplementationFixture) assertFailure(
	t *testing.T, wantTerminal exec.Status, wantOutcome domain.ExecutionOutcomeStatus, pre domain.ExecutionOutcome,
) {
	t.Helper()
	ctx := t.Context()
	item, _ := f.item(t, f.failureItemID())
	facts := item.ExecutionFailure
	if item.Type != domain.AttentionExecutionFailure || item.Subject.RunID == nil || *item.Subject.RunID != f.run.ID ||
		item.Priority != domain.PriorityHigh || item.Status != domain.StatusOpen ||
		facts == nil || facts.Outcome != wantOutcome || facts.Cause != pre.Cause ||
		facts.Stage != domain.StageNameImplementation || facts.InvocationID != f.attempt.InvocationID {
		t.Fatalf("execution_failure item = %#v", item)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, string(f.attempt.InvocationID))
		if err != nil {
			return err
		}
		var terminal productionTerminalRecord
		if err := json.Unmarshal(entry.Payload, &terminal); err != nil {
			return err
		}
		if terminal.Status != wantTerminal {
			return fmt.Errorf("terminal status = %q, want %q", terminal.Status, wantTerminal)
		}
		outcome, err := tx.GetExecutionOutcomeRecord(ctx, f.attempt.InvocationID)
		if err != nil {
			return err
		}
		if outcome.Status != pre.Status || outcome.Summary != pre.Summary ||
			outcome.AdmissionID != pre.AdmissionID || !outcome.RecordedAt.Equal(pre.RecordedAt) {
			return fmt.Errorf("outcome record = %#v, want unchanged status/summary/admission/recorded-at %#v", outcome, pre)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProductionFailedOutcomeConverges(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "the implementation could not be produced")
	pre := f.preRecordOutcome(t, domain.ExecutionOutcomeFailed, "driver-recorded failure")
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertFailure(t, exec.StatusFailed, domain.ExecutionOutcomeFailed, pre)

	_, before := f.item(t, f.failureItemID())
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("replayed reconcile: %v", err)
	}
	reopened := f.reopen(t)
	if _, err := reopened.newEngine(t, reopened.newDriver(t)).Reconcile(t.Context()); err != nil {
		t.Fatalf("restarted reconcile: %v", err)
	}
	f.specificationFixture = reopened
	if _, after := f.item(t, f.failureItemID()); after.EntityVersion != before.EntityVersion {
		t.Fatalf("replay advanced the item to version %d (was %d)", after.EntityVersion, before.EntityVersion)
	}
}

func TestProductionFailedItemCarriesDriverCause(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixtureScript(t, execfake.StageScript{
		Outcome: execfake.OutcomeFail,
		Result:  exec.StageResult{Summary: "quota exhausted", Cause: domain.FailureCauseQuota},
	})
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	item, before := f.item(t, f.failureItemID())
	if item.ExecutionFailure == nil || item.ExecutionFailure.Cause != domain.FailureCauseQuota {
		t.Fatalf("execution_failure facts = %#v, want cause quota", item.ExecutionFailure)
	}
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("replayed reconcile: %v", err)
	}
	if _, after := f.item(t, f.failureItemID()); after.EntityVersion != before.EntityVersion {
		t.Fatalf("replay advanced the item to version %d (was %d)", after.EntityVersion, before.EntityVersion)
	}
}

func TestProductionLostOutcomeConverges(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeCrashBeforeResult, "")
	pre := f.preRecordOutcome(t, domain.ExecutionOutcomeLost, "")
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertFailure(t, exec.StatusGone, domain.ExecutionOutcomeLost, pre)
}

func TestProductionCanceledOutcomeConverges(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeCancel, "the daemon shut down mid-stage")
	pre := f.preRecordOutcome(t, domain.ExecutionOutcomeCanceled, "driver-recorded cancellation")
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertFailure(t, exec.StatusCanceled, domain.ExecutionOutcomeCanceled, pre)
}

func TestProductionOutcomeStatusMismatchFailsClosed(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "the implementation could not be produced")
	f.preRecordOutcome(t, domain.ExecutionOutcomeCanceled, "disagreeing pre-record")
	if _, err := f.engine.Reconcile(t.Context()); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("reconcile with a mismatched outcome = %v, want ErrParentKeyMismatch", err)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		if _, err := tx.GetAttentionItem(t.Context(), f.failureItemID()); !errors.Is(err, store.ErrNotFound) {
			return errors.New("mismatched outcome created an execution_failure item")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProductionSettledTerminalSurvivesLostDriverState(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "the implementation could not be produced")
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	_, before := f.item(t, f.failureItemID())

	engine := f.newEngine(t, execfake.NewStageDriver())
	accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt)
	if err != nil || accepted {
		t.Fatalf("acceptProductionAttempt over a lost driver = accepted %t, %v; want false, nil", accepted, err)
	}
	if _, err := engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile over a lost driver: %v", err)
	}
	if _, after := f.item(t, f.failureItemID()); after.EntityVersion != before.EntityVersion {
		t.Fatalf("lost driver state advanced the item to version %d (was %d)", after.EntityVersion, before.EntityVersion)
	}
}

func TestProductionPendingTerminalSettlesOnceAuthenticated(t *testing.T) {
	t.Parallel()
	const summary = "the implementation could not be produced"
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, summary)
	f.seedPendingTerminal(t, summary)
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !f.terminalSettled(t) {
		t.Fatal("authenticated pending terminal was not settled")
	}
	if _, err := f.newEngine(t, execfake.NewStageDriver()).Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile over a lost driver: %v", err)
	}
}

func TestProductionPendingTerminalDisagreementStaysUnsettled(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "the implementation could not be produced")
	f.seedPendingTerminal(t, "a summary the driver never reported")
	if _, err := f.engine.Reconcile(t.Context()); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("reconcile with a disagreeing terminal = %v, want ErrParentKeyMismatch", err)
	}
	if f.terminalSettled(t) {
		t.Fatal("disagreeing terminal was settled")
	}
}

func (f failedImplementationFixture) seedPendingTerminal(t *testing.T, summary string) {
	t.Helper()
	payload, err := json.Marshal(productionTerminalRecord{
		InvocationID: f.attempt.InvocationID, RunID: f.run.ID, StageID: f.attempt.StageID,
		Status: exec.StatusFailed, Summary: summary,
		Cause: productionTerminalCause(exec.StatusFailed, ""),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(t.Context(), string(f.attempt.InvocationID), kindProductionStageTerminal, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f failedImplementationFixture) terminalSettled(t *testing.T) bool {
	t.Helper()
	var entry store.QueueEntry
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(t.Context(), string(f.attempt.InvocationID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return entry.Settled()
}

func TestProductionDeliveryRefusalReplayStaysInert(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	stage, ok := findProductionStage(f.run)
	if !ok {
		t.Fatal("run has no production stage")
	}
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, "rendered prompt exceeds limit", domain.FailureCauseUnknown,
	); err != nil {
		t.Fatal(err)
	}
	engine := f.newEngine(t, execfake.NewStageDriver())
	accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt)
	if err != nil || accepted {
		t.Fatalf("acceptProductionAttempt after delivery refusal = accepted %t, %v; want false, nil", accepted, err)
	}
}

func TestProductionDeliveryRefusalReplayConvergesAfterDelivery(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	stage, ok := findProductionStage(f.run)
	if !ok {
		t.Fatal("run has no production stage")
	}
	const summary = "rendered prompt exceeds limit"
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); err != nil {
		t.Fatal(err)
	}
	submitted := f.now.UTC()
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutAttentionItemTiming(t.Context(), f.failureItemID(), domain.TimingSummary{
			DeliveryCount: 1, FirstSubmittedAt: &submitted,
		})
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := f.item(t, f.failureItemID())
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); err != nil {
		t.Fatalf("replayed delivery refusal after a delivery receipt = %v, want nil", err)
	}
	after, _ := f.item(t, f.failureItemID())
	assertSameItemJSON(t, before, after)
}

func TestProductionDeliveryRefusalReplayRefusesItemWithoutAdmittedFacts(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	stage, ok := findProductionStage(f.run)
	if !ok {
		t.Fatal("run has no production stage")
	}
	const summary = "rendered prompt exceeds limit"
	terminal := productionTerminalRecord{
		InvocationID: f.attempt.InvocationID,
		RunID:        f.run.ID,
		StageID:      stage.ID,
		Status:       exec.StatusFailed,
		Summary:      "Input delivery was refused before driver start: " + summary,
	}
	f.preRecordOutcome(t, domain.ExecutionOutcomeFailed, terminal.Summary)
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		names, err := tx.DisplayNamesFor(t.Context(), f.run.ProjectID, domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(f.run.ID), RunID: &f.run.ID,
		})
		if err != nil {
			return err
		}
		item, err := productionDeliveryRefusalItem(f.run, terminal, f.now.UTC(), &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseUnknown,
			Stage: domain.StageNameImplementation, InvocationID: f.attempt.InvocationID,
		}, names)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(t.Context(), item)
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := f.item(t, f.failureItemID())
	if before.ExecutionFailure == nil || before.ExecutionFailure.Admitted != nil {
		t.Fatalf("seeded item execution_failure = %+v, want facts without admitted", before.ExecutionFailure)
	}
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("replayed delivery refusal over an item without admitted facts = %v, want ErrImmutableTransition", err)
	}
}

func TestProductionDeliveryRefusalReplayConvergesAfterProjectRename(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	stage, ok := findProductionStage(f.run)
	if !ok {
		t.Fatal("run has no production stage")
	}
	const summary = "rendered prompt exceeds limit"
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); err != nil {
		t.Fatal(err)
	}
	before, _ := f.item(t, f.failureItemID())
	renameRunProject(t, f)
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); err != nil {
		t.Fatalf("replayed delivery refusal after a project rename = %v, want nil", err)
	}
	after, _ := f.item(t, f.failureItemID())
	assertSameItemJSON(t, before, after)
}

func TestProductionDeliveryRefusalReplayConvergesAfterTaskRename(t *testing.T) {
	t.Parallel()
	f := newUntitledFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	stage, ok := findProductionStage(f.run)
	if !ok {
		t.Fatal("run has no production stage")
	}
	const summary = "rendered prompt exceeds limit"
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); err != nil {
		t.Fatal(err)
	}
	renameRunTask(t, f.store, f.run.ID)
	before, _ := f.item(t, f.failureItemID())
	if err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	); err != nil {
		t.Fatalf("replayed delivery refusal after a task rename = %v, want nil", err)
	}
	after, _ := f.item(t, f.failureItemID())
	assertSameItemJSON(t, before, after)
}

func TestProductionDeliveryRefusalReplayFailsClosedOnChangedReason(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	stage, ok := findProductionStage(f.run)
	if !ok {
		t.Fatal("run has no production stage")
	}
	const summary = "rendered prompt exceeds limit"
	terminal := productionTerminalRecord{
		InvocationID: f.attempt.InvocationID,
		RunID:        f.run.ID,
		StageID:      stage.ID,
		Status:       exec.StatusFailed,
		Summary:      "Input delivery was refused before driver start: " + summary,
	}
	f.preRecordOutcome(t, domain.ExecutionOutcomeFailed, terminal.Summary)
	stale := terminal
	stale.Summary = "Input delivery was refused before driver start: a different reason"
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		names, err := tx.DisplayNamesFor(t.Context(), f.run.ProjectID, domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(f.run.ID), RunID: &f.run.ID,
		})
		if err != nil {
			return err
		}
		item, err := productionDeliveryRefusalItem(f.run, stale, f.now.UTC(), &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseUnknown,
			Stage: domain.StageNameImplementation, InvocationID: f.attempt.InvocationID,
		}, names)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(t.Context(), item)
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := f.item(t, f.failureItemID())
	renameRunProject(t, f)
	err := f.engine.recordProductionDeliveryRefusal(
		t.Context(), f.run, stage, f.attempt.InvocationID, summary, domain.FailureCauseUnknown,
	)
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("replayed delivery refusal over a changed reason = %v, want ErrImmutableTransition", err)
	}
	after, _ := f.item(t, f.failureItemID())
	assertSameItemJSON(t, before, after)
}

func renameRunProject(t *testing.T, f failedImplementationFixture) {
	t.Helper()
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		project, err := tx.GetProject(t.Context(), f.run.ProjectID)
		if err != nil {
			return err
		}
		project.Repo += "-renamed"
		if err := tx.RegisterProject(t.Context(), project); err != nil {
			return err
		}
		renamed, err := tx.GetProject(t.Context(), f.run.ProjectID)
		if err == nil && renamed.Repo != project.Repo {
			t.Fatalf("project repo after rename = %q, want %q", renamed.Repo, project.Repo)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func assertSameItemJSON(t *testing.T, want, got domain.AttentionItem) {
	t.Helper()
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("stored item changed:\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

func (f failedImplementationFixture) activeExecutionCount(t *testing.T, id domain.AuthIdentityID) int {
	t.Helper()
	var got int
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		got, err = tx.ActiveUsagePoolSlotCount(t.Context(), domain.AuthIdentity{ID: id}.EffectiveUsagePool())
		return err
	}); err != nil {
		t.Fatalf("ActiveUsagePoolSlotCount: %v", err)
	}
	return got
}

func (f failedImplementationFixture) invocationObservation(t *testing.T) domain.ObservedInvocationStatus {
	t.Helper()
	var status domain.ObservedInvocationStatus
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		observations, err := tx.ListInvocationObservations(t.Context(), f.run.ID)
		if err != nil {
			return err
		}
		for _, o := range observations {
			if o.InvocationID == f.attempt.InvocationID {
				status = o.Status
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("ListInvocationObservations: %v", err)
	}
	return status
}

func (f failedImplementationFixture) outboxDispatched(t *testing.T) bool {
	t.Helper()
	var dispatched bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(t.Context(), string(f.attempt.InvocationID))
		if err != nil {
			return err
		}
		dispatched = entry.Dispatched()
		return nil
	}); err != nil {
		t.Fatalf("GetOutbox: %v", err)
	}
	return dispatched
}

func TestStrandedFailureConvergesWithVisibleTimeline(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixtureScript(t, execfake.StageScript{
		RunningInspects: 1,
		Outcome:         execfake.OutcomeFail,
		Result:          exec.StageResult{Summary: "recovery of the released export failed after grace"},
	})
	identity := domain.AuthIdentityID("auth-1")

	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("running-pass reconcile: %v", err)
	}
	if got := f.invocationObservation(t); got != domain.ObservedStatusRunning {
		t.Fatalf("observation during running pass = %q, want running", got)
	}
	runningCount := f.activeExecutionCount(t, identity)
	if runningCount < 1 {
		t.Fatalf("active execution count while running = %d, want the attempt counted", runningCount)
	}
	if !f.outboxDispatched(t) {
		t.Fatal("outbox row is not dispatched during the running pass")
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		if _, err := tx.GetAttentionItem(t.Context(), f.failureItemID()); !errors.Is(err, store.ErrNotFound) {
			return errors.New("execution_failure card raised before the terminal")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("terminal-pass reconcile: %v", err)
	}
	item, _ := f.item(t, f.failureItemID())
	if item.Type != domain.AttentionExecutionFailure || item.Status != domain.StatusOpen {
		t.Fatalf("execution_failure item = %#v", item)
	}
	if !slices.Contains(item.RequestedDecision, domain.ActionDiscuss) ||
		!slices.Contains(item.RequestedDecision, domain.ActionStop) {
		t.Fatalf("requested decision = %v, want discuss and stop", item.RequestedDecision)
	}
	if got := f.activeExecutionCount(t, identity); got != runningCount-1 {
		t.Fatalf("active execution count after failure = %d, want %d (one slot freed)", got, runningCount-1)
	}
	if got := f.invocationObservation(t); got != domain.ObservedStatusFailed {
		t.Fatalf("observation after failure = %q, want failed", got)
	}
	if !f.outboxDispatched(t) {
		t.Fatal("failure convergence changed the outbox row away from dispatched")
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		milestones, err := tx.ListRunMilestones(t.Context(), f.run.ID)
		if err != nil {
			return err
		}
		started := false
		for _, m := range milestones {
			if m.Kind == domain.MilestoneInvocationStarted && m.InvocationID != nil &&
				*m.InvocationID == f.attempt.InvocationID {
				started = true
			}
		}
		if !started {
			return fmt.Errorf("milestones %+v lack invocation_started for the attempt", milestones)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type inspectErrorDriver struct {
	exec.StageDriver
	err error
}

func (d inspectErrorDriver) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{}, d.err
}

func TestPolicyRefusalRecordsRunHold(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	driver := inspectErrorDriver{
		err: fmt.Errorf("inspect: %w", store.ErrBackendNotConformant),
	}
	engine := f.newEngine(t, driver)

	accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt)
	if err != nil || accepted {
		t.Fatalf("acceptProductionAttempt on a policy refusal = accepted %t, %v; want false, nil", accepted, err)
	}
	var (
		hold  domain.RunHoldObservation
		found bool
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		hold, found, err = tx.GetRunHold(t.Context(), f.run.ID)
		return err
	}); err != nil {
		t.Fatalf("GetRunHold: %v", err)
	}
	if !found || hold.Reason != domain.HoldBackendNotConformant {
		t.Fatalf("run hold = (%+v, found %t), want HoldBackendNotConformant", hold, found)
	}
}

func TestTerminalWriteRefusalClassifiesAsRunHold(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeComplete, "completed before the floor rose")
	raised := f.withRaisedFloor(t)
	engine := raised.newEngine(t, f.driver)

	accepted, err := engine.recordProductionTerminal(t.Context(), f.run, productionTerminalRecord{
		InvocationID: f.attempt.InvocationID, RunID: f.run.ID, StageID: f.attempt.StageID,
		Status: exec.StatusCompleted, Summary: "completed before the floor rose",
	})
	if accepted || !MutableAdmissionPolicyRefusal(err) {
		t.Fatalf("terminal write under a raised floor = accepted %t, %v; want a mutable policy refusal", accepted, err)
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldAdmissionPolicyRefused {
		t.Fatalf("terminal write refusal classifies as (%s, %t), want %s", reason, ok, domain.HoldAdmissionPolicyRefused)
	}
}

type switchableInspectDriver struct {
	exec.StageDriver
	err error
}

func (d *switchableInspectDriver) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	if d.err != nil {
		return exec.Inspection{}, d.err
	}
	return exec.Inspection{Status: exec.StatusRunning, Live: true}, nil
}

func (f failedImplementationFixture) runHold(t *testing.T) (domain.RunHoldObservation, bool) {
	t.Helper()
	var (
		hold  domain.RunHoldObservation
		found bool
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		hold, found, err = tx.GetRunHold(t.Context(), f.run.ID)
		return err
	}); err != nil {
		t.Fatalf("GetRunHold: %v", err)
	}
	return hold, found
}

func TestPolicyRefusalRecoveryClearsRunHold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		err    error
		reason domain.RunHoldReason
	}{
		{"backend not conformant", store.ErrBackendNotConformant, domain.HoldBackendNotConformant},
		{"admission policy refused", domain.ErrCapabilityBelowFloor, domain.HoldAdmissionPolicyRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
			driver := &switchableInspectDriver{err: fmt.Errorf("inspect: %w", tc.err)}
			engine := f.newEngine(t, driver)

			accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt)
			if err != nil || accepted {
				t.Fatalf("refusing pass = accepted %t, %v; want false, nil", accepted, err)
			}
			if hold, found := f.runHold(t); !found || hold.Reason != tc.reason {
				t.Fatalf("hold after refusal = (%+v, found %t), want %s", hold, found, tc.reason)
			}

			driver.err = nil
			accepted, err = engine.acceptProductionAttempt(t.Context(), f.run, f.attempt)
			if err != nil || accepted {
				t.Fatalf("healthy pass = accepted %t, %v; want false, nil", accepted, err)
			}
			if hold, found := f.runHold(t); found {
				t.Fatalf("hold after recovery = %+v, want no hold", hold)
			}
		})
	}
}

func TestPolicyRefusalRecoveryPreservesOtherHold(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	driver := &switchableInspectDriver{err: fmt.Errorf("inspect: %w", store.ErrBackendNotConformant)}
	engine := f.newEngine(t, driver)

	if accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil || accepted {
		t.Fatalf("refusing pass = accepted %t, %v; want false, nil", accepted, err)
	}

	otherFirst := f.now.Add(2 * time.Minute).UTC()
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
			RunID: f.run.ID, Reason: domain.HoldIdentityParallelism,
			FirstObservedAt: otherFirst, LastObservedAt: otherFirst,
		})
	}); err != nil {
		t.Fatalf("record other hold: %v", err)
	}

	driver.err = nil
	if accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil || accepted {
		t.Fatalf("healthy pass = accepted %t, %v; want false, nil", accepted, err)
	}

	hold, found := f.runHold(t)
	if !found || hold.Reason != domain.HoldIdentityParallelism || !hold.FirstObservedAt.Equal(otherFirst) {
		t.Fatalf("hold after recovery = (%+v, found %t), want HoldIdentityParallelism first-observed %s",
			hold, found, otherFirst)
	}
}

func TestPolicyRefusalAfterRecoveryIsRecorded(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
	driver := &switchableInspectDriver{err: fmt.Errorf("inspect: %w", store.ErrBackendNotConformant)}
	engine := f.newEngine(t, driver)

	if _, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil {
		t.Fatalf("refusing pass: %v", err)
	}
	driver.err = nil
	if _, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil {
		t.Fatalf("healthy pass: %v", err)
	}
	if _, found := f.runHold(t); found {
		t.Fatal("hold not cleared on the healthy pass")
	}
	driver.err = fmt.Errorf("inspect: %w", store.ErrBackendNotConformant)
	if _, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil {
		t.Fatalf("second refusing pass: %v", err)
	}
	if hold, found := f.runHold(t); !found || hold.Reason != domain.HoldBackendNotConformant {
		t.Fatalf("hold after second refusal = (%+v, found %t), want HoldBackendNotConformant", hold, found)
	}
}

func TestPolicyRefusalRecoveryClearsRunHoldOnTerminal(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, "the implementation could not be produced")

	first := f.now.Add(time.Minute).UTC()
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
			RunID: f.run.ID, Reason: domain.HoldBackendNotConformant,
			FirstObservedAt: first, LastObservedAt: first,
		})
	}); err != nil {
		t.Fatalf("seed refusal hold: %v", err)
	}

	f.preRecordOutcome(t, domain.ExecutionOutcomeFailed, "driver-recorded failure")
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if hold, found := f.runHold(t); found {
		t.Fatalf("hold after terminal = %+v, want no hold", hold)
	}
}

func TestImplementationRetryNeedsACampaign(t *testing.T) {
	t.Parallel()
	role := domain.RoleImplementer
	facts := &domain.ExecutionFailureFacts{
		Outcome: domain.ExecutionOutcomeLost, Stage: domain.StageNameImplementation,
		InvocationID: "inv-implement", RetryOutlook: domain.RetryOutlookMaySucceed,
		Admitted: &domain.InvocationAdmissionFacts{
			InvocationID: "inv-implement", Kind: domain.AdmissionKindExecution, Role: &role,
			AdmittedAt: time.Unix(0, 0).UTC(),
		},
	}
	terminal := productionTerminalRecord{
		InvocationID: "inv-implement", RunID: "run-1", Status: exec.StatusGone,
	}
	for campaign, want := range map[domain.CampaignID]bool{"": false, "campaign-1": true} {
		run := domain.Run{ID: "run-1", ProjectID: "project-1", CampaignID: campaign}
		item, err := productionFailureItem(run, terminal, time.Unix(0, 0).UTC(), facts, nil, nil, nil, true)
		if err != nil {
			t.Fatalf("campaign %q: %v", campaign, err)
		}
		if got := item.Offers(domain.ActionRetry); got != want {
			t.Errorf("campaign %q offers retry = %v, want %v", campaign, got, want)
		}
	}
}

func TestProductionBaseLeftBranchOffersRetryInCampaign(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationCampaignFixtureScript(t, execfake.StageScript{
		Outcome: execfake.OutcomeFail,
		Result: exec.StageResult{
			Summary: "fetch exact base: base left its branch",
			Cause:   domain.FailureCauseBaseLeftBranch,
		},
	})
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	item, _ := f.item(t, f.failureItemID())
	if item.ExecutionFailure == nil ||
		item.ExecutionFailure.Cause != domain.FailureCauseBaseLeftBranch ||
		item.ExecutionFailure.RetryOutlook != domain.RetryOutlookMaySucceed {
		t.Fatalf("execution_failure facts = %+v, want base_left_branch / may_succeed", item.ExecutionFailure)
	}
	if !item.Offers(domain.ActionRetry) {
		t.Fatalf("requested decisions = %v, want %s offered", item.RequestedDecision, domain.ActionRetry)
	}
}
