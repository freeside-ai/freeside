package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func listDevicesOverHTTP(t *testing.T, handler http.Handler, token string) (map[domain.DeviceID]signet.DeviceListEntry, string) {
	t.Helper()
	response := bearerRequest(t, handler, http.MethodGet, "/devices", "Bearer "+token, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /devices status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var entries []signet.DeviceListEntry
	if err := json.Unmarshal(response.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode device list: %v", err)
	}
	if !slices.IsSortedFunc(entries, func(a, b signet.DeviceListEntry) int {
		return strings.Compare(string(a.Device.ID), string(b.Device.ID))
	}) {
		t.Errorf("device list is not ordered by id: %s", response.Body.String())
	}
	byID := make(map[domain.DeviceID]signet.DeviceListEntry, len(entries))
	for _, entry := range entries {
		byID[entry.Device.ID] = entry
	}
	return byID, response.Body.String()
}

func TestHTTPListDevices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	callerToken, callerID := pairedDevice(t, f, "Caller")
	otherToken, otherID := pairedDevice(t, f, "Other")

	before, err := f.service.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(before) != 3 {
		t.Fatalf("listed %d devices, want the seeded one and two paired", len(before))
	}
	for _, entry := range before {
		if entry.LastSeenAt != nil {
			t.Errorf("device %q last_seen_at = %v before any authenticated request, want null",
				entry.Device.ID, entry.LastSeenAt)
		}
	}
	revision := f.revision(t)

	firstSeen := *f.now
	entries, _ := listDevicesOverHTTP(t, handler, callerToken)
	caller := entries[callerID]
	if caller.LastSeenAt == nil || !caller.LastSeenAt.Equal(firstSeen) {
		t.Fatalf("caller last_seen_at = %v, want its own request at %v", caller.LastSeenAt, firstSeen)
	}
	if caller.EntityVersion != 1 || caller.Device.Status != domain.DeviceActive || caller.Device.DisplayName != "Caller" {
		t.Errorf("caller entry = %+v, want the active version-1 device it paired as", caller)
	}
	if entries[otherID].LastSeenAt != nil || entries[f.device.ID].LastSeenAt != nil {
		t.Errorf("devices that never authenticated report last_seen_at: %+v", entries)
	}

	*f.now = firstSeen.Add(5*time.Minute - time.Second)
	entries, _ = listDevicesOverHTTP(t, handler, callerToken)
	if got := entries[callerID].LastSeenAt; got == nil || !got.Equal(firstSeen) {
		t.Fatalf("last_seen_at inside the granularity = %v, want the first instant %v", got, firstSeen)
	}
	*f.now = firstSeen.Add(5 * time.Minute)
	entries, _ = listDevicesOverHTTP(t, handler, callerToken)
	if got := entries[callerID].LastSeenAt; got == nil || !got.Equal(*f.now) {
		t.Fatalf("last_seen_at at the granularity = %v, want %v", got, *f.now)
	}
	if got := f.revision(t); got != revision {
		t.Fatalf("recording activity moved the server revision %d -> %d", revision, got)
	}
	if got := entries[callerID].EntityVersion; got != 1 {
		t.Fatalf("recording activity moved the caller's entity_version to %d", got)
	}

	otherSeen := *f.now
	if response := bearerRequest(t, handler, http.MethodGet, "/sync/revision", "Bearer "+otherToken, nil); response.Code != http.StatusOK {
		t.Fatalf("other device read status = %d, want 200", response.Code)
	}
	*f.now = f.now.Add(time.Hour)
	revoke := bearerRequest(t, handler, http.MethodPost, "/devices/"+string(otherID)+"/revoke", "Bearer "+callerToken, nil)
	if revoke.Code != http.StatusOK {
		t.Fatalf("revoke status = %d body=%s, want 200", revoke.Code, revoke.Body.String())
	}
	entries, body := listDevicesOverHTTP(t, handler, callerToken)
	other := entries[otherID]
	if other.Device.Status != domain.DeviceRevoked || other.Device.RevokedAt == nil || other.EntityVersion != 2 {
		t.Fatalf("revoked entry = %+v, want revoked at entity_version 2", other)
	}
	if other.AsOfRevision != f.revision(t) || f.revision(t) != revision+1 {
		t.Errorf("revoked as_of_revision = %d at server revision %d, want the one revoking write after %d",
			other.AsOfRevision, f.revision(t), revision)
	}
	if other.LastSeenAt == nil || !other.LastSeenAt.Equal(otherSeen) {
		t.Errorf("revoked device last_seen_at = %v, want the instant it was last seen, %v", other.LastSeenAt, otherSeen)
	}
	if len(entries) != 3 {
		t.Errorf("listed %d devices after revocation, want 3: a revoked device stays listed", len(entries))
	}

	assertNoCredentialMaterial(t, f, body, callerToken, otherToken)
}

