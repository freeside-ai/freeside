package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func rewindUsagePoolCallLimit(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindDaemonReservations(t, ctx, db)
	for _, statement := range []string{
		`UPDATE usage_pools SET body = json_remove(body, '$.pool.max_calls_per_site')`,
		`DELETE FROM schema_migrations WHERE name = '0143_usage_pool_call_limit.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestUsagePoolCallLimitMigrationWritesOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0143_")
	if got := rawVersion(t, db); got != 142 {
		t.Fatalf("schema version before 0143 = %d, want 142", got)
	}
	const recordedAt = "2026-11-01T00:00:00Z"
	seeds := []struct {
		id, provider string
		limit        int
	}{
		{id: "pool-one", provider: "claude", limit: 1},
		{id: "pool-four", provider: "openai", limit: 4},
	}
	bodies := map[string]string{}
	for _, seed := range seeds {
		body := fmt.Sprintf(`{"pool":{"id":%q,"provider":%q,"max_parallel_executions":%d},"recorded_at":%q}`,
			seed.id, seed.provider, seed.limit, recordedAt)
		bodies[seed.id] = body
		if _, err := db.ExecContext(ctx, `INSERT INTO usage_pools
			(id, provider, max_parallel_executions, recorded_at, body) VALUES (?, ?, ?, ?, ?)`,
			seed.id, seed.provider, seed.limit, recordedAt, body); err != nil {
			t.Fatalf("seed %s: %v", seed.id, err)
		}
	}
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	for _, seed := range seeds {
		var provider, at, body string
		if err := db.QueryRowContext(ctx, `SELECT provider, recorded_at, body
			FROM usage_pools WHERE id = ?`, seed.id).Scan(&provider, &at, &body); err != nil {
			t.Fatalf("read %s: %v", seed.id, err)
		}
		if provider != seed.provider || at != recordedAt {
			t.Errorf("%s columns = %s, %s; want them unchanged", seed.id, provider, at)
		}
		var got, want map[string]any
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(bodies[seed.id]), &want); err != nil {
			t.Fatal(err)
		}
		want["pool"].(map[string]any)["max_calls_per_site"] = float64(1)
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("%s body = %s, want %s", seed.id, gotJSON, wantJSON)
		}
		record, err := decode[usagePoolRecord]([]byte(body))
		if err != nil {
			t.Fatalf("%s decodes: %v", seed.id, err)
		}
		wantPool := domain.UsagePool{
			ID: domain.UsagePoolID(seed.id), Provider: domain.AuthProvider(seed.provider),
			MaxParallelExecutions: seed.limit, MaxCallsPerSite: 1,
		}
		if record.Pool != wantPool {
			t.Errorf("%s pool = %#v, want %#v", seed.id, record.Pool, wantPool)
		}
	}
}

func TestUnlimitedLaunchMigrationPreservesFinitePoolsAndObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openObservationStore(t)
	pools := []domain.UsagePool{
		{ID: observedPool, Provider: domain.AuthProviderOpenAI, MaxParallelExecutions: 1, MaxCallsPerSite: 3},
		{ID: "pool-4", Provider: domain.AuthProviderClaude, MaxParallelExecutions: 4, MaxCallsPerSite: 2},
	}
	for _, pool := range pools {
		if err := st.Write(ctx, func(tx *WriteTx) error { return tx.RecordUsagePool(ctx, pool, observationAt) }); err != nil {
			t.Fatal(err)
		}
	}
	observation := collectedObservation(collectorReading("session", 1))
	if err := writeObservation(st, t, observation, observationAt); err != nil {
		t.Fatal(err)
	}
	rewindHostBoundSignIns(t, ctx, st.db)
	execAll(t, ctx, st.db,
		`ALTER TABLE usage_pools ADD COLUMN max_parallel_executions INTEGER NOT NULL DEFAULT 1 CHECK (max_parallel_executions >= 1)`,
		`UPDATE usage_pools SET max_parallel_executions = json_extract(body, '$.pool.max_parallel_executions')`,
		`DELETE FROM schema_migrations WHERE name = '0175_usage_pool_unlimited_launches.sql'`)
	type stored struct{ provider, at, body string }
	snapshot := func(id domain.UsagePoolID) stored {
		t.Helper()
		var row stored
		if err := st.db.QueryRowContext(ctx, `SELECT provider, recorded_at, body FROM usage_pools WHERE id = ?`, id).Scan(&row.provider, &row.at, &row.body); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := map[domain.UsagePoolID]stored{}
	for _, pool := range pools {
		before[pool.ID] = snapshot(pool.ID)
	}
	revision, err := st.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, st.db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, st.db)
	if after, err := st.ServerState(ctx); err != nil || after.Revision != revision.Revision {
		t.Fatalf("revision after migration: %+v %v", after, err)
	}
	for _, pool := range pools {
		if snapshot(pool.ID) != before[pool.ID] || readPool(t, st, pool.ID) != pool {
			t.Errorf("migration changed pool %s", pool.ID)
		}
	}
	if got := mustReadObservation(st, t, observedPool); !reflect.DeepEqual(got, observation) {
		t.Errorf("observation changed: %+v", got)
	}
	var violations int
	if err := st.db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations: %d, %v", violations, err)
	}
}
