package signet

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	pairingCodeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	pairingCodeLength   = 8
	pairingCodeTTL      = 10 * time.Minute
)

const deviceTokenPrefix = "fsd1"

var ErrPairingRejected = errors.New("pairing code is unknown, expired, or already consumed")

type PairingGrant struct {
	DeviceToken      string           `json:"device_token"`
	Device           DeviceSnapshot   `json:"device"`
	NtfySubscription NtfySubscription `json:"ntfy_subscription"`
	Facts            PairingFacts     `json:"facts"`
}

type PairingFacts struct {
	HostDisplayName string                `json:"host_display_name"`
	CodeExpiresAt   time.Time             `json:"code_expires_at"`
	ConnectionMode  domain.ConnectionMode `json:"connection_mode"`
	GrantedScope    domain.DeviceScope    `json:"granted_scope"`
}

type HostFacts struct {
	DisplayName    string
	ConnectionMode domain.ConnectionMode
}

func (h HostFacts) validate() error {
	if h.DisplayName == "" {
		return fmt.Errorf("host display name: %w", domain.ErrEmptyField)
	}
	if !slices.Contains(domain.AllConnectionModes, h.ConnectionMode) {
		return fmt.Errorf("connection mode %q is not registered", h.ConnectionMode)
	}
	return nil
}

func (s *Service) pairingFacts(code domain.PairingCode) PairingFacts {
	return PairingFacts{
		HostDisplayName: s.hostFacts.DisplayName,
		CodeExpiresAt:   code.ExpiresAt.UTC(),
		ConnectionMode:  s.hostFacts.ConnectionMode,
		GrantedScope:    code.Scope,
	}
}

func pairingCodeRedeemable(code domain.PairingCode, now time.Time) bool {
	return code.ConsumedAt == nil && now.Before(code.ExpiresAt)
}

type DeviceSnapshot struct {
	AsOfRevision  int64         `json:"as_of_revision"`
	EntityVersion int64         `json:"entity_version"`
	Device        domain.Device `json:"device"`
}

func deviceSnapshot(device domain.Device, snapshot store.Snapshot) DeviceSnapshot {
	return DeviceSnapshot{
		AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion, Device: device,
	}
}

type DeviceListEntry struct {
	AsOfRevision         int64         `json:"as_of_revision"`
	EntityVersion        int64         `json:"entity_version"`
	Device               domain.Device `json:"device"`
	LastSeenAt           *time.Time    `json:"last_seen_at"`
	NotificationsEnabled bool          `json:"notifications_enabled"`
}

func (s *Service) MintPairingCode(ctx context.Context, scope domain.DeviceScope) (string, domain.PairingCode, error) {
	if len(s.pairingKey) == 0 {
		return "", domain.PairingCode{}, errors.New("mint pairing code: no pairing key configured")
	}
	plaintext, err := s.randomPairingCode()
	if err != nil {
		return "", domain.PairingCode{}, fmt.Errorf("mint pairing code: %w", err)
	}
	now := s.now()
	code := domain.PairingCode{
		CodeHash:  s.pairingCodeHash(plaintext),
		CreatedAt: now,
		ExpiresAt: now.Add(pairingCodeTTL),
		Scope:     scope,
	}
	if err := code.Validate(); err != nil {
		return "", domain.PairingCode{}, fmt.Errorf("mint pairing code: %w", err)
	}
	err = s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MintPairingCode(ctx, code)
	})
	if err != nil {
		return "", domain.PairingCode{}, err
	}
	return plaintext, code, nil
}

func (s *Service) PreviewPairing(ctx context.Context, plaintext string) (PairingFacts, error) {
	if err := s.hostFacts.validate(); err != nil {
		return PairingFacts{}, fmt.Errorf("preview pairing: %w", err)
	}
	if len(s.pairingKey) == 0 {
		return PairingFacts{}, fmt.Errorf("preview pairing: no pairing key: %w", ErrPairingRejected)
	}
	codeHash := s.pairingCodeHash(normalizePairingCode(plaintext))
	var facts PairingFacts
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		code, err := tx.GetPairingCode(ctx, codeHash)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("preview pairing: %w", ErrPairingRejected)
			}
			return err
		}
		if !pairingCodeRedeemable(code, s.now()) {
			return fmt.Errorf("preview pairing: %w", ErrPairingRejected)
		}
		facts = s.pairingFacts(code)
		return nil
	})
	if err != nil {
		return PairingFacts{}, err
	}
	return facts, nil
}

