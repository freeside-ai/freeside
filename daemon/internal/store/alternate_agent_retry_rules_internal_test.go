package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAlternateAgentRetryReadRefusesAColumnThatDisagreesWithItsBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for column, update := range map[string]string{
		"task_id":     `UPDATE alternate_agent_retries SET task_id = 'task-other'`,
		"command_id":  `UPDATE alternate_agent_retries SET command_id = 'cmd-other'`,
		"recorded_at": `UPDATE alternate_agent_retries SET recorded_at = '2026-01-02T03:04:06Z'`,
		"id":          `UPDATE alternate_agent_retries SET id = 'sha256:other'`,
	} {
		st := openTemplateStoreAt(t, t.TempDir()+"/alternate-agent-columns.db", Options{})
		taskID, _ := seedOriginTestTarget(t, ctx, st)
		record := seedParkedMove(t, taskID, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
		if err := st.Write(ctx, func(tx *WriteTx) error { return tx.RecordAlternateAgentRetry(ctx, record) }); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, update); err != nil {
			t.Fatalf("%s: %v", column, err)
		}
		err := st.Read(ctx, func(tx *ReadTx) error {
			if column == "command_id" {
				_, err := tx.GetAlternateAgentRetry(ctx, record.ID)
				return err
			}
			_, err := tx.GetAlternateAgentRetryByCommand(ctx, record.CommandID)
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Errorf("an edited %s: err = %v, want a corrupt row", column, err)
		}
	}
}

func TestRecordAlternateAgentMoveLinesRefusesEveryLineButTheRecordsOwnMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/alternate-agent-move-rules.db", Options{})
	taskID, _ := seedOriginTestTarget(t, ctx, st)
	record := seedParkedMove(t, taskID, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	carded := record
	carded.ItemID, carded.CommandID = "item-1", "cmd-card"
	carded, err := domain.NewAlternateAgentRetry(carded)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RecordAlternateAgentRetry(ctx, record); err != nil {
			return err
		}
		return tx.RecordAlternateAgentRetry(ctx, carded)
	}); err != nil {
		t.Fatal(err)
	}
	move := func(r domain.AlternateAgentRetry) domain.TaskLineInput {
		return domain.TaskLineInput{
			TaskID: taskID, Role: r.Role, Selection: moveSelection("claude-b"),
			Source: domain.TaskLineSourceAlternateAgentMove, SetBy: string(r.ID), Provenance: routerProvenance("pool-b"),
		}
	}
	write := func(r domain.AlternateAgentRetry, inputs ...domain.TaskLineInput) error {
		return st.Write(ctx, func(tx *WriteTx) error {
			_, err := tx.RecordAlternateAgentMoveLines(ctx, r, inputs)
			return err
		})
	}
	router := move(record)
	router.Role, router.Source = domain.RoleRemediator, domain.TaskLineSourceRouter
	otherTask := move(record)
	otherTask.Role, otherTask.TaskID = domain.RoleRemediator, "task-other"
	for name, tc := range map[string]struct {
		record domain.AlternateAgentRetry
		inputs []domain.TaskLineInput
	}{
		"a record made on a card":       {carded, []domain.TaskLineInput{move(carded)}},
		"a router line beside the move": {record, []domain.TaskLineInput{move(record), router}},
		"another task's line":           {record, []domain.TaskLineInput{move(record), otherTask}},
	} {
		if err := write(tc.record, tc.inputs...); !errors.Is(err, domain.ErrTaskLineInconsistent) {
			t.Errorf("%s: err = %v, want ErrTaskLineInconsistent", name, err)
		}
	}
	taskVersion := func() int64 {
		var version int64
		if err := st.db.QueryRowContext(ctx, `SELECT entity_version FROM tasks WHERE id = ?`, taskID).Scan(&version); err != nil {
			t.Fatal(err)
		}
		return version
	}
	before := taskVersion()
	if err := write(record, move(record)); err != nil {
		t.Fatal(err)
	}
	if after := taskVersion(); after != before+1 {
		t.Fatalf("task version %d after a move, want %d so sync serves the moved line", after, before+1)
	}
}

func TestRecordAlternateAgentRetryStoresNoRecordWhoseIDDoesNotAddressItsContent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/alternate-agent-unaddressed.db", Options{})
	taskID, _ := seedOriginTestTarget(t, ctx, st)
	record := seedParkedMove(t, taskID, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	record.Pool = "pool-c"
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.RecordAlternateAgentRetry(ctx, record) }); err == nil {
		t.Fatal("a record whose id addresses other content was stored")
	}
	var rows int
	if err := st.db.QueryRowContext(ctx, `SELECT count(*) FROM alternate_agent_retries`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("%d rows stored, want none", rows)
	}
}
