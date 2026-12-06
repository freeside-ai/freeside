package signet_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func seedStopTask(t *testing.T, s *store.Store, phases ...string) domain.TaskID {
	t.Helper()
	var id domain.TaskID
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		task, err := tx.GetOrCreateTask(t.Context(), "project-1", domain.SpecificationSource{Kind: domain.SpecificationSourceIssueSubject, IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 1, IssueNumber: 1}})
		if err != nil {
			return err
		}
		id = task.ID
		for _, phase := range phases {
			if err := tx.PutRun(t.Context(), domain.Run{ID: domain.RunID("run-" + phase), TaskID: id, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{{ID: domain.StageID("stage-" + phase), RunID: domain.RunID("run-" + phase), Name: phase, Attempts: []domain.Attempt{}}}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func stopCommand(t *testing.T, s *store.Store, id domain.TaskID, commandID string) signet.ClientCommand {
	t.Helper()
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return signet.ClientCommand{CommandID: commandID, DeviceID: "device-1", Kind: domain.CommandKindStopTask, ExpectedEntityVersion: state.Revision, StopTask: signet.StopTaskPayload{TaskID: id, ProjectID: "project-1", ExpectedSyncEpoch: state.SyncEpoch}}
}

func TestStopTaskRejectsChangedRequestsAndStaleBindings(t *testing.T) {
	t.Parallel()
	svc, s := newSubmitTaskService(t, nil, domain.DeviceActive)
	id := seedStopTask(t, s)
	command := stopCommand(t, s, id, "stop-1")
	if _, err := svc.Submit(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*signet.ClientCommand){
		func(c *signet.ClientCommand) { c.StopTask.TaskID = "foreign" },
		func(c *signet.ClientCommand) { c.StopTask.ProjectID = "foreign" },
		func(c *signet.ClientCommand) { c.StopTask.ExpectedSyncEpoch = "foreign" },
		func(c *signet.ClientCommand) { c.ExpectedEntityVersion++ },
	} {
		changed := command
		mutate(&changed)
		if _, err := svc.Submit(t.Context(), changed); !errors.Is(err, store.ErrImmutableConflict) {
			t.Fatalf("changed input: %v", err)
		}
	}
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tooNew := command
	tooNew.CommandID = "too-new"
	tooNew.ExpectedEntityVersion = state.Revision + 1
	var conflict *signet.StaleTaskError
	if _, err := svc.Submit(t.Context(), tooNew); !errors.As(err, &conflict) {
		t.Fatalf("too-new version: %v", err)
	}
	if conflict.ReplacementTask.EntityVersion != state.Revision || conflict.ReplacementTask.Task.Cancellation == nil {
		t.Fatalf("replacement: %+v", conflict)
	}
	fresh := stopCommand(t, s, id, "epoch")
	if _, err := s.NewEpoch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Submit(t.Context(), fresh); !errors.As(err, &conflict) {
		t.Fatalf("epoch: %v", err)
	}
	if _, err := svc.Submit(t.Context(), command); err != nil {
		t.Fatalf("old receipt after epoch: %v", err)
	}
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		device, err := tx.GetDevice(t.Context(), command.DeviceID)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		device.Status = domain.DeviceRevoked
		device.RevokedAt = &now
		return tx.PutDevice(t.Context(), device)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Submit(t.Context(), command); !errors.Is(err, signet.ErrDeviceNotActive) {
		t.Fatalf("revoked replay: %v", err)
	}
}

func TestStopTaskRestartPreservesReceiptAndFence(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	id := seedStopTask(t, f.store, "specification")
	command := stopCommand(t, f.store, id, "survives-restart")
	accepted, err := f.service.Submit(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := storetest.Open(t, f.dbPath, store.Options{})
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := signet.NewService(reopened)
	before, _ := reopened.ServerState(t.Context())
	replay, err := restarted.Submit(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := reopened.ServerState(t.Context())
	if !reflect.DeepEqual(accepted, replay) || before != after {
		t.Fatal("restart changed receipt or revision")
	}
	if err := reopened.Read(t.Context(), func(tx *store.ReadTx) error {
		task, err := tx.GetTask(t.Context(), id)
		if err == nil && (task.Cancellation == nil || task.Cancellation.State != domain.TaskCancellationRequested) {
			t.Fatal("restart inferred quiescence")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
