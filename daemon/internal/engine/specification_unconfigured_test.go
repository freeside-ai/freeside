package engine

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func newUnconfiguredSpecificationEngine(
	t *testing.T, f specificationFixture, driver exec.StageDriver,
) *Engine {
	t.Helper()
	engine, err := New(f.store, f.signet, driver, WithMachineCapacity(f.launchBound))
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func readQuarantineNotice(
	t *testing.T, f specificationFixture, prefix string, runID domain.RunID, occurrence int,
) (domain.AttentionItem, bool) {
	t.Helper()
	item, found, err := readProductionQuarantineItem(
		t.Context(), f.store, productionQuarantineOccurrenceID(prefix, runID, occurrence),
	)
	if err != nil {
		t.Fatal(err)
	}
	return item, found
}

func requireOpenUnconfiguredNotice(
	t *testing.T, f specificationFixture, runID domain.RunID,
) domain.AttentionItem {
	t.Helper()
	item, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 1)
	if !found {
		t.Fatalf("unconfigured notice for run %q not found", runID)
	}
	if item.Status != domain.StatusOpen ||
		item.Type != domain.AttentionExecutionFailure ||
		item.Reason != specificationUnconfiguredReason ||
		item.Subject.Type != domain.SubjectRun ||
		item.Subject.ID != domain.SubjectID(runID) ||
		item.Subject.RunID == nil || *item.Subject.RunID != runID ||
		!slices.Equal(item.RequestedDecision, []domain.Action{domain.ActionStop}) {
		t.Fatalf("unconfigured notice = %+v, want open execution_failure on run %q offering stop only", item, runID)
	}
	if second, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 2); found {
		t.Fatalf("unexpected second unconfigured notice = %+v", second)
	}
	return item
}

func requireNoAdmissionRecord(t *testing.T, f specificationFixture, id domain.InvocationID) {
	t.Helper()
	err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmissionRecord(t.Context(), id)
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("admission lookup for %q = %v, want %v", id, err, store.ErrNotFound)
	}
}

func TestSpecificationIntentWithoutWorkflowRaisesNoticeUntilConfigured(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 4)
	f.submit(t)

	const runID = domain.RunID("specification-run")
	firstID := specificationInvocationID(runID, 1)
	driver := f.newDriver(t)
	unconfigured := newUnconfiguredSpecificationEngine(t, f, driver)

	result, err := unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("first unconfigured reconcile = %+v, %v; want 0 started and nil error", result, err)
	}
	first := requireOpenUnconfiguredNotice(t, f, runID)

	if pending := f.pendingSpecificationIntents(t); len(pending) != 1 || pending[0].IdempotencyKey != string(firstID) {
		t.Fatalf("pending specification intents = %+v, want %q pending", pending, firstID)
	}
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok := findSpecificationStage(run)
	if !ok || len(stage.Attempts) != 0 {
		t.Fatalf("specification stage = %+v (found %t), want no attempts", stage, ok)
	}
	requireNoAdmissionRecord(t, f, firstID)

	result, err = unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("second unconfigured reconcile = %+v, %v; want 0 started and nil error", result, err)
	}
	second := requireOpenUnconfiguredNotice(t, f, runID)
	if second.ItemVersion != first.ItemVersion {
		t.Fatalf("second pass rewrote notice: version %d -> %d", first.ItemVersion, second.ItemVersion)
	}

	if err := specifyfake.Script(driver, firstID, 0, 0, specify.Output{
		Specification: &specify.Specification{
			Summary:    "Specification ready once configured.",
			Body:       "# Specification\n\nImplement the change.",
			Addressals: []specify.Addressal{},
		},
	}); err != nil {
		t.Fatal(err)
	}
	result, err = f.newEngine(t, driver).Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("configured reconcile = %+v, %v; want 1 started and nil error", result, err)
	}
	retired, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 1)
	if !found || retired.Status != domain.StatusSuperseded ||
		retired.Conclusion == nil || retired.Conclusion.Cause != domain.ConcludedBySupersession {
		t.Fatalf("notice after configured pass = %+v (found %t), want superseded", retired, found)
	}
	run, err = f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok = findSpecificationStage(run)
	if !ok || len(stage.Attempts) != 1 || stage.Attempts[0].InvocationID != firstID {
		t.Fatalf("specification stage after configured pass = %+v (found %t), want attempt %q", stage, ok, firstID)
	}
}

func TestSpecificationDiscussionIntentWithoutWorkflowRaisesNoticeUntilConfigured(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 4)
	discussionID := enqueueSpecificationDiscussion(t, f)

	const runID = domain.RunID("specification-run")
	driver := f.newDriver(t)
	unconfigured := newUnconfiguredSpecificationEngine(t, f, driver)

	result, err := unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("first unconfigured discussion reconcile = %+v, %v; want 0 started and nil error", result, err)
	}
	first := requireOpenUnconfiguredNotice(t, f, runID)

	var marker store.QueueEntry
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		marker, err = tx.GetOutbox(t.Context(), string(discussionID))
		return err
	}); err != nil || marker.Dispatched() {
		t.Fatalf("discussion marker = %+v, err = %v; want pending", marker, err)
	}
	requireNoAdmissionRecord(t, f, discussionID)

	result, err = unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("second unconfigured discussion reconcile = %+v, %v; want 0 started and nil error", result, err)
	}
	second := requireOpenUnconfiguredNotice(t, f, runID)
	if second.ItemVersion != first.ItemVersion {
		t.Fatalf("second pass rewrote discussion notice: version %d -> %d", first.ItemVersion, second.ItemVersion)
	}

	reply := "The workflow stays bounded by pinning the approved artifact."
	if err := specifyfake.Script(driver, discussionID, 0, 0, specify.Output{Reply: &reply}); err != nil {
		t.Fatal(err)
	}
	result, err = f.newEngine(t, driver).Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("configured discussion reconcile = %+v, %v; want 1 started and nil error", result, err)
	}
	retired, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 1)
	if !found || retired.Status != domain.StatusSuperseded ||
		retired.Conclusion == nil || retired.Conclusion.Cause != domain.ConcludedBySupersession {
		t.Fatalf("discussion notice after configured pass = %+v (found %t), want superseded", retired, found)
	}
}

