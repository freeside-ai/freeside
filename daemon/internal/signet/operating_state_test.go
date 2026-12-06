package signet_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func seedHealthItem(t *testing.T, f fixture, id domain.ItemID) domain.AttentionItem {
	t.Helper()
	posture := domain.HealthPostureBlocking
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: "proj-1",
		Subject:           domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:              domain.AttentionSystemHealth,
		Priority:          domain.PriorityNormal,
		Reason:            "unattended execution admitted under the backup-encryption waiver",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionStopUnattended},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Posture:           &posture,
		Status:            domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	if err := f.service.PutItem(context.Background(), item); err != nil {
		t.Fatalf("seed health item: %v", err)
	}
	return item
}

func commandOn(item domain.AttentionItem, commandID string, action domain.Action) signet.ClientCommand {
	return signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: 1,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, Action: action, ItemVersion: item.ItemVersion,
			PRHeadSHA: item.PRHeadSHA, ArtifactDigests: item.ArtifactDigests,
		},
	}
}

func latestTransition(t *testing.T, s *store.Store) (domain.UnattendedOperationTransition, bool) {
	t.Helper()
	ctx := context.Background()
	var (
		tr    domain.UnattendedOperationTransition
		found bool
	)
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		tr, found, err = tx.LatestUnattendedOperationTransition(ctx)
		return err
	}); err != nil {
		t.Fatalf("LatestUnattendedOperationTransition: %v", err)
	}
	return tr, found
}

func TestSubmitStopRejectsRevokedDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	health := seedHealthItem(t, f, "health-1")

	revoked := f.device
	revoked.Status = domain.DeviceRevoked
	revokedAt := *f.now
	revoked.RevokedAt = &revokedAt
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, revoked)
	}); err != nil {
		t.Fatalf("revoke device: %v", err)
	}

	if _, err := f.service.Submit(ctx, commandOn(health, "cmd-stop", domain.ActionStopUnattended)); !errors.Is(err, signet.ErrDeviceNotActive) {
		t.Fatalf("stop from revoked device = %v, want ErrDeviceNotActive", err)
	}
	if _, found := latestTransition(t, f.store); found {
		t.Error("a refused stop recorded a transition")
	}
}
