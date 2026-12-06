package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTaskCancellationReconstructionRejectsCorruption(t *testing.T) {
	t.Parallel()
	readCancellation := func(ctx context.Context, tx *ReadTx, requestID string) error {
		_, err := tx.GetTaskCancellation(ctx, requestID)
		return err
	}
	readReceipt := func(ctx context.Context, tx *ReadTx, _ string) error {
		_, _, err := tx.GetStopTaskReceipt(ctx, "stop")
		return err
	}
	for _, tc := range []struct {
		query string
		read  func(context.Context, *ReadTx, string) error
	}{
		{query: `UPDATE task_cancellations SET body=json_set(body,'$.state','confirmed')`, read: readCancellation},
		{query: `UPDATE task_cancellations SET body=json_set(body,'$.target.project_id','foreign')`, read: readCancellation},
		{query: `UPDATE task_cancellations SET target_digest='sha256:forged'`, read: readCancellation},
		{query: `UPDATE task_stop_commands SET body=json_set(body,'$.task_id','foreign')`, read: readReceipt},
		{query: `UPDATE task_cancellation_acknowledgements SET body=json_set(body,'$.request_id','foreign')`, read: readCancellation},
		{query: `UPDATE task_cancellation_acknowledgements SET body=json_set(body,'$.target_digest','sha256:forged')`, read: readCancellation},
	} {
		t.Run(tc.query, func(t *testing.T) {
			s := openTestStore(t)
			ctx := t.Context()
			var task domain.Task
			var receipt domain.StopTaskReceipt
			if err := s.Write(ctx, func(tx *WriteTx) error {
				var err error
				task, err = tx.getOrCreateTask(ctx, "project", "test", nil, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			state, _ := s.ServerState(ctx)
			if err := s.Write(ctx, func(tx *WriteTx) error {
				var err error
				receipt, _, err = tx.StopTask(ctx, domain.StopTaskRequest{CommandID: "stop", DeviceID: "device", TaskID: task.ID, ProjectID: task.ProjectID, ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision}, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			c := receipt.Cancellation
			if err := s.Write(ctx, func(tx *WriteTx) error {
				_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{ID: "ack", RequestID: c.RequestID, TargetDigest: c.TargetDigest, State: domain.TaskCancellationFailed, EvidenceDigest: c.TargetDigest, RecordedAt: c.RequestedAt.Add(time.Second)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, tc.query); err != nil {
				t.Fatal(err)
			}
			err := s.Read(ctx, func(tx *ReadTx) error { return tc.read(ctx, tx, c.RequestID) })
			if !errors.Is(err, ErrRowInconsistent) {
				t.Fatalf("corrupt row accepted: %v", err)
			}
		})
	}
}
