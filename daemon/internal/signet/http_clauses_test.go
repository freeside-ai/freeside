package signet_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestHTTPCommandRoutesEveryRegisteredKindToAnArm(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	for _, kind := range domain.AllCommandKinds {
		t.Run(string(kind), func(t *testing.T) {
			body := mustJSON(map[string]any{
				"command_id": "cmd-" + string(kind), "device_id": "device-1",
				"payload": map[string]any{"kind": kind, "task_id": "task-1"},
			})
			response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(body))
			var rejection struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(response.Body.Bytes(), &rejection)
			if rejection.Reason == string(domain.CommandRequestRejectionUnknownCommandKind) {
				t.Errorf("registered kind %q was refused as unknown: status %d body=%s", kind, response.Code, response.Body.String())
			}
		})
	}
}
