package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var taskRecordAsOf = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

const fixtureActiveRunID = "run-freeside-656"

func openSeededStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: seedfixture.AdmissionCapabilities,
		},
	})
	if _, err := seedfixture.Seed(t.Context(), st, seedfixture.Representative); err != nil {
		t.Fatal(err)
	}
	return st, dbPath
}

func taskOfRun(t *testing.T, st *store.Store, runID domain.RunID) domain.TaskID {
	t.Helper()
	var id domain.TaskID
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		id = run.TaskID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func readRecord(t *testing.T, st *store.Store, id domain.TaskID) taskRecord {
	t.Helper()
	var record taskRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, err = readTaskRecord(t.Context(), tx, id, taskRecordAsOf)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func recordItem(record taskRecord, id domain.ItemID) *taskRecordItem {
	index := slices.IndexFunc(record.Items, func(item taskRecordItem) bool { return item.ID == id })
	if index < 0 {
		return nil
	}
	return &record.Items[index]
}

func TestTaskRecordConclusionDuringExternalReview(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-record-external-review")
	runID := *item.Subject.RunID
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler := externalReentryReconciler(st, staticReview(externalReentryActivity()))
	reconcileClean(t, &reconciler, "start cycle")
	successor, queued := readReentry(t, st, runID)
	if successor == nil || !queued {
		t.Fatal("external review cycle was not queued")
	}
	for _, finished := range []bool{false, true} {
		if finished {
			if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				return tx.MarkOutboxDispatched(t.Context(), successor.TaskKey())
			}); err != nil {
				t.Fatal(err)
			}
		}
		record := readRecord(t, st, taskOfRun(t, st, runID))
		if len(record.Runs) != 1 {
			t.Fatalf("runs = %d, want 1", len(record.Runs))
		}
		run := record.Runs[0]
		if run.Conclusion == nil || len(run.Errors) != 0 {
			t.Errorf("finished=%t: conclusion=%#v, errors=%#v", finished, run.Conclusion, run.Errors)
		}
	}
}

func TestTaskRecordGolden(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	ctx := t.Context()
	id := taskOfRun(t, st, fixtureActiveRunID)
	var invocation domain.InvocationID
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, fixtureActiveRunID)
		if err != nil {
			return err
		}
		invocation = admissions[0].InvocationID
		notice, err := daemoncompose.InvocationStalledItem(ctx, tx, invocation, 5*time.Minute, taskRecordAsOf)
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, notice); err != nil {
			return err
		}
		if err := tx.PutAttentionDelivery(ctx, domain.AttentionDelivery{
			ItemID: "execution-failure-" + fixtureActiveRunID, DeviceID: "device-golden", Channel: "ntfy",
			Attempt: 1, SubmittedAt: taskRecordAsOf, Status: domain.DeliverySubmitted,
		}); err != nil {
			return err
		}
		for _, m := range []struct {
			kind       domain.RunMilestoneKind
			invocation domain.InvocationID
			minutes    int
		}{
			{domain.MilestoneVerificationStarted, "verify-golden-1", 2},
			{domain.MilestoneVerificationPassed, "verify-golden-1", 3},
			{domain.MilestoneVerificationStarted, "verify-golden-2", 4},
		} {
			if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: fixtureActiveRunID, Kind: m.kind, InvocationID: &m.invocation,
				RecordedAt: time.Date(2026, 9, 1, 13, 40+m.minutes, 0, 0, time.UTC),
			}); err != nil {
				return err
			}
		}
		return addRecordV15Facts(ctx, tx, id)
	}); err != nil {
		t.Fatal(err)
	}
	record := readRecord(t, st, id)
	if record.Version != taskRecordVersion {
		t.Fatalf("version = %q", record.Version)
	}
	got, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	created, err := json.Marshal(record.Task.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	got = bytes.ReplaceAll(got, []byte(id), []byte("task-GOLDEN"))
	got = bytes.ReplaceAll(got, created, []byte(`"2026-09-01T00:00:00Z"`))
	for _, line := range record.TaskLines {
		got = bytes.ReplaceAll(got, []byte(line.ID),
			[]byte(fmt.Sprintf("sha256:task-line-GOLDEN-%s-%d", line.Role, line.Version)))
	}
	golden.Assert(t, "task_record", append(got, '\n'))
}

