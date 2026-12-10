package signet_test

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRevisionReportsEachServedProjectsBoundRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	project, err := domain.NewProject("project-bound", "owner/repo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RegisterProject(ctx, project)
	}); err != nil {
		t.Fatalf("RegisterProject: %v", err)
	}
	service := signet.NewService(f.store, signet.WithServedProjects([]domain.ProjectID{"project-bound", "project-unbound"}))

	revision, err := service.Revision(ctx)
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}
	repos := map[domain.ProjectID]*string{}
	for _, configured := range revision.Projects {
		repos[configured.ProjectID] = configured.Repo
	}
	if bound := repos["project-bound"]; bound == nil || *bound != "owner/repo" {
		t.Errorf("bound project repo = %v, want owner/repo", bound)
	}
	if unbound, listed := repos["project-unbound"]; !listed || unbound != nil {
		t.Errorf("unbound project repo = %v (listed %t), want listed with null", unbound, listed)
	}
}
