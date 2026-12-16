package signet_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func (f fixture) deliveries(t *testing.T) []domain.AttentionDelivery {
	t.Helper()
	var rows []domain.AttentionDelivery
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		listed, err := tx.ListAttentionDeliveries(context.Background())
		for _, row := range listed {
			rows = append(rows, row.Value)
		}
		return err
	}); err != nil {
		t.Fatalf("ListAttentionDeliveries: %v", err)
	}
	return rows
}

func newDispatchFixture(t *testing.T) deliveryFixture {
	t.Helper()
	f := newDeliveryFixture(t)
	f.setNotifications(t, f.device.ID, true, f.device.PairedAt)
	return f
}

func (f fixture) setNotifications(t *testing.T, id domain.DeviceID, enabled bool, at time.Time) {
	t.Helper()
	if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.SetDeviceNotificationPreference(context.Background(),
			domain.DeviceNotificationPreference{DeviceID: id, Enabled: enabled, UpdatedAt: at})
	}); err != nil {
		t.Fatalf("set notifications %q: %v", id, err)
	}
}

func (f deliveryFixture) pass(t *testing.T, service *signet.Service) []error {
	t.Helper()
	var reported []error
	if err := service.DeliverOwed(context.Background(), func(err error) { reported = append(reported, err) }); err != nil {
		t.Fatalf("DeliverOwed: %v", err)
	}
	return reported
}

func TestDeliverOwedNotifiesEachDeviceOnce(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)

	if reported := f.pass(t, f.service); len(reported) != 0 {
		t.Fatalf("first pass reported %v, want nothing", reported)
	}
	rows := f.deliveries(t)
	if len(rows) != 1 || rows[0].Status != domain.DeliveryChannelAccepted || rows[0].ChannelAcceptedAt == nil ||
		rows[0].ItemID != f.item.ID || rows[0].DeviceID != f.device.ID || rows[0].Attempt != 1 {
		t.Fatalf("delivery rows = %+v, want one channel_accepted first attempt", rows)
	}

	f.pass(t, f.service)
	restarted := signet.NewService(f.store,
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithNtfy(signet.NtfyConfig{BaseURL: f.server.URL, Client: f.server.Client(), TopicKey: testTopicKey}))
	*f.now = (*f.now).Add(48 * time.Hour)
	f.pass(t, restarted)

	if published := f.ntfy.recorded(t); len(published) != 1 {
		t.Errorf("published %d notifications across three passes and a restart, want 1", len(published))
	}
	if rows := f.deliveries(t); len(rows) != 1 {
		t.Errorf("delivery rows = %+v, want the one accepted attempt and no other", rows)
	}
}

func TestDeliveryRetryWithoutRevisionAndAfterRevocation(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	f.seedDevice(t, "device-admin")
	f.ntfy.status = http.StatusServiceUnavailable
	if failures := f.pass(t, f.service); len(failures) != 1 {
		t.Fatalf("first attempt: %v", failures)
	}
	revision := f.revision(t)
	*f.now = f.now.Add(time.Minute - time.Nanosecond)
	if failures := f.pass(t, f.service); len(failures) != 0 || f.revision(t) != revision {
		t.Fatalf("early retry: %v", failures)
	}
	*f.now = f.now.Add(time.Nanosecond)
	if failures := f.pass(t, f.service); len(failures) != 1 {
		t.Fatalf("due retry: %v", failures)
	}
	if _, err := f.service.Revoke(t.Context(), "device-admin", f.device.ID); err != nil {
		t.Fatal(err)
	}
	*f.now = f.now.Add(time.Hour)
	if failures := f.pass(t, f.service); len(failures) != 0 || len(f.ntfy.recorded(t)) != 2 {
		t.Fatalf("revoked retry: %v", failures)
	}
}

