package engine

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type stoppedSpecification struct {
	f          specificationFixture
	e          *Engine
	driver     *execfake.StageDriver
	invocation domain.InvocationID
	card       domain.ItemID
	stop       domain.TaskCancellation
}

func newStoppedSpecification(t *testing.T, script execfake.StageScript, outcomeAt time.Time) stoppedSpecification {
	t.Helper()
	f := newSpecificationFixture(t, true, 2)
	*f.now = outcomeAt
	driver := f.newDriver(t)
	id := specificationInvocationID("specification-run", 1)
	driver.Script(id, script)
	f.submit(t)
	return stoppedSpecification{
		f: f, e: f.newEngine(t, driver), driver: driver,
		invocation: id, card: specificationFailureItemID(id),
	}
}

func canceledSpecificationScript(runningInspects int) execfake.StageScript {
	return execfake.StageScript{
		RunningInspects: runningInspects, Outcome: execfake.OutcomeCancel,
		Result: exec.StageResult{Artifacts: []domain.Digest{}, Summary: "Claude invocation canceled by daemon request."},
	}
}

func (s *stoppedSpecification) reconcile(t *testing.T, passes int) {
	t.Helper()
	for range passes {
		if _, err := s.e.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *stoppedSpecification) requestStop(t *testing.T, at time.Time) {
	t.Helper()
	run, err := s.f.run("specification-run")
	if err != nil {
		t.Fatal(err)
	}
	state, err := s.f.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		receipt, _, err := tx.StopTask(t.Context(), domain.StopTaskRequest{
			CommandID: "stop-specification", DeviceID: "device-1", TaskID: run.TaskID, ProjectID: run.ProjectID,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, at)
		s.stop = receipt.Cancellation
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *stoppedSpecification) acknowledge(t *testing.T, stopped bool) {
	t.Helper()
	if err := s.e.acknowledgeTaskStop(t.Context(), &taskStopRetry{}, s.stop, stopped); err != nil {
		t.Fatal(err)
	}
}

func (s *stoppedSpecification) item(t *testing.T) domain.AttentionItem {
	t.Helper()
	item, _ := s.f.item(t, s.card)
	return item
}

func (s *stoppedSpecification) lookup(t *testing.T) (domain.AttentionItem, bool) {
	t.Helper()
	var item domain.AttentionItem
	err := s.f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(t.Context(), s.card)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.AttentionItem{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return item, true
}

func (s *stoppedSpecification) task(t *testing.T) domain.Task {
	t.Helper()
	return cancellationTask(t, s.f.store, s.stop.Target.TaskID)
}

func (s *stoppedSpecification) history(t *testing.T) (store.QueueEntry, domain.ExecutionOutcome) {
	t.Helper()
	var terminal store.QueueEntry
	var outcome domain.ExecutionOutcome
	if err := s.f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		if terminal, err = tx.GetInbox(t.Context(), string(s.invocation)); err != nil {
			return err
		}
		outcome, err = tx.GetExecutionOutcomeRecord(t.Context(), s.invocation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return terminal, outcome
}

func (s *stoppedSpecification) requireConverged(t *testing.T) {
	t.Helper()
	before := s.item(t)
	revision, err := s.f.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		s.reconcile(t, 1)
		if err := s.e.ReconcileTaskCancellations(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	after := s.item(t)
	current, err := s.f.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.ItemVersion != before.ItemVersion || after.Status != before.Status || current != revision {
		t.Fatalf("further passes wrote: item %d/%s -> %d/%s, state %+v -> %+v",
			before.ItemVersion, before.Status, after.ItemVersion, after.Status, revision, current)
	}
}

func requireStopExpired(t *testing.T, item domain.AttentionItem) {
	t.Helper()
	c := item.Conclusion
	if item.Status != domain.StatusExpired || c == nil || c.Cause != domain.ConcludedByExpiry ||
		c.Reason != stoppedTaskItemReason || item.DecidedAt != nil {
		t.Fatalf("card = %s, conclusion %+v, decided_at %v; want expired by the confirmed Stop",
			item.Status, c, item.DecidedAt)
	}
	if item.CreatedAt == nil || c.ConcludedAt.Before(*item.CreatedAt) {
		t.Fatalf("card concluded at %v before it was created at %v", c.ConcludedAt, item.CreatedAt)
	}
}

func TestStopConfirmationExpiresItsCanceledCard(t *testing.T) {
	t.Parallel()
	requestedAt := time.Now().UTC().Add(-time.Minute)
	s := newStoppedSpecification(t, canceledSpecificationScript(0), requestedAt.Add(time.Second))
	s.reconcile(t, 1)
	s.requestStop(t, requestedAt)
	opened := s.item(t)
	if opened.Status != domain.StatusOpen || opened.ExecutionFailure == nil ||
		opened.ExecutionFailure.Outcome != domain.ExecutionOutcomeCanceled {
		t.Fatalf("collected card = %s, facts %+v; want an open canceled card", opened.Status, opened.ExecutionFailure)
	}
	terminal, outcome := s.history(t)

	s.acknowledge(t, true)

	if task := s.task(t); task.Cancellation.State != domain.TaskCancellationConfirmed || domain.TaskWIP(task) {
		t.Fatalf("task after confirmation = %+v", task.Cancellation)
	}
	expired := s.item(t)
	requireStopExpired(t, expired)
	if expired.ItemVersion != opened.ItemVersion+1 {
		t.Fatalf("item version %d -> %d, want one bump", opened.ItemVersion, expired.ItemVersion)
	}
	if !expired.Conclusion.ConcludedAt.Equal(s.task(t).Cancellation.Acknowledgement.RecordedAt) {
		t.Fatalf("concluded at %v, want the confirmation's %v",
			expired.Conclusion.ConcludedAt, s.task(t).Cancellation.Acknowledgement.RecordedAt)
	}
	if gotTerminal, gotOutcome := s.history(t); gotTerminal.Kind != terminal.Kind ||
		string(gotTerminal.Payload) != string(terminal.Payload) || gotOutcome != outcome {
		t.Fatal("expiry changed the specification terminal or execution outcome")
	}
	s.requireConverged(t)
}

func TestReconcileExpiresCanceledCardRaisedAfterConfirmation(t *testing.T) {
	t.Parallel()
	requestedAt := time.Now().UTC().Add(-time.Minute)
	s := newStoppedSpecification(t, canceledSpecificationScript(100), time.Now().UTC().Add(time.Hour))
	s.reconcile(t, 1)
	if live, err := s.driver.Inspect(t.Context(), s.invocation); err != nil || !live.Live {
		t.Fatalf("specification invocation not live at Stop: %+v, %v", live, err)
	}
	s.requestStop(t, requestedAt)
	if err := s.driver.Cancel(t.Context(), s.invocation); err != nil {
		t.Fatal(err)
	}
	s.acknowledge(t, true)

	var expired domain.AttentionItem
	for pass := range 3 {
		s.reconcile(t, 1)
		item, found := s.lookup(t)
		if !found {
			continue
		}
		if item.Status != domain.StatusExpired {
			t.Fatalf("pass %d left the canceled card %s", pass, item.Status)
		}
		expired = item
		break
	}
	requireStopExpired(t, expired)
	if expired.CreatedAt == nil || !expired.Conclusion.ConcludedAt.Equal(*expired.CreatedAt) {
		t.Fatalf("concluded at %v, want the card's creation %v", expired.Conclusion.ConcludedAt, expired.CreatedAt)
	}
	if _, outcome := s.history(t); outcome.Status != domain.ExecutionOutcomeCanceled {
		t.Fatalf("execution outcome = %+v, want canceled", outcome)
	}
	s.requireConverged(t)
}

func TestStopConfirmationExpiresAnImplementationCard(t *testing.T) {
	t.Parallel()
	f := newRunningCampaignFixture(t)
	stopRunTask(t, f.store, f.run.ID)
	if err := f.driver.Cancel(t.Context(), f.attempt.InvocationID); err != nil {
		t.Fatal(err)
	}
	f.collect(t, f.run, f.attempt)
	read := func() domain.AttentionItem {
		t.Helper()
		item, _ := f.item(t, domain.ExecutionFailureItemID(f.attempt.InvocationID))
		return item
	}
	opened := read()
	if opened.Status != domain.StatusOpen || opened.ExecutionFailure == nil ||
		opened.ExecutionFailure.Outcome != domain.ExecutionOutcomeCanceled ||
		opened.ExecutionFailure.Stage != domain.StageNameImplementation {
		t.Fatalf("collected card = %s, facts %+v; want an open canceled implementation card",
			opened.Status, opened.ExecutionFailure)
	}

	stop := cancellationTask(t, f.store, f.run.TaskID).Cancellation
	if err := f.engine.acknowledgeTaskStop(t.Context(), &taskStopRetry{}, *stop, true); err != nil {
		t.Fatal(err)
	}

	requireStopExpired(t, read())
	if _, found := f.attemptRun(t, 2); found {
		t.Fatal("a stopped task was re-run")
	}
}

func TestStopConfirmationSurvivesAnUnreadableCard(t *testing.T) {
	t.Parallel()
	requestedAt := time.Now().UTC().Add(-time.Minute)
	s := newStoppedSpecification(t, canceledSpecificationScript(0), requestedAt.Add(time.Second))
	s.reconcile(t, 1)
	s.requestStop(t, requestedAt)
	db, err := sql.Open("sqlite", s.f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `UPDATE attention_items SET body = '{' WHERE id = ?`, s.card); err != nil {
		t.Fatal(err)
	}
	type row struct {
		status  string
		version int64
		body    string
	}
	read := func() row {
		t.Helper()
		var r row
		if err := db.QueryRowContext(t.Context(), `SELECT status, entity_version, body FROM attention_items WHERE id = ?`,
			s.card).Scan(&r.status, &r.version, &r.body); err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := read()
	var logs bytes.Buffer
	s.e.logger = slog.New(slog.NewTextHandler(&logs, nil))
	const warning = "stopped task item cleanup remains incomplete"

	s.acknowledge(t, true)

	if task := s.task(t); task.Cancellation.State != domain.TaskCancellationConfirmed || domain.TaskWIP(task) {
		t.Fatalf("unreadable card held back the Stop: %+v", task.Cancellation)
	}
	if n := strings.Count(logs.String(), warning); n != 1 {
		t.Fatalf("confirmation logged %d cleanup warnings, want 1:\n%s", n, logs.String())
	}
	if after := read(); after != before {
		t.Fatalf("unreadable card row changed: %+v -> %+v", before, after)
	}
	if err := s.e.reconcileStoppedTaskItems(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), warning); n != 2 {
		t.Fatalf("sweep did not log the unreadable card: %d warnings:\n%s", n, logs.String())
	}
	if after := read(); after != before {
		t.Fatalf("sweep changed the unreadable card row: %+v -> %+v", before, after)
	}
}

func TestStopRetirementWaitsForConfirmation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ack  *bool
		want domain.TaskCancellationState
	}{
		{name: "stop requested", want: domain.TaskCancellationRequested},
		{name: "stop failed", ack: new(false), want: domain.TaskCancellationFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requestedAt := time.Now().UTC().Add(-time.Minute)
			s := newStoppedSpecification(t, canceledSpecificationScript(0), requestedAt.Add(time.Second))
			s.reconcile(t, 1)
			s.requestStop(t, requestedAt)
			if tc.ack != nil {
				s.acknowledge(t, *tc.ack)
			}
			s.reconcile(t, 2)
			if state := s.task(t).Cancellation.State; state != tc.want {
				t.Fatalf("stop state = %s, want %s", state, tc.want)
			}
			if item := s.item(t); item.Status != domain.StatusOpen || item.Conclusion != nil {
				t.Fatalf("card = %s, conclusion %+v; want it kept open", item.Status, item.Conclusion)
			}
			if tc.want != domain.TaskCancellationRequested {
				s.requireConverged(t)
			}
		})
	}
}

func TestStopConfirmationExpiresGenuineFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		script            execfake.StageScript
		outcomeBeforeStop bool
	}{
		{name: "failed outcome", script: execfake.StageScript{
			Outcome: execfake.OutcomeFail,
			Result:  exec.StageResult{Artifacts: []domain.Digest{}, Summary: "Specifier exited with status 1."},
		}},
		{name: "lost outcome", script: execfake.StageScript{Outcome: execfake.OutcomeCrashBeforeResult}},
		{name: "canceled before the stop", script: canceledSpecificationScript(0), outcomeBeforeStop: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requestedAt := time.Now().UTC().Add(-time.Minute)
			outcomeAt := requestedAt.Add(time.Second)
			if tc.outcomeBeforeStop {
				outcomeAt = requestedAt.Add(-time.Second)
			}
			s := newStoppedSpecification(t, tc.script, outcomeAt)
			s.reconcile(t, 1)
			s.requestStop(t, requestedAt)
			opened := s.item(t)
			terminal, outcome := s.history(t)

			s.acknowledge(t, true)

			expired := s.item(t)
			requireStopExpired(t, expired)
			if expired.ItemVersion != opened.ItemVersion+1 || expired.Reason != opened.Reason ||
				!reflect.DeepEqual(expired.ExecutionFailure, opened.ExecutionFailure) {
				t.Fatalf("expiry rewrote the card: version %d -> %d, facts %+v -> %+v",
					opened.ItemVersion, expired.ItemVersion, opened.ExecutionFailure, expired.ExecutionFailure)
			}
			if gotTerminal, gotOutcome := s.history(t); gotTerminal.Kind != terminal.Kind ||
				string(gotTerminal.Payload) != string(terminal.Payload) || gotOutcome != outcome {
				t.Fatal("expiry changed the specification terminal or execution outcome")
			}
			if lifecycle := s.task(t).DisplayLifecycle(nil); lifecycle == nil || *lifecycle != domain.TaskStopped {
				t.Fatalf("task lifecycle = %v, want stopped", lifecycle)
			}
			s.requireConverged(t)
		})
	}
}

