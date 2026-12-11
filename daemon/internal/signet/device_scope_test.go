package signet_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const submitOnlyDevice domain.DeviceID = "device-submit-only"

func seedSubmitOnlyDevice(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: submitOnlyDevice, DisplayName: "Submit skill", Status: domain.DeviceActive,
			PairedAt: operatorAt.Add(-time.Hour), Scope: domain.DeviceScopeSubmitOnly,
		})
	}); err != nil {
		t.Fatalf("seed submit_only device: %v", err)
	}
}

func scopedAuthorizer(r *http.Request) (signet.AuthorizedDevice, bool) {
	switch r.Header.Get("Authorization") {
	case "Bearer test-device-1":
		return signet.AuthorizedDevice{ID: "device-1", Scope: domain.DeviceScopeOperator}, true
	case "Bearer submit-only":
		return signet.AuthorizedDevice{ID: submitOnlyDevice, Scope: domain.DeviceScopeSubmitOnly}, true
	}
	return signet.AuthorizedDevice{}, false
}

func scopeRefused(response *httptest.ResponseRecorder) bool {
	var body struct {
		Message string `json:"message"`
	}
	return response.Code == http.StatusForbidden &&
		json.Unmarshal(response.Body.Bytes(), &body) == nil &&
		body.Message == signet.ErrDeviceScopeRefused.Error()
}

func pairOverHTTP(t *testing.T, f fixture, handler http.Handler, scope domain.DeviceScope, name string) signet.PairingGrant {
	t.Helper()
	plaintext, _, err := f.service.MintPairingCode(t.Context(), scope)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	preview := bearerRequest(t, handler, http.MethodPost, "/pairing/preview", "",
		mustJSON(map[string]string{"pairing_code": plaintext}))
	var facts signet.PairingFacts
	if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &facts) != nil || facts.GrantedScope != scope {
		t.Fatalf("preview = %d %s, want 200 granting %q", preview.Code, preview.Body.String(), scope)
	}
	response := bearerRequest(t, handler, http.MethodPost, "/pairing", "",
		mustJSON(map[string]string{"pairing_code": plaintext, "display_name": name}))
	var grant signet.PairingGrant
	if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &grant) != nil {
		t.Fatalf("pairing = %d %s, want 201", response.Code, response.Body.String())
	}
	if grant.Device.Device.Scope != scope {
		t.Fatalf("granted device scope = %q, want %q", grant.Device.Device.Scope, scope)
	}
	return grant
}

func TestHTTPSubmitOnlyDeviceReachesOnlyRevisionAndCommands(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	submitOnly := "Bearer " + pairOverHTTP(t, f, handler, domain.DeviceScopeSubmitOnly, "Submit skill").DeviceToken
	operator := "Bearer " + pairOverHTTP(t, f, handler, domain.DeviceScopeOperator, "Operator Mac").DeviceToken

	open := map[string]bool{"GET /health": true, "POST /pairing": true, "POST /pairing/preview": true}
	submitOnlyRoutes := map[string]bool{"GET /sync/revision": true, "POST /commands": true}
	remainder := regexp.MustCompile(`\{[^}]*\.\.\.\}`)
	segment := regexp.MustCompile(`\{[^}]*\}`)
	for _, pattern := range signet.HTTPRoutePatterns() {
		if open[pattern] {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			method, path, _ := strings.Cut(pattern, " ")
			target := segment.ReplaceAllString(remainder.ReplaceAllString(strings.ReplaceAll(path, "{$}", ""), "x/x"), "x")
			fromSubmitOnly := bearerRequest(t, handler, method, target, submitOnly, nil)
			if submitOnlyRoutes[pattern] {
				if fromSubmitOnly.Code == http.StatusUnauthorized || fromSubmitOnly.Code == http.StatusForbidden {
					t.Errorf("submit_only %s %s = %d %s, want the route served", method, target,
						fromSubmitOnly.Code, fromSubmitOnly.Body.String())
				}
			} else if !scopeRefused(fromSubmitOnly) {
				t.Errorf("submit_only %s %s = %d %s, want 403 scope refused", method, target,
					fromSubmitOnly.Code, fromSubmitOnly.Body.String())
			}
			fromOperator := bearerRequest(t, handler, method, target, operator, nil)
			if fromOperator.Code == http.StatusUnauthorized || scopeRefused(fromOperator) {
				t.Errorf("operator %s %s = %d %s, want the route served", method, target,
					fromOperator.Code, fromOperator.Body.String())
			}
		})
	}

	revision := bearerRequest(t, handler, http.MethodGet, "/sync/revision", submitOnly, nil)
	if revision.Code != http.StatusOK {
		t.Fatalf("submit_only revision = %d %s, want 200", revision.Code, revision.Body.String())
	}
	var current signet.ServerRevision
	if err := json.Unmarshal(revision.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	wait := bearerRequest(t, handler, http.MethodGet, fmt.Sprintf("/sync/revision?after=%d", current.Revision+1), submitOnly, nil)
	if wait.Code != http.StatusOK {
		t.Fatalf("submit_only long poll = %d %s, want 200", wait.Code, wait.Body.String())
	}
}

