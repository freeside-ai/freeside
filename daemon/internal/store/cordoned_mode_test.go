package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestProjectCordonedModeKeepsTheMoveAgainstLaterWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	const project = domain.ProjectID("project-alpha")
	read := func() (domain.ProjectCordonedMode, bool) {
		t.Helper()
		var (
			got   domain.ProjectCordonedMode
			found bool
		)
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, found, err = tx.ProjectCordonedMode(ctx, project)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got, found
	}
	record := func(mode domain.ProjectCordonedMode) {
		t.Helper()
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordProjectCordonedMode(ctx, mode)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, found := read(); found {
		t.Fatal("a project with no evaluation has a cordoned mode record")
	}
	waiting := domain.ProjectCordonedMode{ProjectID: project, WaitingOn: "the reviewer's cordoned launch"}
	record(waiting)
	if got, _ := read(); got.Moved() || got.WaitingOn != waiting.WaitingOn {
		t.Fatalf("after a wait: %+v", got)
	}
	movedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	record(domain.ProjectCordonedMode{ProjectID: project, MovedAt: &movedAt})
	record(domain.ProjectCordonedMode{ProjectID: project, WaitingOn: "a lapsed proof"})
	later := movedAt.Add(time.Hour)
	record(domain.ProjectCordonedMode{ProjectID: project, MovedAt: &later})
	got, _ := read()
	if !got.Moved() || !got.MovedAt.Equal(movedAt) || got.WaitingOn != "" {
		t.Fatalf("after writes that follow the move: %+v; want moved at %s", got, movedAt)
	}
}
