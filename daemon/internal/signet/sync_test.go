package signet_test

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestBootstrapProjectsOneTransactionalSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedSyncResources(t, f)

	bootstrap, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if len(bootstrap.AttentionItems) != 1 || len(bootstrap.AttentionDeliveries) != 1 ||
		len(bootstrap.Runs) != 1 || len(bootstrap.Conversations) != 1 {
		t.Fatalf("bootstrap collection sizes = %d/%d/%d/%d, want 1/1/1/1",
			len(bootstrap.AttentionItems), len(bootstrap.AttentionDeliveries),
			len(bootstrap.Runs), len(bootstrap.Conversations))
	}
	for name, snapshot := range map[string]struct {
		entityVersion int64
		asOfRevision  int64
	}{
		"item":         {bootstrap.AttentionItems[0].EntityVersion, bootstrap.AttentionItems[0].AsOfRevision},
		"delivery":     {bootstrap.AttentionDeliveries[0].EntityVersion, bootstrap.AttentionDeliveries[0].AsOfRevision},
		"run":          {bootstrap.Runs[0].EntityVersion, bootstrap.Runs[0].AsOfRevision},
		"conversation": {bootstrap.Conversations[0].EntityVersion, bootstrap.Conversations[0].AsOfRevision},
	} {
		if snapshot.entityVersion < 1 || snapshot.asOfRevision < 1 || snapshot.asOfRevision > bootstrap.Revision {
			t.Errorf("%s metadata = v%d/r%d outside bootstrap revision %d",
				name, snapshot.entityVersion, snapshot.asOfRevision, bootstrap.Revision)
		}
	}
}

func seedSyncResources(t *testing.T, f fixture) {
	t.Helper()
	ctx := context.Background()
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	run := domain.Run{
		ID: "run-1", ProjectID: "proj-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{ID: "stage-1", RunID: "run-1", Name: "implementation"}},
	}
	conversation := domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle}
	delivery := domain.AttentionDelivery{
		ItemID: f.item.ID, DeviceID: "device-1", Channel: "ntfy", Attempt: 1,
		SubmittedAt: ts, Status: domain.DeliverySubmitted,
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.PutConversation(ctx, conversation); err != nil {
			return err
		}
		return tx.PutAttentionDelivery(ctx, delivery)
	}); err != nil {
		t.Fatalf("seed sync resources: %v", err)
	}
}
