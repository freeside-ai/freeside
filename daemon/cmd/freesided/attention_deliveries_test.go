package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestEachDurableStopNotifiesEveryDevice(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedTemplateStore(t, filepath.Join(root, "freeside.db"))
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: filepath.Join(root, "freeside.db"),
		FakeDriverDir: filepath.Join(root, "driver"), ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	}()
	sink := newNtfySink(t, http.StatusOK)
	service := signet.NewService(h.Store, signet.WithNtfy(signet.NtfyConfig{
		BaseURL: sink.URL, Client: sink.Client(), TopicKey: []byte("fixture-notification-topic-key-32"),
	}))
	for _, device := range []domain.DeviceID{"phone", "tablet"} {
		pairDevice(t, h, device)
	}
	for index, cause := range []string{"janitor stopped", "backup stopped", "backup stopped"} {
		if index == 2 {
			if err := h.EnableDurableStopRecovery(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		// ComponentExited returns once the durable stop is recorded.
		h.ComponentExited(t.Context(), t.Context(), daemonshell.ComponentLocalBackups, errors.New(cause))
		if err := service.DeliverOwed(t.Context(), func(err error) { t.Errorf("delivery: %v", err) }); err != nil {
			t.Fatal(err)
		}
	}
	var items []domain.AttentionItem
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		all, err := tx.ListOpenAttentionItems(t.Context(), domain.AttentionSystemHealth)
		for _, item := range all {
			if strings.HasPrefix(string(item.ID), daemonshell.DurableStopItemPrefix) {
				items = append(items, item)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("stop items = %d, want 2 distinct causes", len(items))
	}
	for _, item := range items {
		if item.Offers(domain.ActionResumeUnattended) {
			t.Error("repeated stop left a recovery action offered")
		}
		for _, device := range []domain.DeviceID{"phone", "tablet"} {
			rows := deliveriesFor(t, h, item.ID, device)
			if len(rows) != 1 || rows[0].Status != domain.DeliveryChannelAccepted {
				t.Errorf("item %s device %s deliveries = %v", item.ID, device, rows)
			}
		}
	}
	_, clicks := sink.published()
	stopNotifications := 0
	for _, click := range clicks {
		if strings.HasPrefix(click, "freeside://attention/items/"+daemonshell.DurableStopItemPrefix) {
			stopNotifications++
		}
	}
	if stopNotifications != 4 {
		t.Errorf("stop notifications = %d, want exactly one per stop and device", stopNotifications)
	}
}

// ntfySink is a loopback stand-in for the ntfy server: it records each
// publish and answers with a scripted status. No test publishes to the hosted
// server.
type ntfySink struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	topics []string
	clicks []string
	// onPublish, when set before the daemon starts, runs for each publish
	// before the sink answers: the moment between a delivery's submission
	// and its acceptance.
	onPublish func(click string)
}

func newNtfySink(t *testing.T, status int) *ntfySink {
	t.Helper()
	sink := &ntfySink{status: status}
	sink.Server = httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sink.onPublish != nil {
			sink.onPublish(r.Header.Get("Click"))
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		sink.topics = append(sink.topics, strings.TrimPrefix(r.URL.Path, "/"))
		sink.clicks = append(sink.clicks, r.Header.Get("Click"))
		w.WriteHeader(sink.status)
	})))
	t.Cleanup(sink.Close)
	return sink
}

func (s *ntfySink) published() (topics, clicks []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.topics...), append([]string(nil), s.clicks...)
}

