package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func seedStartedTask(t *testing.T, s *store.Store) domain.TaskID {
	t.Helper()
	id := seedStopTask(t, s, "specification")
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordTaskStart(t.Context(), "run-specification", operatorAt)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func completeCommand(t *testing.T, s *store.Store, id domain.TaskID, commandID string) signet.ClientCommand {
	t.Helper()
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", Kind: domain.CommandKindCompleteTask,
		ExpectedEntityVersion: state.Revision,
		CompleteTask: signet.CompleteTaskPayload{
			TaskID: id, ProjectID: "project-1", ExpectedSyncEpoch: state.SyncEpoch,
		},
	}
}

func findTaskSnapshot(t *testing.T, svc *signet.Service, id domain.TaskID) signet.TaskSnapshot {
	t.Helper()
	bootstrap, err := svc.Bootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, snap := range bootstrap.Tasks {
		if snap.Task.ID == id {
			return snap
		}
	}
	t.Fatalf("task %s not in bootstrap", id)
	return signet.TaskSnapshot{}
}

func TestCompleteTaskHTTPPayloadsReplayConflictsAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc, s := newSubmitTaskService(t, nil, domain.DeviceActive)
	seedSubmitOnlyDevice(t, s)
	var unstarted domain.TaskID
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		task, err := tx.GetOrCreateTask(ctx, "project-1", domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 1, IssueNumber: 2},
		})
		if err != nil {
			return err
		}
		unstarted = task.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id := seedStartedTask(t, s)
	handler := signet.NewHTTPHandler(svc, scopedAuthorizer)

	state, _ := s.ServerState(ctx)
	unstartedBody := mustJSON(map[string]any{
		"command_id": "complete-unstarted", "device_id": "device-1", "expected_entity_version": state.Revision,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": unstarted, "project_id": "project-1", "expected_sync_epoch": state.SyncEpoch,
		},
	})
	resp := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", unstartedBody)
	if resp.Code != http.StatusBadRequest || !strings.Contains(resp.Body.String(), "not started") {
		t.Fatalf("unstarted status=%d body=%s", resp.Code, resp.Body.String())
	}
	if after, _ := s.ServerState(ctx); after != state {
		t.Fatal("unstarted refusal moved revision")
	}

	base := map[string]any{
		"command_id": "complete-http", "device_id": "device-1", "expected_entity_version": state.Revision,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": state.SyncEpoch,
		},
	}
	for name, mutate := range map[string]func(map[string]any){
		"missing version":   func(b map[string]any) { delete(b, "expected_entity_version") },
		"decision bindings": func(b map[string]any) { b["expected_bindings"] = map[string]string{} },
		"foreign project":   func(b map[string]any) { b["payload"].(map[string]any)["project_id"] = "foreign" },
		"extra field":       func(b map[string]any) { b["payload"].(map[string]any)["extra"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			var b map[string]any
			if err := json.Unmarshal(raw, &b); err != nil {
				t.Fatal(err)
			}
			mutate(b)
			raw, _ = json.Marshal(b)
			r := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", raw)
			want := http.StatusBadRequest
			if name == "foreign project" {
				want = http.StatusNotFound
			}
			if r.Code != want {
				t.Fatalf("status=%d want=%d body=%s", r.Code, want, r.Body.String())
			}
		})
	}

	raw := mustJSON(base)
	accepted := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", raw)
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	var acceptedWire struct {
		Record struct {
			Kind domain.CommandKind `json:"kind"`
			domain.CompleteTaskReceipt
		} `json:"record"`
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(accepted.Body.Bytes(), &acceptedWire); err != nil {
		t.Fatal(err)
	}
	if acceptedWire.Record.Kind != domain.CommandKindCompleteTask || acceptedWire.Record.Cancellation == nil {
		t.Fatalf("accepted wire = %+v", acceptedWire)
	}

	revAfterAccept, _ := s.ServerState(ctx)
	replay := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", raw)
	if replay.Code != http.StatusOK || replay.Body.String() != accepted.Body.String() {
		t.Fatalf("replay status=%d body=%s", replay.Code, replay.Body.String())
	}
	if revAfterReplay, _ := s.ServerState(ctx); revAfterReplay != revAfterAccept {
		t.Fatal("exact replay moved revision")
	}

	submitOnlyReplay := mustJSON(map[string]any{
		"command_id": "complete-http", "device_id": submitOnlyDevice, "expected_entity_version": state.Revision,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": state.SyncEpoch,
		},
	})
	if r := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer submit-only", submitOnlyReplay); !scopeRefused(r) {
		t.Fatalf("submit_only replay status=%d body=%s, want 403", r.Code, r.Body.String())
	}

	changed := mustJSON(map[string]any{
		"command_id": "complete-http", "device_id": "device-1", "expected_entity_version": state.Revision + 1,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": state.SyncEpoch,
		},
	})
	if r := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", changed); r.Code != http.StatusBadRequest {
		t.Fatalf("changed replay status=%d body=%s, want 400", r.Code, r.Body.String())
	}

	second := mustJSON(map[string]any{
		"command_id": "complete-second", "device_id": "device-1", "expected_entity_version": revAfterAccept.Revision,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": revAfterAccept.SyncEpoch,
		},
	})
	if r := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", second); r.Code != http.StatusBadRequest {
		t.Fatalf("second command while completing status=%d body=%s, want 400", r.Code, r.Body.String())
	}

	staleBody := mustJSON(map[string]any{
		"command_id": "complete-stale", "device_id": "device-1", "expected_entity_version": revAfterAccept.Revision + 2,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": revAfterAccept.SyncEpoch,
		},
	})
	staleResp := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-1", staleBody)
	if staleResp.Code != http.StatusConflict {
		t.Fatalf("stale status=%d body=%s, want 409", staleResp.Code, staleResp.Body.String())
	}
	var conflict signet.StaleTaskError
	if err := json.Unmarshal(staleResp.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.SyncEpoch != revAfterAccept.SyncEpoch || conflict.ReplacementTask.Task.ID != id ||
		conflict.ReplacementTask.Task.Lifecycle == nil || *conflict.ReplacementTask.Task.Lifecycle != domain.TaskCompleting {
		t.Fatalf("stale conflict = %+v", conflict)
	}

	completing := findTaskSnapshot(t, svc, id)
	if completing.Task.Lifecycle == nil || *completing.Task.Lifecycle != domain.TaskCompleting || !completing.Task.WIP {
		t.Fatalf("completing snapshot = %+v", completing.Task)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "ack-complete-http", RequestID: acceptedWire.Record.Cancellation.RequestID,
			TargetDigest: acceptedWire.Record.Cancellation.TargetDigest, State: domain.TaskCancellationConfirmed,
			EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("6", 64)), RecordedAt: time.Now().UTC(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	finished := findTaskSnapshot(t, svc, id)
	if finished.Task.Lifecycle == nil || *finished.Task.Lifecycle != domain.TaskFinished || finished.Task.WIP {
		t.Fatalf("finished snapshot = %+v", finished.Task)
	}

	timelineResp := bearerRequest(t, handler, http.MethodGet, "/tasks/"+string(id)+"/timeline", "Bearer test-device-1", nil)
	if timelineResp.Code != http.StatusOK {
		t.Fatalf("timeline status=%d body=%s", timelineResp.Code, timelineResp.Body.String())
	}
	var timeline signet.ClientTaskTimeline
	if err := json.Unmarshal(timelineResp.Body.Bytes(), &timeline); err != nil {
		t.Fatal(err)
	}
	foundEvent := false
	for _, ev := range timeline.Events {
		if ev.Kind == domain.TaskEventOperatorCompleted {
			foundEvent = true
			break
		}
	}
	if !foundEvent {
		t.Fatalf("timeline missing task_operator_completed: %+v", timeline.Events)
	}
}

func TestCompleteTaskImmediateCallsRetirementHookAndRefusesRevokedReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, s := newSubmitTaskService(t, nil, domain.DeviceActive)
	id := seedStartedTask(t, s)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AbandonTask(ctx, id, operatorAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	retired := []domain.TaskID{}
	svc := signet.NewService(s,
		signet.WithClock(func() time.Time { return operatorAt.Add(2 * time.Minute) }),
		signet.WithTaskCompletionRetirement(func(_ context.Context, _ *store.WriteTx, taskID domain.TaskID) error {
			retired = append(retired, taskID)
			return nil
		}),
	)
	cmd := completeCommand(t, s, id, "complete-immediate")
	result, err := svc.Submit(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete == nil || result.Complete.Cancellation != nil {
		t.Fatalf("immediate result = %+v", result.Complete)
	}
	if len(retired) != 1 || retired[0] != id {
		t.Fatalf("retirement hook calls = %v, want [%s]", retired, id)
	}
	finished := findTaskSnapshot(t, svc, id)
	if finished.Task.Lifecycle == nil || *finished.Task.Lifecycle != domain.TaskFinished || finished.Task.WIP {
		t.Fatalf("finished snapshot = %+v", finished.Task)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		device, err := tx.GetDevice(ctx, cmd.DeviceID)
		if err != nil {
			return err
		}
		now := operatorAt.Add(3 * time.Minute)
		device.Status = domain.DeviceRevoked
		device.RevokedAt = &now
		return tx.PutDevice(ctx, device)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Submit(ctx, cmd); !errors.Is(err, signet.ErrDeviceNotActive) {
		t.Fatalf("revoked replay = %v, want ErrDeviceNotActive", err)
	}
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	raw := mustJSON(map[string]any{
		"command_id": cmd.CommandID, "device_id": cmd.DeviceID, "expected_entity_version": cmd.ExpectedEntityVersion,
		"payload": map[string]any{
			"kind": "complete_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": cmd.CompleteTask.ExpectedSyncEpoch,
		},
	})
	if resp := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(raw)); resp.Code != http.StatusForbidden {
		t.Fatalf("revoked HTTP replay status=%d body=%s, want 403", resp.Code, resp.Body.String())
	}
}