func TestMalformedSpecificationMarkerWithoutWorkflowTakesMarkerQuarantine(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 4)

	const badRunID = domain.RunID("a-bad-run")
	badRun := domain.Run{
		ID: badRunID, ProjectID: "project-1",
		SpecDigest: f.source.Digest, PolicyDigest: f.policy.Digest,
		Stages: []domain.Stage{{
			ID: specificationStageID(badRunID), RunID: badRunID,
			Name: specificationStageName, Attempts: []domain.Attempt{},
		}},
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), badRun); err != nil {
			return err
		}
		_, _, err := tx.EnqueueOutbox(t.Context(), string(specificationInvocationID(badRunID, 1)),
			KindSpecificationInvocationRequested, []byte("{"))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	unconfigured := newUnconfiguredSpecificationEngine(t, f, f.newDriver(t))
	result, err := unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("unconfigured reconcile with malformed marker = %+v, %v; want 0 started and nil error", result, err)
	}
	markerNotice, found := readQuarantineNotice(t, f, specificationMarkerQuarantinePrefix, badRunID, 1)
	if !found || markerNotice.Status != domain.StatusOpen ||
		markerNotice.Type != domain.AttentionExecutionFailure ||
		markerNotice.Subject.RunID == nil || *markerNotice.Subject.RunID != badRunID ||
		markerNotice.Reason != specificationQuarantineUnreadable {
		t.Fatalf("marker quarantine notice = %+v (found %t), want open marker-quarantine item", markerNotice, found)
	}
	if unconfiguredNotice, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, badRunID, 1); found {
		t.Fatalf("unexpected unconfigured notice for malformed marker = %+v", unconfiguredNotice)
	}
}

func TestStoppedUnconfiguredNoticeDoesNotReopen(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 4)
	f.submit(t)

	const runID = domain.RunID("specification-run")
	firstID := specificationInvocationID(runID, 1)
	unconfigured := newUnconfiguredSpecificationEngine(t, f, f.newDriver(t))

	result, err := unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("first unconfigured reconcile = %+v, %v; want 0 started and nil error", result, err)
	}
	first := requireOpenUnconfiguredNotice(t, f, runID)
	item, snapshot := f.item(t, first.ID)
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: "stop-unconfigured-notice", DeviceID: "device-1",
		ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, Action: domain.ActionStop,
			ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := unconfigured.ReconcileTaskCancellations(t.Context()); err != nil {
		t.Fatalf("reconcile task cancellations: %v", err)
	}
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	task := cancellationTask(t, f.store, run.TaskID)
	if task.Cancellation == nil || task.Cancellation.State != domain.TaskCancellationFailed {
		t.Fatalf("task cancellation after stop on unconfigured engine = %+v, want %q",
			task.Cancellation, domain.TaskCancellationFailed)
	}

	result, err = unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("reconcile after stop = %+v, %v; want 0 started and nil error", result, err)
	}
	concluded, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 1)
	if !found || concluded.Status != domain.StatusResolved || concluded.Conclusion == nil {
		t.Fatalf("first notice after stop = %+v (found %t), want resolved", concluded, found)
	}
	if second, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 2); found {
		t.Fatalf("unexpected second unconfigured notice after stop = %+v", second)
	}
	if pending := f.pendingSpecificationIntents(t); len(pending) != 1 || pending[0].IdempotencyKey != string(firstID) {
		t.Fatalf("pending specification intents = %+v, want %q pending", pending, firstID)
	}
}

func TestTaskStopRetiresOpenUnconfiguredNotice(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 4)
	f.submit(t)

	const runID = domain.RunID("specification-run")
	firstID := specificationInvocationID(runID, 1)
	unconfigured := newUnconfiguredSpecificationEngine(t, f, f.newDriver(t))

	result, err := unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("first unconfigured reconcile = %+v, %v; want 0 started and nil error", result, err)
	}
	requireOpenUnconfiguredNotice(t, f, runID)

	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, _, err := tx.StopTask(t.Context(), domain.StopTaskRequest{
			CommandID: "stop-specification-task", DeviceID: "device-1",
			TaskID: run.TaskID, ProjectID: run.ProjectID,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireOpenUnconfiguredNotice(t, f, runID)

	result, err = unconfigured.Reconcile(t.Context())
	if err != nil || result.InvocationsStarted != 0 {
		t.Fatalf("reconcile after task stop = %+v, %v; want 0 started and nil error", result, err)
	}
	retired, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 1)
	if !found || retired.Status != domain.StatusSuperseded ||
		retired.Conclusion == nil || retired.Conclusion.Cause != domain.ConcludedBySupersession {
		t.Fatalf("notice after task stop = %+v (found %t), want superseded", retired, found)
	}
	if second, found := readQuarantineNotice(t, f, specificationUnconfiguredPrefix, runID, 2); found {
		t.Fatalf("unexpected second unconfigured notice after task stop = %+v", second)
	}
	if pending := f.pendingSpecificationIntents(t); len(pending) != 1 || pending[0].IdempotencyKey != string(firstID) {
		t.Fatalf("pending specification intents = %+v, want %q pending", pending, firstID)
	}
}
