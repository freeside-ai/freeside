package signet_test

import (
	"context"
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
		Scope: domain.DeviceScopeOperator,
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

func TestPairingTopicMatchesDeliveryTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	code, _, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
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
