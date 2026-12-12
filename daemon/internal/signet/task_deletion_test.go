package signet_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func deleteCommand(t *testing.T, s *store.Store, id domain.TaskID, commandID string) signet.ClientCommand {
	t.Helper()
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", Kind: domain.CommandKindDeleteTask,
		ExpectedEntityVersion: state.Revision,
		DeleteTask: signet.DeleteTaskPayload{
			TaskID: id, ProjectID: "project-1", ExpectedSyncEpoch: state.SyncEpoch,
		},
	}
}

func taskCommandBody(
	kind domain.CommandKind, commandID string, device domain.DeviceID, id domain.TaskID, state store.ServerState,
) map[string]any {
	return map[string]any{
		"command_id": commandID, "device_id": device, "expected_entity_version": state.Revision,
		"payload": map[string]any{
			"kind": kind, "task_id": id, "project_id": "project-1", "expected_sync_epoch": state.SyncEpoch,
		},
	}
}

func TestDeleteTaskHTTPPayloadsReplayConflictsAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc, s := newSubmitTaskService(t, nil, domain.DeviceActive)
	seedSubmitOnlyDevice(t, s)
	id := seedStartedTask(t, s)
	handler := signet.NewHTTPHandler(svc, scopedAuthorizer)
	post := func(token string, body map[string]any) (int, string) {
		t.Helper()
		response := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer "+token, mustJSON(body))
		return response.Code, response.Body.String()
	}
	state, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for name, mutate := range map[string]func(body, payload map[string]any){
		"missing version":   func(body, _ map[string]any) { delete(body, "expected_entity_version") },
		"decision bindings": func(body, _ map[string]any) { body["expected_bindings"] = map[string]string{} },
		"missing epoch":     func(_, payload map[string]any) { delete(payload, "expected_sync_epoch") },
		"extra field":       func(_, payload map[string]any) { payload["force"] = true },
	} {
		body := taskCommandBody(domain.CommandKindDeleteTask, "delete-http", "device-1", id, state)
		mutate(body, body["payload"].(map[string]any))
		if code, text := post("test-device-1", body); code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, code, text)
		}
	}
	foreign := taskCommandBody(domain.CommandKindDeleteTask, "delete-http", "device-1", id, state)
	foreign["payload"].(map[string]any)["project_id"] = "foreign"
	if code, text := post("test-device-1", foreign); code != http.StatusNotFound {
		t.Errorf("another project's task = %d %s, want 404", code, text)
	}
	if after, _ := s.ServerState(ctx); after != state {
		t.Fatalf("refused deletes moved the state %+v to %+v", state, after)
	}

	request := taskCommandBody(domain.CommandKindDeleteTask, "delete-http", "device-1", id, state)
	code, accepted := post("test-device-1", request)
	if code != http.StatusOK {
		t.Fatalf("accept = %d %s, want 200", code, accepted)
	}
	var receipt struct {
		Record struct {
			Kind domain.CommandKind `json:"kind"`
			domain.DeleteTaskReceipt
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(accepted), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Record.Kind != domain.CommandKindDeleteTask || receipt.Record.CancellationRequestID == nil {
		t.Fatalf("receipt = %s, want a delete_task record naming its cancellation", accepted)
	}
	pending, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deleting := findTaskSnapshot(t, svc, id)
	if deleting.Task.Lifecycle == nil || *deleting.Task.Lifecycle != domain.TaskDeleting {
		t.Fatalf("lifecycle while the delete waits = %v, want deleting", deleting.Task.Lifecycle)
	}

	replays := func(when string) {
		t.Helper()
		before, _ := s.ServerState(ctx)
		if code, text := post("test-device-1", request); code != http.StatusOK || text != accepted {
			t.Errorf("exact replay %s = %d %s, want the original receipt %s", when, code, text, accepted)
		}
		if after, _ := s.ServerState(ctx); after != before {
			t.Errorf("exact replay %s moved the state", when)
		}
		scoped := taskCommandBody(domain.CommandKindDeleteTask, "delete-http", submitOnlyDevice, id, state)
		if r := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer submit-only", mustJSON(scoped)); !scopeRefused(r) {
			t.Errorf("submit_only replay %s = %d %s, want 403", when, r.Code, r.Body.String())
		}
	}
	replays("while the delete waits")
	changed := taskCommandBody(domain.CommandKindDeleteTask, "delete-http", "device-1", id, pending)
	if code, text := post("test-device-1", changed); code != http.StatusBadRequest {
		t.Errorf("changed request under the same id = %d %s, want 400", code, text)
	}
	code, text := post("test-device-1", taskCommandBody(domain.CommandKindCompleteTask, "complete-late", "device-1", id, pending))
	var conflict signet.StaleTaskError
	if code != http.StatusConflict || json.Unmarshal([]byte(text), &conflict) != nil ||
		conflict.ReplacementTask.Task.ID != id || conflict.ReplacementTask.Task.Lifecycle == nil ||
		*conflict.ReplacementTask.Task.Lifecycle != domain.TaskDeleting {
		t.Errorf("complete_task while the delete waits = %d %s, want 409 showing deleting", code, text)
	}

	confirmTeardown(t, s, *receipt.Record.CancellationRequestID)
	replays("after the deletion")
	bootstrap, err := svc.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bootstrap.Tasks) != 0 || len(bootstrap.Runs) != 0 {
		t.Fatalf("bootstrap after the deletion holds %d tasks and %d runs, want none", len(bootstrap.Tasks), len(bootstrap.Runs))
	}
	deleted, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []domain.CommandKind{
		domain.CommandKindStopTask, domain.CommandKindCompleteTask, domain.CommandKindDeleteTask,
	} {
		if code, text := post("test-device-1", taskCommandBody(kind, "late-"+string(kind), "device-1", id, deleted)); code != http.StatusNotFound {
			t.Errorf("%s after the deletion = %d %s, want 404", kind, code, text)
		}
	}
	if after, _ := s.ServerState(ctx); after != deleted {
		t.Fatalf("commands on a deleted task moved the state %+v to %+v", deleted, after)
	}
}

func TestDeleteTaskRefusesWhileACompletionWaits(t *testing.T) {
	t.Parallel()
	svc, s := newSubmitTaskService(t, nil, domain.DeviceActive)
	id := seedStartedTask(t, s)
	if _, err := svc.Submit(t.Context(), completeCommand(t, s, id, "complete-first")); err != nil {
		t.Fatal(err)
	}
	before := serverRevision(t, s)
	var stale *signet.StaleTaskError
	if _, err := svc.Submit(t.Context(), deleteCommand(t, s, id, "delete-second")); !errors.As(err, &stale) {
		t.Fatalf("delete while a completion waits = %v, want StaleTaskError", err)
	}
	if lifecycle := stale.ReplacementTask.Task.Lifecycle; lifecycle == nil || *lifecycle != domain.TaskCompleting {
		t.Fatalf("replacement lifecycle = %v, want completing", lifecycle)
	}
	if after := serverRevision(t, s); after != before {
		t.Fatalf("refused delete moved the revision %d to %d", before, after)
	}
}
