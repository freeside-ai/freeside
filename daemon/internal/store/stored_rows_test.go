package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestDecodeStoredRowsReadsScheduleOccurrence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	schedule := deadlineSchedule(t)
	putSchedule(t, s, schedule)

	occ := domain.ScheduleOccurrence{
		ScheduleID: schedule.ID, Generation: schedule.Generation,
		NominalFireAt: *schedule.FireAt, Status: domain.OccurrencePending,
		CreatedAt: schedule.FireAt.Add(time.Second),
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		created, err := tx.CreatePendingScheduleOccurrence(ctx, occ)
		if err != nil {
			return err
		}
		if !created {
			return errors.New("the occurrence was not stored")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	report, err := s.DecodeStoredRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Failed) != 0 {
		t.Fatalf("Failed = %v, want none", report.Failed)
	}
}