func assertNoCredentialMaterial(t *testing.T, f fixture, body string, tokens ...string) {
	t.Helper()
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode raw device list: %v", err)
	}
	for _, entry := range raw {
		if got, want := slices.Sorted(maps.Keys(entry)), []string{"as_of_revision", "device", "entity_version", "last_seen_at", "notifications_enabled"}; !slices.Equal(got, want) {
			t.Errorf("entry fields = %v, want %v", got, want)
		}
		var device map[string]json.RawMessage
		if err := json.Unmarshal(entry["device"], &device); err != nil {
			t.Fatalf("decode raw device: %v", err)
		}
		if got, want := slices.Sorted(maps.Keys(device)), []string{"display_name", "id", "paired_at", "revoked_at", "scope", "status"}; !slices.Equal(got, want) {
			t.Errorf("device fields = %v, want %v", got, want)
		}
	}

	forbidden := []string{"fsd1.", "sha256:", "credential", "public_key", "device_token", "ntfy", "topic"}
	for _, token := range tokens {
		parts := strings.Split(token, ".")
		forbidden = append(forbidden, token, parts[len(parts)-1])
	}
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		devices, err := tx.ListDevices(context.Background())
		if err != nil {
			return err
		}
		for _, device := range devices {
			credential, err := tx.GetDeviceCredential(context.Background(), device.Value.ID)
			if err != nil {
				continue
			}
			forbidden = append(forbidden, credential.Credential)
		}
		return nil
	}); err != nil {
		t.Fatalf("read stored credentials: %v", err)
	}
	for _, secret := range forbidden {
		if strings.Contains(body, secret) {
			t.Errorf("device list body contains credential material %q: %s", secret, body)
		}
	}
}

func TestHTTPActivityRecordingFailureDoesNotDenyTheRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var logs bytes.Buffer
	service := signet.NewService(f.store,
		signet.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	handler := signet.NewHTTPHandler(service, func(*http.Request) (signet.AuthorizedDevice, bool) {
		return signet.AuthorizedDevice{ID: "device-without-a-row", Scope: domain.DeviceScopeOperator}, true
	})

	for range 2 {
		response := bearerRequest(t, handler, http.MethodGet, "/devices", "Bearer unused", nil)
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s, want 200 despite the failed activity write", response.Code, response.Body.String())
		}
		var entries []signet.DeviceListEntry
		if err := json.Unmarshal(response.Body.Bytes(), &entries); err != nil {
			t.Fatalf("decode device list: %v", err)
		}
		for _, entry := range entries {
			if entry.LastSeenAt != nil {
				t.Errorf("device %q last_seen_at = %v, want null: every request came from an unrecorded device",
					entry.Device.ID, entry.LastSeenAt)
			}
		}
	}
	if got := strings.Count(logs.String(), `level=WARN msg="record device activity"`); got != 2 {
		t.Errorf("failed activity write warnings = %d, want 2:\n%s", got, logs.String())
	}
}

func TestHTTPCanceledRequestActivityLogsAtDebug(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var logs bytes.Buffer
	service := signet.NewService(f.store,
		signet.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	handler := signet.NewHTTPHandler(service, func(*http.Request) (signet.AuthorizedDevice, bool) {
		return signet.AuthorizedDevice{ID: f.device.ID, Scope: domain.DeviceScopeOperator}, true
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/devices", nil)
	request.Header.Set("Authorization", "Bearer unused")
	handler.ServeHTTP(httptest.NewRecorder(), request)

	got := logs.String()
	if strings.Contains(got, `level=WARN msg="record device activity"`) ||
		!strings.Contains(got, `level=DEBUG msg="record device activity"`) {
		t.Errorf("canceled activity write must log at debug, not warn:\n%s", got)
	}
}

func TestHTTPActivityWriteSkippedInsideGranularity(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	t0 := *f.now
	now := t0
	var logs bytes.Buffer
	service := signet.NewService(f.store,
		signet.WithClock(func() time.Time { return now }),
		signet.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	handler := signet.NewHTTPHandler(service, func(*http.Request) (signet.AuthorizedDevice, bool) {
		return signet.AuthorizedDevice{ID: f.device.ID, Scope: domain.DeviceScopeOperator}, true
	})

	entries, _ := listDevicesOverHTTP(t, handler, "unused")
	if got := entries[f.device.ID].LastSeenAt; got == nil || !got.Equal(t0) {
		t.Fatalf("initial last_seen_at = %v, want %v", got, t0)
	}

	canceledRequest := func() {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/devices", nil)
		request.Header.Set("Authorization", "Bearer unused")
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}

	now = t0.Add(5*time.Minute - time.Second)
	canceledRequest()
	if strings.Contains(logs.String(), `record device activity`) {
		t.Fatalf("throttled request inside granularity logged an activity write:\n%s", logs.String())
	}

	now = t0.Add(5 * time.Minute)
	canceledRequest()
	if got := logs.String(); strings.Contains(got, `level=WARN msg="record device activity"`) ||
		!strings.Contains(got, `level=DEBUG msg="record device activity"`) {
		t.Fatalf("canceled request after granularity must log at debug, not warn:\n%s", got)
	}

	entries, _ = listDevicesOverHTTP(t, handler, "unused")
	if got := entries[f.device.ID].LastSeenAt; got == nil || !got.Equal(now) {
		t.Fatalf("last_seen_at after failed activity write = %v, want %v", got, now)
	}
}
