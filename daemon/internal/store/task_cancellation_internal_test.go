package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestClosedPullRefusesOnlyCapturedCardsOfTheClosingEpisode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTestStore(t)
	now := time.Now().UTC()
	var taskID domain.TaskID
	if err := st.Write(ctx, func(tx *WriteTx) error {
		task, err := tx.getOrCreateTask(ctx, "project", "test", nil, now)
		if err != nil {
			return err
		}
		for _, id := range []domain.RunID{"previous", "closing"} {
			run := domain.Run{ID: id, TaskID: task.ID, ProjectID: task.ProjectID, SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
			if err := tx.PutRun(ctx, run); err != nil {
				return err
			}
			if err := tx.AdmitTaskStart(ctx, id, now, 1); err != nil {
				return err
			}
			if id == "previous" {
				if _, err := tx.AbandonTask(ctx, task.ID, now); err != nil {
					return err
				}
			}
		}
		taskID = task.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		merged := false
		c, err := tx.requestTaskCancellation(ctx, task, state.SyncEpoch, now, &merged)
		if err != nil {
			return err
		}
		card := func(id domain.RunID) domain.AttentionItem {
			return domain.AttentionItem{
				ProjectID: task.ProjectID,
				Subject:   domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(id), RunID: &id},
			}
		}
		if stop, err := tx.StopEndingItem(ctx, card("closing")); err != nil || stop != nil {
			t.Fatalf("before confirmation: %v, %v", stop, err)
		}
		if _, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "ack", RequestID: c.RequestID, TargetDigest: c.TargetDigest, State: domain.TaskCancellationConfirmed,
			EvidenceDigest: c.TargetDigest, RecordedAt: now.Add(time.Minute),
		}); err != nil {
			return err
		}
		if stop, err := tx.StopEndingItem(ctx, card("previous")); err != nil || stop != nil {
			t.Fatalf("previous episode: %v, %v", stop, err)
		}
		if stop, err := tx.StopEndingItem(ctx, card("closing")); err != nil || stop == nil || stop.RequestID != c.RequestID {
			t.Fatalf("closing episode: %v, %v", stop, err)
		}
		receipt, _, err := tx.StopTask(ctx, domain.StopTaskRequest{
			CommandID: "explicit-stop", DeviceID: "device", TaskID: task.ID, ProjectID: task.ProjectID,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, now.Add(2*time.Minute))
		if err != nil {
			return err
		}
		if receipt.Cancellation.RequestID != c.RequestID {
			t.Fatal("explicit Stop did not join the existing cancellation")
		}
		if stop, err := tx.StopEndingItem(ctx, card("previous")); err != nil || stop == nil || stop.RequestID != c.RequestID {
			t.Fatalf("previous episode after explicit Stop: %v, %v", stop, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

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
