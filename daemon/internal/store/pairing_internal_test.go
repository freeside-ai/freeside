package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestParseTime(t *testing.T) {
	t.Parallel()

	t.Run("normalizes an offset input to UTC", func(t *testing.T) {
		t.Parallel()
		want := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)
		offset := want.In(time.FixedZone("+0200", 2*60*60)).Format(time.RFC3339Nano)
		got, err := parseTime(offset)
		if err != nil {
			t.Fatalf("parseTime(%q): %v", offset, err)
		}
		if got.Location() != time.UTC {
			t.Errorf("location = %v, want UTC", got.Location())
		}
		if !got.Equal(want) {
			t.Errorf("parseTime(%q) = %v, want the same instant as %v", offset, got, want)
		}
	})

	t.Run("round-trips formatTime with nanoseconds", func(t *testing.T) {
		t.Parallel()
		want := time.Date(2026, 1, 2, 15, 4, 5, 123456789, time.UTC)
		got, err := parseTime(formatTime(want))
		if err != nil {
			t.Fatalf("parseTime(formatTime): %v", err)
		}
		if got.Location() != time.UTC || !got.Equal(want) {
			t.Errorf("round-trip = %v (%v), want %v (UTC)", got, got.Location(), want)
		}
	})

	t.Run("rejects an unparsable column with the uniform prefix", func(t *testing.T) {
		t.Parallel()
		_, err := parseTime("not-a-timestamp")
		if err == nil {
			t.Fatal("parseTime of garbage returned a nil error")
		}
		if !strings.Contains(err.Error(), "parse RFC3339Nano timestamp") {
			t.Errorf("error = %q, want the uniform parse prefix", err)
		}
	})
}

func TestParseTimeErrorAddsNoCopyOfTheValue(t *testing.T) {
	t.Parallel()
	_, err := parseTime("not-a-timestamp")
	if err == nil {
		t.Fatal("parseTime of garbage returned a nil error")
	}
	_, parseErr := time.Parse(time.RFC3339Nano, "not-a-timestamp")
	if got, want := strings.Count(err.Error(), "not-a-timestamp"), strings.Count(parseErr.Error(), "not-a-timestamp"); got != want {
		t.Errorf("error %q names the value %d times, want the %d times time.Parse already does", err, got, want)
	}
}

func TestStoreSQLCallsNoSQLiteClockFunction(t *testing.T) {
	t.Parallel()
	clock := regexp.MustCompile(`(?i)\b(current_timestamp|current_date|current_time|datetime\s*\(|strftime\s*\(|julianday\s*\(|unixepoch\s*\(|date\s*\(|time\s*\()`)
	sources := map[string][]byte{}
	sqlFiles, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil || len(sqlFiles) == 0 {
		t.Fatalf("glob migrations: %v (%d files)", err, len(sqlFiles))
	}
	for _, name := range sqlFiles {
		raw, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		sources["migrations/"+name] = raw
	}
	packageDir := os.DirFS(".")
	entries, err := fs.ReadDir(packageDir, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := fs.ReadFile(packageDir, name)
		if err != nil {
			t.Fatal(err)
		}
		sources[name] = raw
	}
	sqlLiteral := regexp.MustCompile("(?s)`[^`]*`")
	for name, raw := range sources {
		text := string(raw)
		if strings.HasSuffix(name, ".go") {
			text = strings.Join(sqlLiteral.FindAllString(text, -1), "\n")
		}
		if match := clock.FindString(text); match != "" {
			t.Errorf("%s calls the SQLite clock (%q); timestamps are written from Go by formatTime", name, match)
		}
	}
}

func TestConsumePairingCodeLeavesExpiryToTheService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	minted := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	code := domain.PairingCode{
		CodeHash:  domain.Digest("sha256:" + strings.Repeat("ab", 32)),
		CreatedAt: minted, ExpiresAt: minted.Add(10 * time.Minute),
		Scope: domain.DeviceScopeOperator,
	}
	device := domain.Device{ID: "device-late", DisplayName: "Late", Status: domain.DeviceActive, PairedAt: minted, Scope: domain.DeviceScopeOperator}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutDevice(ctx, device); err != nil {
			return err
		}
		if err := tx.MintPairingCode(ctx, code); err != nil {
			return err
		}
		return tx.ConsumePairingCode(ctx, code.CodeHash, device.ID, code.ExpiresAt.Add(time.Hour))
	}); err != nil {
		t.Fatalf("consume after expiry: %v", err)
	}
}

type pairingTamperFixture struct {
	st       *Store
	consumed domain.PairingCode
	fresh    domain.PairingCode
}

