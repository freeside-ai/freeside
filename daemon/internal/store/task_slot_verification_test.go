package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestTaskSlotVerification sets a task's setting, replaces it, reads it back,
// and clears it, and refuses a task that doesn't exist and one whose project
// has no project image.
func TestTaskSlotVerification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	set := func(task domain.TaskID, setBy string) error {
		return s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SetTaskSlotVerification(ctx, domain.TaskSlotVerification{
				TaskID: task, SetBy: setBy, SetAt: taskWriterClassSetAt,
			})
		})
	}
	clear := func(task domain.TaskID) (removed bool, err error) {
		err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			removed, err = tx.ClearTaskSlotVerification(ctx, task)
			return err
		})
		return removed, err
	}
	requireStored := func(want *domain.TaskSlotVerification) {
		t.Helper()
		var got *domain.TaskSlotVerification
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, err = tx.TaskSlotVerification(ctx, taskID)
			return err
		}); err != nil || (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("stored %+v, %v; want %+v", got, err, want)
		}
	}

	requireStored(nil)
	for _, setBy := range []string{"cli:operator", "cli:other"} {
		if err := set(taskID, setBy); err != nil {
			t.Fatal(err)
		}
		requireStored(&domain.TaskSlotVerification{TaskID: taskID, SetBy: setBy, SetAt: taskWriterClassSetAt})
	}
	for _, want := range []bool{true, false} {
		if removed, err := clear(taskID); err != nil || removed != want {
			t.Fatalf("clear removed %t, %v; want %t", removed, err, want)
		}
	}
	requireStored(nil)

	if err := set("task-missing", "cli:operator"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("set on a missing task: %v, want ErrNotFound", err)
	}
	if _, err := clear("task-missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("clear on a missing task: %v, want ErrNotFound", err)
	}
	if err := set(taskID, ""); err == nil {
		t.Fatal("a setting with no setter was stored")
	}
	binding := `{"repository":"acme/widgets","repository_id":42,"commit_sha":"` + hex64[:40] +
		`","recipe_digest":"sha256:` + hex64 + `"}`
	if _, err := appendProjectSettings(t, s, "project", domain.ProjectSectionRecipeBinding, binding); err != nil {
		t.Fatal(err)
	}
	if err := set(taskID, "cli:operator"); !errors.Is(err, domain.ErrSlotVerificationWithoutProjectImage) {
		t.Fatalf("set on a no-image project's task: %v, want ErrSlotVerificationWithoutProjectImage", err)
	}
	requireStored(nil)
}