func TestHTTPPairingRequestCannotChooseItsScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	plaintext, _, err := f.service.MintPairingCode(t.Context(), domain.DeviceScopeSubmitOnly)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	response := bearerRequest(t, handler, http.MethodPost, "/pairing", "",
		mustJSON(map[string]string{"pairing_code": plaintext, "display_name": "Skill", "scope": "operator"}))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("pairing with a scope field = %d %s, want 400", response.Code, response.Body.String())
	}
	grant := pairOverHTTP(t, f, handler, domain.DeviceScopeOperator, "Operator Mac")
	if grant.Device.Device.Scope != domain.DeviceScopeOperator {
		t.Fatalf("operator code granted %q", grant.Device.Device.Scope)
	}
}

func TestHTTPRevokeIsOperatorOnlyInBothDirections(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	skill := pairOverHTTP(t, f, handler, domain.DeviceScopeSubmitOnly, "Submit skill")
	operator := pairOverHTTP(t, f, handler, domain.DeviceScopeOperator, "Operator Mac")
	skillID, operatorID := skill.Device.Device.ID, operator.Device.Device.ID

	for _, target := range []domain.DeviceID{operatorID, skillID} {
		response := bearerRequest(t, handler, http.MethodPost, "/devices/"+string(target)+"/revoke",
			"Bearer "+skill.DeviceToken, nil)
		if !scopeRefused(response) {
			t.Fatalf("submit_only revoking %s = %d %s, want 403 scope refused", target, response.Code, response.Body.String())
		}
	}
	if _, err := f.service.Revoke(t.Context(), skillID, operatorID); !errors.Is(err, signet.ErrDeviceScopeRefused) {
		t.Fatalf("service Revoke by submit_only = %v, want ErrDeviceScopeRefused", err)
	}

	revoked := bearerRequest(t, handler, http.MethodPost, "/devices/"+string(skillID)+"/revoke",
		"Bearer "+operator.DeviceToken, nil)
	var snapshot signet.DeviceSnapshot
	if revoked.Code != http.StatusOK || json.Unmarshal(revoked.Body.Bytes(), &snapshot) != nil ||
		snapshot.Device.Status != domain.DeviceRevoked || snapshot.Device.Scope != domain.DeviceScopeSubmitOnly {
		t.Fatalf("operator revoking submit_only = %d %s, want 200 with a revoked submit_only device",
			revoked.Code, revoked.Body.String())
	}
	if after := bearerRequest(t, handler, http.MethodGet, "/sync/revision", "Bearer "+skill.DeviceToken, nil); after.Code != http.StatusUnauthorized {
		t.Fatalf("revoked submit_only token = %d, want 401", after.Code)
	}
}

