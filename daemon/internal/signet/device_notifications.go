package signet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrDeviceRevoked = errors.New("device is revoked")

var errNotificationsReplay = errors.New("notifications switch replay: entry captured")

func (s *Service) SetDeviceNotifications(
	ctx context.Context, caller, id domain.DeviceID, enabled bool,
) (DeviceListEntry, error) {
	var out DeviceListEntry
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateActiveOperator(ctx, tx, caller); err != nil {
			return fmt.Errorf("set notifications of device %q: caller %w", id, err)
		}
		device, snap, err := tx.GetDeviceSnapshot(ctx, id)
		if err != nil {
			return fmt.Errorf("set notifications of device %q: %w", id, err)
		}
		if device.Status != domain.DeviceActive {
			return fmt.Errorf("set notifications of device %q: %w", id, ErrDeviceRevoked)
		}
		pref, err := tx.GetDeviceNotificationPreference(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			pref = domain.DeviceNotificationPreference{DeviceID: id}
		case err != nil:
			return fmt.Errorf("set notifications of device %q: %w", id, err)
		}
		replay := pref.Enabled == enabled
		if !replay {
			pref = domain.DeviceNotificationPreference{DeviceID: id, Enabled: enabled, UpdatedAt: s.now().UTC()}
			if err := tx.SetDeviceNotificationPreference(ctx, pref); err != nil {
				return fmt.Errorf("set notifications of device %q: %w", id, err)
			}
		}
		activity, err := tx.ListDeviceActivity(ctx)
		if err != nil {
			return fmt.Errorf("set notifications of device %q: %w", id, err)
		}
		out = deviceListEntry(device, snap, activity, pref.Enabled)
		if replay {
			return errNotificationsReplay
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNotificationsReplay) {
		return DeviceListEntry{}, err
	}
	return out, nil
}

func deviceListEntry(
	device domain.Device, snap store.Snapshot, activity map[domain.DeviceID]time.Time, notificationsEnabled bool,
) DeviceListEntry {
	entry := DeviceListEntry{
		AsOfRevision: snap.AsOfRevision, EntityVersion: snap.EntityVersion,
		Device: device, NotificationsEnabled: notificationsEnabled && device.Status == domain.DeviceActive &&
			device.Scope.ReceivesDeliveries(),
	}
	if lastSeenAt, ok := activity[device.ID]; ok {
		entry.LastSeenAt = &lastSeenAt
	}
	return entry
}

type deviceNotificationsRequest struct {
	Enabled *bool `json:"enabled"`
}

func (h httpHandler) setDeviceNotifications(w http.ResponseWriter, r *http.Request, caller domain.DeviceID) {
	var request deviceNotificationsRequest
	if err := decodeRequest(w, r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if request.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "enabled is required"})
		return
	}
	entry, err := h.service.SetDeviceNotifications(
		r.Context(), caller, domain.DeviceID(r.PathValue("device_id")), *request.Enabled)
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
			return
		}
		if errors.Is(err, ErrDeviceRevoked) {
			writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}
