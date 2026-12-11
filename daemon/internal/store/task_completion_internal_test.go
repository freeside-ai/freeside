package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func seedStartedCompletionTask(t *testing.T, s *Store, now time.Time) domain.TaskID {
	t.Helper()
	ctx := t.Context()
	var id domain.TaskID
	if err := s.Write(ctx, func(tx *WriteTx) error {
		task, err := tx.getOrCreateTask(ctx, "project", "fixture", nil, now)
		if err != nil {
			return err
		}
		id = task.ID
		if err := tx.PutRun(ctx, domain.Run{ID: "implementation", ProjectID: "project", TaskID: id, SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{}}); err != nil {
			return err
		}
		return tx.RecordTaskStart(ctx, "implementation", now)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func completeTaskReceipt(t *testing.T, s *Store, id domain.TaskID, commandID string, now time.Time) domain.CompleteTaskReceipt {
	t.Helper()
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return domain.CompleteTaskReceipt{
		CompleteTaskRequest: domain.CompleteTaskRequest{
			CommandID: commandID, DeviceID: "device-1", TaskID: id, ProjectID: "project",
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		},
		EpisodeOrdinal: 1, AcceptedAt: now,
	}
}

func readTask(t *testing.T, s *Store, id domain.TaskID) (domain.Task, error) {
	t.Helper()
	var task domain.Task
	err := s.Read(t.Context(), func(tx *ReadTx) error {
		var err error
		task, err = tx.GetTask(t.Context(), id)
		return err
	})
	return task, err
}

func TestTaskLifecycleFactKindsRoundTripThroughTheStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	id := seedStartedCompletionTask(t, s, now)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO work_unit_declarations VALUES ('workunit-implementation', 'implementation', 'project', '{}', ?)`, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO work_unit_completions VALUES ('workunit-implementation', '{}', ?)`, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	receipt := completeTaskReceipt(t, s, id, "complete-1", now)
	var start domain.TaskLifecycleFact
	for _, kind := range domain.AllTaskLifecycleFactKinds {
		if err := s.Write(ctx, func(tx *WriteTx) error {
			switch kind {
			case domain.TaskLifecycleStarted:
				return nil
			case domain.TaskLifecycleOperatorCompleted:
				task, err := tx.GetTask(ctx, id)
				if err != nil {
					return err
				}
				start = *task.CurrentStart()
				if _, err := tx.RecordCompleteTaskCommand(ctx, receipt); err != nil {
					return err
				}
				return tx.RecordTaskLifecycleFact(ctx, id, domain.TaskLifecycleFact{
					Kind: kind, RunID: start.RunID, CampaignID: start.CampaignID,
					SourceID: domain.OperatorCompleteSourceID(start), RecordedAt: now,
				})
			case domain.TaskLifecycleCompleted:
				return tx.RecordTaskCompletion(ctx, "implementation", "workunit-implementation", now)
			case domain.TaskLifecycleAbandoned:
				return tx.RecordTaskLifecycleFact(ctx, id, domain.TaskLifecycleFact{Kind: kind, RunID: "implementation", SourceID: "abandon:fixture", RecordedAt: now})
			}
			return nil
		}); err != nil {
			t.Fatalf("record %s: %v", kind, err)
		}
	}
	task, err := readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []domain.TaskLifecycleFactKind
	for _, fact := range task.LifecycleFacts {
		kinds = append(kinds, fact.Kind)
		if fact.Kind == domain.TaskLifecycleOperatorCompleted && (fact.EpisodeOrdinal != start.Ordinal || fact.BindingUnitID != nil) {
			t.Fatalf("operator_completed fact = %+v, want episode %d and no binding", fact, start.Ordinal)
		}
	}
	if !reflect.DeepEqual(kinds, domain.AllTaskLifecycleFactKinds) {
		t.Fatalf("fact kinds = %v, want %v", kinds, domain.AllTaskLifecycleFactKinds)
	}
}

func TestOperatorCompletionReadRequiresItsCommandAndMakesNoWorkUnitCompletion(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	id := seedStartedCompletionTask(t, s, now)
	task, err := readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	start := *task.CurrentStart()
	fact := domain.TaskLifecycleFact{
		Kind: domain.TaskLifecycleOperatorCompleted, RunID: start.RunID, CampaignID: start.CampaignID,
		SourceID: domain.OperatorCompleteSourceID(start), RecordedAt: now,
	}
	if err := s.Write(ctx, func(tx *WriteTx) error { return tx.RecordTaskLifecycleFact(ctx, id, fact) }); err != nil {
		t.Fatal(err)
	}
	if _, err := readTask(t, s, id); !errors.Is(err, errUnbackedOperatorCompletion) {
		t.Fatalf("read without a command row = %v, want errUnbackedOperatorCompletion", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_complete_commands
		(command_id, device_id, task_id, start_ordinal, expected_sync_epoch, expected_entity_version, as_of_revision, accepted_at)
		VALUES ('complete-1', 'device-1', ?, ?, 'epoch', 1, 1, ?)`, id, start.Ordinal, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	task, err = readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if domain.TaskWIP(task) || *task.DisplayLifecycle(new(domain.RunLifecycleActive)) != domain.TaskFinished {
		t.Fatalf("operator completion left WIP %v, lifecycle %v", domain.TaskWIP(task), *task.DisplayLifecycle(new(domain.RunLifecycleActive)))
	}
	var completions int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_unit_completions`).Scan(&completions); err != nil || completions != 0 {
		t.Fatalf("work unit completions = %d, %v; want 0", completions, err)
	}
}

func TestCompleteTaskCommandRoundTripsWithAndWithoutACancellation(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	id := seedStartedCompletionTask(t, s, now)

	record := func(receipt domain.CompleteTaskReceipt) (Snapshot, error) {
		var snap Snapshot
		err := s.Write(ctx, func(tx *WriteTx) error {
			var err error
			snap, err = tx.RecordCompleteTaskCommand(ctx, receipt)
			return err
		})
		return snap, err
	}
	read := func(commandID string) (domain.CompleteTaskReceipt, Snapshot) {
		var receipt domain.CompleteTaskReceipt
		var snap Snapshot
		if err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			receipt, snap, err = tx.GetCompleteTaskReceipt(ctx, commandID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return receipt, snap
	}

	plain := completeTaskReceipt(t, s, id, "complete-plain", now)
	written, err := record(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got, snap := read(plain.CommandID); !reflect.DeepEqual(got, plain) || snap != written {
		t.Fatalf("receipt = %+v at %+v, want %+v at %+v", got, snap, plain, written)
	}

	stop := domain.StopTaskRequest{
		CommandID: "stop-1", DeviceID: "device-1", TaskID: id, ProjectID: "project",
		ExpectedSyncEpoch: plain.ExpectedSyncEpoch, ExpectedEntityVersion: 1,
	}
	var stopped domain.StopTaskReceipt
	if err := s.Write(ctx, func(tx *WriteTx) error {
		var err error
		stopped, _, err = tx.StopTask(ctx, stop, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	joining := completeTaskReceipt(t, s, id, "complete-joining", now)
	joining.Cancellation = &stopped.Cancellation
	written, err = record(joining)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "ack-1", RequestID: stopped.Cancellation.RequestID, TargetDigest: stopped.Cancellation.TargetDigest,
			State: domain.TaskCancellationConfirmed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("0", 64)),
			RecordedAt: now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, snap := read(joining.CommandID); !reflect.DeepEqual(got, joining) || snap != written {
		t.Fatalf("receipt = %+v at %+v, want the acceptance snapshot %+v at %+v", got, snap, joining, written)
	}

	for _, commandID := range []string{"stop-1", "complete-plain"} {
		if _, err := record(completeTaskReceipt(t, s, id, commandID, now)); !errors.Is(err, ErrImmutableConflict) {
			t.Fatalf("complete_task reusing %q = %v, want ErrImmutableConflict", commandID, err)
		}
	}
	reuse := stop
	reuse.CommandID = "complete-plain"
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.StopTask(ctx, reuse, now)
		return err
	}); !errors.Is(err, ErrImmutableConflict) {
		t.Fatalf("stop_task reusing a complete_task command_id = %v, want ErrImmutableConflict", err)
	}
}

func completeTaskRequest(t *testing.T, s *Store, id domain.TaskID, commandID string) domain.CompleteTaskRequest {
	t.Helper()
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return domain.CompleteTaskRequest{
		CommandID: commandID, DeviceID: "device-1", TaskID: id, ProjectID: "project",
		ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
	}
}

func readCompletionPending(t *testing.T, s *Store, id domain.TaskID) bool {
	t.Helper()
	var pending bool
	if err := s.Read(t.Context(), func(tx *ReadTx) error {
		task, err := tx.GetTask(t.Context(), id)
		if err != nil {
			return err
		}
		pending, err = tx.TaskCompletionPending(t.Context(), task)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return pending
}

func TestCompleteTaskActiveLifecycleAndConfirmation(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	id := seedStartedCompletionTask(t, s, now)

	var beforeSnap Snapshotted[domain.Task]
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		beforeSnap, err = tx.GetTaskSnapshot(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	req := completeTaskRequest(t, s, id, "complete-active")
	var receipt domain.CompleteTaskReceipt
	var snap Snapshot
	if err := s.Write(ctx, func(tx *WriteTx) error {
		var err error
		receipt, snap, err = tx.CompleteTask(ctx, req, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if receipt.Cancellation == nil || receipt.Cancellation.State != domain.TaskCancellationRequested || receipt.EpisodeOrdinal != 1 {
		t.Fatalf("active complete receipt = %+v", receipt)
	}
	var afterSnap Snapshotted[domain.Task]
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		afterSnap, err = tx.GetTaskSnapshot(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if afterSnap.Snapshot.EntityVersion <= beforeSnap.Snapshot.EntityVersion || !domain.TaskWIP(afterSnap.Value) ||
		len(afterSnap.Value.LifecycleFacts) != 1 || !readCompletionPending(t, s, id) {
		t.Fatalf("after pending complete: snap=%+v task=%+v pending=%v", afterSnap.Snapshot, afterSnap.Value, readCompletionPending(t, s, id))
	}

	if err := s.Write(ctx, func(tx *WriteTx) error {
		got, gotSnap, err := tx.CompleteTask(ctx, req, now.Add(time.Minute))
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, receipt) || gotSnap != snap {
			t.Fatalf("replay = %+v @ %+v, want %+v @ %+v", got, gotSnap, receipt, snap)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var afterReplaySnap Snapshotted[domain.Task]
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		afterReplaySnap, err = tx.GetTaskSnapshot(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if afterReplaySnap.Snapshot != afterSnap.Snapshot {
		t.Fatalf("replay changed task snapshot %+v -> %+v", afterSnap.Snapshot, afterReplaySnap.Snapshot)
	}

	changed := req
	changed.ExpectedEntityVersion++
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.CompleteTask(ctx, changed, now)
		return err
	}); !errors.Is(err, ErrImmutableConflict) {
		t.Fatalf("changed replay = %v, want ErrImmutableConflict", err)
	}

	second := completeTaskRequest(t, s, id, "complete-second")
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.CompleteTask(ctx, second, now)
		return err
	}); !errors.Is(err, ErrTaskCompletionRecorded) {
		t.Fatalf("second complete while pending = %v, want ErrTaskCompletionRecorded", err)
	}

	var released bool
	if err := s.Write(ctx, func(tx *WriteTx) error {
		var err error
		released, err = tx.ReleaseTaskStart(ctx, id, now.Add(time.Second))
		return err
	}); err != nil || released || !readCompletionPending(t, s, id) {
		t.Fatalf("ReleaseTaskStart during pending completion = %v, %v, pending=%v", released, err, readCompletionPending(t, s, id))
	}
	if taskAfterRelease, err := readTask(t, s, id); err != nil || len(taskAfterRelease.LifecycleFacts) != 1 {
		t.Fatalf("ReleaseTaskStart during pending completion recorded facts: task=%+v err=%v", taskAfterRelease, err)
	}

	failedAck := domain.TaskCancellationAcknowledgement{
		ID: "ack-fail", RequestID: receipt.Cancellation.RequestID, TargetDigest: receipt.Cancellation.TargetDigest,
		State: domain.TaskCancellationFailed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("1", 64)),
		RecordedAt: now.Add(time.Second),
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(ctx, failedAck)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	taskAfterFail, err := readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if !domain.TaskWIP(taskAfterFail) || len(taskAfterFail.LifecycleFacts) != 1 || !readCompletionPending(t, s, id) {
		t.Fatalf("failed ack altered pending completion: task=%+v pending=%v", taskAfterFail, readCompletionPending(t, s, id))
	}

	confirmAck := domain.TaskCancellationAcknowledgement{
		ID: "ack-confirm", RequestID: receipt.Cancellation.RequestID, TargetDigest: receipt.Cancellation.TargetDigest,
		State: domain.TaskCancellationConfirmed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
		RecordedAt: now.Add(2 * time.Second),
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(ctx, confirmAck)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	task, err := readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if domain.TaskWIP(task) || readCompletionPending(t, s, id) || len(task.LifecycleFacts) != 2 ||
		task.LifecycleFacts[1].Kind != domain.TaskLifecycleOperatorCompleted ||
		*task.DisplayLifecycle(new(domain.RunLifecycleActive)) != domain.TaskFinished {
		t.Fatalf("after confirmation: task=%+v pending=%v", task, readCompletionPending(t, s, id))
	}
	afterConfirm := completeTaskRequest(t, s, id, "complete-after-confirm")
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.CompleteTask(ctx, afterConfirm, now)
		return err
	}); !errors.Is(err, ErrTaskCompletionRecorded) {
		t.Fatalf("second complete after commit = %v, want ErrTaskCompletionRecorded", err)
	}
}

func TestCompleteTaskJoinsRequestedAndFailedStopCancellations(t *testing.T) {
	t.Parallel()
	for _, failStop := range []bool{false, true} {
		name := "requested"
		if failStop {
			name = "failed_to_stop"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)
			id := seedStartedCompletionTask(t, s, now)
			state, err := s.ServerState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var stopped domain.StopTaskReceipt
			if err := s.Write(ctx, func(tx *WriteTx) error {
				var err error
				stopped, _, err = tx.StopTask(ctx, domain.StopTaskRequest{
					CommandID: "stop-1", DeviceID: "device-1", TaskID: id, ProjectID: "project",
					ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
				}, now)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			wantState := domain.TaskCancellationRequested
			if failStop {
				wantState = domain.TaskCancellationFailed
				if err := s.Write(ctx, func(tx *WriteTx) error {
					_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
						ID: "ack-fail", RequestID: stopped.Cancellation.RequestID, TargetDigest: stopped.Cancellation.TargetDigest,
						State: domain.TaskCancellationFailed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("3", 64)),
						RecordedAt: now.Add(time.Second),
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			joinReq := completeTaskRequest(t, s, id, "complete-join")
			var receipt domain.CompleteTaskReceipt
			if err := s.Write(ctx, func(tx *WriteTx) error {
				var err error
				receipt, _, err = tx.CompleteTask(ctx, joinReq, now.Add(2*time.Second))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if receipt.Cancellation == nil || receipt.Cancellation.RequestID != stopped.Cancellation.RequestID ||
				receipt.Cancellation.State != wantState {
				t.Fatalf("joined cancellation = %+v, want request %q state %q", receipt.Cancellation, stopped.Cancellation.RequestID, wantState)
			}
		})
	}
}

func TestCompleteTaskAbandonEndsPendingCompletionAndAcceptsNewCommand(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	id := seedStartedCompletionTask(t, s, now)

	pendingReq := completeTaskRequest(t, s, id, "complete-1")
	var pending domain.CompleteTaskReceipt
	if err := s.Write(ctx, func(tx *WriteTx) error {
		var err error
		pending, _, err = tx.CompleteTask(ctx, pendingReq, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AbandonTask(ctx, id, now.Add(time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if readCompletionPending(t, s, id) {
		t.Fatal("completion stayed pending after abandon")
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "ack-after-abandon", RequestID: pending.Cancellation.RequestID, TargetDigest: pending.Cancellation.TargetDigest,
			State: domain.TaskCancellationConfirmed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("4", 64)),
			RecordedAt: now.Add(2 * time.Second),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	afterConfirm, err := readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterConfirm.LifecycleFacts) != 2 || afterConfirm.LifecycleFacts[1].Kind != domain.TaskLifecycleAbandoned {
		t.Fatalf("confirmation after abandon recorded unexpected facts: %+v", afterConfirm.LifecycleFacts)
	}

	freshReq := completeTaskRequest(t, s, id, "complete-2")
	var fresh domain.CompleteTaskReceipt
	if err := s.Write(ctx, func(tx *WriteTx) error {
		var err error
		fresh, _, err = tx.CompleteTask(ctx, freshReq, now.Add(3*time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if fresh.Cancellation != nil {
		t.Fatalf("completion after abandon carried cancellation = %+v, want nil", fresh.Cancellation)
	}
	finished, err := readTask(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(finished.LifecycleFacts) != 3 || finished.LifecycleFacts[2].Kind != domain.TaskLifecycleOperatorCompleted ||
		*finished.DisplayLifecycle(new(domain.RunLifecycleActive)) != domain.TaskFinished {
		t.Fatalf("after fresh complete = %+v", finished)
	}
}

func TestCompleteTaskImmediatePathsRefusalsAndNoReadmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("stopped and abandoned commit immediately and fence starts", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"stopped", "abandoned", "released"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				s := openTestStore(t)
				id := seedStartedCompletionTask(t, s, now)
				switch mode {
				case "stopped":
					state, err := s.ServerState(ctx)
					if err != nil {
						t.Fatal(err)
					}
					var stop domain.StopTaskReceipt
					if err := s.Write(ctx, func(tx *WriteTx) error {
						var err error
						stop, _, err = tx.StopTask(ctx, domain.StopTaskRequest{
							CommandID: "stop-1", DeviceID: "device-1", TaskID: id, ProjectID: "project",
							ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
						}, now)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if err := s.Write(ctx, func(tx *WriteTx) error {
						_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
							ID: "ack-1", RequestID: stop.Cancellation.RequestID, TargetDigest: stop.Cancellation.TargetDigest,
							State: domain.TaskCancellationConfirmed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("5", 64)),
							RecordedAt: now.Add(time.Second),
						})
						return err
					}); err != nil {
						t.Fatal(err)
					}
				case "abandoned":
					if err := s.Write(ctx, func(tx *WriteTx) error {
						_, err := tx.AbandonTask(ctx, id, now.Add(time.Second))
						return err
					}); err != nil {
						t.Fatal(err)
					}
				case "released":
					if err := s.Write(ctx, func(tx *WriteTx) error {
						_, err := tx.ReleaseTaskStart(ctx, id, now.Add(time.Second))
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
				nowReq := completeTaskRequest(t, s, id, "complete-now")
				var receipt domain.CompleteTaskReceipt
				if err := s.Write(ctx, func(tx *WriteTx) error {
					var err error
					receipt, _, err = tx.CompleteTask(ctx, nowReq, now.Add(2*time.Second))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if receipt.Cancellation != nil {
					t.Fatalf("%s receipt cancellation = %+v, want nil", mode, receipt.Cancellation)
				}
				task, err := readTask(t, s, id)
				if err != nil {
					t.Fatal(err)
				}
				if *task.DisplayLifecycle(new(domain.RunLifecycleActive)) != domain.TaskFinished {
					t.Fatalf("%s task lifecycle = %v, want finished", mode, task.DisplayLifecycle(new(domain.RunLifecycleActive)))
				}
				if err := s.Write(ctx, func(tx *WriteTx) error {
					if err := tx.PutRun(ctx, domain.Run{
						ID: "next-run", ProjectID: "project", TaskID: id,
						SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
					}); err != nil {
						return err
					}
					if err := tx.RecordTaskStart(ctx, "next-run", now.Add(3*time.Second)); !errors.Is(err, ErrTaskCancellationFenced) {
						t.Fatalf("RecordTaskStart = %v, want ErrTaskCancellationFenced", err)
					}
					if err := tx.AdmitTaskStart(ctx, "next-run", now.Add(3*time.Second), 2); !errors.Is(err, ErrTaskCancellationFenced) {
						t.Fatalf("AdmitTaskStart = %v, want ErrTaskCancellationFenced", err)
					}
					if err := tx.RecordTaskStartAfterRelease(ctx, "implementation", now.Add(3*time.Second)); !errors.Is(err, ErrTaskCancellationFenced) {
						t.Fatalf("RecordTaskStartAfterRelease = %v, want ErrTaskCancellationFenced", err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("unstarted and stale binding refusals", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		var unstarted domain.TaskID
		if err := s.Write(ctx, func(tx *WriteTx) error {
			task, err := tx.getOrCreateTask(ctx, "project", "unstarted-fixture", nil, now)
			if err != nil {
				return err
			}
			unstarted = task.ID
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		unstartedReq := completeTaskRequest(t, s, unstarted, "complete-unstarted")
		if err := s.Write(ctx, func(tx *WriteTx) error {
			_, _, err := tx.CompleteTask(ctx, unstartedReq, now)
			return err
		}); !errors.Is(err, ErrTaskNotStarted) {
			t.Fatalf("unstarted complete = %v, want ErrTaskNotStarted", err)
		}

		started := seedStartedCompletionTask(t, s, now)
		staleEpoch := completeTaskRequest(t, s, started, "complete-stale-epoch")
		staleEpoch.ExpectedSyncEpoch = "wrong-epoch"
		if err := s.Write(ctx, func(tx *WriteTx) error {
			_, _, err := tx.CompleteTask(ctx, staleEpoch, now)
			return err
		}); !errors.Is(err, ErrCancellationBinding) {
			t.Fatalf("stale epoch = %v, want ErrCancellationBinding", err)
		}

		tooNew := completeTaskRequest(t, s, started, "complete-too-new")
		tooNew.ExpectedEntityVersion++
		if err := s.Write(ctx, func(tx *WriteTx) error {
			_, _, err := tx.CompleteTask(ctx, tooNew, now)
			return err
		}); !errors.Is(err, ErrCancellationBinding) {
			t.Fatalf("too-new version = %v, want ErrCancellationBinding", err)
		}
	})
}