func TestTaskRecordConclusionMatchesFollow(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	ctx := t.Context()
	var tasks []store.Snapshotted[domain.Task]
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		tasks, err = tx.ListTasks(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	concluded, refused := 0, 0
	for _, task := range tasks {
		for _, run := range readRecord(t, st, task.Value.ID).Runs {
			_, want, err := observedb.Borrow(st).ObserveConclusion(ctx, run.RunID)
			if err != nil {
				refused++
				if run.Conclusion != nil || !slices.Equal(runErrorSections(run), []taskRecordRunSection{taskRecordRunConclusion}) ||
					run.Errors[0].Kind != taskRecordErrorIntegrity {
					t.Errorf("run %s: follow refuses (%v); record conclusion = %+v, errors = %+v",
						run.RunID, err, run.Conclusion, run.Errors)
				}
				continue
			}
			concluded++
			got := run.Conclusion
			if len(run.Errors) != 0 || got == nil || got.Outcome != want.Outcome || got.Final != want.Final ||
				!equalPointers(got.HoldReason, want.Reason) || !equalPointers(got.TerminalStatus, want.Terminal) {
				t.Errorf("run %s: record conclusion = %+v (errors %+v), follow = %+v", run.RunID, got, run.Errors, want)
			}
		}
	}
	if concluded+refused != 8 || concluded == 0 || refused == 0 {
		t.Fatalf("%d concluded and %d refused, want the fixture's 8 runs with both cases", concluded, refused)
	}
}

func runErrorSections(run taskRecordRun) []taskRecordRunSection {
	sections := make([]taskRecordRunSection, 0, len(run.Errors))
	for _, runError := range run.Errors {
		sections = append(sections, runError.Section)
	}
	return sections
}

func equalPointers[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestTaskRecordReadsBrokenTimeline(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	execStoreSQL(t, dbPath,
		`UPDATE tasks SET body = json_set(body, '$.created_at', '2026-09-12T08:00:00-04:00') WHERE id = '`+string(id)+`'`)
	record := readRecord(t, st, id)
	if record.Timeline != nil || record.TimelineError == nil || record.TimelineError.Kind != taskRecordErrorIntegrity {
		t.Fatalf("timeline = %v, error = %+v", record.Timeline, record.TimelineError)
	}
	if !strings.Contains(record.TimelineError.Message, signet.ErrRunObservationIntegrity.Error()) {
		t.Fatalf("timeline error message = %q", record.TimelineError.Message)
	}
	if len(record.Runs) != 3 || record.Items == nil || record.ItemsError != nil {
		t.Fatalf("runs = %d, items = %v, items error = %+v", len(record.Runs), record.Items, record.ItemsError)
	}
	if recordItem(record, "execution-failure-"+fixtureActiveRunID) == nil {
		t.Fatal("the failed attempt's item is missing")
	}
}

func TestTaskRecordReportsUnreadableRun(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	runs := readRecord(t, st, id).Runs
	broken := runs[len(runs)-1].RunID
	execStoreSQL(t, dbPath, `DELETE FROM runs WHERE id = '`+string(broken)+`'`)
	record := readRecord(t, st, id)
	if len(record.Runs) != len(runs) {
		t.Fatalf("runs = %d, want %d", len(record.Runs), len(runs))
	}
	for _, run := range record.Runs {
		if run.RunID != broken {
			if len(run.Errors) != 0 || run.Conclusion == nil {
				t.Errorf("run %s: conclusion = %+v, errors = %+v", run.RunID, run.Conclusion, run.Errors)
			}
			continue
		}
		sections := runErrorSections(run)
		if len(sections) == 0 || !slices.Contains(sections, taskRecordRunConclusion) || run.Conclusion != nil {
			t.Fatalf("run errors = %+v, conclusion = %+v", run.Errors, run.Conclusion)
		}
		for _, runError := range run.Errors {
			if !runError.Section.valid() || runError.Kind != taskRecordErrorIntegrity || runError.Message == "" {
				t.Errorf("run error = %+v", runError)
			}
		}
		if (run.Admissions == nil) != slices.Contains(sections, taskRecordRunAdmissions) ||
			(run.Invocations == nil) != slices.Contains(sections, taskRecordRunObservation) {
			t.Errorf("admissions = %v, invocations = %v, errors = %+v", run.Admissions, run.Invocations, run.Errors)
		}
	}
}

func TestTaskRecordKeepsRunFactsPastAFailedRead(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	before := readRecord(t, st, id)
	execStoreSQL(t, dbPath, `UPDATE execution_admissions SET run_id = 'run-elsewhere'
		WHERE invocation_id = (SELECT invocation_id FROM execution_admissions WHERE run_id NOT IN (`+
		quotedRunIDs(before.Runs)+`) LIMIT 1)`)
	record := readRecord(t, st, id)
	for index, run := range record.Runs {
		want := before.Runs[index]
		if !slices.Equal(runErrorSections(run), []taskRecordRunSection{taskRecordRunAdmissions, taskRecordRunUsage}) ||
			run.Errors[0].Kind != taskRecordErrorIntegrity || run.Errors[1].Kind != taskRecordErrorIntegrity ||
			run.Admissions != nil || run.Usage != nil {
			t.Fatalf("run %s: errors = %+v, admissions = %v, usage = %v", run.RunID, run.Errors, run.Admissions, run.Usage)
		}
		run.Admissions, run.Usage, run.Errors = want.Admissions, want.Usage, want.Errors
		got, wantJSON := mustJSON(t, run), mustJSON(t, want)
		if run.Conclusion == nil || run.Invocations == nil || !bytes.Equal(got, wantJSON) {
			t.Errorf("run %s lost facts: %s, want %s", run.RunID, got, wantJSON)
		}
	}
	if record.Counts.RunsHeld != before.Counts.RunsHeld {
		t.Fatalf("runs_held = %d, want %d", record.Counts.RunsHeld, before.Counts.RunsHeld)
	}
}

func TestTaskRecordReportsUnreadableReviewAdmissions(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return addRecordV15Facts(t.Context(), tx, id)
	}); err != nil {
		t.Fatal(err)
	}
	execStoreSQL(t, dbPath, `UPDATE review_admissions SET body = '{}'`)
	record := readRecord(t, st, id)
	for _, run := range record.Runs {
		if run.RunID != fixtureActiveRunID {
			if len(run.Errors) != 0 {
				t.Errorf("run %s errors = %+v", run.RunID, run.Errors)
			}
			continue
		}
		if !slices.Equal(runErrorSections(run), []taskRecordRunSection{taskRecordRunReviewAdmissions}) ||
			run.ReviewAdmissions != nil || run.Conclusion == nil || run.Admissions == nil {
			t.Fatalf("run errors = %+v, review admissions = %v", run.Errors, run.ReviewAdmissions)
		}
	}
}

func TestTaskRecordReportsUnreadableTaskLines(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendTaskLine(t.Context(), domain.TaskLineInput{
			TaskID: id, Role: domain.RoleImplementer, Agent: "implementer-golden",
			Source: domain.TaskLineSourceCLISubmit, SetBy: "submission-golden",
		}, taskRecordAsOf)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if lines := readRecord(t, st, id).TaskLines; len(lines) != 1 {
		t.Fatalf("task lines = %+v, want one", lines)
	}
	execStoreSQL(t, dbPath, `DROP TABLE task_lines`)
	record := readRecord(t, st, id)
	if record.TaskLines != nil || record.TaskLinesError == nil || record.Items == nil || record.Task == nil {
		t.Fatalf("task lines = %+v, error = %+v", record.TaskLines, record.TaskLinesError)
	}
}

