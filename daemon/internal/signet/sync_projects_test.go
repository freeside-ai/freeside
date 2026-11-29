package signet_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// TestSyncServesConfiguredProjects checks the configured-project list in both
// bootstrap and heartbeat: project id order, bound repository display name vs
// unbound identifier fallback, inclusion of a project with no entities,
// parity with workflow_policy.projects, and exclusion of a formerly
// configured project after restart even when its tasks and binding remain.
func TestSyncServesConfiguredProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, t.TempDir()+"/signet.db", store.Options{})

	// Seed a bound project that has no entities, a bound project with a task
	// that a later start drops, and an onboarded project never configured for
	// manual submission.
	boundAlpha, err := domain.NewProject("alpha", "owner/alpha", 101)
	if err != nil {
		t.Fatal(err)
	}
	boundRetired, err := domain.NewProject("retired", "owner/retired", 102)
	if err != nil {
		t.Fatal(err)
	}
	onboardedOnly, err := domain.NewProject("onboarded-only", "owner/onboarded", 103)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, project := range []domain.Project{boundAlpha, boundRetired, onboardedOnly} {
			if err := tx.RegisterProject(ctx, project); err != nil {
				return err
			}
		}
		run := domain.Run{
			ID: "run-retired", ProjectID: boundRetired.ID,
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
		}
		if err := tx.AssignTask(ctx, &run, nil); err != nil {
			return err
		}
		return tx.PutRun(ctx, run)
	}); err != nil {
		t.Fatal(err)
	}

	// Pass projects unsorted to confirm canonical project-id ordering.
	first := signet.NewService(st, signet.WithServedProjects([]domain.ProjectID{"zeta", "retired", "alpha"}))
	bootstrap, err := first.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	heartbeat, err := first.Revision(ctx)
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}

	wantFirst := []signet.ConfiguredProject{
		{
			ProjectID:   "alpha",
			DisplayName: domain.DisplayName{Text: "owner/alpha", Source: domain.DisplayNameSourceName},
		},
		{
			ProjectID:   "retired",
			DisplayName: domain.DisplayName{Text: "owner/retired", Source: domain.DisplayNameSourceName},
		},
		{
			ProjectID:   "zeta",
			DisplayName: domain.DisplayName{Text: "zeta", Source: domain.DisplayNameSourceIdentifier},
		},
	}
	if !reflect.DeepEqual(bootstrap.Projects, wantFirst) {
		t.Fatalf("bootstrap projects = %+v, want %+v", bootstrap.Projects, wantFirst)
	}
	if !reflect.DeepEqual(heartbeat.Projects, bootstrap.Projects) {
		t.Fatalf("heartbeat projects = %+v, want bootstrap projects %+v", heartbeat.Projects, bootstrap.Projects)
	}
	if got := workflowPolicyProjectIDs(bootstrap.WorkflowPolicy); !reflect.DeepEqual(got, configuredProjectIDs(bootstrap.Projects)) {
		t.Fatalf("workflow_policy.projects ids = %v, want configured project ids %v", got, configuredProjectIDs(bootstrap.Projects))
	}

	// A new service built over the same store without "retired" drops it from
	// both bootstrap and heartbeat even though its task and binding remain,
	// and without moving the sync revision.
	restarted := signet.NewService(st, signet.WithServedProjects([]domain.ProjectID{"alpha", "zeta"}))
	afterBootstrap, err := restarted.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("restarted Bootstrap: %v", err)
	}
	afterHeartbeat, err := restarted.Revision(ctx)
	if err != nil {
		t.Fatalf("restarted Revision: %v", err)
	}
	wantAfter := []signet.ConfiguredProject{wantFirst[0], wantFirst[2]}
	if !reflect.DeepEqual(afterBootstrap.Projects, wantAfter) {
		t.Fatalf("restarted bootstrap projects = %+v, want %+v", afterBootstrap.Projects, wantAfter)
	}
	if !reflect.DeepEqual(afterHeartbeat.Projects, afterBootstrap.Projects) {
		t.Fatalf("restarted heartbeat projects = %+v, want %+v", afterHeartbeat.Projects, afterBootstrap.Projects)
	}
	if afterHeartbeat.SyncEpoch != heartbeat.SyncEpoch || afterHeartbeat.Revision != heartbeat.Revision {
		t.Fatalf("restart moved sync state from %s/%d to %s/%d",
			heartbeat.SyncEpoch, heartbeat.Revision, afterHeartbeat.SyncEpoch, afterHeartbeat.Revision)
	}
	if got := workflowPolicyProjectIDs(afterBootstrap.WorkflowPolicy); !reflect.DeepEqual(got, configuredProjectIDs(afterBootstrap.Projects)) {
		t.Fatalf("restarted workflow_policy.projects ids = %v, want %v", got, configuredProjectIDs(afterBootstrap.Projects))
	}
}

// TestSyncEncodesEmptyConfiguredProjectsAsArray checks that a daemon with no
// served projects emits `"projects":[]` rather than null or an absent field.
func TestSyncEncodesEmptyConfiguredProjectsAsArray(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service := signet.NewService(storetest.Open(t, t.TempDir()+"/signet.db", store.Options{}))

	bootstrap, err := service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	heartbeat, err := service.Revision(ctx)
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}
	encodedBootstrap, err := json.Marshal(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	encodedHeartbeat, err := json.Marshal(heartbeat)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encodedBootstrap), `"projects":[]`) {
		t.Fatalf("bootstrap JSON lacks empty projects array: %s", encodedBootstrap)
	}
	if !strings.Contains(string(encodedHeartbeat), `"projects":[]`) {
		t.Fatalf("heartbeat JSON lacks empty projects array: %s", encodedHeartbeat)
	}
}

func configuredProjectIDs(projects []signet.ConfiguredProject) []domain.ProjectID {
	ids := make([]domain.ProjectID, 0, len(projects))
	for _, project := range projects {
		ids = append(ids, project.ProjectID)
	}
	return ids
}

func workflowPolicyProjectIDs(policy signet.WorkflowPolicySnapshot) []domain.ProjectID {
	ids := make([]domain.ProjectID, 0, len(policy.Projects))
	for _, project := range policy.Projects {
		ids = append(ids, project.ProjectID)
	}
	return ids
}
