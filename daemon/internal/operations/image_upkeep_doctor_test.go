package operations_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestDoctorConcludesEveryLeftoverImageUpkeepCard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	attention := signet.NewService(storetest.Open(t, t.TempDir()+"/freeside.db", store.Options{}))
	cards := map[domain.ItemID]domain.ProjectID{
		"system-health-doctor-image_upkeep_host_fault-1": "project-a",
		"system-health-doctor-image_upkeep_host_fault-2": "project-b",
		"system-health-doctor-project_not_ready-3":       "project-a",
	}
	for id, project := range cards {
		posture := domain.HealthPostureAdvisory
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: id, ProjectID: project, Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh, Reason: "seeded",
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic: &domain.HealthDiagnostic{
				Code: "seeded", Impairs: domain.ImpairedCapabilityUnattendedAdmission,
			},
			InterruptionClass: domain.InterruptionExceptional, Posture: &posture,
			ItemVersion: 1, Status: domain.StatusOpen,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := attention.PutItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	if err := (operations.Doctor{Attention: attention, Now: time.Now}).ConcludeImageUpkeep(ctx); err != nil {
		t.Fatal(err)
	}
	snapshots, err := attention.ListAttentionItems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	open := map[domain.ItemID]domain.ProjectID{}
	for _, snapshot := range snapshots {
		if snapshot.Item.Status == domain.StatusOpen {
			open[snapshot.Item.ID] = snapshot.Item.ProjectID
		}
	}
	want := map[domain.ItemID]domain.ProjectID{"system-health-doctor-project_not_ready-3": "project-a"}
	if !maps.Equal(open, want) {
		t.Fatalf("open cards = %v, want only the other check's", open)
	}
}
