package daemoncompose

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestBindManualProjectsKeepsAZeroRepositoryForAnUnboundProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freesided.db"), store.Options{})
	registered, err := domain.NewProject("proj-bound", "owner/repo", 77)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.RegisterProject(ctx, registered) }); err != nil {
		t.Fatal(err)
	}
	bound, err := bindManualProjects(ctx, st, map[domain.ProjectID]engine.ManualInitiator{
		"proj-unbound": {}, "proj-bound": {},
	})
	if err != nil {
		t.Fatalf("bindManualProjects: %v", err)
	}
	want := []boundManualProject{{ID: "proj-bound", RepositoryID: 77}, {ID: "proj-unbound"}}
	if !reflect.DeepEqual(bound, want) {
		t.Fatalf("bound = %+v, want %+v", bound, want)
	}
}
