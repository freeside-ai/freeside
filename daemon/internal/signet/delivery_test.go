package signet_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type fakeNtfy struct {
	mu        sync.Mutex
	status    int
	location  string
	onPublish func()
	requests  []publishRequest
}

type publishRequest struct {
	topic, title, click, priority, auth, body string
}

func (f *fakeNtfy) recorded(t *testing.T) []publishRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]publishRequest(nil), f.requests...)
}

type deliveryFixture struct {
	fixture
	ntfy   *fakeNtfy
	server *httptest.Server
}

func newDeliveryFixture(t *testing.T) deliveryFixture {
	t.Helper()
	f := newServiceFixture(t, true, true)
	fake := &fakeNtfy{status: http.StatusOK}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("fake ntfy read body: %v", err)
		}
		fake.requests = append(fake.requests, publishRequest{
			topic:    strings.TrimPrefix(r.URL.Path, "/"),
			title:    r.Header.Get("Title"),
			click:    r.Header.Get("Click"),
			priority: r.Header.Get("Priority"),
			auth:     r.Header.Get("Authorization"),
			body:     string(body),
		})
		if fake.onPublish != nil {
			fake.onPublish()
		}
		if fake.location != "" {
			w.Header().Set("Location", fake.location)
		}
		w.WriteHeader(fake.status)
	})))
	t.Cleanup(server.Close)
	service := signet.NewService(f.store,
		signet.WithPairingKey(testPairingKey),
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithNtfy(signet.NtfyConfig{
			BaseURL:  server.URL,
			Client:   server.Client(),
			Token:    signet.NewSecret(secretValue),
			TopicKey: testTopicKey,
		}),
	)
	return deliveryFixture{
		fixture: fixture{service: service, store: f.store, item: f.item, device: f.device, now: f.now},
		ntfy:    fake,
		server:  server,
	}
}

func seedSubmittedDelivery(t *testing.T, f fixture, deviceID domain.DeviceID, attempt int, at time.Time) domain.AttentionDelivery {
	t.Helper()
	row := domain.AttentionDelivery{
		ItemID: f.item.ID, DeviceID: deviceID, Channel: "ntfy", Attempt: attempt,
		SubmittedAt: at, Status: domain.DeliverySubmitted,
	}
	if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.PutAttentionDelivery(context.Background(), row)
	}); err != nil {
		t.Fatalf("seed delivery: %v", err)
	}
	return row
}

func readItem(f fixture) (domain.AttentionItem, store.Snapshot, error) {
	var (
		item domain.AttentionItem
		snap store.Snapshot
	)
	err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		item, snap, err = tx.GetAttentionItemSnapshot(context.Background(), f.item.ID)
		return err
	})
	return item, snap, err
}

func assertTimingWrite(t *testing.T, f fixture, event string, wantVersion int, before store.Snapshot) store.Snapshot {
	t.Helper()
	item, after := f.itemSnapshot(t)
	if item.ItemVersion != wantVersion {
		t.Errorf("%s: item_version = %d, want %d unchanged", event, item.ItemVersion, wantVersion)
	}
	if after.EntityVersion <= before.EntityVersion {
		t.Errorf("%s: entity_version %d → %d, want an advance", event, before.EntityVersion, after.EntityVersion)
	}
	if got, want := mustMarshal(t, item.Timing), mustMarshal(t, domain.TimingAggregates(f.deliveries(t))); got != want {
		t.Errorf("%s: stored timing = %s, want the delivery rows' %s", event, got, want)
	}
	return after
}

func TestDeliveryTimingKeepsItemVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("open item", func(t *testing.T) {
		f := newDeliveryFixture(t)
		_, created := f.itemSnapshot(t)
		var (
			submitted     domain.AttentionItem
			afterSubmit   store.Snapshot
			submitReadErr error
		)
		f.ntfy.onPublish = func() {
			submitted, afterSubmit, submitReadErr = readItem(f.fixture)
			*f.now = f.now.Add(30 * time.Second)
		}
		if _, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID); err != nil {
			t.Fatalf("SubmitDelivery: %v", err)
		}
		f.ntfy.recorded(t)
		if submitReadErr != nil {
			t.Fatalf("read item after submission: %v", submitReadErr)
		}
		if submitted.ItemVersion != f.item.ItemVersion {
			t.Errorf("submission: item_version = %d, want %d unchanged", submitted.ItemVersion, f.item.ItemVersion)
		}
		if afterSubmit.EntityVersion <= created.EntityVersion {
			t.Errorf("submission: entity_version %d → %d, want an advance", created.EntityVersion, afterSubmit.EntityVersion)
		}
		if submitted.Timing.DeliveryCount != 1 || submitted.Timing.FirstSubmittedAt == nil || submitted.Timing.FirstAcceptedAt != nil {
			t.Errorf("submission: timing = %+v, want one submitted, unaccepted delivery", submitted.Timing)
		}
		afterAccept := assertTimingWrite(t, f.fixture, "acceptance", f.item.ItemVersion, afterSubmit)

		*f.now = f.now.Add(time.Minute)
		if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1); err != nil {
			t.Fatalf("RecordDeliveryOpened: %v", err)
		}
		assertTimingWrite(t, f.fixture, "opened receipt", f.item.ItemVersion, afterAccept)
	})

	t.Run("decided item", func(t *testing.T) {
		f := newDeliveryFixture(t)
		var (
			decided     domain.AttentionItem
			afterDecide store.Snapshot
			decideErr   error
		)
		f.ntfy.onPublish = func() {
			item, snap, err := readItem(f.fixture)
			if err != nil {
				decideErr = err
				return
			}
			cmd := f.command("cmd-decide", domain.ActionStop)
			cmd.Payload.ItemVersion = item.ItemVersion
			cmd.ExpectedEntityVersion = snap.EntityVersion
			if _, decideErr = f.service.Submit(ctx, cmd); decideErr != nil {
				return
			}
			decided, afterDecide, decideErr = readItem(f.fixture)
			*f.now = f.now.Add(30 * time.Second)
		}
		row, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
		if err != nil {
			t.Fatalf("SubmitDelivery: %v", err)
		}
		f.ntfy.recorded(t)
		if decideErr != nil {
			t.Fatalf("decide between submission and acceptance: %v", decideErr)
		}
		if decided.Status == domain.StatusOpen || decided.ItemVersion != f.item.ItemVersion+1 {
			t.Fatalf("decided item = status %q version %d, want concluded at version %d",
				decided.Status, decided.ItemVersion, f.item.ItemVersion+1)
		}
		if row.Status != domain.DeliveryChannelAccepted {
			t.Fatalf("delivery status = %q, want channel_accepted after the decision", row.Status)
		}
		afterAccept := assertTimingWrite(t, f.fixture, "late acceptance", decided.ItemVersion, afterDecide)

		*f.now = f.now.Add(time.Minute)
		if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1); err != nil {
			t.Fatalf("RecordDeliveryOpened: %v", err)
		}
		assertTimingWrite(t, f.fixture, "late opened receipt", decided.ItemVersion, afterAccept)
		if item, _ := f.itemSnapshot(t); item.Status != decided.Status || item.Timing.FirstOpenedAt == nil {
			t.Errorf("after the late receipt: status %q first_opened_at %v, want %q and an instant",
				item.Status, item.Timing.FirstOpenedAt, decided.Status)
		}
	})
}

func TestRecordDeliveryOpenedReplayNoNewEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedSubmittedDelivery(t, f, f.device.ID, 1, *f.now)
	openedAt := f.now.Add(time.Minute)
	*f.now = openedAt
	first, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("RecordDeliveryOpened: %v", err)
	}
	before := f.revision(t)

	*f.now = openedAt.Add(time.Hour)
	replay, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("RecordDeliveryOpened replay: %v", err)
	}
	if replay.OpenedAt == nil || !replay.OpenedAt.Equal(*first.OpenedAt) {
		t.Errorf("replay opened_at = %v, want the recorded %v", replay.OpenedAt, first.OpenedAt)
	}
	if after := f.revision(t); after != before {
		t.Errorf("replay moved the revision %d → %d", before, after)
	}
}

func TestRecordDeliveryOpenedGatesDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedSubmittedDelivery(t, f, f.device.ID, 1, *f.now)
	if _, err := f.service.Revoke(ctx, f.device.ID, f.device.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	before := f.revision(t)
	if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1); !errors.Is(err, signet.ErrDeviceNotActive) {
		t.Fatalf("RecordDeliveryOpened error = %v, want ErrDeviceNotActive", err)
	}
	if after := f.revision(t); after != before {
		t.Errorf("gated receipt moved the revision %d → %d", before, after)
	}

	f.seedDevice(t, "device-2")
	if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, "device-2", "ntfy", 9); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("RecordDeliveryOpened(unknown attempt) error = %v, want ErrNotFound", err)
	}
}

func TestReportDeliveryOpenedSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedSubmittedDelivery(t, f, f.device.ID, 1, *f.now)
	*f.now = f.now.Add(time.Minute)

	snapshot, err := f.service.ReportDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("ReportDeliveryOpened: %v", err)
	}
	if snapshot.Delivery.Status != domain.DeliveryOpened || snapshot.Delivery.OpenedAt == nil {
		t.Fatalf("snapshot delivery = %+v, want opened with a receipt", snapshot.Delivery)
	}
	listed, err := f.service.ListAttentionItemDeliveries(ctx, f.item.ID)
	if err != nil {
		t.Fatalf("ListAttentionItemDeliveries: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("deliveries = %d rows, want 1", len(listed))
	}
	if got, want := mustMarshal(t, snapshot), mustMarshal(t, listed[0]); got != want {
		t.Errorf("reported snapshot %s differs from the listed snapshot %s", got, want)
	}

	before := f.revision(t)
	*f.now = f.now.Add(time.Hour)
	replay, err := f.service.ReportDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("ReportDeliveryOpened replay: %v", err)
	}
	if got, want := mustMarshal(t, replay), mustMarshal(t, snapshot); got != want {
		t.Errorf("replay snapshot %s differs from the recorded %s", got, want)
	}
	if after := f.revision(t); after != before {
		t.Errorf("replay moved the revision %d → %d", before, after)
	}
}