func TestHTTPSubmitOnlyDeviceSendsOnlySubmitTask(t *testing.T) {
	t.Parallel()
	submitter := &fakeTaskSubmitter{}
	service, st := newSubmitTaskService(t, submitter, domain.DeviceActive)
	seedSubmitOnlyDevice(t, st)
	handler := signet.NewHTTPHandler(service, scopedAuthorizer)
	post := func(commandID, payload string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer submit-only", []byte(
			`{"command_id":"`+commandID+`","device_id":"`+string(submitOnlyDevice)+`","payload":`+payload+`}`))
	}

	for _, kind := range append([]domain.CommandKind{""}, domain.AllCommandKinds...) {
		if kind == domain.CommandKindSubmitTask {
			continue
		}
		if response := post("cmd-"+string(kind), `{"kind":"`+string(kind)+`"}`); !scopeRefused(response) {
			t.Errorf("submit_only %q = %d %s, want 403 scope refused", kind, response.Code, response.Body.String())
		}
	}
	attachment := `{"kind":"submit_task","project_id":"project-1","source":"Body.","attachments":[` +
		`{"digest":"sha256:` + strings.Repeat("0", 64) + `","name":"a.txt","media_type":"text/plain"}]}`
	if response := post("cmd-attachment", attachment); !scopeRefused(response) {
		t.Errorf("submit_only submit_task naming an attachment = %d %s, want 403 scope refused",
			response.Code, response.Body.String())
	}
	if submitter.calls != 0 {
		t.Fatalf("submitter calls = %d after refusals, want 0", submitter.calls)
	}

	for commandID, payload := range map[string]string{
		"cmd-plain": `{"kind":"submit_task","project_id":"project-1","source":"Add a health endpoint."}`,
		"cmd-lines": `{"kind":"submit_task","project_id":"project-1","source":"Body.","task_lines":[` +
			wireChoice(t, domain.RoleReviewer, "codex") + `]}`,
	} {
		if response := post(commandID, payload); response.Code != http.StatusOK {
			t.Errorf("submit_only %s = %d %s, want 200", commandID, response.Code, response.Body.String())
		}
	}
	if submitter.calls != 2 {
		t.Fatalf("submitter calls = %d, want 2", submitter.calls)
	}
}

func TestSubmitOnlyDeviceTransactionGateRefusesEveryOtherKind(t *testing.T) {
	t.Parallel()
	svc, st, taskID := newOperatorService(t, signet.WithUsageOperator(&recordingUsageOperator{}),
		signet.WithTaskLineChanger(engineTaskLineChanger), signet.WithRoutingPolicySetter(engineRoutingPolicySetter),
		withOperatorCatalog, signet.WithParkedTaskMover(fakeParkedTaskMover),
		signet.WithWorkflowPolicySetter(engineWorkflowPolicySetter),
		signet.WithWriterMessages(func() signet.WriterMessageSender { return &fakeWriterSender{} }))
	seedSubmitOnlyDevice(t, st)
	decision := newFixture(t)
	seedSubmitOnlyDevice(t, decision.store)

	commands := []struct {
		service *signet.Service
		st      *store.Store
		command signet.ClientCommand
		want    error
	}{
		{svc, st, refreshCommand("cmd-refresh", "pool-a"), nil},
		{svc, st, reassignCommand("cmd-reassign", "pool-a", "enrollment-usage-1"), nil},
		{svc, st, lineCommand("cmd-line", taskID, new("codex-primary")), nil},
		{svc, st, policyCommand("cmd-policy", nil, codexPrimary), nil},
		{svc, st, workflowCommand("cmd-workflow", domain.WorkflowPolicyScopeGeneral, nil, domain.WorkflowGateIssueComment, new("true"), nil), nil},
		{svc, st, moveCommand("cmd-move", taskID, "move-claude/claude_code"), nil},
		{svc, st, stopCommand(t, st, taskID, "cmd-stop"), nil},
		{svc, st, writerMessageCommand("cmd-message", "run-1", "inv-1", "hello"), nil},
		{decision.service, decision.store, commandOn(decision.item, "cmd-decision", domain.ActionDismiss), nil},
		{
			svc, st,
			signet.ClientCommand{CommandID: "cmd-complete", Kind: notServedBeforeAcceptance, ExpectedEntityVersion: 1},
			domain.ErrInvalidCommandKind,
		},
	}
	covered := map[domain.CommandKind]bool{domain.CommandKindSubmitTask: true, domain.CommandKindDeleteTask: true}
	t.Run(string(domain.CommandKindDeleteTask), func(t *testing.T) {
		before := serverRevision(t, st)
		unserved := signet.ClientCommand{CommandID: "cmd-delete", DeviceID: submitOnlyDevice, Kind: domain.CommandKindDeleteTask}
		if _, err := svc.Submit(t.Context(), unserved); !errors.Is(err, domain.ErrInvalidCommandKind) {
			t.Fatalf("submit_only delete_task = %v, want ErrInvalidCommandKind while the daemon doesn't serve it", err)
		}
		if after := serverRevision(t, st); after != before {
			t.Fatalf("revision %d after a refused delete_task, want %d", after, before)
		}
	})
	for _, tc := range commands {
		kind := tc.command.Kind
		if kind == "" {
			kind = domain.CommandKindDecision
		}
		covered[kind] = true
		t.Run(string(kind), func(t *testing.T) {
			command := tc.command
			command.DeviceID = submitOnlyDevice
			before := serverRevision(t, tc.st)
			want := tc.want
			if want == nil {
				want = signet.ErrDeviceScopeRefused
			}
			if _, err := tc.service.Submit(t.Context(), command); !errors.Is(err, want) {
				t.Fatalf("submit_only %s = %v, want %v", kind, err, want)
			}
			if after := serverRevision(t, tc.st); after != before {
				t.Fatalf("revision %d after a refused %s, want %d", after, kind, before)
			}
		})
	}
	for _, kind := range domain.AllCommandKinds {
		if !covered[kind] {
			t.Errorf("command kind %q has no transaction-gate case", kind)
		}
	}
}

