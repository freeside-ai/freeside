package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestSetTaskSlotVerificationRefusesASettingValidateRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.SetTaskSlotVerification(ctx, domain.TaskSlotVerification{
			TaskID: taskID, SetBy: "cli:operator", SetAt: taskExecutionModeSetAt.In(time.FixedZone("x", 3600)),
		})
	})
	if !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("set at a non-UTC time = %v, want ErrTimestampNotUTC", err)
	}
}

func TestTaskSlotVerificationReadFailsOnAStoredRowThatFailsValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	s := openStoreAt(t, path, store.Options{})
	taskID, _ := seedTaskSubmissionTarget(t, ctx, s)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.SetTaskSlotVerification(ctx, domain.TaskSlotVerification{
			TaskID: taskID, SetBy: "cli:operator", SetAt: taskExecutionModeSetAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `UPDATE task_slot_verifications SET set_at = '0001-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	err = s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.TaskSlotVerification(ctx, taskID)
		return err
	})
	if !errors.Is(err, domain.ErrMissingTimestamp) {
		t.Fatalf("read after rewrite = %v, want ErrMissingTimestamp", err)
	}
}
