package signet_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type fixture struct {
	service *signet.Service
	store   *store.Store
	blobs   *signet.BlobStore
	dbPath  string
	item    domain.AttentionItem
	device  domain.Device
	now     *time.Time
}

var testHostFacts = signet.HostFacts{
	DisplayName: "fixture-host.local", ConnectionMode: domain.ConnectionLoopback,
}

var testPairingKey = []byte("signet-test-pairing-key")

var testTopicKey = []byte("0123456789abcdef0123456789abcdef")

func newFixture(t *testing.T) fixture {
	return newServiceFixture(t, true, false)
}

func newRunFixture(t *testing.T) fixture {
	return newServiceFixture(t, false, false)
}

func newServiceFixture(t *testing.T, seedItem, datedItem bool) fixture {
	t.Helper()
	ctx := context.Background()
	dbPath := t.TempDir() + "/signet.db"
	s := storetest.Open(t, dbPath, store.Options{AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
	}, ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained}})
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	runID := domain.RunID("run-1")
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	expires := start.Add(24 * time.Hour)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-1", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "checks are green and the diff is ready",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss},
		PRHeadSHA:         "cafebabe",
		PRReference:       &domain.PRReference{Repo: "owner/repo", Number: 123},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		ExpiresWhen:       &expires, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	if datedItem {
		item.CreatedAt = &start
	}
	now := start
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := signet.NewService(s,
		signet.WithBlobStore(blobs),
		signet.WithPairingKey(testPairingKey),
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return now }),
		signet.WithNtfy(signet.NtfyConfig{
			BaseURL: "https://ntfy.example", TopicKey: testTopicKey,
		}),
	)
	if seedItem {
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return storetest.BindSubject(ctx, tx, &item) }); err != nil {
			t.Fatal(err)
		}
		if err := service.PutItem(ctx, item); err != nil {
			t.Fatalf("seed item: %v", err)
		}
	}

	device := domain.Device{
		ID: "device-1", DisplayName: "Ben's iPhone",
		Status: domain.DeviceActive, PairedAt: start,
		Scope: domain.DeviceScopeOperator,
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutDevice(ctx, device) }); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	return fixture{service: service, store: s, blobs: blobs, dbPath: dbPath, item: item, device: device, now: &now}
}

func TestPutItemRejectsDisallowedAction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	before := f.revision(t)

	item := f.item
	item.ID = "item-invalid-policy"
	item.Type = domain.AttentionSpecApproval
	item.RequestedDecision = []domain.Action{domain.ActionOpenPR}
	item.PRReference = nil
	if err := item.Validate(); err != nil {
		t.Fatalf("domain fixture must be structurally valid: %v", err)
	}
	if err := f.service.PutItem(ctx, item); !errors.Is(err, signet.ErrActionNotAllowedForType) {
		t.Fatalf("PutItem error = %v, want ErrActionNotAllowedForType", err)
	}
	if after := f.revision(t); after != before {
		t.Errorf("rejected item moved the revision %d → %d", before, after)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, item.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetAttentionItem after rejection = %v, want ErrNotFound", err)
	}
}

func TestPutItemRejectsCallerSetDecidedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	before := f.revision(t)

	item := f.item
	item.ID = "item-prestamped"
	stamped, err := item.WithDecidedAt(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err != nil {
		t.Fatalf("WithDecidedAt: %v", err)
	}
	if err := f.service.PutItem(ctx, stamped); !errors.Is(err, signet.ErrCallerSetDecidedAt) {
		t.Fatalf("PutItem error = %v, want ErrCallerSetDecidedAt", err)
	}
	if after := f.revision(t); after != before {
		t.Errorf("rejected item moved the revision %d → %d", before, after)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, stamped.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetAttentionItem after rejection = %v, want ErrNotFound", err)
	}
}

func TestSubmitRegatesDurableItemPolicy(t *testing.T) {
	t.Parallel()
	for _, action := range []domain.Action{domain.ActionOpenPR, domain.ActionSnooze} {
		t.Run(string(action), func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			item := f.item
			item.ID = domain.ItemID("item-legacy-" + string(action))
			item.Type = domain.AttentionSpecApproval
			item.RequestedDecision = []domain.Action{action}
			item.PRReference = nil
			if err := item.Validate(); err != nil {
				t.Fatalf("domain fixture must be structurally valid: %v", err)
			}
			if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
				return tx.PutAttentionItem(ctx, item)
			}); err != nil {
				t.Fatalf("seed direct-store item: %v", err)
			}
			before := f.revision(t)

			cmd := f.command("cmd-legacy-"+string(action), action)
			cmd.Payload.ItemID = item.ID
			if _, err := f.service.Submit(ctx, cmd); !errors.Is(err, signet.ErrActionNotAllowedForType) {
				t.Fatalf("Submit error = %v, want ErrActionNotAllowedForType", err)
			}
			if after := f.revision(t); after != before {
				t.Errorf("rejected command moved the revision %d → %d", before, after)
			}
			if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				_, err := tx.GetCommand(ctx, cmd.CommandID)
				return err
			}); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetCommand after rejection = %v, want ErrNotFound", err)
			}
		})
	}
}