func newPairingTamperFixture(t *testing.T) pairingTamperFixture {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	minted := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	consumedAt := minted.Add(time.Minute)
	consumed := domain.PairingCode{
		CodeHash:  domain.Digest("sha256:" + strings.Repeat("aa", 32)),
		CreatedAt: minted, ExpiresAt: minted.Add(10 * time.Minute),
		Scope: domain.DeviceScopeOperator,
	}
	fresh := domain.PairingCode{
		CodeHash:  domain.Digest("sha256:" + strings.Repeat("bb", 32)),
		CreatedAt: minted, ExpiresAt: minted.Add(10 * time.Minute),
		Scope: domain.DeviceScopeOperator,
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, id := range []domain.DeviceID{"device-paired", "device-other"} {
			if err := tx.PutDevice(ctx, domain.Device{ID: id, DisplayName: string(id), Status: domain.DeviceActive, PairedAt: minted, Scope: domain.DeviceScopeOperator}); err != nil {
				return err
			}
		}
		for _, code := range []domain.PairingCode{consumed, fresh} {
			if err := tx.MintPairingCode(ctx, code); err != nil {
				return err
			}
		}
		return tx.ConsumePairingCode(ctx, consumed.CodeHash, "device-paired", consumedAt)
	}); err != nil {
		t.Fatalf("seed pairing codes: %v", err)
	}
	device := domain.DeviceID("device-paired")
	consumed.ConsumedAt, consumed.DeviceID = &consumedAt, &device
	return pairingTamperFixture{st: st, consumed: consumed, fresh: fresh}
}

func TestGetPairingCodeRefusesAColumnTheBodyDoesNotBack(t *testing.T) {
	t.Parallel()
	movedHash := domain.Digest("sha256:" + strings.Repeat("cc", 32))
	for name, tamper := range map[string]struct {
		consumedRow bool
		update      string
	}{
		"code_hash":              {true, `UPDATE pairing_codes SET code_hash = '` + string(movedHash) + `' WHERE code_hash = ?`},
		"created_at moved":       {false, `UPDATE pairing_codes SET created_at = '2026-01-02T03:05:05Z' WHERE code_hash = ?`},
		"created_at unparsable":  {false, `UPDATE pairing_codes SET created_at = 'yesterday' WHERE code_hash = ?`},
		"expires_at moved":       {false, `UPDATE pairing_codes SET expires_at = '2026-01-02T05:04:05Z' WHERE code_hash = ?`},
		"consumed_at moved":      {true, `UPDATE pairing_codes SET consumed_at = '2026-01-02T03:09:05Z' WHERE code_hash = ?`},
		"consumption cleared":    {true, `UPDATE pairing_codes SET consumed_at = NULL, device_id = NULL WHERE code_hash = ?`},
		"consumption fabricated": {false, `UPDATE pairing_codes SET consumed_at = '2026-01-02T03:05:05Z', device_id = 'device-other' WHERE code_hash = ?`},
		"device_id swapped":      {true, `UPDATE pairing_codes SET device_id = 'device-other' WHERE code_hash = ?`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newPairingTamperFixture(t)
			target := f.fresh.CodeHash
			if tamper.consumedRow {
				target = f.consumed.CodeHash
			}
			if _, err := f.st.db.ExecContext(ctx, tamper.update, string(target)); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			read := target
			if name == "code_hash" {
				read = movedHash
			}
			err := f.st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetPairingCode(ctx, read)
				return err
			})
			if !errors.Is(err, ErrRowInconsistent) {
				t.Fatalf("GetPairingCode after %s = %v, want ErrRowInconsistent", name, err)
			}
		})
	}
}

func TestGetDeviceCredentialRefusesAForgedKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	device := domain.Device{
		ID: "device-forged", DisplayName: "Forged", Status: domain.DeviceActive,
		PairedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Scope:    domain.DeviceScopeOperator,
	}
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutDevice(ctx, device) }); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO device_credentials (device_id, credential_kind, credential) VALUES (?, 'plaintext', 'fsd1.secret')`,
		string(device.ID)); err != nil {
		t.Fatalf("forge credential row: %v", err)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetDeviceCredential(ctx, device.ID)
		return err
	})
	if !errors.Is(err, domain.ErrInvalidCredentialKind) {
		t.Fatalf("GetDeviceCredential of a forged kind = %v, want ErrInvalidCredentialKind", err)
	}
}

func TestGetDeviceRefusesABodyWithoutARegisteredScope(t *testing.T) {
	t.Parallel()
	for name, update := range map[string]string{
		"missing":      `UPDATE devices SET body = json_remove(body, '$.scope') WHERE id = ?`,
		"unregistered": `UPDATE devices SET body = json_set(body, '$.scope', 'unknown') WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := openTestStore(t)
			device := domain.Device{
				ID: "device-scopeless", DisplayName: "Scopeless", Status: domain.DeviceActive,
				PairedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Scope:    domain.DeviceScopeSubmitOnly,
			}
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutDevice(ctx, device) }); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx, update, string(device.ID)); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetDevice(ctx, device.ID)
				return err
			})
			if !errors.Is(err, domain.ErrInvalidDeviceScope) {
				t.Fatalf("GetDevice of a %s scope = %v, want ErrInvalidDeviceScope", name, err)
			}
		})
	}
}