func TestReportDeliveryOpenedRegatesItemOnReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := t.TempDir() + "/signet.db"
	recipe := domain.Digest("sha256:recipe-approved")
	approved := map[domain.Digest]bool{recipe: true}

	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log",
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-1",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            "cafebabe",
			VerificationRecipeDigest: &recipe,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1,
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Source:    domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, approved)
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}

	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	runID := domain.RunID("run-1")
	expires := start.Add(24 * time.Hour)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-1", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "checks are green and the diff is ready",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss},
		PRReference:       &domain.PRReference{Repo: "owner/repo", Number: 123},
		EvidenceSnapshot:  []domain.Artifact{artifact},
		AgentClaims: []domain.AgentClaim{{
			Label: "screenshot", Artifact: "art-2", Digest: "sha256:img",
			Provenance: domain.Provenance{
				ProducerClass:        domain.ProducerAgent,
				ProducerInvocationID: "inv-2",
				HeadBinding:          domain.HeadBound,
				SourceHeadSHA:        "cafebabe",
				SensitivityClass:     domain.SensitivityNormal,
			},
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaImagePNG, SizeBytes: 1,
				CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Source:    domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
			},
		}},
		PRHeadSHA: "cafebabe", ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate,
		ExpiresWhen:       &expires, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}

	now := start
	newService := func(s *store.Store) *signet.Service {
		return signet.NewService(s,
			signet.WithPairingKey(testPairingKey),
			signet.WithClock(func() time.Time { return now }),
			signet.WithNtfy(signet.NtfyConfig{
				BaseURL: "https://ntfy.example", TopicKey: testTopicKey,
			}),
		)
	}

	approving := storetest.Open(t, path, store.Options{ApprovedRecipes: approved})
	device := domain.Device{
		ID: "device-1", DisplayName: "Ben's iPhone",
		Status: domain.DeviceActive, PairedAt: start,
	}
	if err := approving.Write(ctx, func(tx *store.WriteTx) error { return tx.PutDevice(ctx, device) }); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	svc := newService(approving)
	if err := approving.Write(ctx, func(tx *store.WriteTx) error { return storetest.BindSubject(ctx, tx, &item) }); err != nil {
		t.Fatal(err)
	}
	if err := svc.PutItem(ctx, item); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	submitted := domain.AttentionDelivery{
		ItemID: item.ID, DeviceID: device.ID, Channel: "ntfy", Attempt: 1,
		SubmittedAt: start, Status: domain.DeliverySubmitted,
	}
	if err := approving.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionDelivery(ctx, submitted) }); err != nil {
		t.Fatalf("seed delivery: %v", err)
	}
	now = start.Add(time.Minute)
	if _, err := svc.RecordDeliveryOpened(ctx, item.ID, device.ID, "ntfy", 1); err != nil {
		t.Fatalf("RecordDeliveryOpened: %v", err)
	}
	if err := approving.Close(); err != nil {
		t.Fatalf("Close approving: %v", err)
	}

	closed := storetest.Open(t, path, store.Options{})
	t.Cleanup(func() {
		if err := closed.Close(); err != nil {
			t.Errorf("Close closed: %v", err)
		}
	})
	svc = newService(closed)

	now = start.Add(time.Hour)
	if _, err := svc.ReportDeliveryOpened(ctx, item.ID, device.ID, "ntfy", 1); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("ReportDeliveryOpened(replay) under empty policy error = %v, want ErrUnapprovedRecipe", err)
	}
	if _, err := svc.ListAttentionItemDeliveries(ctx, item.ID); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("ListAttentionItemDeliveries under empty policy error = %v, want ErrUnapprovedRecipe", err)
	}
}

func mustMarshal(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return string(encoded)
}

func TestTimingReputSkippedWhenUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	f.seedDevice(t, "device-2")
	submittedAt := *f.now
	seedSubmittedDelivery(t, f, f.device.ID, 1, submittedAt)
	seedSubmittedDelivery(t, f, "device-2", 1, submittedAt)

	*f.now = submittedAt.Add(time.Minute)
	if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1); err != nil {
		t.Fatalf("RecordDeliveryOpened(first): %v", err)
	}
	item, before := f.itemSnapshot(t)
	if item.Timing.DeliveryCount != 2 || item.Timing.FirstOpenedAt == nil {
		t.Fatalf("timing after first open = %+v, want count 2 with first_opened_at", item.Timing)
	}

	*f.now = submittedAt.Add(2 * time.Minute)
	if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, "device-2", "ntfy", 1); err != nil {
		t.Fatalf("RecordDeliveryOpened(second): %v", err)
	}
	second, err := readDelivery(f, f.item.ID, "device-2", "ntfy", 1)
	if err != nil {
		t.Fatalf("GetAttentionDelivery: %v", err)
	}
	if second.Status != domain.DeliveryOpened {
		t.Errorf("second row status = %q, want opened", second.Status)
	}
	if _, after := f.itemSnapshot(t); after.EntityVersion != before.EntityVersion {
		t.Errorf("aggregate-neutral receipt churned entity_version %d → %d", before.EntityVersion, after.EntityVersion)
	}
}

