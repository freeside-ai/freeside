package signet

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrDeviceNotActive = errors.New("device is not active")

var ErrDeviceScopeRefused = errors.New("device scope does not allow this request")

func readCallingDevice(ctx context.Context, tx *store.WriteTx, id domain.DeviceID) (domain.Device, error) {
	device, err := tx.GetDevice(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.Device{}, fmt.Errorf("device %q: %w", id, ErrDeviceNotActive)
		}
		return domain.Device{}, err
	}
	return device, nil
}

func refuseUnlessActive(device domain.Device) error {
	if device.Status != domain.DeviceActive {
		return fmt.Errorf("device %q: %w", device.ID, ErrDeviceNotActive)
	}
	return nil
}

func refuseUnlessMaySend(device domain.Device, kind domain.CommandKind) error {
	if !device.Scope.MaySend(kind) {
		return fmt.Errorf("device %q scope %q sending %q: %w", device.ID, device.Scope, kind, ErrDeviceScopeRefused)
	}
	return nil
}

func gateActiveOperator(ctx context.Context, tx *store.WriteTx, id domain.DeviceID) error {
	device, err := readCallingDevice(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := refuseUnlessActive(device); err != nil {
		return err
	}
	if device.Scope != domain.DeviceScopeOperator {
		return fmt.Errorf("device %q scope %q: %w", id, device.Scope, ErrDeviceScopeRefused)
	}
	return nil
}

func gateActiveCommandSender(ctx context.Context, tx *store.WriteTx, id domain.DeviceID, kind domain.CommandKind) error {
	device, err := readCallingDevice(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := refuseUnlessActive(device); err != nil {
		return err
	}
	return refuseUnlessMaySend(device, kind)
}

func gateCommandSenderScope(ctx context.Context, tx *store.WriteTx, id domain.DeviceID, kind domain.CommandKind) error {
	device, err := readCallingDevice(ctx, tx, id)
	if err != nil {
		return err
	}
	return refuseUnlessMaySend(device, kind)
}

func gateSubmitTaskScope(ctx context.Context, tx *store.WriteTx, id domain.DeviceID, payload SubmitTaskPayload) error {
	device, err := readCallingDevice(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := refuseUnlessMaySend(device, domain.CommandKindSubmitTask); err != nil {
		return err
	}
	if len(payload.Attachments) != 0 && !device.Scope.MayNameAttachments() {
		return fmt.Errorf("device %q scope %q naming attachments: %w", id, device.Scope, ErrDeviceScopeRefused)
	}
	return nil
}

func NewRequestAuthorizer(st *store.Store) RequestAuthorizer {
	return func(r *http.Request) (AuthorizedDevice, bool) {
		token, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok {
			return AuthorizedDevice{}, false
		}
		deviceID, ok := parseDeviceToken(token)
		if !ok {
			return AuthorizedDevice{}, false
		}
		presented := credentialDigest(token)
		authorized := false
		var scope domain.DeviceScope
		err := st.Read(r.Context(), func(tx *store.ReadTx) error {
			credential, err := tx.GetDeviceCredential(r.Context(), deviceID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return nil
				}
				return err
			}
			device, err := tx.GetDevice(r.Context(), deviceID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return nil
				}
				return err
			}
			authorized = credential.Kind == domain.CredentialHash &&
				subtle.ConstantTimeCompare([]byte(credential.Credential), []byte(presented)) == 1 &&
				device.Status == domain.DeviceActive
			scope = device.Scope
			return nil
		})
		if err != nil || !authorized {
			return AuthorizedDevice{}, false
		}
		return AuthorizedDevice{ID: deviceID, Scope: scope}, true
	}
}

func bearerToken(header string) (string, bool) {
	scheme, credential, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	credential = strings.TrimLeft(credential, " ")
	if credential == "" {
		return "", false
	}
	return credential, true
}

func parseDeviceToken(token string) (domain.DeviceID, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != deviceTokenPrefix || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(raw) == 0 {
		return "", false
	}
	return domain.DeviceID(raw), true
}

var errRevokeReplay = errors.New("idempotent revocation replay: recorded snapshot captured")

func (s *Service) Revoke(ctx context.Context, caller, id domain.DeviceID) (DeviceSnapshot, error) {
	var out DeviceSnapshot
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateActiveOperator(ctx, tx, caller); err != nil {
			return fmt.Errorf("revoke device %q: caller %w", id, err)
		}
		device, snap, err := tx.GetDeviceSnapshot(ctx, id)
		if err != nil {
			return fmt.Errorf("revoke device %q: %w", id, err)
		}
		if device.Status == domain.DeviceRevoked {
			out = deviceSnapshot(device, snap)
			return errRevokeReplay
		}
		now := s.now()
		if now.Before(device.PairedAt) {
			now = device.PairedAt
		}
		revoked := device
		revoked.Status = domain.DeviceRevoked
		revoked.RevokedAt = &now
		if err := tx.PutDevice(ctx, revoked); err != nil {
			return fmt.Errorf("revoke device %q: %w", id, err)
		}
		device, snap, err = tx.GetDeviceSnapshot(ctx, id)
		if err != nil {
			return fmt.Errorf("revoke device %q: %w", id, err)
		}
		out = deviceSnapshot(device, snap)
		return nil
	})
	if err != nil && !errors.Is(err, errRevokeReplay) {
		return DeviceSnapshot{}, err
	}
	return out, nil
}

const deviceActivityGranularity = 5 * time.Minute

func (s *Service) recordDeviceActivity(ctx context.Context, id domain.DeviceID) {
	err := s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.TouchDeviceActivity(ctx, id, s.now(), deviceActivityGranularity)
	})
	if err == nil {
		return
	}
	if ended := ctx.Err(); ended != nil && errors.Is(err, ended) {
		s.logger.Debug("record device activity", "device_id", id, "error", err)
		return
	}
	s.logger.Warn("record device activity", "device_id", id, "error", err)
}

func (s *Service) ListDevices(ctx context.Context) ([]DeviceListEntry, error) {
	var out []DeviceListEntry
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		devices, err := tx.ListDevices(ctx)
		if err != nil {
			return err
		}
		activity, err := tx.ListDeviceActivity(ctx)
		if err != nil {
			return err
		}
		prefs, err := tx.ListDeviceNotificationPreferences(ctx)
		if err != nil {
			return err
		}
		out = make([]DeviceListEntry, 0, len(devices))
		for _, device := range devices {
			if err := validateSnapshot(state, device.Snapshot); err != nil {
				return fmt.Errorf("device %q: %w", device.Value.ID, err)
			}
			out = append(out, deviceListEntry(device.Value, device.Snapshot, activity, prefs[device.Value.ID].Enabled))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	return out, nil
}