func fixtureRunningRun(t *testing.T, st *store.Store) (domain.TaskID, domain.ExecutionAdmission, domain.InvocationObservation) {
	t.Helper()
	id := taskOfRun(t, st, fixtureActiveRunID)
	runs := readRecord(t, st, id).Runs
	run := runs[len(runs)-1]
	if len(run.Invocations) != 1 || run.Invocations[0].Status != domain.ObservedStatusRunning ||
		!run.Invocations[0].Live {
		t.Fatalf("fixture run %s invocations = %+v, want one running", run.RunID, run.Invocations)
	}
	var admission domain.ExecutionAdmission
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(t.Context(), run.Invocations[0].InvocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id, admission, run.Invocations[0]
}

func TestTaskRecordShowsRecordedTerminal(t *testing.T) {
	t.Parallel()
	for _, terminal := range []domain.ObservedInvocationStatus{
		domain.ObservedStatusCompleted, domain.ObservedStatusFailed,
	} {
		t.Run(string(terminal), func(t *testing.T) {
			t.Parallel()
			st, _ := openSeededStore(t)
			id, admission, observed := fixtureRunningRun(t, st)
			at := observed.ObservedAt.Add(time.Minute)
			if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
				if terminal == domain.ObservedStatusCompleted {
					export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
						InvocationID: admission.InvocationID, AdmissionID: admission.ID,
						ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
						ManifestDigest: domain.Digest(contentaddr.Sum([]byte("manifest"))), RecordedAt: at,
					})
					if err != nil {
						return err
					}
					if err := tx.RecordExecutionExportRecord(t.Context(), export); err != nil {
						return err
					}
				} else if err := tx.RecordExecutionOutcome(t.Context(), domain.ExecutionOutcome{
					InvocationID: admission.InvocationID, AdmissionID: admission.ID,
					Status: domain.ExecutionOutcomeFailed, Summary: "failed",
					Cause: domain.FailureCauseUnknown, RecordedAt: at,
				}); err != nil {
					return err
				}
				return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
					RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
					InvocationID: &admission.InvocationID, Terminal: &terminal, RecordedAt: at,
				})
			}); err != nil {
				t.Fatal(err)
			}
			runs := readRecord(t, st, id).Runs
			run := runs[len(runs)-1]
			want := observed
			want.Status, want.Live = terminal, false
			if len(run.Errors) != 0 || !slices.Equal(run.Invocations, []domain.InvocationObservation{want}) {
				t.Fatalf("invocations = %+v, errors = %+v, want %+v", run.Invocations, run.Errors, want)
			}
		})
	}
}