func TestDeliverOwedHonorsTheNotificationsSwitch(t *testing.T) {
	t.Parallel()

	t.Run("a device never turned on", func(t *testing.T) {
		f := newDeliveryFixture(t)
		if reported := f.pass(t, f.service); len(reported) != 0 {
			t.Errorf("reported %v, want nothing", reported)
		}
		if rows := f.deliveries(t); len(rows) != 0 {
			t.Errorf("delivery rows = %+v, want none for a device with no switch", rows)
		}
	})

	t.Run("a device turned off", func(t *testing.T) {
		f := newDeliveryFixture(t)
		f.setNotifications(t, f.device.ID, false, f.device.PairedAt)
		f.pass(t, f.service)
		if rows := f.deliveries(t); len(rows) != 0 {
			t.Errorf("delivery rows = %+v, want none for a device turned off", rows)
		}
	})

	t.Run("a device turned on after the item was created", func(t *testing.T) {
		f := newDeliveryFixture(t)
		f.setNotifications(t, f.device.ID, true, f.item.CreatedAt.Add(time.Second))
		f.pass(t, f.service)
		if rows := f.deliveries(t); len(rows) != 0 {
			t.Errorf("delivery rows = %+v, want none for an item already open when the switch went on", rows)
		}
	})

	t.Run("a device turned off while a retry is due", func(t *testing.T) {
		f := newDispatchFixture(t)
		f.ntfy.status = http.StatusServiceUnavailable
		if reported := f.pass(t, f.service); len(reported) != 1 {
			t.Fatalf("first pass reported %v, want one failure", reported)
		}
		f.setNotifications(t, f.device.ID, false, *f.now)
		f.ntfy.status = http.StatusOK
		*f.now = (*f.now).Add(time.Hour)
		if reported := f.pass(t, f.service); len(reported) != 0 {
			t.Errorf("reported %v, want nothing", reported)
		}
		if rows := f.deliveries(t); len(rows) != 1 {
			t.Errorf("delivery rows = %+v, want only the first failed attempt", rows)
		}
	})
}

func TestDeliverOwedReportsNoTopic(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	f.ntfy.status = http.StatusInternalServerError
	rejected := f.pass(t, f.service)
	topic := f.ntfy.recorded(t)[0].topic
	serverURL := f.server.URL
	f.server.Close()
	*f.now = (*f.now).Add(time.Minute)

	unreachable := f.pass(t, f.service)
	if len(rejected) != 1 || len(unreachable) != 1 || !errors.Is(unreachable[0], signet.ErrChannelUnreachable) {
		t.Fatalf("reported %v then %v, want a rejection then an unreachable provider", rejected, unreachable)
	}
	for _, reported := range []error{rejected[0], unreachable[0]} {
		for _, secret := range []string{topic, serverURL, strings.TrimPrefix(serverURL, "http://")} {
			if strings.Contains(reported.Error(), secret) {
				t.Errorf("reported error %q carries %q", reported, secret)
			}
		}
	}
}

func TestDeliverOwedPublishesTheGenericHint(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	f.pass(t, f.service)

	published := f.ntfy.recorded(t)
	if len(published) != 1 {
		t.Fatalf("published %d notifications, want 1", len(published))
	}
	got := published[0]
	if got.title != "Attention needed" {
		t.Errorf("title = %q, want %q", got.title, "Attention needed")
	}
	if got.body != "ready for final review" {
		t.Errorf("body = %q, want the item's type in words", got.body)
	}
	if want := "freeside://attention/items/item-1?channel=ntfy&attempt=1"; got.click != want {
		t.Errorf("tap link = %q, want %q", got.click, want)
	}
}

type recordingRoundTripper func(*http.Request) (*http.Response, error)

func (fn recordingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestRunDeliveriesSendsANewItemWithoutWaitingForTheInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newServiceFixture(t, false, true)
		var published atomic.Int64
		service := signet.NewService(f.store,
			signet.WithClock(func() time.Time { return *f.now }),
			signet.WithNtfy(signet.NtfyConfig{
				BaseURL: "http://127.0.0.1",
				Client: &http.Client{Transport: recordingRoundTripper(func(r *http.Request) (*http.Response, error) {
					published.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       http.NoBody,
						Header:     make(http.Header),
						Request:    r,
					}, nil
				})},
				TopicKey: testTopicKey,
			}),
		)
		f.setNotifications(t, f.device.ID, true, f.device.PairedAt)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- service.RunDeliveries(ctx, time.Hour, nil)
		}()

		synctest.Wait()
		if got := published.Load(); got != 0 {
			t.Fatalf("published %d notifications before any item existed, want 0", got)
		}

		item := f.item
		if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
			return storetest.BindSubject(context.Background(), tx, &item)
		}); err != nil {
			t.Fatalf("BindSubject: %v", err)
		}
		if err := service.PutItem(context.Background(), item); err != nil {
			t.Fatalf("PutItem: %v", err)
		}

		synctest.Sleep(time.Second)
		if got := published.Load(); got != 1 {
			t.Fatalf("published %d notifications within the one-second gap, want 1", got)
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("RunDeliveries returned %v, want nil", err)
		}
	})
}