func (s *Service) Pair(ctx context.Context, plaintext, displayName string) (PairingGrant, error) {
	if displayName == "" {
		return PairingGrant{}, fmt.Errorf("pair device: display_name: %w", domain.ErrEmptyField)
	}
	if err := s.hostFacts.validate(); err != nil {
		return PairingGrant{}, fmt.Errorf("pair device: %w", err)
	}
	if len(s.pairingKey) == 0 {
		return PairingGrant{}, fmt.Errorf("pair device: no pairing key: %w", ErrPairingRejected)
	}
	codeHash := s.pairingCodeHash(normalizePairingCode(plaintext))
	deviceID, token, credential, err := s.newDeviceIdentity()
	if err != nil {
		return PairingGrant{}, fmt.Errorf("pair device: %w", err)
	}
	subscription, err := s.ntfySubscription(deviceID)
	if err != nil {
		return PairingGrant{}, fmt.Errorf("pair device: %w", err)
	}

	var grant PairingGrant
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		code, err := tx.GetPairingCode(ctx, codeHash)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("pair device: %w", ErrPairingRejected)
			}
			return err
		}
		now := s.now()
		if !pairingCodeRedeemable(code, now) {
			return fmt.Errorf("pair device: %w", ErrPairingRejected)
		}
		if now.Before(code.CreatedAt) {
			now = code.CreatedAt
		}
		if err := tx.PutDevice(ctx, domain.Device{
			ID: deviceID, DisplayName: displayName,
			Status: domain.DeviceActive, PairedAt: now, Scope: code.Scope,
		}); err != nil {
			return err
		}
		if err := tx.RecordDeviceCredential(ctx, domain.DeviceCredential{
			DeviceID: deviceID, Kind: domain.CredentialHash, Credential: credential,
		}); err != nil {
			return err
		}
		if err := tx.ConsumePairingCode(ctx, codeHash, deviceID, now); err != nil {
			if errors.Is(err, store.ErrImmutableConflict) {
				return fmt.Errorf("pair device: %w", ErrPairingRejected)
			}
			return err
		}
		device, snap, err := tx.GetDeviceSnapshot(ctx, deviceID)
		if err != nil {
			return err
		}
		grant = PairingGrant{
			DeviceToken: token, Device: deviceSnapshot(device, snap), NtfySubscription: subscription,
			Facts: s.pairingFacts(code),
		}
		return nil
	})
	if err != nil {
		return PairingGrant{}, err
	}
	return grant, nil
}

func normalizePairingCode(typed string) string {
	var code strings.Builder
	code.Grow(len(typed))
	for _, r := range strings.ToUpper(typed) {
		switch r {
		case '-', ' ':
			continue
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		code.WriteRune(r)
	}
	return code.String()
}

func (s *Service) pairingCodeHash(plaintext string) domain.Digest {
	mac := hmac.New(sha256.New, s.pairingKey)
	mac.Write([]byte(plaintext))
	return domain.Digest(contentaddr.Format(mac.Sum(nil)))
}

func (s *Service) randomPairingCode() (string, error) {
	var raw [pairingCodeLength]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", fmt.Errorf("generate code: %w", err)
	}
	code := make([]byte, pairingCodeLength)
	for i, b := range raw {
		code[i] = pairingCodeAlphabet[int(b)%len(pairingCodeAlphabet)]
	}
	return string(code), nil
}

func (s *Service) newDeviceIdentity() (domain.DeviceID, string, string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", "", "", fmt.Errorf("generate device id: %w", err)
	}
	deviceID := domain.DeviceID(hex.EncodeToString(raw[:]))
	var secret [32]byte
	if _, err := io.ReadFull(rand.Reader, secret[:]); err != nil {
		return "", "", "", fmt.Errorf("generate token secret: %w", err)
	}
	token := deviceTokenPrefix +
		"." + base64.RawURLEncoding.EncodeToString([]byte(deviceID)) +
		"." + base64.RawURLEncoding.EncodeToString(secret[:])
	return deviceID, token, credentialDigest(token), nil
}

func credentialDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return contentaddr.Format(sum[:])
}