func TestSubmitOnlyDeviceTransactionGateAdmitsSubmitTaskWithoutAttachments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	submitter := &fakeTaskSubmitter{}
	service, st, blobs := newAttachmentSubmitService(t, submitter)
	seedSubmitOnlyDevice(t, st)

	named := submitTaskCommandWithAttachments("cmd-attachment",
		signet.TaskAttachmentInput{Digest: putBlob(t, blobs, []byte("notes")), Name: "notes.txt", MediaType: "text/plain"})
	named.DeviceID = submitOnlyDevice
	if _, err := service.Submit(ctx, named); !errors.Is(err, signet.ErrDeviceScopeRefused) {
		t.Fatalf("submit_only submit_task naming an attachment = %v, want ErrDeviceScopeRefused", err)
	}
	if submitter.calls != 0 {
		t.Fatalf("submitter calls = %d, want 0", submitter.calls)
	}

	plain := submitTaskCommand("cmd-plain", "Add a health endpoint.", "")
	plain.DeviceID = submitOnlyDevice
	if _, err := service.Submit(ctx, plain); err != nil {
		t.Fatalf("submit_only submit_task: %v", err)
	}
	if submitter.calls != 1 {
		t.Fatalf("submitter calls = %d, want 1", submitter.calls)
	}
}

func TestSubmitOnlyDeviceIsRefusedEveryOperatorWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedSubmitOnlyDevice(t, f.store)
	before := f.revision(t)

	for name, write := range map[string]func() error{
		"capability contract": func() error {
			_, err := f.service.RegisterClientCapability(ctx, submitOnlyDevice, []domain.Action{domain.ActionDismiss})
			return err
		},
		"action surface": func() error {
			_, err := f.service.DeriveActionSurface(ctx, submitOnlyDevice, f.item.ID)
			return err
		},
		"delivery submission": func() error {
			_, err := f.service.SubmitDelivery(ctx, f.item.ID, submitOnlyDevice)
			return err
		},
		"delivery opened": func() error {
			_, err := f.service.RecordDeliveryOpened(ctx, f.item.ID, submitOnlyDevice, "ntfy", 1)
			return err
		},
		"notification settings": func() error {
			_, err := f.service.SetDeviceNotifications(ctx, submitOnlyDevice, submitOnlyDevice, true)
			return err
		},
		"revocation": func() error {
			_, err := f.service.Revoke(ctx, submitOnlyDevice, f.device.ID)
			return err
		},
	} {
		if err := write(); !errors.Is(err, signet.ErrDeviceScopeRefused) {
			t.Errorf("%s from submit_only = %v, want ErrDeviceScopeRefused", name, err)
		}
	}
	if after := f.revision(t); after != before {
		t.Fatalf("revision %d after refused writes, want %d", after, before)
	}
}

func TestDeviceListReportsNoNotificationsForASubmitOnlyDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	seedSubmitOnlyDevice(t, f.store)

	entry, err := f.service.SetDeviceNotifications(t.Context(), f.device.ID, submitOnlyDevice, true)
	if err != nil {
		t.Fatalf("operator enabling a submit_only device's switch: %v", err)
	}
	if entry.NotificationsEnabled {
		t.Fatal("submit_only device reads notifications_enabled true, but it is never sent attention items")
	}
}
