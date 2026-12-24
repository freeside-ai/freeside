package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func launchWaiting(t *testing.T, st *store.Store, id domain.InvocationID) bool {
	t.Helper()
	var waiting bool
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		waiting, err = tx.LaunchWaiting(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return waiting
}

func fillMemory(t *testing.T, st *store.Store, runID domain.RunID, budgetMiB, memoryMiB int, at time.Time) {
	t.Helper()
	holder := domain.LaunchReservation{
		InvocationID: "inv-holder", RunID: runID, Kind: domain.ReservationVerification, MemoryMiB: memoryMiB,
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RequireMachineCapacity(t.Context(), budgetMiB, holder, at)
	}); err != nil {
		t.Fatal(err)
	}
}

func memoryNotice(t *testing.T, st *store.Store, runID domain.RunID) (domain.AttentionItem, bool) {
	t.Helper()
	item, found, err := readProductionQuarantineItem(t.Context(), st,
		productionQuarantineOccurrenceID(launchMemoryRefusedPrefix, runID, 1))
	if err != nil {
		t.Fatal(err)
	}
	return item, found
}

func scriptSpecification(t *testing.T, driver *fake.StageDriver, id domain.InvocationID, pendingInspects int) {
	t.Helper()
	if err := specifyfake.Script(driver, id, pendingInspects, 0, specify.Output{Specification: &specify.Specification{
		Summary: "The implementation plan is ready.", Body: "# Specification\n\nImplement.",
		Addressals: []specify.Addressal{},
	}}); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetTooSmallRefusesAWaitingDispatchForGood(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.launchBound = runnerio.LaunchBound{RuntimeVersion: runnerio.RuntimeNone}
	driver := f.newDriver(t)
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	scriptSpecification(t, driver, id, 0)
	f.submit(t)
	reconcileUnder := func(budgetMiB int) error {
		t.Helper()
		f.launchBound.BudgetMiB = budgetMiB
		_, err := f.newEngine(t, driver).Reconcile(ctx)
		return err
	}
	fillMemory(t, f.store, runID, 3072, 2048, *f.now)
	if err := reconcileUnder(3072); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil || hold.Reason != domain.HoldMachineCapacity ||
		!launchWaiting(t, f.store, id) {
		t.Fatalf("hold = %+v, want the dispatch waiting for memory", hold)
	}

	if err := reconcileUnder(1024); err != nil {
		t.Fatalf("a launch the lowered budget refuses stopped the pass: %v", err)
	}
	item, found := memoryNotice(t, f.store, runID)
	if !found || item.Status != domain.StatusOpen ||
		!strings.Contains(item.Reason, "2048 MiB declared plus 0 MiB per-VM overhead exceeds the 1024 MiB budget") ||
		!strings.Contains(item.Reason, "-memory-budget-mib") {
		t.Fatalf("notice = %+v, %t", item, found)
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("the refused dispatch still holds: %+v", hold)
	}
	if launchWaiting(t, f.store, id) {
		t.Fatal("the refused dispatch still holds a place in the memory order")
	}
	if _, started := driver.StartSpec(id); started {
		t.Fatal("the refused dispatch started")
	}

	if err := reconcileUnder(3072); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil || hold.Reason != domain.HoldMachineCapacity ||
		!launchWaiting(t, f.store, id) {
		t.Fatalf("hold = %+v, want the dispatch waiting for memory again", hold)
	}
	if item, _ := memoryNotice(t, f.store, runID); item.Status == domain.StatusOpen {
		t.Fatal("a dispatch the budget fits again left its can-never-fit notice open")
	}
}

func TestBudgetTooSmallRefusesAWaitingVerificationForGood(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	size := runnerio.DefaultLaunchSize(runnerio.LaunchVerification).MemoryMiB
	budget := size + 512
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, now: func() time.Time { return *f.now },
		launchBound: runnerio.LaunchBound{BudgetMiB: budget, RuntimeVersion: runnerio.RuntimeNone},
	}
	task := productionPublicationTask{RunID: runID, ProjectID: run.ProjectID, VerificationID: "inv-verification"}
	id := task.verificationInvocationID()
	fillMemory(t, f.store, runID, budget, 1024, *f.now)
	reserve := func() error {
		t.Helper()
		_, _, err := w.reserveVerification(ctx, task, productionBinding{})
		if err != nil {
			if holdErr := w.recordRetryableHold(ctx, task, err); holdErr != nil {
				t.Fatal(holdErr)
			}
		}
		return err
	}
	if err := reserve(); !errors.Is(err, domain.ErrMachineCapacity) || !launchWaiting(t, f.store, id) {
		t.Fatalf("reserve = %v, want the job waiting for memory", err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil || hold.Reason != domain.HoldMachineCapacity {
		t.Fatalf("hold = %+v, want machine_capacity", hold)
	}

	w.launchBound.BudgetMiB = size - 1
	if err := reserve(); !launchMemoryRefusal(err) {
		t.Fatalf("reserve under the lowered budget = %v, want a refusal for good", err)
	}
	if _, found := memoryNotice(t, f.store, runID); !found {
		t.Fatal("the lowered budget raised no notice")
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("the refused job still holds: %+v", hold)
	}
	if launchWaiting(t, f.store, id) {
		t.Fatal("the refused job still holds a place in the memory order")
	}

	w.launchBound.BudgetMiB = budget
	if err := reserve(); !errors.Is(err, domain.ErrMachineCapacity) || !launchWaiting(t, f.store, id) {
		t.Fatalf("reserve = %v, want the job waiting for memory again", err)
	}
	if item, _ := memoryNotice(t, f.store, runID); item.Status == domain.StatusOpen {
		t.Fatal("a job the budget fits again left its can-never-fit notice open")
	}
}

func TestBudgetTooSmallRefusesAWaitingReviewForGood(t *testing.T) {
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
	size := runnerio.DefaultLaunchSize(runnerio.LaunchReview).MemoryMiB
	budget := size + 512
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, simulatesWard: true, reviewAdmitter: fake.AdmitReview,
		now:         func() time.Time { return *f.now },
		launchBound: runnerio.LaunchBound{BudgetMiB: budget, RuntimeVersion: runnerio.RuntimeNone},
	}
	id := ProductionReviewInvocationID(runID, 1)
	fillMemory(t, f.store, runID, budget, 1024, *f.now)
	_, err = w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
	if !reviewCapacityRefusal(err) {
		t.Fatalf("admission = %v, want a wait for memory", err)
	}
	if err := w.holdReviewForCapacity(ctx, runID, id, err); err != nil {
		t.Fatal(err)
	}
	if !launchWaiting(t, f.store, id) {
		t.Fatal("the review did not join the memory order")
	}

	w.launchBound.BudgetMiB = size - 1
	_, err = w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
	if !launchMemoryRefusal(err) || reviewCapacityRefusal(err) {
		t.Fatalf("admission under the lowered budget = %v, want a refusal for good", err)
	}
	if err := noticeLaunchMemoryRefusal(ctx, f.store, f.signet, &w.holdPace, runID, id, run.ProjectID, err); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("the refused review still holds: %+v", hold)
	}
	if launchWaiting(t, f.store, id) {
		t.Fatal("the refused review still holds a place in the memory order")
	}
	if _, found := memoryNotice(t, f.store, runID); !found {
		t.Fatal("the lowered budget raised no notice")
	}

	w.launchBound.BudgetMiB = budget
	_, err = w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
	if !errors.Is(err, domain.ErrMachineCapacity) {
		t.Fatalf("admission = %v, want a wait for memory again", err)
	}
	if err := w.holdReviewForCapacity(ctx, runID, id, err); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil || hold.Reason != domain.HoldMachineCapacity ||
		!launchWaiting(t, f.store, id) {
		t.Fatalf("hold = %+v, want the review waiting for memory again", hold)
	}
	if item, _ := memoryNotice(t, f.store, runID); item.Status == domain.StatusOpen {
		t.Fatal("a review the budget fits again left its can-never-fit notice open")
	}
}