func TestTaskRecordRefusesUnbackedTerminal(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	id, admission, observed := fixtureRunningRun(t, st)
	before := readRecord(t, st, id)
	failed := domain.ObservedStatusFailed
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
			RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &admission.InvocationID, Terminal: &failed,
			RecordedAt: observed.ObservedAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	record := readRecord(t, st, id)
	run := record.Runs[len(record.Runs)-1]
	if !slices.Equal(runErrorSections(run), []taskRecordRunSection{taskRecordRunObservation}) ||
		run.Errors[0].Kind != taskRecordErrorIntegrity {
		t.Fatalf("run errors = %+v", run.Errors)
	}
	if run.Hold != nil || run.Invocations != nil {
		t.Fatalf("hold = %+v, invocations = %+v, want both null", run.Hold, run.Invocations)
	}
	if run.Conclusion == nil || run.Admissions == nil {
		t.Fatalf("conclusion = %+v, admissions = %v", run.Conclusion, run.Admissions)
	}
	for index, other := range record.Runs[:len(record.Runs)-1] {
		if got, want := mustJSON(t, other), mustJSON(t, before.Runs[index]); !bytes.Equal(got, want) {
			t.Errorf("run %s changed: %s, want %s", other.RunID, got, want)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func quotedRunIDs(runs []taskRecordRun) string {
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		ids = append(ids, `'`+string(run.RunID)+`'`)
	}
	return strings.Join(ids, ", ")
}

func TestTaskRecordReportsUnreadableTask(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	execStoreSQL(t, dbPath, `UPDATE tasks SET body = json_set(body, '$.project_id', 'project-elsewhere') WHERE id = '`+string(id)+`'`)
	record := readRecord(t, st, id)
	if record.Task != nil || record.TaskError == nil || record.TaskError.Kind != taskRecordErrorIntegrity ||
		record.Counts.FailedStops != nil || record.TaskID != id {
		t.Fatalf("task = %+v, error = %+v, failed_stops = %v", record.Task, record.TaskError, record.Counts.FailedStops)
	}
	if record.Timeline != nil || record.TimelineError == nil || len(record.Runs) != 3 {
		t.Fatalf("timeline = %v, error = %+v, runs = %d", record.Timeline, record.TimelineError, len(record.Runs))
	}
	for _, run := range record.Runs {
		if !slices.Equal(runErrorSections(run), []taskRecordRunSection{taskRecordRunObservation, taskRecordRunConclusion}) ||
			run.Admissions == nil || run.Invocations != nil {
			t.Errorf("run %s: admissions = %v, invocations = %v, errors = %+v",
				run.RunID, run.Admissions, run.Invocations, run.Errors)
		}
	}
}

func TestTaskRecordReportsUnreadableItems(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	want := readRecord(t, st, id).Items
	execStoreSQL(t, dbPath, `DELETE FROM production_attempts`)
	record := readRecord(t, st, id)
	if record.ItemsError != nil || len(record.Items) != len(want) || len(want) == 0 {
		t.Fatalf("items = %d (want %d), items_error = %+v", len(record.Items), len(want), record.ItemsError)
	}
	for index, item := range record.Items {
		refused := taskRecordItem{ID: want[index].ID, Error: item.Error}
		if item.Error == nil || item.Error.Kind != taskRecordErrorIntegrity || !reflect.DeepEqual(item, refused) {
			t.Errorf("item %d = %+v, want only id %q and an integrity error", index, item, want[index].ID)
		}
	}
	for _, count := range record.Counts.ItemsByType {
		if count.Count != 0 {
			t.Errorf("counts = %+v, want zero: a refused item has no type", record.Counts.ItemsByType)
		}
	}
	if record.Task == nil || len(record.Runs) != 3 || record.Counts.FailedStops == nil {
		t.Fatalf("task = %v, runs = %d, failed_stops = %v", record.Task, len(record.Runs), record.Counts.FailedStops)
	}
}

func TestTaskRecordCountsUnattributedRefusedRows(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	const forged = "execution-failure-" + fixtureActiveRunID
	before := readRecord(t, st, id)
	if recordItem(before, forged) == nil || !equalPointers(before.Counts.UnattributedRefusedItems, new(0)) {
		t.Fatalf("before forging: item = %+v, unattributed = %v", recordItem(before, forged), before.Counts.UnattributedRefusedItems)
	}
	execStoreSQL(t, dbPath, `UPDATE attention_items SET subject_task_id = NULL, subject_run_id = NULL WHERE id = '`+forged+`'`)
	record := readRecord(t, st, id)
	if recordItem(record, forged) != nil || len(record.Items) != len(before.Items)-1 || record.ItemsError != nil {
		t.Fatalf("items = %d (before %d), items_error = %+v", len(record.Items), len(before.Items), record.ItemsError)
	}
	if !equalPointers(record.Counts.UnattributedRefusedItems, new(1)) {
		t.Fatalf("unattributed refused items = %v, want 1", record.Counts.UnattributedRefusedItems)
	}
}

func TestTaskRecordReportsFailedItemEnumeration(t *testing.T) {
	t.Parallel()
	st, dbPath := openSeededStore(t)
	id := taskOfRun(t, st, fixtureActiveRunID)
	execStoreSQL(t, dbPath, `DROP TABLE attention_deliveries`)
	record := readRecord(t, st, id)
	if record.Items != nil || record.ItemsError == nil {
		t.Fatalf("items = %v, error = %+v", record.Items, record.ItemsError)
	}
	if record.Counts.ItemsByType != nil || record.Counts.HealthNoticesByCode != nil ||
		record.Counts.UnattributedRefusedItems != nil {
		t.Fatalf("counts = %+v, want null item counts", record.Counts)
	}
}

func TestTaskRecordLeavesOutContent(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	ctx := t.Context()
	id := taskOfRun(t, st, fixtureActiveRunID)
	const message = "operator-message-that-must-not-leak"
	owned := readRecord(t, st, id).Items
	var private []string
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, entry := range owned {
			item, err := tx.GetAttentionItem(ctx, entry.ID)
			if err != nil {
				return err
			}
			private = append(private, item.Reason)
			for _, artifact := range item.EvidenceSnapshot {
				private = append(private, string(artifact.ID))
			}
			for _, claim := range item.AgentClaims {
				private = append(private, string(claim.Artifact))
				if claim.Text != nil {
					private = append(private, claim.Text.Content)
				}
			}
		}
		target, err := tx.GetAttentionItem(ctx, "execution-failure-"+fixtureActiveRunID)
		if err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "discuss-leak-check", DeviceID: "device-leak-check", ItemID: target.ID,
			ItemVersion: target.ItemVersion, PRHeadSHA: target.PRHeadSHA, ArtifactDigests: target.ArtifactDigests,
			Action: domain.ActionDiscuss, Message: message,
		})
		if err != nil {
			return err
		}
		return tx.PutCommand(ctx, command)
	}); err != nil {
		t.Fatal(err)
	}
	private = slices.DeleteFunc(private, func(text string) bool { return text == "" })
	if len(owned) < 7 || len(private) <= len(owned) {
		t.Fatalf("%d items with %d private strings: the fixture no longer exercises this check", len(owned), len(private))
	}
	record := readRecord(t, st, id)
	item := recordItem(record, "execution-failure-"+fixtureActiveRunID)
	if item == nil || len(item.Commands) != 1 || item.Commands[0] != (taskRecordCommand{
		CommandID: "discuss-leak-check", Action: domain.ActionDiscuss, DeviceID: "device-leak-check",
	}) {
		t.Fatalf("item = %+v", item)
	}
	var interpretation *domain.InterpretationFailureFacts
	for _, entry := range record.Items {
		if entry.InterpretationFailure != nil {
			interpretation = entry.InterpretationFailure
		}
	}
	if interpretation == nil {
		t.Fatal("the fixture no longer records an interpretation failure")
	}
	fact, err := json.Marshal(interpretation)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(fact, &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 3 || keys["cause"] == nil || keys["stage"] == nil || keys["invocation_id"] == nil ||
		!slices.Contains(domain.AllInterpretationFailureCauses, interpretation.Cause) {
		t.Fatalf("interpretation_failure = %s, want only a known cause, the stage, and the invocation id", fact)
	}
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range append(private, message) {
		if bytes.Contains(out, []byte(text)) {
			t.Errorf("the record contains %q", text)
		}
	}
}