func (f fixture) command(commandID string, action domain.Action) signet.ClientCommand {
	return signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: 1,
		Payload: signet.DecisionPayload{
			ItemID: f.item.ID, Action: action, ItemVersion: f.item.ItemVersion,
			PRHeadSHA: f.item.PRHeadSHA, ArtifactDigests: f.item.ArtifactDigests,
		},
	}
}

func (f fixture) seedDevice(t *testing.T, id domain.DeviceID) {
	t.Helper()
	device := domain.Device{
		ID: id, DisplayName: "seeded " + string(id),
		Status: domain.DeviceActive, PairedAt: f.device.PairedAt,
		Scope: domain.DeviceScopeOperator,
	}
	if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.PutDevice(context.Background(), device)
	}); err != nil {
		t.Fatalf("seed device %q: %v", id, err)
	}
}

func (f fixture) revision(t *testing.T) int64 {
	t.Helper()
	state, err := f.store.ServerState(context.Background())
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	return state.Revision
}

func (f fixture) itemSnapshot(t *testing.T) (domain.AttentionItem, store.Snapshot) {
	t.Helper()
	var (
		item domain.AttentionItem
		snap store.Snapshot
	)
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		item, snap, err = tx.GetAttentionItemSnapshot(context.Background(), f.item.ID)
		return err
	}); err != nil {
		t.Fatalf("GetAttentionItemSnapshot: %v", err)
	}
	return item, snap
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestSubmitAcceptsAndResolves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	before := f.revision(t)

	result, err := f.service.Submit(ctx, f.command("cmd-1", domain.ActionStop))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	after := f.revision(t)
	if after != before+1 {
		t.Errorf("revision moved %d → %d, want exactly one bump", before, after)
	}
	if result.Revision != after {
		t.Errorf("result revision = %d, want the accepting transaction's %d", result.Revision, after)
	}
	if result.Record.CommandID != "cmd-1" || result.Record.Action != domain.ActionStop {
		t.Errorf("record = %+v, want the submitted command", result.Record)
	}

	item, snap := f.itemSnapshot(t)
	if item.Status != domain.StatusResolved || item.ItemVersion != 2 {
		t.Errorf("item after resolve: status %q version %d, want resolved v2", item.Status, item.ItemVersion)
	}
	if snap.AsOfRevision != result.Revision {
		t.Errorf("item as_of_revision = %d, command revision = %d; want the same transaction",
			snap.AsOfRevision, result.Revision)
	}
	if item.DecidedAt == nil || !item.DecidedAt.Equal(*f.now) {
		t.Errorf("item decided_at = %v, want the accepting instant %v", item.DecidedAt, *f.now)
	}
	if item.DecidedAt != nil && item.DecidedAt.Location() != time.UTC {
		t.Errorf("item decided_at location = %v, want UTC", item.DecidedAt.Location())
	}
}

func TestSubmitSupersededVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	advance := func(t *testing.T, f fixture) domain.AttentionItem {
		t.Helper()
		next := f.item
		next.ItemVersion = 2
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.PutAttentionItem(ctx, next)
		}); err != nil {
			t.Fatalf("advance item: %v", err)
		}
		return next
	}

	assertStaleWithReplacement := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, signet.ErrStaleVersion) {
			t.Fatalf("error = %v, want ErrStaleVersion", err)
		}
		var stale *signet.StaleVersionError
		if !errors.As(err, &stale) {
			t.Fatalf("error = %v, want *StaleVersionError", err)
		}
		if stale.Replacement.ItemVersion != 2 {
			t.Errorf("replacement version = %d, want the advanced 2", stale.Replacement.ItemVersion)
		}
		if stale.Snapshot.EntityVersion != 2 || stale.Snapshot.AsOfRevision < 1 {
			t.Errorf("rejection snapshot = %+v, want entity_version 2 with a positive revision", stale.Snapshot)
		}
	}

	t.Run("entity_version mismatch with matching bindings", func(t *testing.T) {
		f := newFixture(t)
		live := advance(t, f)
		cmd := f.command("cmd-stale-ev", domain.ActionStop)
		cmd.Payload.ItemVersion = live.ItemVersion
		_, err := f.service.Submit(ctx, cmd)
		assertStaleWithReplacement(t, err)
	})

	t.Run("binding staleness with matching entity_version", func(t *testing.T) {
		f := newFixture(t)
		advance(t, f)
		cmd := f.command("cmd-stale-bind", domain.ActionStop)
		cmd.ExpectedEntityVersion = 2
		_, err := f.service.Submit(ctx, cmd)
		assertStaleWithReplacement(t, err)
	})

	t.Run("no side effect was applied", func(t *testing.T) {
		f := newFixture(t)
		advance(t, f)
		before := f.revision(t)
		if _, err := f.service.Submit(ctx, f.command("cmd-stale", domain.ActionStop)); err == nil {
			t.Fatal("stale Submit succeeded, want rejection")
		}
		if after := f.revision(t); after != before {
			t.Errorf("rejected submission moved the revision %d → %d", before, after)
		}
		if item, _ := f.itemSnapshot(t); item.Status != domain.StatusOpen {
			t.Errorf("rejected submission changed the item status to %q", item.Status)
		}
	})
}

func TestSubmitRetryIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)

	original, err := f.service.Submit(ctx, f.command("cmd-1", domain.ActionStop))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	before := f.revision(t)
	decidedAt := *f.now

	*f.now = f.now.Add(45 * time.Minute)

	retried, err := f.service.Submit(ctx, f.command("cmd-1", domain.ActionStop))
	if err != nil {
		t.Fatalf("retry Submit: %v", err)
	}
	if marshal(t, retried) != marshal(t, original) {
		t.Errorf("retry result differs from the original:\ngot:  %s\nwant: %s",
			marshal(t, retried), marshal(t, original))
	}
	if retried.Revision != original.Revision {
		t.Errorf("retry revision = %d, want the original %d", retried.Revision, original.Revision)
	}
	if after := f.revision(t); after != before {
		t.Errorf("retry moved the revision %d → %d, want no second effect", before, after)
	}
	if item, _ := f.itemSnapshot(t); item.ItemVersion != 2 {
		t.Errorf("retry re-applied the transition: item at v%d, want v2", item.ItemVersion)
	} else if item.DecidedAt == nil || !item.DecidedAt.Equal(decidedAt) {
		t.Errorf("retry moved decided_at to %v, want the original instant %v", item.DecidedAt, decidedAt)
	}

	mutated := f.command("cmd-1", domain.ActionDismiss)
	if _, err := f.service.Submit(ctx, mutated); !errors.Is(err, store.ErrImmutableConflict) {
		t.Errorf("mutated retry error = %v, want ErrImmutableConflict", err)
	}
}

func TestHeldItemOffersOpenPROnlyWithItsPullRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	hold := publicationBlockedFixture(t, f.item)
	hold.RequestedDecision = []domain.Action{domain.ActionInspectTrustFailure, domain.ActionOpenPR}

	before := f.revision(t)
	if err := f.service.PutItem(ctx, hold); !errors.Is(err, signet.ErrActionNotAllowedForType) {
		t.Fatalf("PutItem without a reference = %v, want ErrActionNotAllowedForType", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("rejected hold consumed revision %d, want unchanged %d", after, before)
	}

	hold.PRReference = &domain.PRReference{Repo: "owner/repo", Number: 123}
	if err := f.service.PutItem(ctx, hold); err != nil {
		t.Fatalf("PutItem with a reference: %v", err)
	}
	f.item = hold
	if _, err := f.service.Submit(ctx, f.command("cmd-hold-nav", domain.ActionOpenPR)); err != nil {
		t.Fatalf("Submit open_pr: %v", err)
	}
	item, snap := f.itemSnapshot(t)
	if item.Status != domain.StatusOpen || item.ItemVersion != 1 || snap.EntityVersion != 1 {
		t.Errorf("hold after open_pr: status %q v%d entity_version %d, want open v1 at 1",
			item.Status, item.ItemVersion, snap.EntityVersion)
	}
	if item.DecidedAt != nil {
		t.Errorf("open_pr stamped decided_at %v on a hold, want nil", item.DecidedAt)
	}
}
