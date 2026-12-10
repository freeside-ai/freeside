package store

import (
	"context"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestDeviceScopeMigrationGivesStoredDevicesAndCodesOperator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0165_")
	const at = "2026-01-02T03:04:05Z"
	const later = "2026-01-02T03:14:05Z"
	consumedHash := "sha256:" + strings.Repeat("aa", 32)
	freshHash := "sha256:" + strings.Repeat("bb", 32)
	execAll(t, ctx, db,
		`INSERT INTO devices (id, status, entity_version, as_of_revision, body) VALUES ('device-1', 'active', 1, 1,
		 '{"id":"device-1","display_name":"Mac","status":"active","paired_at":"`+at+`","revoked_at":null}')`,
		`INSERT INTO pairing_codes (code_hash, created_at, expires_at, consumed_at, device_id, body) VALUES
		 ('`+consumedHash+`', '`+at+`', '`+later+`', '`+at+`', 'device-1',
		 '{"code_hash":"`+consumedHash+`","created_at":"`+at+`","expires_at":"`+later+`","consumed_at":"`+at+`","device_id":"device-1"}')`,
		`INSERT INTO pairing_codes (code_hash, created_at, expires_at, consumed_at, device_id, body) VALUES
		 ('`+freshHash+`', '`+at+`', '`+later+`', NULL, NULL,
		 '{"code_hash":"`+freshHash+`","created_at":"`+at+`","expires_at":"`+later+`","consumed_at":null,"device_id":null}')`,
	)
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	read := &ReadTx{tx: tx}
	device, err := read.GetDevice(ctx, "device-1")
	if err != nil {
		t.Fatalf("device after migration: %v", err)
	}
	if device.Scope != domain.DeviceScopeOperator {
		t.Fatalf("device scope = %q, want operator", device.Scope)
	}
	assertStoredBodyReencodes(t, ctx, read, `SELECT body FROM devices WHERE id = ?`, "device-1", device)
	for _, hash := range []string{consumedHash, freshHash} {
		code, err := read.GetPairingCode(ctx, domain.Digest(hash))
		if err != nil {
			t.Fatalf("pairing code %s after migration: %v", hash, err)
		}
		if code.Scope != domain.DeviceScopeOperator {
			t.Fatalf("pairing code %s scope = %q, want operator", hash, code.Scope)
		}
		assertStoredBodyReencodes(t, ctx, read, `SELECT body FROM pairing_codes WHERE code_hash = ?`, hash, code)
	}
}

func assertStoredBodyReencodes(t *testing.T, ctx context.Context, read *ReadTx, query, key string, record validator) {
	t.Helper()
	var stored string
	if err := read.tx.QueryRowContext(ctx, query, key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if encoded, err := encode(record); err != nil || encoded != stored {
		t.Fatalf("%s re-encodes to %s, %v; stored %s", key, encoded, err, stored)
	}
}
