package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const servedProject domain.ProjectID = "project-served"

func engineWorkflowPolicySetter(
	ctx context.Context, tx *store.WriteTx, change signet.WorkflowPolicyChange, now time.Time,
) (signet.WorkflowPolicyOutcome, error) {
	result, err := engine.SetWorkflowPolicyTx(ctx, tx, engine.SetWorkflowPolicyRequest{
		Scope: change.Scope, ProjectID: change.ProjectID, Key: change.Key, Value: change.Value, SetBy: change.SetBy,
	}, now)
	return signet.WorkflowPolicyOutcome{Recorded: result.Recorded, Revision: result.Revision}, err
}

var withWorkflowPolicy = []signet.Option{
	signet.WithWorkflowPolicySetter(engineWorkflowPolicySetter),
	signet.WithServedProjects([]domain.ProjectID{servedProject}),
}

func workflowCommand(
	id string, scope domain.WorkflowPolicyScope, project *domain.ProjectID,
	key domain.WorkflowPolicyKey, value *string, expected *int,
) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindSetWorkflowPolicy)
	in.SetWorkflowPolicy = signet.SetWorkflowPolicyPayload{
		Scope: scope, ProjectID: project, Key: key, Value: value, ExpectedRevision: expected,
	}
	return in
}

func TestSetWorkflowPolicyHTTP(t *testing.T) {
	t.Parallel()
	svc, _, _ := newOperatorService(t, withWorkflowPolicy...)
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	post := func(t *testing.T, commandID, payload string) (int, map[string]any) {
		t.Helper()
		body := `{"command_id":"` + commandID + `","device_id":"device-1","payload":` + payload + `}`
		response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader([]byte(body)))
		var decoded map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode %q: %v", response.Body.String(), err)
		}
		return response.Code, decoded
	}

	code, body := post(t, "h-set", `{"kind":"set_workflow_policy","scope":"project","project_id":"`+string(servedProject)+
		`","key":"gates.follow_up_filing","value":"true","expected_revision":null}`)
	record, _ := body["record"].(map[string]any)
	if code != 200 || record["kind"] != "set_workflow_policy" || record["recorded"] != true || record["revision"] != float64(1) ||
		record["scope"] != "project" || record["project_id"] != string(servedProject) || record["value"] != "true" ||
		record["device_id"] != "device-1" {
		t.Fatalf("set: %d %v", code, body)
	}
	code, body = post(t, "h-stale", `{"kind":"set_workflow_policy","scope":"general","key":"gates.issue_comment","value":"true"}`)
	if current, _ := body["current_workflow_policy"].(map[string]any); code != 409 || body["message"] == "" ||
		current["revision"] != float64(1) {
		t.Fatalf("stale: %d %v", code, body)
	}
	for name, payload := range map[string]string{
		"unknown key":      `{"kind":"set_workflow_policy","scope":"general","key":"gates.publish","value":"true","expected_revision":1}`,
		"bad value":        `{"kind":"set_workflow_policy","scope":"general","key":"gates.issue_comment","value":"` + pastedRole + `","expected_revision":1}`,
		"unserved project": `{"kind":"set_workflow_policy","scope":"project","project_id":"` + pastedRole + `","key":"gates.issue_comment","value":"true","expected_revision":1}`,
		"unknown member":   `{"kind":"set_workflow_policy","scope":"general","key":"gates.issue_comment","value":"true","expected_revision":1,"force":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			code, body := post(t, "h-"+strings.ReplaceAll(name, " ", "-"), payload)
			if code != 400 || strings.Contains(fmt.Sprint(body), pastedRole) {
				t.Fatalf("%d %v, want a 400 that does not repeat the request", code, body)
			}
		})
	}
}