func TestOpenToDecisionDerivableFromDeliveries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedSubmittedDelivery(t, f, f.device.ID, 1, *f.now)

	openedAt := f.now.Add(2 * time.Minute)
	*f.now = openedAt
	if _, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1); err != nil {
		t.Fatalf("RecordDeliveryOpened: %v", err)
	}

	decidedAt := openedAt.Add(5 * time.Minute)
	*f.now = decidedAt
	item, snap := f.itemSnapshot(t)
	cmd := f.command("cmd-decide", domain.ActionStop)
	cmd.Payload.ItemVersion = item.ItemVersion
	cmd.ExpectedEntityVersion = snap.EntityVersion
	if _, err := f.service.Submit(ctx, cmd); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	rows, err := f.service.ListAttentionItemDeliveries(ctx, f.item.ID)
	if err != nil {
		t.Fatalf("ListAttentionItemDeliveries: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("deliveries = %d rows, want 1", len(rows))
	}
	opened := rows[0].Delivery.OpenedAt
	if opened == nil || !opened.Equal(openedAt) {
		t.Fatalf("opened_at = %v, want %v", opened, openedAt)
	}

	got, err := f.service.GetAttentionItem(ctx, f.item.ID)
	if err != nil {
		t.Fatalf("GetAttentionItem: %v", err)
	}
	decided := got.Item.DecidedAt
	if decided == nil || !decided.Equal(decidedAt) {
		t.Fatalf("persisted decided_at = %v, want %v", decided, decidedAt)
	}

	if openToDecision := decided.Sub(*opened); openToDecision != 5*time.Minute {
		t.Errorf("open-to-decision = %v, want 5m", openToDecision)
	}
}

func TestSubmitDeliveryRecordsHonestReceipts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	submittedAt := *f.now
	acceptedAt := submittedAt.Add(30 * time.Second)
	f.ntfy.onPublish = func() { *f.now = acceptedAt }

	row, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if err != nil {
		t.Fatalf("SubmitDelivery: %v", err)
	}
	if row.Status != domain.DeliveryChannelAccepted {
		t.Errorf("row status = %q, want channel_accepted", row.Status)
	}
	if row.Channel != "ntfy" || row.Attempt != 1 {
		t.Errorf("row channel/attempt = %s/%d, want ntfy/1", row.Channel, row.Attempt)
	}
	if !row.SubmittedAt.Equal(submittedAt) {
		t.Errorf("submitted_at = %v, want %v", row.SubmittedAt, submittedAt)
	}
	if row.ChannelAcceptedAt == nil || !row.ChannelAcceptedAt.Equal(acceptedAt) {
		t.Errorf("channel_accepted_at = %v, want %v", row.ChannelAcceptedAt, acceptedAt)
	}
	if row.OpenedAt != nil {
		t.Errorf("opened_at = %v, want nil: acceptance is never an open", row.OpenedAt)
	}

	item, _ := f.itemSnapshot(t)
	if item.Timing.DeliveryCount != 1 {
		t.Errorf("timing delivery_count = %d, want 1", item.Timing.DeliveryCount)
	}
	if item.Timing.FirstSubmittedAt == nil || !item.Timing.FirstSubmittedAt.Equal(submittedAt) {
		t.Errorf("timing first_submitted_at = %v, want %v", item.Timing.FirstSubmittedAt, submittedAt)
	}
	if item.Timing.FirstAcceptedAt == nil || !item.Timing.FirstAcceptedAt.Equal(acceptedAt) {
		t.Errorf("timing first_accepted_at = %v, want %v", item.Timing.FirstAcceptedAt, acceptedAt)
	}
	if item.Timing.FirstOpenedAt != nil {
		t.Errorf("timing first_opened_at = %v, want nil", item.Timing.FirstOpenedAt)
	}

	requests := f.ntfy.recorded(t)
	if len(requests) != 1 {
		t.Fatalf("published %d notifications, want 1", len(requests))
	}
	got := requests[0]
	if !strings.HasPrefix(got.topic, "fs-") || len(got.topic) != len("fs-")+32 {
		t.Errorf("topic = %q, want fs- prefix and 32 hex chars", got.topic)
	}
	if got.title != "Attention needed" {
		t.Errorf("title = %q, want the generic hint", got.title)
	}
	if got.click != "freeside://attention/items/"+string(f.item.ID)+"?channel=ntfy&attempt=1" {
		t.Errorf("click = %q, want the app link carrying the attempt identity", got.click)
	}
	if got.priority != "default" {
		t.Errorf("priority = %q, want default for a normal item", got.priority)
	}
	if got.auth != "Bearer "+secretValue {
		t.Errorf("authorization = %q, want the bearer token", got.auth)
	}
	for _, leak := range []string{f.item.Reason, string(f.item.Subject.ID), f.item.PRHeadSHA} {
		if strings.Contains(got.title+got.body+got.click, leak) {
			t.Errorf("published hint leaks item content %q", leak)
		}
	}
}

