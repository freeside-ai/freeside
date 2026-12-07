package signet_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var itemActions = []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss}

func registerAndDerive(t *testing.T, f fixture, deviceID domain.DeviceID, actions []domain.Action) domain.DecisionActionSurface {
	t.Helper()
	ctx := context.Background()
	if _, err := f.service.RegisterClientCapability(ctx, deviceID, actions); err != nil {
		t.Fatalf("RegisterClientCapability: %v", err)
	}
	surface, err := f.service.DeriveActionSurface(ctx, deviceID, f.item.ID)
	if err != nil {
		t.Fatalf("DeriveActionSurface: %v", err)
	}
	return surface
}

func TestDeriveActionSurfaceRequiresCapability(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := f.service.DeriveActionSurface(context.Background(), f.device.ID, f.item.ID)
	if !errors.Is(err, signet.ErrCapabilityNotRegistered) {
		t.Fatalf("DeriveActionSurface without contract = %v, want ErrCapabilityNotRegistered", err)
	}
}

func TestSubmitRejectsForeignActionSurface(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seedDevice(t, "device-2")
	foreign := registerAndDerive(t, f, "device-2", itemActions)
	if _, err := f.service.RegisterClientCapability(context.Background(), f.device.ID, itemActions); err != nil {
		t.Fatalf("register device-1: %v", err)
	}
	cmd := f.command("cmd-1", domain.ActionOpenPR)
	cmd.Payload.DecisionActionSurfaceDigest = &foreign.Digest
	if _, err := f.service.Submit(context.Background(), cmd); !errors.Is(err, signet.ErrActionSurfaceMismatch) {
		t.Fatalf("Submit with foreign surface = %v, want ErrActionSurfaceMismatch", err)
	}
}

func TestSubmitRejectsUnknownActionSurface(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.service.RegisterClientCapability(context.Background(), f.device.ID, itemActions); err != nil {
		t.Fatalf("register: %v", err)
	}
	unknown := domain.Digest("sha256:" + strings.Repeat("a", 64))
	cmd := f.command("cmd-1", domain.ActionOpenPR)
	cmd.Payload.DecisionActionSurfaceDigest = &unknown
	if _, err := f.service.Submit(context.Background(), cmd); !errors.Is(err, signet.ErrActionSurfaceMismatch) {
		t.Fatalf("Submit with unknown surface = %v, want ErrActionSurfaceMismatch", err)
	}
}

func TestSubmitRejectsActionOutsideSurface(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	surface := registerAndDerive(t, f, f.device.ID, []domain.Action{domain.ActionOpenPR, domain.ActionDismiss})
	cmd := f.command("cmd-1", domain.ActionStop)
	cmd.Payload.DecisionActionSurfaceDigest = &surface.Digest
	if _, err := f.service.Submit(context.Background(), cmd); !errors.Is(err, signet.ErrActionSurfaceMismatch) {
		t.Fatalf("Submit stop outside surface = %v, want ErrActionSurfaceMismatch", err)
	}
}

func TestSubmitRejectsStaleCapabilityDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	surface := registerAndDerive(t, f, f.device.ID, itemActions)
	if _, err := f.service.RegisterClientCapability(ctx, f.device.ID,
		[]domain.Action{domain.ActionOpenPR, domain.ActionDismiss}); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	cmd := f.command("cmd-1", domain.ActionOpenPR)
	cmd.Payload.DecisionActionSurfaceDigest = &surface.Digest
	if _, err := f.service.Submit(ctx, cmd); !errors.Is(err, signet.ErrActionSurfaceMismatch) {
		t.Fatalf("Submit with stale capability digest = %v, want ErrActionSurfaceMismatch", err)
	}
}

func TestRecordComprehensionEventInactiveDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	surface := registerAndDerive(t, f, f.device.ID, itemActions)
	revokedAt := f.now.Add(time.Minute)
	revoked := f.device
	revoked.Status = domain.DeviceRevoked
	revoked.RevokedAt = &revokedAt
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error { return tx.PutDevice(ctx, revoked) }); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	_, err := f.service.RecordComprehensionEvent(ctx, domain.ComprehensionEventInput{
		DeviceID: f.device.ID, EventID: "event-1", ItemID: f.item.ID,
		Kind: domain.ComprehensionCardOpened, ItemDecisionSurfaceDigest: surface.ItemDecisionSurfaceDigest,
		OccurredAt: *f.now, Sequence: 1,
	})
	if !errors.Is(err, signet.ErrDeviceNotActive) {
		t.Fatalf("record from revoked device = %v, want ErrDeviceNotActive", err)
	}
}