// startNotifyingDaemon runs the walking-skeleton daemon with the notification
// sender on a short interval, publishing to ntfyURL.
func startNotifyingDaemon(t *testing.T, root, ntfyURL string, logs *lockedBuffer) *daemon {
	t.Helper()
	cfg := config{
		Environment:   environmentEphemeral,
		DBPath:        filepath.Join(root, "freeside.db"),
		FakeDriverDir: filepath.Join(root, "driver"),
		ListenAddr:    "127.0.0.1:0", ReconcileInterval: 5 * time.Millisecond,
		SeedWalkingSkeleton: true, FakeDriverEnabled: true,
		NtfyURL: ntfyURL, AttentionDeliveryInterval: 5 * time.Millisecond,
	}
	if logs != nil {
		cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	seedTemplateStore(t, cfg.DBPath)
	h, err := run(t.Context(), nil, cfg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return h
}

// pairDevice registers an active device that paired, and had its
// notifications turned on, before any item existed, so every open item owes
// it a notification.
func pairDevice(t *testing.T, h *daemon, id domain.DeviceID) {
	t.Helper()
	ctx := t.Context()
	paired := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	if err := h.Store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutDevice(ctx, domain.Device{
			ID: id, DisplayName: string(id), Status: domain.DeviceActive, PairedAt: paired,
		}); err != nil {
			return err
		}
		return tx.SetDeviceNotificationPreference(ctx,
			domain.DeviceNotificationPreference{DeviceID: id, Enabled: true, UpdatedAt: paired})
	}); err != nil {
		t.Fatalf("put device: %v", err)
	}
}

func deliveriesFor(t *testing.T, h *daemon, itemID domain.ItemID, deviceID domain.DeviceID) []domain.AttentionDelivery {
	t.Helper()
	var rows []domain.AttentionDelivery
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		listed, err := tx.ListAttentionDeliveries(t.Context())
		for _, row := range listed {
			if row.Value.ItemID == itemID && row.Value.DeviceID == deviceID {
				rows = append(rows, row.Value)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("list deliveries: %v", err)
	}
	return rows
}

// eventually polls until ok holds. The daemon under test runs its own
// listeners and store, which a synctest bubble cannot hold, so this waits in
// real time as the package's other whole-daemon tests do; the sender's ticker
// cadence itself is pinned under synctest in the signet package.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(daemonWaitBound)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not happen within %s", what, daemonWaitBound)
}

// TestDaemonNotifiesAPhoneOncePerItem is the sender's whole-daemon proof: an
// open item and a paired phone produce exactly one accepted notification
// carrying the app's link, further passes send nothing, and neither does a
// daemon restarted over the same store.
//
// A later pass is proved, not waited for: a device paired afterwards is
// notified only by a pass that also saw the phone's settled row.
//
//nolint:paralleltest // Serial: waitForItem gives the live daemon 2s, which parallel load can overrun.
func TestDaemonNotifiesAPhoneOncePerItem(t *testing.T) {
	root := t.TempDir()
	sink := newNtfySink(t, http.StatusOK)
	approval := "approval-" + domain.ItemID(daemoncompose.DefaultFakeRunID)
	link := "freeside://attention/items/" + string(approval) + "?channel=ntfy&attempt=1"
	accepted := func(h *daemon, device domain.DeviceID) func() bool {
		return func() bool {
			rows := deliveriesFor(t, h, approval, device)
			return len(rows) == 1 && rows[0].Status == domain.DeliveryChannelAccepted
		}
	}

	h := startNotifyingDaemon(t, root, sink.URL, nil)
	waitForItem(t, h.Attention, approval)
	pairDevice(t, h, "phone")
	eventually(t, "the phone's accepted notification", accepted(h, "phone"))
	// Only the phone is paired, so the one publish of the item's link names
	// the phone's topic.
	var phoneTopic string
	topics, clicks := sink.published()
	for i, click := range clicks {
		if click == link {
			phoneTopic = topics[i]
		}
	}
	if phoneTopic == "" {
		t.Fatalf("published tap links = %v, want %q", clicks, link)
	}
	sentToPhone := func() int {
		topics, clicks := sink.published()
		n := 0
		for i, click := range clicks {
			if topics[i] == phoneTopic && strings.HasPrefix(click, "freeside://attention/items/"+string(approval)+"?") {
				n++
			}
		}
		return n
	}

	pairDevice(t, h, "tablet")
	eventually(t, "a later pass notifying the tablet", accepted(h, "tablet"))
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := sentToPhone(); got != 1 {
		t.Fatalf("sent the phone %d notifications for the item before the restart, want 1", got)
	}

	restarted := startNotifyingDaemon(t, root, sink.URL, nil)
	pairDevice(t, restarted, "laptop")
	eventually(t, "a pass after the restart notifying the laptop", accepted(restarted, "laptop"))
	rows := deliveriesFor(t, restarted, approval, "phone")
	if err := restarted.Close(); err != nil {
		t.Fatalf("Close after restart: %v", err)
	}
	if got := sentToPhone(); got != 1 || len(rows) != 1 {
		t.Errorf("after a restart: sent the phone %d notifications and hold %d rows for the item, want 1 and 1", got, len(rows))
	}
}