func TestTaskRecordJoinsStallNotices(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	ctx := t.Context()
	id := taskOfRun(t, st, fixtureActiveRunID)
	notices := map[string]func(*store.WriteTx, domain.InvocationID) (domain.AttentionItem, error){
		"invocation_stalled": func(tx *store.WriteTx, target domain.InvocationID) (domain.AttentionItem, error) {
			return daemoncompose.InvocationStalledItem(ctx, tx, target, 5*time.Minute, taskRecordAsOf)
		},
		"stage_recovery_stalled": func(tx *store.WriteTx, target domain.InvocationID) (domain.AttentionItem, error) {
			return daemoncompose.StageRecoveryStalledItem(ctx, tx, stage.RecoveryStall{
				InvocationID: target, RunID: "run", Phase: "exported", Elapsed: 5 * time.Minute,
				Grace: 30 * time.Minute, Error: "import failed", Stalled: true,
			}, taskRecordAsOf)
		},
	}
	own := map[string]domain.ItemID{}
	var others []domain.ItemID
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, fixtureActiveRunID)
		if err != nil {
			return err
		}
		invocation := admissions[0].InvocationID
		for code, file := range notices {
			for _, target := range []domain.InvocationID{invocation, "inv-of-no-task", invocation + "-b"} {
				notice, err := file(tx, target)
				if err != nil {
					return err
				}
				if err := tx.PutAttentionItem(ctx, notice); err != nil {
					return err
				}
				if target == invocation {
					own[code] = notice.ID
				} else {
					others = append(others, notice.ID)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	record := readRecord(t, st, id)
	for code, itemID := range own {
		notice := recordItem(record, itemID)
		if notice == nil || notice.HealthDiagnostic == nil || notice.HealthDiagnostic.Code != code {
			t.Fatalf("%s notice = %+v", code, notice)
		}
	}
	for _, itemID := range others {
		if recordItem(record, itemID) != nil {
			t.Fatalf("the record carries another invocation's notice %s", itemID)
		}
	}
	want := []taskRecordCodeCount{{Code: "invocation_stalled", Count: 1}, {Code: "stage_recovery_stalled", Count: 1}}
	if !slices.Equal(record.Counts.HealthNoticesByCode, want) {
		t.Fatalf("health notices = %+v, want %+v", record.Counts.HealthNoticesByCode, want)
	}
}

func TestTaskRecordProjectsCancellation(t *testing.T) {
	t.Parallel()
	requested := taskRecordAsOf.Add(time.Minute)
	recorded := taskRecordAsOf.Add(2 * time.Minute)
	for _, state := range domain.AllTaskCancellationStates {
		task := domain.Task{ProjectID: "freeside", CreatedAt: taskRecordAsOf, Cancellation: &domain.TaskCancellation{
			RequestID: "stop-1", State: state, RequestedAt: requested,
		}}
		if state != domain.TaskCancellationRequested {
			task.Cancellation.Acknowledgement = &domain.TaskCancellationAcknowledgement{
				ID: "ack-1", RequestID: "stop-1", State: state, EvidenceDigest: "sha256:evidence", RecordedAt: recorded,
			}
		}
		got := projectTaskRecordTask(task)
		want := taskRecordCancellation{RequestID: "stop-1", State: state, RequestedAt: requested}
		if state != domain.TaskCancellationRequested {
			want.Acknowledgement = &taskRecordAcknowledgement{State: state, EvidenceDigest: "sha256:evidence", RecordedAt: recorded}
		}
		if got.Cancellation == nil || got.Cancellation.RequestID != want.RequestID || got.Cancellation.State != want.State ||
			!equalPointers(got.Cancellation.Acknowledgement, want.Acknowledgement) || got.LifecycleFacts == nil {
			t.Errorf("%s: cancellation = %+v", state, got.Cancellation)
		}
	}
	if got := projectTaskRecordTask(domain.Task{}); got.Cancellation != nil {
		t.Fatalf("cancellation = %+v, want none", got.Cancellation)
	}
}

func TestTaskRecordErrorKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want taskRecordErrorKind
	}{
		{signet.ErrRunObservationIntegrity, taskRecordErrorIntegrity},
		{domain.ErrParentKeyMismatch, taskRecordErrorIntegrity},
		{store.ErrNotFound, taskRecordErrorIntegrity},
		{domain.ErrUnapprovedRecipe, taskRecordErrorUnapprovedRecipe},
		{errors.New("disk I/O error"), taskRecordErrorOther},
	} {
		got := newTaskRecordError(tc.err)
		if got.Kind != tc.want || !got.Kind.valid() || got.Message != tc.err.Error() {
			t.Errorf("%v: %+v, want kind %s", tc.err, got, tc.want)
		}
	}
	for _, kind := range allTaskRecordErrorKinds {
		if !kind.valid() {
			t.Errorf("%q is listed but not valid", kind)
		}
	}
	for _, section := range allTaskRecordRunSections {
		if !section.valid() {
			t.Errorf("%q is listed but not valid", section)
		}
	}
	if taskRecordErrorKind("").valid() || taskRecordRunSection("").valid() {
		t.Error("a zero value is valid")
	}
}

func TestTaskRecordReportsPublication(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	ctx := t.Context()
	runID := domain.RunID("run-published")
	capturedRunNamed(t, st, runID, domain.ProductionReadyItemID(runID))
	readRun := func() taskRecordRun {
		var run taskRecordRun
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			run = readTaskRecordRun(ctx, tx, runID)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := readRun()
	want := taskRecordPublication{
		ReadyItemID: domain.ProductionReadyItemID(runID), ExportHeadSHA: "cafed00d",
		Outcome: taskRecordPublicationOutcome{
			Repo: "owner/repo", BaseRef: "main", HeadSHA: "cafed00d", PRNumber: 450, EvidenceEligible: true,
		},
	}
	if run.Publication == nil || !reflect.DeepEqual(*run.Publication, want) {
		t.Fatalf("publication = %+v, want %+v", run.Publication, want)
	}
	if sections := runErrorSections(run); slices.Contains(sections, taskRecordRunPublication) ||
		slices.Contains(sections, taskRecordRunCompletion) {
		t.Fatalf("errors = %+v", run.Errors)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		ready, err := tx.GetReadyItemPRBinding(ctx, domain.ProductionReadyItemID(runID))
		if err != nil {
			return err
		}
		ready.RunID = "run-other"
		if _, err := readTaskRecordCompletion(ctx, tx, runID, ready); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("a ready binding of another run: %v, want an integrity error", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var unit domain.WorkUnitID
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
		unit = declaration.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refused := domain.WorkUnitRebaseProof{
		UnitID: unit, RepositoryID: 424242, PRNumber: 450,
		ReviewedBaseSHA: "deadbeef", ReviewedHeadSHA: "cafed00d", ProvenHeadSHA: "beadfeed",
		Detail: "the head does not descend from the reviewed base", RecordedAt: taskRecordAsOf,
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordWorkUnitRebaseProof(ctx, refused)
	}); err != nil {
		t.Fatal(err)
	}
	run = readRun()
	want.RebaseProofs = []taskRecordRebaseProof{{
		ReviewedBaseSHA: "deadbeef", ReviewedHeadSHA: "cafed00d", ProvenHeadSHA: "beadfeed",
		Detail: refused.Detail, RecordedAt: taskRecordAsOf,
	}}
	if run.Publication == nil || !reflect.DeepEqual(*run.Publication, want) {
		t.Fatalf("publication = %+v, want %+v", run.Publication, want)
	}

	boundIssue := 443
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordWorkUnitCompletion(ctx, domain.WorkUnitCompletion{
			UnitID: unit, Criterion: domain.CompletionBoundIssueClosedByMergedPR, PRNumber: 450,
			MergeCommitSHA: "feedface", BoundIssue: &boundIssue, RecordedAt: taskRecordAsOf,
		})
	}); err != nil {
		t.Fatal(err)
	}
	run = readRun()
	if run.Publication == nil || run.Publication.Completion != nil {
		t.Fatalf("publication = %+v, want it with no completion", run.Publication)
	}
	index := slices.IndexFunc(run.Errors, func(e taskRecordRunError) bool { return e.Section == taskRecordRunCompletion })
	if index < 0 || run.Errors[index].Kind != taskRecordErrorIntegrity {
		t.Fatalf("errors = %+v, want an integrity error on the completion", run.Errors)
	}
}

