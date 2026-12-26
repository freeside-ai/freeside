package store

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestMintStrikesMigrationCarriesEveryHoldAsOneStrike(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openRawThrough(t, "0181_")
	execAll(t, ctx, db, `INSERT INTO publish_installation_mint_holds
		(installation_id, registration_id, requested_at, held_until) VALUES
		(701, 11, '2026-12-26T10:00:00.123456789Z', '2026-12-26T11:09:00.123456789Z'),
		(702, 12, '2026-12-26T10:00:00Z', '2026-12-26T11:09:00Z')`)
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT installation_id || ' ' || registration_id || ' ' || requested_at || ' ' || held_until
		FROM publish_installation_mint_strikes ORDER BY installation_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"701 11 2026-12-26T10:00:00.123456789Z 2026-12-26T11:09:00.123456789Z",
		"702 12 2026-12-26T10:00:00Z 2026-12-26T11:09:00Z",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("strikes = %v, want %v", got, want)
	}
}
