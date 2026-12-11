package signet_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestReadRunBreakdownSelectionsAndIntegrity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newCorpusFixture(t)
	f.seedAuthIdentity(t)

	f.at = time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)
	task1, adm1 := f.seedWorkHoursRun(t, "proj-1", 1, "run-older", 10*time.Minute)
	f.seedWorkHoursWaits(t, adm1, "proj-1")

	f.at = time.Date(2026, 8, 12, 11, 0, 0, 0, time.UTC)
	_, admB := f.seedWorkHoursRun(t, "proj-1", 2, "run-newer-b", 5*time.Minute)
	f.seedOutcome(t, admB, domain.ExecutionOutcomeFailed)
	_, admA := f.seedWorkHoursRun(t, "proj-1", 3, "run-newer-a", 5*time.Minute)
	f.seedOutcome(t, admA, domain.ExecutionOutcomeFailed)

	_, admCorrupt := f.seedWorkHoursRun(t, "proj-1", 4, "run-corrupt", 5*time.Minute)
	f.seedOutcome(t, admCorrupt, domain.ExecutionOutcomeFailed)
	f.appendMilestone(t, domain.RunMilestone{
		RunID:        "run-corrupt",
		Kind:         domain.MilestonePublicationReady,
		InvocationID: new(domain.ProductionPublicationInvocationID("run-corrupt")),
		RecordedAt:   f.at.Add(20 * time.Minute),
	})

	asOf := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
	read := func(sel signet.RunBreakdownSelection) (signet.RunBreakdownData, error) {
		var data signet.RunBreakdownData
		err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			data, err = signet.ReadRunBreakdown(ctx, tx, sel, asOf)
			return err
		})
		return data, err
	}

	window, err := read(signet.RunBreakdownSelection{Limit: 2})
	if err != nil {
		t.Fatalf("window read: %v", err)
	}
	if window.SkippedRunCount != 1 {
		t.Fatalf("skipped_run_count = %d, want 1", window.SkippedRunCount)
	}
	if len(window.Runs) != 2 || window.Runs[0].Run.RunID != "run-newer-a" || window.Runs[1].Run.RunID != "run-newer-b" {
		t.Fatalf("window runs = %+v, want [run-newer-a run-newer-b] newest first with run ID tie-breaker", window.Runs)
	}
	if len(window.Runs[0].Admissions) != 1 || window.Runs[0].Admissions[0].Role == nil ||
		*window.Runs[0].Admissions[0].Role != domain.RoleImplementer {
		t.Fatalf("window admissions = %+v, want implementer admission", window.Runs[0].Admissions)
	}

	byTask, err := read(signet.RunBreakdownSelection{TaskID: &task1, Limit: 20})
	if err != nil {
		t.Fatalf("task read: %v", err)
	}
	if byTask.SkippedRunCount != 0 || len(byTask.Runs) != 1 || byTask.Runs[0].Run.RunID != "run-older" ||
		len(byTask.Runs[0].Items) != 1 || len(byTask.Runs[0].Run.Holds) != 2 {
		t.Fatalf("task read = %+v, want run-older with 1 item and 2 holds", byTask)
	}

	singleID := domain.RunID("run-older")
	single, err := read(signet.RunBreakdownSelection{RunID: &singleID})
	if err != nil {
		t.Fatalf("single run read: %v", err)
	}
	if single.SkippedRunCount != 0 || len(single.Runs) != 1 || single.Runs[0].Run.RunID != singleID {
		t.Fatalf("single read = %+v, want run-older", single)
	}

	corruptID := domain.RunID("run-corrupt")
	if _, err := read(signet.RunBreakdownSelection{RunID: &corruptID}); !errors.Is(err, signet.ErrRunObservationIntegrity) {
		t.Fatalf("corrupt single run err = %v, want ErrRunObservationIntegrity", err)
	}

	missingRun := domain.RunID("run-missing")
	if _, err := read(signet.RunBreakdownSelection{RunID: &missingRun}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing run err = %v, want ErrNotFound", err)
	}
	missingTask := domain.TaskID("task-missing")
	if _, err := read(signet.RunBreakdownSelection{TaskID: &missingTask, Limit: 20}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing task err = %v, want ErrNotFound", err)
	}
}
