package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var taskExecutionModeSetAt = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func readTaskExecutionMode(t *testing.T, s *store.Store, task domain.TaskID) (*domain.TaskExecutionMode, error) {
	t.Helper()
	var got *domain.TaskExecutionMode
	err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		got, err = tx.TaskExecutionMode(context.Background(), task)
		return err
	})
	return got, err
}

func TestTaskExecutionModeSetsReadsAndClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	if got, err := readTaskExecutionMode(t, s, taskID); err != nil || got != nil {
		t.Fatalf("before any set: %+v, %v; want nil, nil", got, err)
	}
	requirement := domain.TaskExecutionMode{
		TaskID: taskID, Mode: domain.ExecutionModeWard, SetBy: "cli:operator", SetAt: taskExecutionModeSetAt,
	}
	for _, setBy := range []string{"cli:operator", "cli:other"} {
		requirement.SetBy = setBy
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SetTaskExecutionMode(ctx, requirement)
		}); err != nil {
			t.Fatal(err)
		}
		got, err := readTaskExecutionMode(t, s, taskID)
		if err != nil || got == nil || *got != requirement {
			t.Fatalf("after set by %s: %+v, %v; want %+v", setBy, got, err, requirement)
		}
	}
	for _, want := range []bool{true, false} {
		var removed bool
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			removed, err = tx.ClearTaskExecutionMode(ctx, taskID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if removed != want {
			t.Fatalf("clear removed %t, want %t", removed, want)
		}
	}
	if got, err := readTaskExecutionMode(t, s, taskID); err != nil || got != nil {
		t.Fatalf("after clear: %+v, %v; want nil, nil", got, err)
	}
}

func TestTaskExecutionModeRefusesAMissingTaskAndAnotherMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	missing := domain.TaskExecutionMode{
		TaskID: "task-missing", Mode: domain.ExecutionModeWard, SetBy: "cli:operator", SetAt: taskExecutionModeSetAt,
	}
	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.SetTaskExecutionMode(ctx, missing) })
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("set on a missing task: %v, want ErrNotFound", err)
	}
	err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.ClearTaskExecutionMode(ctx, "task-missing")
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("clear on a missing task: %v, want ErrNotFound", err)
	}
	cordoned := missing
	cordoned.TaskID, cordoned.Mode = taskID, domain.ExecutionModeCordoned
	err = s.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.SetTaskExecutionMode(ctx, cordoned) })
	if !errors.Is(err, domain.ErrTaskExecutionModeNotWard) {
		t.Fatalf("set naming cordoned mode: %v, want ErrTaskExecutionModeNotWard", err)
	}
}

func TestTaskExecutionModeRefusesATaskOfAProjectWithNoImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	binding := `{"repository":"acme/widgets","repository_id":42,"commit_sha":"` + hex64[:40] +
		`","recipe_digest":"sha256:` + hex64 + `"}`
	if _, err := appendProjectSettings(t, s, "project", domain.ProjectSectionRecipeBinding, binding); err != nil {
		t.Fatal(err)
	}
	requirement := domain.TaskExecutionMode{
		TaskID: taskID, Mode: domain.ExecutionModeWard, SetBy: "cli:operator", SetAt: taskExecutionModeSetAt,
	}
	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.SetTaskExecutionMode(ctx, requirement) })
	if !errors.Is(err, domain.ErrWardModeWithoutProjectImage) {
		t.Fatalf("set on a no-image project's task: %v, want ErrWardModeWithoutProjectImage", err)
	}
}

func TestTaskExecutionModeReadFailsOnAStoredRowNamingAnotherMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	s := openStoreAt(t, path, store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.SetTaskExecutionMode(ctx, domain.TaskExecutionMode{
			TaskID: taskID, Mode: domain.ExecutionModeWard, SetBy: "cli:operator", SetAt: taskExecutionModeSetAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `UPDATE task_execution_modes SET mode = 'cordoned'`); err != nil {
		t.Fatal(err)
	}
	if _, err := readTaskExecutionMode(t, s, taskID); !errors.Is(err, domain.ErrTaskExecutionModeNotWard) {
		t.Fatalf("read after rewrite: %v, want ErrTaskExecutionModeNotWard", err)
	}
}