// TestDaemonAnswersADiscussAskedWhileItsNotificationIsInFlight is #1946's
// reproduced failure, in one daemon: the operator discusses the feedback item
// after its notification is submitted and before the provider accepts it, so
// the acceptance lands on an item with a pending invocation intent. That
// intent is bound to the item's exact version. An acceptance that moved the
// version ended the engine loop in a durable stop; it now changes only the
// item's timing, and the discuss is dispatched and answered.
func TestDaemonAnswersADiscussAskedWhileItsNotificationIsInFlight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	approvalID := "approval-" + domain.ItemID(daemoncompose.DefaultFakeRunID)
	feedbackID := "feedback-" + domain.ItemID(daemoncompose.DefaultFakeRunID)
	sink := newNtfySink(t, http.StatusOK)

	// The publish handler runs on the sink's goroutine, so it takes the
	// daemon from a channel instead of sharing the test's variable.
	started := make(chan *daemon, 1)
	var once sync.Once
	asked := make(chan signet.AttentionItemSnapshot, 1)
	failed := make(chan error, 1)
	sink.onPublish = func(click string) {
		if !strings.HasPrefix(click, "freeside://attention/items/"+string(feedbackID)+"?") {
			return
		}
		once.Do(func() {
			attention := (<-started).Attention
			feedback, err := attention.GetAttentionItem(ctx, feedbackID)
			if err == nil {
				_, err = attention.Submit(ctx, signet.ClientCommand{
					CommandID: "discuss-in-flight", DeviceID: "phone", ExpectedEntityVersion: feedback.EntityVersion,
					Payload: signet.DecisionPayload{
						ItemID: feedbackID, Action: domain.ActionDiscuss,
						ItemVersion: feedback.Item.ItemVersion, Message: "advance the workflow",
					},
				})
			}
			if err != nil {
				failed <- err
				return
			}
			asked <- feedback
		})
	}

	h := startNotifyingDaemon(t, t.TempDir(), sink.URL, nil)
	started <- h
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	waitForItem(t, h.Attention, approvalID)
	pairDevice(t, h, "phone")
	// The approval's own notification moves its entity_version, so read it
	// for the command only once that delivery has settled.
	eventually(t, "the approval's accepted notification", func() bool {
		rows := deliveriesFor(t, h, approvalID, "phone")
		return len(rows) == 1 && rows[0].Status == domain.DeliveryChannelAccepted
	})
	approval, err := h.Attention.GetAttentionItem(ctx, approvalID)
	if err != nil {
		t.Fatalf("get approval: %v", err)
	}
	if _, err := h.Attention.Submit(ctx, signet.ClientCommand{
		CommandID: "approve-in-flight", DeviceID: "phone", ExpectedEntityVersion: approval.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: approvalID, Action: domain.ActionApprove, ItemVersion: approval.Item.ItemVersion,
		},
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}

	var before signet.AttentionItemSnapshot
	select {
	case before = <-asked:
	case err := <-failed:
		t.Fatalf("discuss during the feedback item's publish: %v", err)
	case <-time.After(daemonWaitBound):
		t.Fatalf("the feedback item's notification was not published within %s", daemonWaitBound)
	}
	if before.Item.Timing.DeliveryCount != 1 || before.Item.Timing.FirstAcceptedAt != nil {
		t.Fatalf("timing when the discuss was asked = %+v, want one submitted delivery, not yet accepted", before.Item.Timing)
	}

	eventually(t, "the discuss's accepted reply", func() bool {
		// A durable stop (#1946) never yields the reply, so fail on it now
		// rather than wait out the bound.
		if stops := durableStops(t, h); len(stops) > 0 {
			t.Fatalf("daemon recorded a durable stop before the discuss's reply: %+v", stops)
		}
		item, err := h.Attention.GetAttentionItem(ctx, feedbackID)
		if err != nil {
			t.Fatalf("get feedback: %v", err)
		}
		if item.Item.ConversationID == nil || item.Item.Timing.FirstAcceptedAt == nil {
			return false
		}
		conversation, err := h.Attention.GetConversation(ctx, *item.Item.ConversationID)
		if err != nil {
			t.Fatalf("get conversation: %v", err)
		}
		return len(conversation.Conversation.Messages) == 2 &&
			conversation.Conversation.Status == domain.ConversationIdle
	})
	after, err := h.Attention.GetAttentionItem(ctx, feedbackID)
	if err != nil {
		t.Fatalf("get feedback after the reply: %v", err)
	}
	// The discuss and its reply each moved the version; the acceptance that
	// landed between them did not.
	if got, want := after.Item.ItemVersion, before.Item.ItemVersion+2; got != want {
		t.Errorf("feedback item version = %d, want %d: only the discuss and its reply move it", got, want)
	}
	assertDaemonHealthy(t, h)
}