func putClosureCheckpoint(
	t *testing.T, st *store.Store, runID domain.RunID, publication domain.InvocationID, kind, payload string,
) {
	t.Helper()
	key := "production-closure/" + string(runID) + "/" + string(publication)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, _, err := tx.RecordInbox(t.Context(), key, kind, []byte(payload))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func closureCheckpointJSON(runID domain.RunID, publication domain.InvocationID, proposal string) string {
	return `{"version":"1","run_id":"` + string(runID) + `","publication_id":"` + string(publication) + `"` + proposal + `}`
}

func seedClosureRecordRun(
	t *testing.T, st *store.Store, runID domain.RunID, provenance domain.ClosureProvenance,
) (domain.ResolvedPolicy, domain.ClosableSource) {
	t.Helper()
	ctx := t.Context()
	const projectID, repo, repositoryID = domain.ProjectID("project-closure"), "owner/closure", int64(4242)
	policy, err := domain.NewResolvedPolicy(runID, []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	source := domain.ClosableSource{
		Present: true, Provenance: provenance, Repo: repo, RepositoryID: repositoryID,
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{ID: projectID, Repo: repo, RepositoryID: repositoryID}); err != nil {
			return err
		}
		var taskID domain.TaskID
		if provenance == domain.ClosureProvenanceVerified {
			source.IssueNumber = 117
			task, err := tx.GetOrCreateTask(ctx, projectID, domain.SpecificationSource{
				Kind: domain.SpecificationSourceIssueSubject,
				IssueSubject: &domain.IssueSubjectRef{
					Repo: repo, RepositoryID: repositoryID, IssueNumber: source.IssueNumber,
				},
			})
			if err != nil {
				return err
			}
			taskID = task.ID
		}
		if err := tx.PutRun(ctx, domain.Run{
			ID: runID, ProjectID: projectID, TaskID: taskID,
			SpecDigest: "sha256:spec", PolicyDigest: policy.Digest, Stages: []domain.Stage{},
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged, DeclaredPaths: domain.CanonicalDeclaredPaths(policy),
		}, runID, projectID, proposalSeedAt.Add(-time.Hour))
		if err != nil {
			return err
		}
		return tx.RecordWorkUnitDeclaration(ctx, declaration)
	}); err != nil {
		t.Fatalf("seed closure run: %v", err)
	}
	return policy, source
}

func allocateClosureInstance(
	t *testing.T, st *store.Store, policy domain.ResolvedPolicy, source domain.ClosableSource,
	origin domain.ClosureFlagOrigin,
) domain.ProposalInstanceID {
	t.Helper()
	ctx := t.Context()
	proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle: domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID)),
		Source:        source,
		ProposedTarget: domain.IssueSubjectRef{
			Repo: source.Repo, RepositoryID: source.RepositoryID, IssueNumber: 9,
		},
		Origin: origin, Resolves: true,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.ProposalInstance
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "closure-record"},
			domain.ProposalBatchID("batch-closure-record"), proposal, proposalSeedAt)
		return err
	}); err != nil {
		t.Fatalf("allocate closure instance: %v", err)
	}
	return instance.ID
}