func TestSubmitDeliveryTopicIsDeterministicPerDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	f.seedDevice(t, "device-2")
	for _, device := range []domain.DeviceID{f.device.ID, f.device.ID, "device-2"} {
		if _, err := f.service.SubmitDelivery(ctx, f.item.ID, device); err != nil {
			t.Fatalf("SubmitDelivery(%s): %v", device, err)
		}
	}
	requests := f.ntfy.recorded(t)
	if len(requests) != 3 {
		t.Fatalf("published %d notifications, want 3", len(requests))
	}
	if requests[0].topic != requests[1].topic {
		t.Errorf("one device produced two topics: %q, %q", requests[0].topic, requests[1].topic)
	}
	if requests[0].topic == requests[2].topic {
		t.Errorf("two devices share topic %q", requests[0].topic)
	}
}

func TestPairingTopicMatchesDeliveryTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	code, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	grant, err := f.service.Pair(ctx, code, "Notification subscriber")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if _, err := f.service.SubmitDelivery(ctx, f.item.ID, grant.Device.Device.ID); err != nil {
		t.Fatalf("SubmitDelivery: %v", err)
	}
	requests := f.ntfy.recorded(t)
	if len(requests) != 1 {
		t.Fatalf("published %d notifications, want 1", len(requests))
	}
	if got, want := requests[0].topic, grant.NtfySubscription.Topic; got != want {
		t.Errorf("published topic = %q, pairing grant topic = %q", got, want)
	}
}

func TestSubmitDeliverySurvivesCallerCancellation(t *testing.T) {
	t.Parallel()
	f := newDeliveryFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.ntfy.onPublish = cancel

	row, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if err != nil {
		t.Fatalf("SubmitDelivery under canceled caller: %v", err)
	}
	if row.Status != domain.DeliveryChannelAccepted || row.ChannelAcceptedAt == nil {
		t.Errorf("row = status %q accepted_at %v, want channel_accepted with a receipt",
			row.Status, row.ChannelAcceptedAt)
	}
	stored, err := readDelivery(f.fixture, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("GetAttentionDelivery: %v", err)
	}
	if stored.Status != domain.DeliveryChannelAccepted {
		t.Errorf("stored row status = %q, want the acceptance recorded despite the canceled caller", stored.Status)
	}
}

func TestOpenedReceiptRacingTheAcceptanceWins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	var openErr error
	f.ntfy.onPublish = func() {
		_, openErr = f.service.RecordDeliveryOpened(ctx, f.item.ID, f.device.ID, "ntfy", 1)
	}

	row, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if err != nil {
		t.Fatalf("SubmitDelivery: %v", err)
	}
	f.ntfy.recorded(t)
	if openErr != nil {
		t.Fatalf("RecordDeliveryOpened during the publish: %v", openErr)
	}
	stored, err := readDelivery(f.fixture, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("GetAttentionDelivery: %v", err)
	}
	for name, got := range map[string]domain.AttentionDelivery{"returned": row, "stored": stored} {
		if got.Status != domain.DeliveryOpened || got.OpenedAt == nil || got.ChannelAcceptedAt != nil {
			t.Errorf("%s row = status %q opened_at %v accepted_at %v, want the opened receipt kept and no acceptance",
				name, got.Status, got.OpenedAt, got.ChannelAcceptedAt)
		}
	}
}

func TestSubmitDeliveryErrorsNeverNameTheTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	if _, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID); err != nil {
		t.Fatalf("SubmitDelivery: %v", err)
	}
	topic := f.ntfy.recorded(t)[0].topic
	serverURL := f.server.URL
	host := strings.TrimPrefix(serverURL, "http://")

	assertSilent := func(t *testing.T, err error) {
		t.Helper()
		for _, secret := range []string{topic, serverURL, host, secretValue} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q carries %q", err, secret)
			}
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			t.Errorf("error still wraps the transport's *url.Error %q", urlErr)
		}
	}

	f.ntfy.status = http.StatusTooManyRequests
	_, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if !errors.Is(err, signet.ErrChannelRejected) {
		t.Fatalf("SubmitDelivery error = %v, want ErrChannelRejected", err)
	}
	assertSilent(t, err)

	f.server.Close()
	_, err = f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if !errors.Is(err, signet.ErrChannelUnreachable) {
		t.Fatalf("SubmitDelivery error = %v, want ErrChannelUnreachable", err)
	}
	var unreachable *signet.ChannelTransportError
	if !errors.As(err, &unreachable) || unreachable.Kind != "connection failed" {
		t.Errorf("transport failure = %+v, want kind %q", unreachable, "connection failed")
	}
	assertSilent(t, err)
}

func TestSubmitDeliveryFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	var (
		mu       sync.Mutex
		followed []string
	)
	landing := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		followed = append(followed, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
	})))
	t.Cleanup(landing.Close)
	f.ntfy.location = landing.URL + "/sign-in"

	private := signet.NewService(f.store,
		signet.WithPairingKey(testPairingKey),
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithNtfy(signet.NtfyConfig{BaseURL: f.server.URL, TopicKey: testTopicKey}),
	)
	for name, service := range map[string]*signet.Service{"supplied": f.service, "private": private} {
		for _, status := range []int{
			http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
		} {
			f.ntfy.status = status
			row, err := service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
			var rejection *signet.ChannelRejectionError
			if !errors.As(err, &rejection) || rejection.Status != status {
				t.Errorf("%s client, status %d: SubmitDelivery error = %v, want a rejection carrying the status",
					name, status, err)
			}
			if row.Status != domain.DeliverySubmitted {
				t.Errorf("%s client, status %d: row status = %q, want submitted", name, status, row.Status)
			}
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(followed) != 0 {
		t.Errorf("the redirect was followed: %v", followed)
	}
}

func TestSubmitDeliveryChannelFailureStaysSubmitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	f.ntfy.status = http.StatusInternalServerError

	row, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if !errors.Is(err, signet.ErrChannelRejected) {
		t.Fatalf("SubmitDelivery error = %v, want ErrChannelRejected", err)
	}
	var rejection *signet.ChannelRejectionError
	if !errors.As(err, &rejection) || rejection.Status != http.StatusInternalServerError {
		t.Errorf("rejection = %+v, want status 500", rejection)
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Errorf("error leaks the channel token: %v", err)
	}
	if row.Status != domain.DeliverySubmitted {
		t.Errorf("returned row status = %q, want submitted", row.Status)
	}
	stored, err := readDelivery(f.fixture, f.item.ID, f.device.ID, "ntfy", 1)
	if err != nil {
		t.Fatalf("GetAttentionDelivery: %v", err)
	}
	if stored.Status != domain.DeliverySubmitted || stored.ChannelAcceptedAt != nil {
		t.Errorf("stored row = %+v, want submitted with no acceptance", stored)
	}
	item, _ := f.itemSnapshot(t)
	if item.Timing.DeliveryCount != 1 {
		t.Errorf("timing delivery_count = %d, want the failed attempt counted", item.Timing.DeliveryCount)
	}

	f.ntfy.status = http.StatusOK
	retry, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
	if err != nil {
		t.Fatalf("SubmitDelivery retry: %v", err)
	}
	if retry.Attempt != 2 || retry.Status != domain.DeliveryChannelAccepted {
		t.Errorf("retry = attempt %d status %q, want attempt 2 accepted", retry.Attempt, retry.Status)
	}
	if item, _ := f.itemSnapshot(t); item.Timing.DeliveryCount != 2 {
		t.Errorf("timing delivery_count = %d, want 2 after the retry", item.Timing.DeliveryCount)
	}
}

func TestSubmitDeliveryFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("unconfigured channel", func(t *testing.T) {
		f := newFixture(t)
		service := signet.NewService(f.store, signet.WithClock(func() time.Time { return *f.now }))
		before := f.revision(t)
		if _, err := service.SubmitDelivery(ctx, f.item.ID, f.device.ID); !errors.Is(err, signet.ErrNotifierUnavailable) {
			t.Fatalf("SubmitDelivery error = %v, want ErrNotifierUnavailable", err)
		}
		if after := f.revision(t); after != before {
			t.Errorf("refusal moved the revision %d → %d", before, after)
		}
	})

	t.Run("misconfigured channel", func(t *testing.T) {
		for name, cfg := range map[string]signet.NtfyConfig{
			"malformed base URL": {
				BaseURL: "not a url", TopicKey: testTopicKey,
			},
			"relative base URL": {
				BaseURL: "ntfy.example/path", TopicKey: testTopicKey,
			},
			"userinfo in base URL": {
				BaseURL: "https://publisher-value@ntfy.example", TopicKey: testTopicKey,
			},
			"cleartext non-loopback": {
				BaseURL: "http://ntfy.internal", TopicKey: testTopicKey,
			},
			"query in base URL": {
				BaseURL: "https://ntfy.example/base?route=shared", TopicKey: testTopicKey,
			},
			"fragment in base URL": {
				BaseURL: "https://ntfy.example/base#shared", TopicKey: testTopicKey,
			},
			"out-of-range base port": {
				BaseURL: "https://ntfy.example:99999", TopicKey: testTopicKey,
			},
			"weak topic key": {
				BaseURL: "https://ntfy.example", TopicKey: []byte("weak"),
			},
		} {
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				service := signet.NewService(f.store,
					signet.WithClock(func() time.Time { return *f.now }), signet.WithNtfy(cfg))
				before := f.revision(t)
				_, err := service.SubmitDelivery(ctx, f.item.ID, f.device.ID)
				if !errors.Is(err, signet.ErrNotifierUnavailable) {
					t.Fatalf("SubmitDelivery error = %v, want ErrNotifierUnavailable", err)
				}
				if strings.Contains(err.Error(), secretValue) {
					t.Errorf("refusal leaks the channel token: %v", err)
				}
				if after := f.revision(t); after != before {
					t.Errorf("refusal moved the revision %d → %d", before, after)
				}
			})
		}
	})

	t.Run("revoked device", func(t *testing.T) {
		f := newDeliveryFixture(t)
		if _, err := f.service.Revoke(ctx, f.device.ID, f.device.ID); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		before := f.revision(t)
		if _, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID); !errors.Is(err, signet.ErrDeviceNotActive) {
			t.Fatalf("SubmitDelivery error = %v, want ErrDeviceNotActive", err)
		}
		if after := f.revision(t); after != before {
			t.Errorf("refusal moved the revision %d → %d", before, after)
		}
		if requests := f.ntfy.recorded(t); len(requests) != 0 {
			t.Errorf("refused submission still published %d notifications", len(requests))
		}
	})

	t.Run("concluded item", func(t *testing.T) {
		f := newDeliveryFixture(t)
		if _, err := f.service.Submit(ctx, f.command("cmd-conclude", domain.ActionStop)); err != nil {
			t.Fatalf("Submit: %v", err)
		}
		before := f.revision(t)
		if _, err := f.service.SubmitDelivery(ctx, f.item.ID, f.device.ID); !errors.Is(err, signet.ErrItemNotOpenForDelivery) {
			t.Fatalf("SubmitDelivery error = %v, want ErrItemNotOpenForDelivery", err)
		}
		if after := f.revision(t); after != before {
			t.Errorf("refusal moved the revision %d → %d", before, after)
		}
		if requests := f.ntfy.recorded(t); len(requests) != 0 {
			t.Errorf("refused submission still published %d notifications", len(requests))
		}
	})
}

func readDelivery(f fixture, itemID domain.ItemID, deviceID domain.DeviceID, channel string, attempt int) (domain.AttentionDelivery, error) {
	var row domain.AttentionDelivery
	err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		row, err = tx.GetAttentionDelivery(context.Background(), itemID, deviceID, channel, attempt)
		return err
	})
	return row, err
}