// TestDaemonSurvivesANotificationOutage: a provider that rejects every send,
// or cannot be reached at all, costs a logged warning per attempt and nothing
// else. The daemon keeps serving, the failed attempt is recorded as submitted
// with no acceptance, and the log names the status or the failure class but
// never the device's topic or the publish URL.
func TestDaemonSurvivesANotificationOutage(t *testing.T) {
	t.Parallel()
	approval := "approval-" + domain.ItemID(daemoncompose.DefaultFakeRunID)

	t.Run("rejected", func(t *testing.T) {
		t.Parallel()
		sink := newNtfySink(t, http.StatusServiceUnavailable)
		var logs lockedBuffer
		h := startNotifyingDaemon(t, t.TempDir(), sink.URL, &logs)
		t.Cleanup(func() { _ = h.Close() })
		waitForItem(t, h.Attention, approval)
		pairDevice(t, h, "phone")

		eventually(t, "the logged rejection", func() bool {
			return strings.Contains(logs.String(), "phone notification not sent")
		})
		rows := deliveriesFor(t, h, approval, "phone")
		if len(rows) != 1 || rows[0].Status != domain.DeliverySubmitted || rows[0].ChannelAcceptedAt != nil {
			t.Errorf("delivery rows = %+v, want one submitted attempt with no acceptance", rows)
		}
		assertDaemonHealthy(t, h)
		log := logs.String()
		if !strings.Contains(log, "ntfy returned status 503") || !strings.Contains(log, "item_id="+string(approval)) ||
			!strings.Contains(log, "device_id=phone") || !strings.Contains(log, "attempt=1") {
			t.Errorf("log = %s\nwant the item, device, attempt, and the provider's status", log)
		}
		topics, _ := sink.published()
		for _, secret := range append(topics, sink.URL, strings.TrimPrefix(sink.URL, "http://")) {
			if strings.Contains(log, secret) {
				t.Errorf("log carries %q:\n%s", secret, log)
			}
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()
		// An address that resets every connection, held until cleanup.
		goneURL := resettingServerURL(t)
		var logs lockedBuffer
		h := startNotifyingDaemon(t, t.TempDir(), goneURL, &logs)
		t.Cleanup(func() { _ = h.Close() })
		waitForItem(t, h.Attention, approval)
		pairDevice(t, h, "phone")

		eventually(t, "the logged transport failure", func() bool {
			return strings.Contains(logs.String(), "phone notification not sent")
		})
		assertDaemonHealthy(t, h)
		log := logs.String()
		if !strings.Contains(log, "ntfy connection failed") {
			t.Errorf("log = %s\nwant the failure's class", log)
		}
		// Every topic starts fs-, and the publish URL is the server's
		// address followed by the topic.
		for _, secret := range []string{"fs-", goneURL, strings.TrimPrefix(goneURL, "http://")} {
			if strings.Contains(log, secret) {
				t.Errorf("log carries %q:\n%s", secret, log)
			}
		}
	})
}

// TestDaemonWithoutTheSenderSendsNothing: a composition that does not ask for
// the sender never notifies. That keeps every other whole-daemon test from
// publishing to the default hosted server, and it is how the freesided
// command runs until #1924 starts the sender there.
//
//nolint:paralleltest // Serial: waitForItem gives the live daemon 2s, which parallel load can overrun.
func TestDaemonWithoutTheSenderSendsNothing(t *testing.T) {
	sink := newNtfySink(t, http.StatusOK)
	root := t.TempDir()
	seedTemplateStore(t, filepath.Join(root, "freeside.db"))
	h, err := run(t.Context(), nil, config{
		Environment:   environmentEphemeral,
		DBPath:        filepath.Join(root, "freeside.db"),
		FakeDriverDir: filepath.Join(root, "driver"),
		ListenAddr:    "127.0.0.1:0", ReconcileInterval: 5 * time.Millisecond,
		SeedWalkingSkeleton: true, FakeDriverEnabled: true, NtfyURL: sink.URL,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	approval := "approval-" + domain.ItemID(daemoncompose.DefaultFakeRunID)
	waitForItem(t, h.Attention, approval)
	pairDevice(t, h, "phone")

	time.Sleep(100 * time.Millisecond)
	if topics, _ := sink.published(); len(topics) != 0 {
		t.Errorf("published %d notifications with the sender off, want 0", len(topics))
	}
}

func assertDaemonHealthy(t *testing.T, h *daemon) {
	t.Helper()
	response, err := http.Get(h.Readiness().APIURL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Errorf("GET /health = %d, want 200", response.StatusCode)
	}
	if err := waitBriefly(h.Shell); err != nil {
		t.Errorf("daemon reported a component exit: %v", err)
	}
	for _, item := range durableStops(t, h) {
		t.Errorf("daemon recorded a durable stop: %+v", item)
	}
}

// durableStops returns the daemon's open durable-stop items. A durable stop
// leaves the listener up and Wait quiet; its item is the only sign of it.
func durableStops(t *testing.T, h *daemon) []domain.AttentionItem {
	t.Helper()
	var stops []domain.AttentionItem
	if err := h.Store.Read(context.Background(), func(tx *store.ReadTx) error {
		items, err := tx.ListOpenAttentionItems(context.Background(), domain.AttentionSystemHealth)
		for _, item := range items {
			if strings.HasPrefix(string(item.ID), daemonshell.DurableStopItemPrefix) {
				stops = append(stops, item)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("list system health items: %v", err)
	}
	return stops
}

// resettingServerURL returns the URL of a loopback listener that resets every
// connection it accepts: an ntfy server that can't be reached. A closed
// server's freed port won't do, because a parallel test can bind it before
// the daemon dials. This listener holds its port until cleanup, and a reset,
// unlike a listener that never accepts, fails at once with a non-timeout
// *net.OpError, which transportFailure in internal/signet/ntfy.go classes as
// a connection failure.
//
// It reads the whole request before the reset. A reset that reached the
// client before it wrote would leave the write to take the error; on Linux
// the next read then sees a clean EOF, which classes as "request failed".
func resettingServerURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			if req, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
				_, _ = io.Copy(io.Discard, req.Body)
			}
			// A zero linger turns Close into a reset.
			_ = conn.(*net.TCPConn).SetLinger(0)
			_ = conn.Close()
		}
	}()
	return "http://" + l.Addr().String()
}