func TestStoppedTaskSpecificationCardOmitsRetry(t *testing.T) {
	t.Parallel()
	requestedAt := time.Now().UTC().Add(-time.Minute)

	t.Run("with stop", func(t *testing.T) {
		t.Parallel()
		s := newStoppedSpecification(t, canceledSpecificationScript(100), requestedAt.Add(time.Second))
		s.reconcile(t, 1)
		s.requestStop(t, requestedAt)
		if err := s.driver.Cancel(t.Context(), s.invocation); err != nil {
			t.Fatal(err)
		}
		s.reconcile(t, 1)
		card := s.item(t)
		wantActions := []domain.Action{domain.ActionDiscuss, domain.ActionStop}
		if card.Status != domain.StatusOpen || !slices.Equal(card.RequestedDecision, wantActions) {
			t.Fatalf("stopped card = status %s actions %v, want open with %v",
				card.Status, card.RequestedDecision, wantActions)
		}
		if card.ExecutionFailure == nil || card.ExecutionFailure.Outcome != domain.ExecutionOutcomeCanceled ||
			card.ExecutionFailure.RetryOutlook != domain.RetryOutlookMaySucceed {
			t.Fatalf("stopped card facts = %+v, want unchanged canceled/may_succeed facts", card.ExecutionFailure)
		}
	})

	t.Run("without stop", func(t *testing.T) {
		t.Parallel()
		s := newStoppedSpecification(t, canceledSpecificationScript(0), requestedAt.Add(time.Second))
		s.reconcile(t, 1)
		card := s.item(t)
		wantActions := []domain.Action{domain.ActionRetry, domain.ActionDiscuss, domain.ActionStop}
		if card.Status != domain.StatusOpen || !slices.Equal(card.RequestedDecision, wantActions) {
			t.Fatalf("unstopped card = status %s actions %v, want open with %v",
				card.Status, card.RequestedDecision, wantActions)
		}
	})
}

