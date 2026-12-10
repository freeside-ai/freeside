package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func runTaskExecutionMode(t *testing.T, ctx context.Context, args ...string) (taskExecutionModeResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runTaskExecutionModeCommand(ctx, args, &stdout, io.Discard)
	var result taskExecutionModeResult
	if err == nil {
		if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", stdout.String(), decodeErr)
		}
	}
	return result, err
}

func taskRecordExecutionModeAt(t *testing.T, dbPath string, task domain.TaskID) (*taskRecordExecutionMode, *taskRecordError) {
	t.Helper()
	st, err := store.Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var record taskRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, err = readTaskRecord(t.Context(), tx, task, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record.ExecutionMode, record.ExecutionModeError
}

func TestTaskExecutionModeCommandSetsAndClears(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	run := seedReviewedRun(t, st, "run-execution-mode")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	task := string(run.TaskID)
	if shown, shownErr := taskRecordExecutionModeAt(t, dbPath, run.TaskID); shown != nil || shownErr != nil {
		t.Fatalf("record before any set: %+v, %+v", shown, shownErr)
	}

	set, err := runTaskExecutionMode(t, t.Context(), "-db", dbPath, "-task", task, "-mode", "ward")
	if err != nil {
		t.Fatal(err)
	}
	if set.TaskID != run.TaskID || set.ExecutionMode == nil || set.ExecutionMode.Mode != domain.ExecutionModeWard ||
		!strings.HasPrefix(set.ExecutionMode.SetBy, "cli:") || set.Removed {
		t.Fatalf("set = %+v", set)
	}
	shown, shownErr := taskRecordExecutionModeAt(t, dbPath, run.TaskID)
	if shownErr != nil || shown == nil || shown.Mode != domain.ExecutionModeWard ||
		shown.SetBy != set.ExecutionMode.SetBy || !shown.SetAt.Equal(set.ExecutionMode.SetAt) {
		t.Fatalf("record after set: %+v, %+v; want %+v", shown, shownErr, set.ExecutionMode)
	}

	for _, want := range []bool{true, false} {
		cleared, err := runTaskExecutionMode(t, t.Context(), "-db", dbPath, "-task", task, "-clear")
		if err != nil {
			t.Fatal(err)
		}
		if cleared.ExecutionMode != nil || cleared.Removed != want {
			t.Fatalf("clear = %+v, want removed %t", cleared, want)
		}
	}
	if shown, shownErr := taskRecordExecutionModeAt(t, dbPath, run.TaskID); shown != nil || shownErr != nil {
		t.Fatalf("record after clear: %+v, %+v", shown, shownErr)
	}
}

func TestTaskExecutionModeCommandRefusals(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	task := string(seedReviewedRun(t, st, "run-execution-mode").TaskID)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		want error
	}{
		"cordoned mode": {[]string{"-db", dbPath, "-task", task, "-mode", "cordoned"}, domain.ErrTaskExecutionModeNotWard},
		"unknown mode":  {[]string{"-db", dbPath, "-task", task, "-mode", "warded"}, domain.ErrTaskExecutionModeNotWard},
		"missing task": {
			[]string{"-db", dbPath, "-task", "task-missing", "-mode", "ward"}, store.ErrNotFound,
		},
		"clear on a missing task": {[]string{"-db", dbPath, "-task", "task-missing", "-clear"}, store.ErrNotFound},
		"no db":                   {[]string{"-task", task, "-clear"}, nil},
		"no task":                 {[]string{"-db", dbPath, "-clear"}, nil},
		"neither mode nor clear":  {[]string{"-db", dbPath, "-task", task}, nil},
		"both mode and clear":     {[]string{"-db", dbPath, "-task", task, "-clear", "-mode", "ward"}, nil},
	} {
		_, err := runTaskExecutionMode(t, t.Context(), tc.args...)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
	if shown, shownErr := taskRecordExecutionModeAt(t, dbPath, domain.TaskID(task)); shown != nil || shownErr != nil {
		t.Fatalf("record after refusals: %+v, %+v", shown, shownErr)
	}
}