func TestTaskRecordReportsClosure(t *testing.T) {
	t.Parallel()
	const kind = "production_closure_checkpoint"
	verified, recommended := domain.ClosureProvenanceVerified, domain.ClosureProvenanceRecommended
	for _, tc := range []struct {
		label, kind string
		provenance  domain.ClosureProvenance
		origin      domain.ClosureFlagOrigin
		reason      string
		missing     bool
		want        string
	}{
		{label: "no answer yet", provenance: verified, want: "null"},
		{
			label: "fallback with a cause", kind: kind, provenance: verified,
			origin: domain.ClosureFlagOriginDaemonFallback, reason: "resolve author input failed: read source issue text",
			want: `{"origin":"daemon_fallback","provenance":"verified","fallback_cause":"resolve author input failed: read source issue text"}`,
		},
		{
			label: "fallback recorded before causes", kind: kind, provenance: recommended,
			origin: domain.ClosureFlagOriginDaemonFallback,
			want:   `{"origin":"daemon_fallback","provenance":"recommended","fallback_cause":null}`,
		},
		{
			label: "propose site answer", kind: kind, provenance: recommended,
			origin: domain.ClosureFlagOriginProposeSite,
			want:   `{"origin":"propose_site","provenance":"recommended","fallback_cause":null}`,
		},
		{
			label: "default policy close over a verified source", kind: kind, provenance: verified,
			origin: domain.ClosureFlagOriginPolicyDefault,
			want:   `{"origin":"policy_default","provenance":"verified","fallback_cause":null}`,
		},
		{
			label: "default policy close over a recommended source", kind: kind, provenance: recommended,
			origin: domain.ClosureFlagOriginPolicyDefault,
			want:   `{"origin":"policy_default","provenance":"recommended","fallback_cause":null}`,
		},
		{
			label: "no proposal made", kind: kind, provenance: verified,
			want: `{"origin":null,"provenance":null,"fallback_cause":null}`,
		},
		{
			label: "instance the store has no row for", kind: kind, provenance: verified,
			origin: domain.ClosureFlagOriginPolicyDefault, missing: true,
		},
		{label: "unreadable row", kind: "not_a_closure_checkpoint", provenance: verified},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			st := schedTestStore(t)
			ctx := t.Context()
			runID := domain.RunID("run-closure")
			policy, source := seedClosureRecordRun(t, st, runID, tc.provenance)
			if tc.kind != "" {
				proposal := `,"has_proposal":false`
				if tc.origin != "" {
					instanceID := domain.ProposalInstanceID("proposal-missing")
					if !tc.missing {
						instanceID = allocateClosureInstance(t, st, policy, source, tc.origin)
					}
					proposal = fmt.Sprintf(`,"has_proposal":true,"instance_id":%q,"origin":%q`, instanceID, tc.origin)
					if tc.reason != "" {
						proposal += fmt.Sprintf(`,"reason":%q`, tc.reason)
					}
				}
				publication := domain.ProductionPublicationInvocationID(runID)
				putClosureCheckpoint(t, st, runID, publication, tc.kind, closureCheckpointJSON(runID, publication, proposal))
			}
			var run taskRecordRun
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				run = readTaskRecordRun(ctx, tx, runID)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			sections := runErrorSections(run)
			if run.ClosureCards == nil {
				t.Fatalf("closure cards = %v, errors = %+v; want them read", run.ClosureCards, run.Errors)
			}
			if tc.want == "" {
				if !slices.Equal(sections, []taskRecordRunSection{taskRecordRunClosure}) ||
					run.Errors[0].Kind != taskRecordErrorIntegrity || run.Closure != nil {
					t.Fatalf("closure = %+v, errors = %+v; want an integrity error on the closure alone", run.Closure, run.Errors)
				}
				return
			}
			if len(sections) != 0 {
				t.Fatalf("errors = %+v", run.Errors)
			}
			if got := string(mustJSON(t, run.Closure)); got != tc.want {
				t.Fatalf("closure = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestTaskRecordClosureFollowsPublishedCycle(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	ctx := t.Context()
	item := reentryReadyItem(t, st, "run-record-closure-cycle")
	runID := *item.Subject.RunID
	first := domain.ProductionPublicationInvocationID(runID)
	putClosureCheckpoint(t, st, runID, first, "production_closure_checkpoint",
		closureCheckpointJSON(runID, first, `,"has_proposal":false`))
	readClosure := func() *taskRecordClosure {
		t.Helper()
		var run taskRecordRun
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			run = readTaskRecordRun(ctx, tx, runID)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(runErrorSections(run), taskRecordRunClosure) {
			t.Fatalf("errors = %+v", run.Errors)
		}
		return run.Closure
	}
	if got, want := string(mustJSON(t, readClosure())),
		`{"origin":null,"provenance":null,"fallback_cause":null}`; got != want {
		t.Fatalf("closure of the first publication = %s, want %s", got, want)
	}
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler := externalReentryReconciler(st, staticReview(externalReentryActivity()))
	reconcileClean(t, &reconciler, "start cycle")
	successor, queued := readReentry(t, st, runID)
	if successor == nil || !queued {
		t.Fatal("external review cycle was not queued")
	}
	putClosureCheckpoint(t, st, runID, successor.PublicationID(), "production_closure_checkpoint",
		closureCheckpointJSON(runID, successor.PublicationID(), `,"has_proposal":true,"instance_id":"proposal-2","origin":"propose_site"`))
	if got, want := string(mustJSON(t, readClosure())),
		`{"origin":null,"provenance":null,"fallback_cause":null}`; got != want {
		t.Fatalf("closure with an unpublished successor = %s, want the published cycle's %s", got, want)
	}
}

func TestTaskRecordConcludesConfirmedStop(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	ctx := t.Context()
	id, admission, _ := fixtureRunningRun(t, st)
	before := readRecord(t, st, id).Runs
	state, err := st.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		receipt, _, err := tx.StopTask(ctx, domain.StopTaskRequest{
			CommandID: "stop", DeviceID: "device", TaskID: id, ProjectID: "freeside",
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, taskRecordAsOf)
		if err != nil {
			return err
		}
		c := receipt.Cancellation
		_, err = tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "confirmed", RequestID: c.RequestID, State: domain.TaskCancellationConfirmed,
			TargetDigest: c.TargetDigest, EvidenceDigest: c.TargetDigest, RecordedAt: taskRecordAsOf,
		})
		return err
	}); err != nil {
		t.Fatalf("stop and confirm: %v", err)
	}
	after := readRecord(t, st, id).Runs
	if len(after) != len(before) || len(after) < 2 {
		t.Fatalf("runs = %d after the stop, %d before; want the fixture's replaced and running runs", len(after), len(before))
	}
	for i, run := range after {
		want := before[i].Conclusion
		if run.RunID == admission.RunID {
			want = &taskRecordConclusion{Outcome: domain.RunOutcomeStopped, Final: true}
		}
		got := run.Conclusion
		if len(run.Errors) != 0 || got == nil || want == nil || got.Outcome != want.Outcome || got.Final != want.Final ||
			!equalPointers(got.HoldReason, want.HoldReason) || !equalPointers(got.TerminalStatus, want.TerminalStatus) {
			t.Errorf("run %s: conclusion = %+v (errors %+v), want %+v", run.RunID, got, run.Errors, want)
			continue
		}
		_, followed, err := observedb.Borrow(st).ObserveConclusion(ctx, run.RunID)
		if err != nil || followed.Outcome != got.Outcome || followed.Final != got.Final {
			t.Errorf("run %s: follow = %+v (%v), record = %+v", run.RunID, followed, err, got)
		}
	}
}

