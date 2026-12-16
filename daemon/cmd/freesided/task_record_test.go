package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var taskRecordAsOf = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

const fixtureActiveRunID = "run-freeside-656"

func TestInspectTaskPreservesPullClosure(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		record := projectTaskRecordTask(domain.Task{Cancellation: &domain.TaskCancellation{ClosedPRMerged: &merged}})
		if got := record.Cancellation.ClosedPRMerged; got == nil || *got != merged {
			t.Fatalf("inspection lost the closure reason for merged=%t", merged)
		}
	}
}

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