func TestStopSweepExpiresRunBackedProposals(t *testing.T) {
	t.Parallel()
	for _, kind := range []domain.AttentionType{domain.AttentionEffectProposal, domain.AttentionTaskProposal} {
		for _, own := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/own-task-%t", kind, own), func(t *testing.T) {
				t.Parallel()
				st, runID, created := closureMatrixItem(t, kind)
				before := closureMatrixRead(t, st, created.ID)
				if before.Status != domain.StatusOpen {
					t.Fatalf("proposal card = %s, want open", before.Status)
				}
				stoppedRun := runID
				if !own {
					stoppedRun = "run-unrelated-stop"
					unrelated := domain.AttentionItem{
						ProjectID: before.ProjectID,
						Subject:   domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(stoppedRun), RunID: &stoppedRun},
					}
					if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
						return storetest.BindSubject(t.Context(), tx, &unrelated)
					}); err != nil {
						t.Fatal(err)
					}
				}
				stopRunTask(t, st, stoppedRun)
				var taskID domain.TaskID
				if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
					run, err := tx.GetRun(t.Context(), stoppedRun)
					if err != nil {
						return err
					}
					taskID = run.TaskID
					task, err := tx.GetTask(t.Context(), taskID)
					if err != nil {
						return err
					}
					c := task.Cancellation
					_, err = tx.AcknowledgeTaskCancellation(t.Context(), domain.TaskCancellationAcknowledgement{
						ID: "ack-" + c.RequestID, RequestID: c.RequestID, TargetDigest: c.TargetDigest,
						State: domain.TaskCancellationConfirmed, EvidenceDigest: c.TargetDigest, RecordedAt: time.Now().UTC(),
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if lifecycle := cancellationTask(t, st, taskID).DisplayLifecycle(nil); lifecycle == nil || *lifecycle != domain.TaskStopped {
					t.Fatalf("task lifecycle = %v, want stopped", lifecycle)
				}
				e := &Engine{store: st, logger: slog.New(slog.DiscardHandler)}
				for range 2 {
					if err := e.reconcileStoppedTaskItems(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				after := closureMatrixRead(t, st, before.ID)
				if !own {
					if !reflect.DeepEqual(after, before) {
						t.Fatalf("another task's Stop changed the proposal: %+v -> %+v", before, after)
					}
					return
				}
				requireStopExpired(t, after)
				if after.ItemVersion != before.ItemVersion+1 || after.Reason != before.Reason {
					t.Fatalf("proposal after the sweep = %+v, want the same card expired once", after)
				}
			})
		}
	}
}