func TestTaskRecordWallSecondsFollowTimelineClocks(t *testing.T) {
	t.Parallel()
	at := func(seconds int) *time.Time { return new(taskRecordAsOf.Add(time.Duration(seconds) * time.Second)) }
	timeline := signet.TaskTimeline{Sections: []signet.TaskTimelineSection{{Runs: []signet.TaskTimelineRun{{
		RunID: "run-1",
		Clocks: &domain.RunClocks{ActiveIntervals: []domain.RunActiveInterval{
			{InvocationID: "inv-missing", StartedAt: *at(0), EndedAt: at(90)},
			{InvocationID: "inv-missing", StartedAt: *at(100), EndedAt: at(130)},
			{InvocationID: "inv-working", StartedAt: *at(140), EndedAt: nil},
		}},
	}}}}}
	usage := func(ids ...domain.InvocationID) []taskRecordInvocationUsage {
		entries := []taskRecordInvocationUsage{}
		for _, id := range ids {
			entries = append(entries, taskRecordInvocationUsage{
				InvocationID: id, Coverage: domain.UsageCoverageMissing, Tokens: []domain.UsageTotal{},
			})
		}
		return entries
	}
	runs := []taskRecordRun{
		{RunID: "run-1", Usage: usage("inv-missing", "inv-working", "inv-unstarted")},
		{RunID: "run-absent", Usage: usage("inv-other")},
	}
	fillTaskRecordWallSeconds(timeline, runs)
	got := map[domain.InvocationID]*int64{}
	for _, run := range runs {
		for _, entry := range run.Usage {
			got[entry.InvocationID] = entry.WallSeconds
		}
	}
	if got["inv-missing"] == nil || *got["inv-missing"] != 120 {
		t.Fatalf("inv-missing wall_seconds = %v, want 120", got["inv-missing"])
	}
	for _, id := range []domain.InvocationID{"inv-working", "inv-unstarted", "inv-other"} {
		if got[id] != nil {
			t.Errorf("%s wall_seconds = %d, want null", id, *got[id])
		}
	}
}

func TestProjectTaskRecordVerificationsPairsStartsWithResultsInFirstAppearanceOrder(t *testing.T) {
	t.Parallel()
	at := func(minutes int) time.Time { return taskRecordAsOf.Add(time.Duration(minutes) * time.Minute) }
	milestone := func(kind domain.RunMilestoneKind, invocation domain.InvocationID, minutes int) domain.RunMilestone {
		return domain.RunMilestone{Kind: kind, InvocationID: &invocation, RecordedAt: at(minutes)}
	}
	got := projectTaskRecordVerifications([]domain.RunMilestone{
		milestone(domain.MilestoneVerificationFailed, "verify-refused", 1),
		milestone(domain.MilestoneVerificationStarted, "verify-passed", 2),
		milestone(domain.MilestoneInvocationStarted, "writer", 3),
		milestone(domain.MilestoneVerificationStarted, "verify-running", 4),
		milestone(domain.MilestoneVerificationPassed, "verify-passed", 5),
	})
	want := []taskRecordVerification{
		{InvocationID: "verify-refused", FinishedAt: new(at(1)), Result: new(domain.VerificationFailed)},
		{InvocationID: "verify-passed", StartedAt: new(at(2)), FinishedAt: new(at(5)), Result: new(domain.VerificationPassed)},
		{InvocationID: "verify-running", StartedAt: new(at(4))},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("verifications = %s, want %s", mustJSON(t, got), mustJSON(t, want))
	}
	if got := projectTaskRecordVerifications(nil); got == nil || len(got) != 0 {
		t.Fatalf("verifications of a run that never verified = %v, want an empty list", got)
	}
}

func TestTaskRecordHasErrorKindSeesSectionsItemsRunsAndClosureCards(t *testing.T) {
	t.Parallel()
	unapproved := &taskRecordError{Kind: taskRecordErrorUnapprovedRecipe, Message: "recipe not approved"}
	for name, record := range map[string]taskRecord{
		"task section":       {TaskError: unapproved},
		"timeline section":   {TimelineError: unapproved},
		"items section":      {ItemsError: unapproved},
		"task lines section": {TaskLinesError: unapproved},
		"writer class":       {WriterClassError: unapproved},
		"slot verification":  {SlotVerificationError: unapproved},
		"item":               {Items: []taskRecordItem{{ID: "item", Error: unapproved}}},
		"run":                {Runs: []taskRecordRun{{Errors: []taskRecordRunError{{Kind: taskRecordErrorUnapprovedRecipe}}}}},
		"closure card":       {Runs: []taskRecordRun{{ClosureCards: []proposalCard{{ItemID: "card", Error: unapproved}}}}},
	} {
		if !record.hasErrorKind(taskRecordErrorUnapprovedRecipe) {
			t.Errorf("%s: an unapproved-recipe error is not reported", name)
		}
		if record.hasErrorKind(taskRecordErrorIntegrity) {
			t.Errorf("%s: reports an integrity error it does not hold", name)
		}
	}
}

func TestTaskRecordKeepsVerificationsPastAFailedStatusCheck(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	id, admission, observed := fixtureRunningRun(t, st)
	failed := domain.ObservedStatusFailed
	verifier := domain.InvocationID("verify-kept")
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
			RunID: admission.RunID, Kind: domain.MilestoneVerificationStarted,
			InvocationID: &verifier, RecordedAt: observed.ObservedAt,
		}); err != nil {
			return err
		}
		return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
			RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &admission.InvocationID, Terminal: &failed,
			RecordedAt: observed.ObservedAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	record := readRecord(t, st, id)
	run := record.Runs[len(record.Runs)-1]
	if !slices.Equal(runErrorSections(run), []taskRecordRunSection{taskRecordRunObservation}) {
		t.Fatalf("run errors = %+v, want the observation section alone", run.Errors)
	}
	if len(run.Verifications) != 1 || run.Verifications[0].InvocationID != verifier {
		t.Fatalf("verifications = %+v, want the started verification", run.Verifications)
	}
}
