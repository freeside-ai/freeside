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
