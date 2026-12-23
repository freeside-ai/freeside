package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func execAll(t *testing.T, ctx context.Context, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestAgentBaseBumpScheduleMigrationKeepsSchedules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0155_")
	created := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	interval := int64(3600)
	schedule := func(id domain.ScheduleID, kind domain.ScheduleKind) domain.Schedule {
		s, err := domain.NewSchedule(domain.ScheduleInput{
			ID: id, ProjectID: "project-system", Kind: kind,
			Subject:   domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
			CreatedAt: created, IntervalSeconds: &interval,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	write := func(fn func(*WriteTx) error) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fn(&WriteTx{InternalTx: InternalTx{ReadTx: ReadTx{tx: tx}}, asOfRevision: 1}); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	armed := []domain.Schedule{
		schedule("schedule-doctor", domain.ScheduleDoctor),
		schedule("schedule-image-upkeep", domain.ScheduleImageUpkeep),
	}
	write(func(tx *WriteTx) error {
		for _, s := range armed {
			if err := tx.PutSchedule(ctx, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	bump := schedule("schedule-agent-base-bump", domain.ScheduleAgentBaseBump)
	write(func(tx *WriteTx) error {
		for _, s := range armed {
			got, err := tx.GetSchedule(ctx, s.ID)
			if err != nil {
				return err
			}
			if got.Kind != s.Kind || got.Generation != s.Generation || got.Status != s.Status {
				t.Errorf("kept schedule %s = %+v, want %+v", s.ID, got, s)
			}
		}
		return tx.PutSchedule(ctx, bump)
	})
}
