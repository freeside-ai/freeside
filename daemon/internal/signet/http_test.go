package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func testAuthorizer(r *http.Request) (signet.AuthorizedDevice, bool) {
	if r.Header.Get("Authorization") != "Bearer test-device-1" {
		return signet.AuthorizedDevice{}, false
	}
	return signet.AuthorizedDevice{ID: "device-1", Scope: domain.DeviceScopeOperator}, true
}

func TestHTTPAuthenticationFailsClosed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for name, handler := range map[string]http.Handler{
		"nil authorizer":      signet.NewHTTPHandler(f.service, nil),
		"rejected credential": signet.NewHTTPHandler(f.service, testAuthorizer),
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/sync/revision", nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("response = %d WWW-Authenticate %q, want 401 Bearer",
					response.Code, response.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

func TestHTTPHealthIsMinimalAndUnauthenticated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	startedAt := time.Date(2026, 8, 10, 12, 13, 14, 0, time.UTC)
	handler := signet.NewHTTPHandler(f.service, nil, signet.HealthResponse{
		Status: "ok", Version: "v1.2.3", StartedAt: startedAt,
		ContractDigest:     "sha256:configured",
		CompatibilityLevel: signet.APIContractCompatibilityLevel + 7,
		CompatibilityFloor: signet.APIContractCompatibilityFloor + 5,
		Features:           []domain.DaemonFeature{"configured_feature"},
	})
	response := bearerRequest(t, handler, http.MethodGet, "/health", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if len(body) != 7 {
		t.Fatalf("health keys = %v, want exactly status, contract_digest, compatibility_level, compatibility_floor, features, version, started_at", body)
	}
	wantDigest := `"` + signet.APIContractDigest + `"`
	wantLevel := strconv.Itoa(signet.APIContractCompatibilityLevel)
	wantFloor := strconv.Itoa(signet.APIContractCompatibilityFloor)
	wantFeatures, err := json.Marshal(slices.DeleteFunc(slices.Clone(domain.AllDaemonFeatures),
		func(f domain.DaemonFeature) bool { return f == domain.DaemonFeatureTaskDelete }))
	if err != nil {
		t.Fatal(err)
	}
	if string(body["status"]) != `"ok"` || string(body["contract_digest"]) != wantDigest ||
		string(body["compatibility_level"]) != wantLevel ||
		string(body["compatibility_floor"]) != wantFloor ||
		string(body["features"]) != string(wantFeatures) ||
		string(body["version"]) != `"v1.2.3"` ||
		string(body["started_at"]) != `"2026-08-10T12:13:14Z"` {
		t.Fatalf("health = %s", response.Body.String())
	}
}

func TestHTTPOnlyHealthAndPairingAreUnauthenticated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	unauthenticated := map[string]bool{
		"GET /health":           true,
		"POST /pairing":         true,
		"POST /pairing/preview": true,
	}
	patterns := signet.HTTPRoutePatterns()
	for allowed := range unauthenticated {
		if !slices.Contains(patterns, allowed) {
			t.Errorf("allowlisted route %q is not in the route table", allowed)
		}
	}
	probeMux := http.NewServeMux()
	for _, pattern := range patterns {
		probeMux.Handle(pattern, http.NotFoundHandler())
	}
	probePath := strings.NewReplacer("{$}", "").Replace
	remainder := regexp.MustCompile(`\{[^}]*\.\.\.\}`)
	segment := regexp.MustCompile(`\{[^}]*\}`)
	for _, pattern := range patterns {
		if unauthenticated[pattern] {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			method, path, ok := strings.Cut(pattern, " ")
			if !ok || method == "" || !strings.HasPrefix(path, "/") {
				t.Fatalf("pattern %q is not METHOD /path", pattern)
			}
			target := segment.ReplaceAllString(remainder.ReplaceAllString(probePath(path), "x/x"), "x")
			if _, matched := probeMux.Handler(httptest.NewRequest(method, target, nil)); matched != pattern {
				t.Fatalf("probe %s %s reaches %q, not its own pattern", method, target, matched)
			}
			response := bearerRequest(t, handler, method, target, "", nil)
			if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("status = %d WWW-Authenticate %q body=%s, want 401 Bearer",
					response.Code, response.Header().Get("WWW-Authenticate"), response.Body.String())
			}
		})
	}
	if response := bearerRequest(t, handler, http.MethodGet, "/health", "", nil); response.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", response.Code)
	}
	if response := bearerRequest(t, handler, http.MethodPost, "/pairing", "", nil); response.Code == http.StatusUnauthorized {
		t.Fatal("POST /pairing unexpectedly required a credential")
	}
	if response := bearerRequest(t, handler, http.MethodPost, "/pairing/preview", "", nil); response.Code == http.StatusUnauthorized {
		t.Fatal("POST /pairing/preview unexpectedly required a credential")
	}
}

func TestHTTPPartialRefetchPreservesRevisionGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	initial, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("initial Bootstrap: %v", err)
	}
	second := f.item
	second.ID = "item-2"
	if err := f.service.PutItem(ctx, second); err != nil {
		t.Fatalf("PutItem: %v", err)
	}

	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := authenticatedRequest(t, handler, http.MethodGet, "/attention/items/item-1", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET item status = %d body=%s", response.Code, response.Body.String())
	}
	var partial map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &partial); err != nil {
		t.Fatalf("decode partial response: %v", err)
	}
	if _, hasRevision := partial["revision"]; hasRevision {
		t.Fatal("partial entity response exposed a whole-cache revision cursor")
	}
	var asOf int64
	if err := json.Unmarshal(partial["as_of_revision"], &asOf); err != nil {
		t.Fatalf("decode as_of_revision: %v", err)
	}
	if asOf != initial.AttentionItems[0].AsOfRevision {
		t.Errorf("partial item revision = %d, want unchanged row revision %d",
			asOf, initial.AttentionItems[0].AsOfRevision)
	}

	heartbeatResponse := authenticatedRequest(t, handler, http.MethodGet, "/sync/revision", nil)
	var heartbeat signet.ServerRevision
	if err := json.Unmarshal(heartbeatResponse.Body.Bytes(), &heartbeat); err != nil {
		t.Fatalf("decode heartbeat: %v", err)
	}
	if heartbeat.Revision <= initial.Revision || heartbeat.Revision <= asOf {
		t.Fatalf("heartbeat revision = %d, initial=%d partial row=%d; want a visible gap",
			heartbeat.Revision, initial.Revision, asOf)
	}
	refreshed, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("refreshed Bootstrap: %v", err)
	}
	if refreshed.Revision != heartbeat.Revision || len(refreshed.AttentionItems) != 2 {
		t.Errorf("refreshed bootstrap = revision %d with %d items, want %d with 2",
			refreshed.Revision, len(refreshed.AttentionItems), heartbeat.Revision)
	}
}

func TestHTTPBootstrapMatchesOpenAPIEnvelope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	seedSyncResources(t, f)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := authenticatedRequest(t, handler, http.MethodGet, "/sync/bootstrap", nil)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("response = %d %q body=%s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	var bootstrap signet.BootstrapSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &bootstrap); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	if bootstrap.SyncEpoch == "" || bootstrap.Revision < 1 ||
		len(bootstrap.AttentionItems) != 1 || len(bootstrap.AttentionDeliveries) != 1 ||
		len(bootstrap.Runs) != 1 || len(bootstrap.Conversations) != 1 {
		t.Fatalf("bootstrap envelope = %+v", bootstrap)
	}
	if !strings.Contains(response.Body.String(), `"unattended_operation":{"admission":"open","stops":[]}`) {
		t.Errorf("bootstrap lacks the open unattended_operation envelope: %s", response.Body.String())
	}
	for _, forbidden := range []string{
		`"evidence_snapshot":null`, `"agent_claims":null`, `"artifact_digests":null`,
		`"attempts":null`, `"messages":null`,
	} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Errorf("bootstrap contains contract-invalid null array %s: %s", forbidden, response.Body.String())
		}
	}
}

func TestHTTPCommandBindsAuthenticatedDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	before := f.revision(t)

	mismatched := commandJSON("cmd-wrong-device", "device-2", 1, domain.ActionStop)
	response := authenticatedRequest(t, handler, http.MethodPost, "/commands", mismatched)
	if response.Code != http.StatusForbidden {
		t.Fatalf("mismatched device status = %d body=%s, want 403", response.Code, response.Body.String())
	}
	if after := f.revision(t); after != before {
		t.Fatalf("rejected identity moved revision %d -> %d", before, after)
	}

	response = authenticatedRequest(t, handler, http.MethodPost, "/commands",
		commandJSON("cmd-valid", "device-1", 1, domain.ActionOpenPR))
	if response.Code != http.StatusOK {
		t.Fatalf("valid command status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode command result: %v", err)
	}
	if _, ok := result["record"]; !ok {
		t.Fatalf("command result keys = %v, want OpenAPI record field", result)
	}
	if _, ok := result["revision"]; !ok {
		t.Fatalf("command result keys = %v, want OpenAPI revision field", result)
	}
	if strings.Contains(response.Body.String(), `"artifact_digests":null`) {
		t.Fatalf("command result contains a contract-invalid null digest array: %s", response.Body.String())
	}
}

func TestHTTPCommandRendersStaleReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	advanced := f.item
	advanced.ItemVersion++
	advanced.Reason = "canonical state changed"
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, advanced)
	}); err != nil {
		t.Fatalf("advance item: %v", err)
	}

	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := authenticatedRequest(t, handler, http.MethodPost, "/commands",
		commandJSON("cmd-stale", "device-1", 1, domain.ActionStop))
	if response.Code != http.StatusConflict {
		t.Fatalf("stale command status = %d body=%s, want 409", response.Code, response.Body.String())
	}
	var rejection struct {
		Message         string                       `json:"message"`
		ReplacementItem signet.AttentionItemSnapshot `json:"replacement_item"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rejection); err != nil {
		t.Fatalf("decode rejection: %v", err)
	}
	if rejection.Message == "" || rejection.ReplacementItem.Item.ItemVersion != 2 ||
		rejection.ReplacementItem.EntityVersion != 2 {
		t.Fatalf("rejection = %+v, want canonical item v2/entity_version 2", rejection)
	}
}

func TestHTTPCommandRejectsMalformedBodiesWithoutStateChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	valid := string(mustJSON(map[string]any{
		"command_id": "cmd-1", "device_id": "device-1", "expected_entity_version": 1,
		"expected_bindings": map[string]string{},
		"payload": map[string]any{
			"item_id": "item-1", "action": "open_pr", "item_version": 1,
			"pr_head_sha": "cafebabe", "artifact_digests": []string{},
		},
	}))
	for _, test := range []struct {
		name   string
		body   string
		status int
	}{
		{"unknown field", strings.Replace(valid, `"command_id"`, `"unexpected":true,"command_id"`, 1), http.StatusBadRequest},
		{"unknown payload field", strings.Replace(valid, `"item_id"`, `"unexpected":true,"item_id"`, 1), http.StatusBadRequest},
		{"unknown action", strings.Replace(valid, `"action":"open_pr"`, `"action":"unknown"`, 1), http.StatusBadRequest},
		{"missing expected bindings", strings.Replace(valid, `"expected_bindings":{},`, "", 1), http.StatusBadRequest},
		{"empty expected binding", strings.Replace(valid, `"expected_bindings":{}`, `"expected_bindings":{"evidence":""}`, 1), http.StatusBadRequest},
		{"null expected binding", strings.Replace(valid, `"expected_bindings":{}`, `"expected_bindings":{"evidence":null}`, 1), http.StatusBadRequest},
		{"missing pr head", strings.Replace(valid, `,"pr_head_sha":"cafebabe"`, "", 1), http.StatusBadRequest},
		{"null pr head", strings.Replace(valid, `"pr_head_sha":"cafebabe"`, `"pr_head_sha":null`, 1), http.StatusBadRequest},
		{"missing artifact digests", strings.Replace(valid, `,"artifact_digests":[]`, "", 1), http.StatusBadRequest},
		{"null artifact digests", strings.Replace(valid, `"artifact_digests":[]`, `"artifact_digests":null`, 1), http.StatusBadRequest},
		{"multiple objects", valid + valid, http.StatusBadRequest},
		{"oversized", `{"padding":"` + strings.Repeat("x", maxTestCommandBodyBytes) + `"}`, http.StatusRequestEntityTooLarge},
		{"malformed prefix oversized", `{not-json` + strings.Repeat("x", maxTestCommandBodyBytes), http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := f.revision(t)
			response := authenticatedRequest(t, handler, http.MethodPost, "/commands",
				bytes.NewReader([]byte(test.body)))
			if response.Code != test.status {
				t.Fatalf("status = %d body=%s, want %d", response.Code, response.Body.String(), test.status)
			}
			if after := f.revision(t); after != before {
				t.Fatalf("malformed request moved revision %d -> %d", before, after)
			}
		})
	}
}

func TestHTTPCommandRefusesAnUnknownKindByReason(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	for _, kind := range []string{
		"archive_task", "unknown", string(domain.CommandKindCompleteTask),
		string(domain.CommandKindDeleteTask),
	} {
		t.Run(kind, func(t *testing.T) {
			before := f.revision(t)
			body := mustJSON(map[string]any{
				"command_id": "cmd-" + kind, "device_id": "device-1", "expected_entity_version": 1,
				"payload": map[string]any{
					"kind": kind, "task_id": "task-1", "project_id": "project-1", "expected_sync_epoch": "epoch-1",
				},
			})
			response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(body))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s, want 400", response.Code, response.Body.String())
			}
			var rejection map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &rejection); err != nil {
				t.Fatalf("decode rejection: %v", err)
			}
			if rejection["reason"] != string(domain.CommandRequestRejectionUnknownCommandKind) || rejection["message"] == "" {
				t.Fatalf("rejection = %v, want a message and reason unknown_command_kind", rejection)
			}
			if after := f.revision(t); after != before {
				t.Fatalf("unknown kind moved revision %d -> %d", before, after)
			}
		})
	}
}

func closureCommandBody(
	commandID string, item domain.AttentionItem, action domain.Action, revision map[string]any,
) []byte {
	payload := map[string]any{
		"item_id": item.ID, "action": string(action), "item_version": item.ItemVersion,
		"pr_head_sha": item.PRHeadSHA, "artifact_digests": item.ArtifactDigests,
	}
	if revision != nil {
		payload["effect_proposal_revision"] = revision
	}
	return mustJSON(map[string]any{
		"command_id": commandID, "device_id": "device-1", "expected_entity_version": 1,
		"expected_bindings": map[string]string{}, "payload": payload,
	})
}

func TestHTTPApproveWithChangesRecordsRevisedClosureApproval(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, false, domain.ClosureFlagOriginProposeSite)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	item := f.open(t, f.merge)

	body := closureCommandBody("cmd-awc", item, domain.ActionApproveWithChanges,
		map[string]any{"source_issue_closure": map[string]any{"resolves": true}})
	response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(body))
	if response.Code != http.StatusOK {
		t.Fatalf("approve_with_changes status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	approval := f.approval(t)
	if approval == nil {
		t.Fatal("approve_with_changes recorded no closure approval")
	}
	if approval.ProposalDigest == f.instance.Proposal.Digest {
		t.Fatal("approval bound to the prior digest, not the revised one")
	}
}

func TestHTTPEffectProposalRevisionRejectedOnWrongActionOrNullArm(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, false, domain.ClosureFlagOriginProposeSite)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	item := f.open(t, f.merge)
	before := f.revision(t)

	onApprove := closureCommandBody("cmd-awc-wrong", item, domain.ActionApprove,
		map[string]any{"source_issue_closure": map[string]any{"resolves": true}})
	if r := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(onApprove)); r.Code != http.StatusBadRequest {
		t.Fatalf("effect_proposal_revision on approve status = %d body=%s, want 400", r.Code, r.Body.String())
	}

	nullArm := closureCommandBody("cmd-awc-null", item, domain.ActionApproveWithChanges,
		map[string]any{"source_issue_closure": nil})
	if r := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(nullArm)); r.Code != http.StatusBadRequest {
		t.Fatalf("null closure arm status = %d body=%s, want 400", r.Code, r.Body.String())
	}

	missingResolves := closureCommandBody("cmd-awc-empty", item, domain.ActionApproveWithChanges,
		map[string]any{"source_issue_closure": map[string]any{}})
	if r := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(missingResolves)); r.Code != http.StatusBadRequest {
		t.Fatalf("missing resolves status = %d body=%s, want 400", r.Code, r.Body.String())
	}

	if after := f.revision(t); after != before {
		t.Fatalf("rejected revision commands moved revision %d -> %d", before, after)
	}
}

const maxTestCommandBodyBytes = (1 << 20) + 1

func bearerRequest(t *testing.T, handler http.Handler, method, target, header string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request := httptest.NewRequest(method, target, reader)
	if header != "" {
		request.Header.Set("Authorization", header)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestHTTPPairingFlowEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))

	plaintext, _, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	response := bearerRequest(t, handler, http.MethodPost, "/pairing", "",
		mustJSON(map[string]string{"pairing_code": plaintext, "display_name": "Ben's iPhone"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("pairing status = %d body=%s, want 201", response.Code, response.Body.String())
	}
	var grant signet.PairingGrant
	if err := json.Unmarshal(response.Body.Bytes(), &grant); err != nil {
		t.Fatalf("decode grant: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	for _, key := range []string{"device_token", "device", "ntfy_subscription"} {
		if _, ok := envelope[key]; !ok {
			t.Errorf("grant envelope is missing %q: %s", key, response.Body.String())
		}
	}
	if grant.DeviceToken == "" || grant.Device.EntityVersion != 1 || grant.NtfySubscription.Topic == "" {
		t.Fatalf("grant = %+v, want a token, private topic, and a version-1 device snapshot", grant)
	}
	deviceID := grant.Device.Device.ID

	authorized := bearerRequest(t, handler, http.MethodGet, "/sync/revision", "Bearer "+grant.DeviceToken, nil)
	if authorized.Code != http.StatusOK {
		t.Fatalf("granted token read status = %d, want 200", authorized.Code)
	}

	revoke := bearerRequest(t, handler, http.MethodPost, "/devices/"+string(deviceID)+"/revoke",
		"Bearer "+grant.DeviceToken, nil)
	if revoke.Code != http.StatusOK {
		t.Fatalf("revoke status = %d body=%s, want 200", revoke.Code, revoke.Body.String())
	}
	var snapshot signet.DeviceSnapshot
	if err := json.Unmarshal(revoke.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode revoke snapshot: %v", err)
	}
	if snapshot.Device.Status != domain.DeviceRevoked || snapshot.EntityVersion != 2 {
		t.Fatalf("revoke snapshot = %+v, want revoked at entity_version 2", snapshot)
	}

	if after := bearerRequest(t, handler, http.MethodGet, "/sync/revision", "Bearer "+grant.DeviceToken, nil); after.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token read status = %d, want 401", after.Code)
	}

	secondToken, _ := pairedDevice(t, f, "Second device")
	again := bearerRequest(t, handler, http.MethodPost, "/devices/"+string(deviceID)+"/revoke",
		"Bearer "+secondToken, nil)
	if again.Code != http.StatusOK || again.Body.String() != revoke.Body.String() {
		t.Fatalf("re-revoke = %d %s, want the recorded 200 %s",
			again.Code, again.Body.String(), revoke.Body.String())
	}
}

func TestHTTPPairingRejectionsAreUndifferentiated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))

	expired, _, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
	if err != nil {
		t.Fatalf("mint expired-case code: %v", err)
	}
	*f.now = f.now.Add(10 * time.Minute)
	consumed, _, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
	if err != nil {
		t.Fatalf("mint consumed-case code: %v", err)
	}
	if _, err := f.service.Pair(ctx, consumed, "First device"); err != nil {
		t.Fatalf("consume code: %v", err)
	}

	pairBody := func(code string) []byte {
		return mustJSON(map[string]string{"pairing_code": code, "display_name": "Probe"})
	}
	responses := map[string]*httptest.ResponseRecorder{}
	for name, code := range map[string]string{
		"unknown": "AAAAAAAA", "expired": expired, "consumed": consumed,
	} {
		response := bearerRequest(t, handler, http.MethodPost, "/pairing", "", pairBody(code))
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s code status = %d body=%s, want 403", name, response.Code, response.Body.String())
		}
		responses[name] = response
	}
	for name, response := range responses {
		if response.Body.String() != responses["unknown"].Body.String() {
			t.Errorf("%s rejection %q differs from unknown %q: the 403 must not distinguish causes",
				name, response.Body.String(), responses["unknown"].Body.String())
		}
	}

	for name, body := range map[string][]byte{
		"missing code":  mustJSON(map[string]string{"display_name": "Probe"}),
		"empty code":    pairBody(""),
		"missing label": mustJSON(map[string]string{"pairing_code": "AAAAAAAA"}),
		"unknown field": mustJSON(map[string]string{"pairing_code": "AAAAAAAA", "display_name": "P", "extra": "x"}),
	} {
		t.Run(name, func(t *testing.T) {
			response := bearerRequest(t, handler, http.MethodPost, "/pairing", "", body)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s, want 400", response.Code, response.Body.String())
			}
		})
	}
}

func TestHTTPPreviewPairingReportsFactsAndLeavesTheCodeRedeemable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	plaintext, code, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	before := f.revision(t)

	response := bearerRequest(t, handler, http.MethodPost, "/pairing/preview", "",
		mustJSON(map[string]string{"pairing_code": plaintext}))
	if response.Code != http.StatusOK {
		t.Fatalf("preview status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var facts signet.PairingFacts
	if err := json.Unmarshal(response.Body.Bytes(), &facts); err != nil {
		t.Fatalf("decode facts: %v", err)
	}
	want := signet.PairingFacts{
		HostDisplayName: "fixture-host.local", CodeExpiresAt: code.ExpiresAt.UTC(),
		ConnectionMode: domain.ConnectionLoopback, GrantedScope: domain.DeviceScopeOperator,
	}
	if !facts.CodeExpiresAt.Equal(want.CodeExpiresAt) {
		t.Errorf("code_expires_at = %v, want %v", facts.CodeExpiresAt, want.CodeExpiresAt)
	}
	facts.CodeExpiresAt = want.CodeExpiresAt
	if facts != want {
		t.Errorf("facts = %+v, want %+v", facts, want)
	}
	if after := f.revision(t); after != before {
		t.Errorf("preview moved the server revision %d -> %d", before, after)
	}

	response = bearerRequest(t, handler, http.MethodPost, "/pairing", "",
		mustJSON(map[string]string{"pairing_code": plaintext, "display_name": "Previewed"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("pairing after preview status = %d body=%s, want 201", response.Code, response.Body.String())
	}
	var grant signet.PairingGrant
	if err := json.Unmarshal(response.Body.Bytes(), &grant); err != nil {
		t.Fatalf("decode grant: %v", err)
	}
	if grant.Facts.HostDisplayName != want.HostDisplayName || !grant.Facts.CodeExpiresAt.Equal(want.CodeExpiresAt) ||
		grant.Facts.ConnectionMode != want.ConnectionMode || grant.Facts.GrantedScope != want.GrantedScope {
		t.Errorf("grant facts = %+v, want the previewed %+v", grant.Facts, want)
	}
}

func TestHTTPPreviewPairingRejectionsAreUndifferentiated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))

	expired, _, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
	if err != nil {
		t.Fatalf("mint expired-case code: %v", err)
	}
	*f.now = f.now.Add(10 * time.Minute)
	consumed, _, err := f.service.MintPairingCode(ctx, domain.DeviceScopeOperator)
	if err != nil {
		t.Fatalf("mint consumed-case code: %v", err)
	}
	if _, err := f.service.Pair(ctx, consumed, "First device"); err != nil {
		t.Fatalf("consume code: %v", err)
	}
	before := f.revision(t)

	previewBody := func(code string) []byte {
		return mustJSON(map[string]string{"pairing_code": code})
	}
	responses := map[string]*httptest.ResponseRecorder{}
	for name, code := range map[string]string{
		"unknown": "AAAAAAAA", "expired": expired, "consumed": consumed,
	} {
		response := bearerRequest(t, handler, http.MethodPost, "/pairing/preview", "", previewBody(code))
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s code status = %d body=%s, want 403", name, response.Code, response.Body.String())
		}
		responses[name] = response
	}
	for name, response := range responses {
		if response.Body.String() != responses["unknown"].Body.String() {
			t.Errorf("%s rejection %q differs from unknown %q: the 403 must not distinguish causes",
				name, response.Body.String(), responses["unknown"].Body.String())
		}
	}

	for name, test := range map[string]struct {
		body   []byte
		status int
	}{
		"missing code":  {mustJSON(map[string]string{}), http.StatusBadRequest},
		"empty code":    {previewBody(""), http.StatusBadRequest},
		"unknown field": {mustJSON(map[string]string{"pairing_code": "AAAAAAAA", "display_name": "P"}), http.StatusBadRequest},
		"oversized":     {[]byte(`{"pairing_code":"` + strings.Repeat("x", maxTestCommandBodyBytes) + `"}`), http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			response := bearerRequest(t, handler, http.MethodPost, "/pairing/preview", "", test.body)
			if response.Code != test.status {
				t.Fatalf("status = %d body=%s, want %d", response.Code, response.Body.String(), test.status)
			}
		})
	}
	if after := f.revision(t); after != before {
		t.Errorf("rejected previews moved the server revision %d -> %d", before, after)
	}
}

func TestHTTPRevokeRequiresAuthAndKnownDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)

	unauthenticated := bearerRequest(t, handler, http.MethodPost, "/devices/device-1/revoke", "", nil)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated revoke status = %d, want 401", unauthenticated.Code)
	}
	unknown := authenticatedRequest(t, handler, http.MethodPost, "/devices/device-ghost/revoke", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown device revoke status = %d, want 404", unknown.Code)
	}
}

func TestHTTPRevokedDeviceCommandRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	token, deviceID := pairedDevice(t, f, "Doomed device")

	if _, err := f.service.Revoke(ctx, f.device.ID, deviceID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	before := f.revision(t)
	prepared := commandJSON("cmd-prepared", deviceID, 1, domain.ActionStop)
	preparedBody := make([]byte, prepared.Len())
	if _, err := prepared.Read(preparedBody); err != nil {
		t.Fatalf("read prepared body: %v", err)
	}
	response := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer "+token, preparedBody)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked device command status = %d body=%s, want 401", response.Code, response.Body.String())
	}
	if after := f.revision(t); after != before {
		t.Errorf("rejected command moved revision %d -> %d", before, after)
	}
}

func TestHTTPReportDeliveryOpened(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	seedSubmittedDelivery(t, f, f.device.ID, 1, *f.now)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	*f.now = f.now.Add(time.Minute)

	target := "/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/1/opened"
	response := authenticatedRequest(t, handler, http.MethodPut, target, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("report opened status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var snapshot signet.AttentionDeliverySnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snapshot.Delivery.Status != domain.DeliveryOpened || snapshot.Delivery.OpenedAt == nil {
		t.Fatalf("snapshot delivery = %+v, want opened with a receipt", snapshot.Delivery)
	}
	item, _ := f.itemSnapshot(t)
	if item.Timing.FirstOpenedAt == nil || !item.Timing.FirstOpenedAt.Equal(*snapshot.Delivery.OpenedAt) {
		t.Errorf("timing first_opened_at = %v, want %v", item.Timing.FirstOpenedAt, snapshot.Delivery.OpenedAt)
	}

	before := f.revision(t)
	*f.now = f.now.Add(time.Hour)
	replay := authenticatedRequest(t, handler, http.MethodPut, target, nil)
	if replay.Code != http.StatusOK || replay.Body.String() != response.Body.String() {
		t.Fatalf("replay = %d %s, want the recorded 200 %s",
			replay.Code, replay.Body.String(), response.Body.String())
	}
	if after := f.revision(t); after != before {
		t.Errorf("replay moved the revision %d → %d", before, after)
	}

	f.seedDevice(t, "device-2")
	seedSubmittedDelivery(t, f, "device-2", 2, *f.now)
	for name, probe := range map[string]struct {
		target string
		want   int
	}{
		"garbage attempt":        {"/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/junk/opened", http.StatusBadRequest},
		"zero attempt":           {"/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/0/opened", http.StatusBadRequest},
		"negative attempt":       {"/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/-1/opened", http.StatusBadRequest},
		"unknown attempt":        {"/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/9/opened", http.StatusNotFound},
		"unknown channel":        {"/attention/items/" + string(f.item.ID) + "/deliveries/carrier-pigeon/1/opened", http.StatusNotFound},
		"unknown item":           {"/attention/items/item-ghost/deliveries/ntfy/1/opened", http.StatusNotFound},
		"another device attempt": {"/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/2/opened", http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			before := f.revision(t)
			response := authenticatedRequest(t, handler, http.MethodPut, probe.target, nil)
			if response.Code != probe.want {
				t.Fatalf("status = %d body=%s, want %d", response.Code, response.Body.String(), probe.want)
			}
			if after := f.revision(t); after != before {
				t.Errorf("refused receipt moved the revision %d → %d", before, after)
			}
		})
	}
	if row, err := readDelivery(f, f.item.ID, "device-2", "ntfy", 2); err != nil || row.Status != domain.DeliverySubmitted {
		t.Errorf("device-2 row = %+v (%v), want untouched submitted: device-1 must not open it", row, err)
	}
}

func TestHTTPReportDeliveryOpenedRevokedDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
	token, deviceID := pairedDevice(t, f, "Doomed device")
	seedSubmittedDelivery(t, f, deviceID, 1, *f.now)
	if _, err := f.service.Revoke(ctx, f.device.ID, deviceID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	before := f.revision(t)

	target := "/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/1/opened"
	response := bearerRequest(t, handler, http.MethodPut, target, "Bearer "+token, nil)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked credential status = %d body=%s, want 401", response.Code, response.Body.String())
	}

	permissive := signet.NewHTTPHandler(f.service, func(*http.Request) (signet.AuthorizedDevice, bool) {
		return signet.AuthorizedDevice{ID: deviceID, Scope: domain.DeviceScopeOperator}, true
	})
	raced := bearerRequest(t, permissive, http.MethodPut, target, "", nil)
	if raced.Code != http.StatusForbidden {
		t.Fatalf("raced revoked device status = %d body=%s, want 403", raced.Code, raced.Body.String())
	}

	if after := f.revision(t); after != before {
		t.Errorf("refused receipt moved the revision %d → %d", before, after)
	}
	row, err := readDelivery(f, f.item.ID, deviceID, "ntfy", 1)
	if err != nil {
		t.Fatalf("readDelivery: %v", err)
	}
	if row.Status != domain.DeliverySubmitted || row.OpenedAt != nil {
		t.Errorf("row = %+v, want untouched submitted: the refused receipt must have no effect", row)
	}
}

func TestHTTPLateNotificationDeepLinksToCanonicalState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDeliveryFixture(t)
	f.seedDevice(t, "device-2")
	handler := signet.NewHTTPHandler(f.service, func(r *http.Request) (signet.AuthorizedDevice, bool) {
		switch r.Header.Get("Authorization") {
		case "Bearer test-device-1":
			return signet.AuthorizedDevice{ID: "device-1", Scope: domain.DeviceScopeOperator}, true
		case "Bearer test-device-2":
			return signet.AuthorizedDevice{ID: "device-2", Scope: domain.DeviceScopeOperator}, true
		}
		return signet.AuthorizedDevice{}, false
	})

	if _, err := f.service.SubmitDelivery(ctx, f.item.ID, "device-2"); err != nil {
		t.Fatalf("SubmitDelivery: %v", err)
	}
	notifiedItem, notifiedSnap := f.itemSnapshot(t)

	resolve := f.command("cmd-resolve", domain.ActionStop)
	resolve.Payload.ItemVersion = notifiedItem.ItemVersion
	resolve.ExpectedEntityVersion = notifiedSnap.EntityVersion
	if _, err := f.service.Submit(ctx, resolve); err != nil {
		t.Fatalf("Submit(resolve): %v", err)
	}
	resolvedItem, resolvedSnap := f.itemSnapshot(t)
	if resolvedItem.Status != domain.StatusResolved {
		t.Fatalf("item status = %q, want resolved", resolvedItem.Status)
	}

	requests := f.ntfy.recorded(t)
	if len(requests) != 1 {
		t.Fatalf("published %d notifications, want 1", len(requests))
	}
	click, err := url.Parse(requests[0].click)
	if err != nil {
		t.Fatalf("parse click URL %q: %v", requests[0].click, err)
	}
	if click.Scheme != "freeside" || click.Host != "attention" {
		t.Fatalf("click URL %q, want a freeside://attention link", requests[0].click)
	}
	itemPath := "/" + click.Host + click.Path
	linked := bearerRequest(t, handler, http.MethodGet, itemPath, "Bearer test-device-2", nil)
	if linked.Code != http.StatusOK {
		t.Fatalf("deep link status = %d body=%s, want 200", linked.Code, linked.Body.String())
	}
	var canonical signet.AttentionItemSnapshot
	if err := json.Unmarshal(linked.Body.Bytes(), &canonical); err != nil {
		t.Fatalf("decode deep-link response: %v", err)
	}
	if canonical.Item.Status != domain.StatusResolved || canonical.Item.ItemVersion != resolvedItem.ItemVersion {
		t.Errorf("deep link = status %q version %d, want the resolved item at version %d",
			canonical.Item.Status, canonical.Item.ItemVersion, resolvedItem.ItemVersion)
	}
	if canonical.EntityVersion != resolvedSnap.EntityVersion {
		t.Errorf("deep link entity_version = %d, want the canonical %d",
			canonical.EntityVersion, resolvedSnap.EntityVersion)
	}

	before := f.revision(t)
	prepared := `{
		"command_id":"cmd-from-notification",
		"device_id":"device-2",
		"expected_entity_version":` + jsonNumber(notifiedSnap.EntityVersion) + `,
		"expected_bindings":{},
		"payload":{
			"item_id":"` + string(f.item.ID) + `",
			"action":"stop",
			"item_version":` + jsonNumber(int64(notifiedItem.ItemVersion)) + `,
			"pr_head_sha":"cafebabe",
			"artifact_digests":[]
		}
	}`
	refused := bearerRequest(t, handler, http.MethodPost, "/commands", "Bearer test-device-2", []byte(prepared))
	if refused.Code != http.StatusConflict {
		t.Fatalf("stale prepared command status = %d body=%s, want 409", refused.Code, refused.Body.String())
	}
	var conflict struct {
		ReplacementItem signet.AttentionItemSnapshot `json:"replacement_item"`
	}
	if err := json.Unmarshal(refused.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode conflict response: %v", err)
	}
	if conflict.ReplacementItem.Item.Status != domain.StatusResolved {
		t.Errorf("replacement status = %q, want the canonical resolved item", conflict.ReplacementItem.Item.Status)
	}
	if after := f.revision(t); after != before {
		t.Errorf("refused command moved the revision %d → %d", before, after)
	}
	if finalItem, finalSnap := f.itemSnapshot(t); finalItem.ItemVersion != resolvedItem.ItemVersion ||
		finalSnap.EntityVersion != resolvedSnap.EntityVersion {
		t.Errorf("refused command changed the item: version %d entity %d, want %d/%d",
			finalItem.ItemVersion, finalSnap.EntityVersion, resolvedItem.ItemVersion, resolvedSnap.EntityVersion)
	}

	channel, attempt := click.Query().Get("channel"), click.Query().Get("attempt")
	if channel != "ntfy" || attempt != "1" {
		t.Fatalf("click identity = channel %q attempt %q, want ntfy/1", channel, attempt)
	}
	receipt := bearerRequest(t, handler, http.MethodPut,
		itemPath+"/deliveries/"+channel+"/"+attempt+"/opened", "Bearer test-device-2", nil)
	if receipt.Code != http.StatusOK {
		t.Fatalf("late receipt status = %d body=%s, want 200", receipt.Code, receipt.Body.String())
	}
	var opened signet.AttentionDeliverySnapshot
	if err := json.Unmarshal(receipt.Body.Bytes(), &opened); err != nil {
		t.Fatalf("decode receipt snapshot: %v", err)
	}
	if opened.Delivery.Status != domain.DeliveryOpened || opened.Delivery.OpenedAt == nil {
		t.Errorf("late receipt = %+v, want the opened row recorded", opened.Delivery)
	}
}

func authenticatedRequest(t *testing.T, handler http.Handler, method, target string, body *bytes.Reader) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if body == nil {
		request = httptest.NewRequest(method, target, nil)
	} else {
		request = httptest.NewRequest(method, target, body)
	}
	request.Header.Set("Authorization", "Bearer test-device-1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func commandJSON(commandID string, deviceID domain.DeviceID, entityVersion int64, action domain.Action) *bytes.Reader {
	body := `{
		"command_id":"` + commandID + `",
		"device_id":"` + string(deviceID) + `",
		"expected_entity_version":` + jsonNumber(entityVersion) + `,
		"expected_bindings":{},
		"payload":{
			"item_id":"item-1",
			"action":"` + string(action) + `",
			"item_version":1,
			"pr_head_sha":"cafebabe",
			"artifact_digests":[]
		}
	}`
	return bytes.NewReader([]byte(body))
}

func jsonNumber(value int64) string {
	return strings.TrimSpace(string(mustJSON(value)))
}

func mustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func TestHTTPComprehensionRoutesBindTheBearerDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	contract := mustJSON(map[string]any{"actions": []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss}})

	if got := authenticatedRequest(t, handler, http.MethodPut, "/devices/device-other/capability-contract", bytes.NewReader(contract)); got.Code != http.StatusNotFound {
		t.Errorf("register another device's contract = %d, want 404", got.Code)
	}
	if got := authenticatedRequest(t, handler, http.MethodGet, "/attention/items/item-1/action-surface", nil); got.Code != http.StatusConflict {
		t.Errorf("action surface before registering = %d, want 409", got.Code)
	}
	if got := authenticatedRequest(t, handler, http.MethodPut, "/devices/device-1/capability-contract", bytes.NewReader(contract)); got.Code != http.StatusOK {
		t.Fatalf("register own contract = %d %s, want 200", got.Code, got.Body)
	}
	if got := authenticatedRequest(t, handler, http.MethodGet, "/attention/items/item-missing/action-surface", nil); got.Code != http.StatusNotFound {
		t.Errorf("action surface of a missing item = %d, want 404", got.Code)
	}
	surfaceResponse := authenticatedRequest(t, handler, http.MethodGet, "/attention/items/item-1/action-surface", nil)
	if surfaceResponse.Code != http.StatusOK {
		t.Fatalf("action surface = %d %s, want 200", surfaceResponse.Code, surfaceResponse.Body)
	}
	var surface struct {
		ItemDecisionSurfaceDigest string `json:"item_decision_surface_digest"`
		Digest                    string `json:"digest"`
	}
	if err := json.Unmarshal(surfaceResponse.Body.Bytes(), &surface); err != nil || surface.ItemDecisionSurfaceDigest == "" || surface.Digest == "" {
		t.Fatalf("action surface body %s: %v", surfaceResponse.Body, err)
	}
	event := func(fields map[string]any) *bytes.Reader {
		body := map[string]any{
			"item_id": "item-1", "kind": "card_opened",
			"item_decision_surface_digest": surface.ItemDecisionSurfaceDigest,
			"occurred_at":                  f.now.Format(time.RFC3339Nano), "sequence": 1,
		}
		for key, value := range fields {
			body[key] = value
		}
		return bytes.NewReader(mustJSON(body))
	}
	for name, body := range map[string]*bytes.Reader{
		"device_id in the body": event(map[string]any{"device_id": "device-1"}),
		"event_id in the body":  event(map[string]any{"event_id": "event-1"}),
		"unknown kind":          event(map[string]any{"kind": "card_licked"}),
		"unbacked action reference": event(map[string]any{
			"kind": "action_taken", "command_id": "cmd-missing", "decision_action_surface_digest": surface.Digest,
		}),
	} {
		if got := authenticatedRequest(t, handler, http.MethodPut, "/telemetry/comprehension/event-1", body); got.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, got.Code)
		}
	}
	if got := authenticatedRequest(t, handler, http.MethodPut, "/telemetry/comprehension/event-2", event(map[string]any{"item_id": "item-missing"})); got.Code != http.StatusNotFound {
		t.Errorf("event for a missing item = %d %s, want 404", got.Code, got.Body)
	}
	if got := authenticatedRequest(t, handler, http.MethodPut, "/telemetry/comprehension/event-3", event(nil)); got.Code != http.StatusOK {
		t.Fatalf("event = %d %s, want 200", got.Code, got.Body)
	}
	if _, err := f.service.Revoke(ctx, f.device.ID, f.device.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got := authenticatedRequest(t, handler, http.MethodPut, "/telemetry/comprehension/event-4", event(nil)); got.Code != http.StatusForbidden {
		t.Errorf("event from a revoked device = %d, want 403", got.Code)
	}
}

func TestHTTPDecisionCommandRequiresAnExpectedEntityVersion(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	before := f.revision(t)
	body := mustJSON(map[string]any{
		"command_id": "cmd-no-version", "device_id": "device-1", "expected_bindings": map[string]string{},
		"payload": map[string]any{
			"item_id": "item-1", "action": "stop", "item_version": 1,
			"pr_head_sha": "cafebabe", "artifact_digests": []string{},
		},
	})
	response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(body))
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "expected_entity_version") {
		t.Fatalf("decision without expected_entity_version = %d %s, want a 400 naming it", response.Code, response.Body.String())
	}
	if after := f.revision(t); after != before {
		t.Errorf("refused decision moved revision %d -> %d", before, after)
	}
}

func TestHTTPEffectProposalRevisionRefusesAnUnknownArmMember(t *testing.T) {
	t.Parallel()
	f := newClosureFixture(t, false, domain.ClosureFlagOriginProposeSite)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	item := f.open(t, f.merge)
	body := closureCommandBody("cmd-awc-extra", item, domain.ActionApproveWithChanges,
		map[string]any{"source_issue_closure": map[string]any{"resolves": true, "close_keyword": "Fixes"}})
	response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(body))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("closure arm with an unknown member = %d %s, want 400", response.Code, response.Body.String())
	}
	if approval := f.approval(t); approval != nil {
		t.Fatalf("refused revision recorded approval %+v", approval)
	}
}

func TestHTTPRevokeByARevokedCallerIsForbidden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	_, target := pairedDevice(t, f, "Remaining device")
	if _, err := f.service.Revoke(ctx, f.device.ID, f.device.ID); err != nil {
		t.Fatalf("self-revoke: %v", err)
	}
	response := authenticatedRequest(t, handler, http.MethodPost, "/devices/"+string(target)+"/revoke", nil)
	if response.Code != http.StatusForbidden {
		t.Fatalf("revoke by a revoked caller = %d %s, want 403", response.Code, response.Body.String())
	}
}

func TestHTTPReportDeliveryOpenedIgnoresARequestBody(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	seedSubmittedDelivery(t, f, f.device.ID, 1, *f.now)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	target := "/attention/items/" + string(f.item.ID) + "/deliveries/ntfy/1/opened"
	response := authenticatedRequest(t, handler, http.MethodPut, target, bytes.NewReader([]byte(`{"device_id":"device-2","not":"json`)))
	if response.Code != http.StatusOK {
		t.Fatalf("report opened with a body = %d %s, want 200", response.Code, response.Body.String())
	}
}

type muxRegistration struct {
	file      string
	function  string
	call      string
	overTable bool
}

func signetMuxRegistrations(t *testing.T) []muxRegistration {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []muxRegistration
	fset := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a path globbed from the package's own directory
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, body, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var tableRanges []*ast.RangeStmt
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if r, ok := n.(*ast.RangeStmt); ok && isRoutesCall(r.X) {
					tableRanges = append(tableRanges, r)
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				var name string
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if n.Sel.Name == "ServeMux" || n.Sel.Name == "NewServeMux" {
						name = n.Sel.Name
					}
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") {
						name = sel.Sel.Name
					}
				}
				if name == "" {
					return true
				}
				overTable := false
				for _, r := range tableRanges {
					if n.Pos() >= r.Body.Pos() && n.End() <= r.Body.End() {
						overTable = true
					}
				}
				found = append(found, muxRegistration{file: path, function: fn.Name.Name, call: name, overTable: overTable})
				return true
			})
		}
	}
	return found
}

func isRoutesCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "routes"
}

func TestHTTPRouteTableIsTheOnlyServedRegistration(t *testing.T) {
	t.Parallel()
	registrations := signetMuxRegistrations(t)
	var mux, handles int
	for _, r := range registrations {
		if r.function != "NewHTTPHandler" {
			t.Errorf("%s: %s registers HTTP routes through %s outside NewHTTPHandler", r.file, r.function, r.call)
			continue
		}
		switch r.call {
		case "NewServeMux":
			mux++
		case "Handle", "HandleFunc":
			handles++
			if !r.overTable {
				t.Errorf("%s: NewHTTPHandler calls %s outside its loop over h.routes()", r.file, r.call)
			}
		default:
			t.Errorf("%s: NewHTTPHandler names http.%s beside its one NewServeMux", r.file, r.call)
		}
	}
	if mux != 1 || handles != 1 {
		t.Fatalf("NewHTTPHandler makes %d muxes and %d registrations, want one mux mounting only h.routes()", mux, handles)
	}
}

func routeTableLoops(t *testing.T) []*ast.RangeStmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var loops []*ast.RangeStmt
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewHTTPHandler" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if r, ok := n.(*ast.RangeStmt); ok && isRoutesCall(r.X) {
				loops = append(loops, r)
			}
			return true
		})
	}
	return loops
}

func registersEntryAsIs(loop *ast.RangeStmt) bool {
	value, ok := loop.Value.(*ast.Ident)
	if !ok || len(loop.Body.List) != 1 {
		return false
	}
	statement, ok := loop.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := statement.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Handle" {
		return false
	}
	for index, field := range []string{"pattern", "handler"} {
		selector, ok := call.Args[index].(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != field {
			return false
		}
		owner, ok := selector.X.(*ast.Ident)
		if !ok || owner.Name != value.Name {
			return false
		}
	}
	return true
}

func TestHTTPRouteTableMountsEachEntrysOwnPatternAndHandler(t *testing.T) {
	t.Parallel()
	loops := routeTableLoops(t)
	if len(loops) != 1 {
		t.Fatalf("NewHTTPHandler ranges over h.routes() %d times, want once", len(loops))
	}
	if !registersEntryAsIs(loops[0]) {
		t.Fatal("NewHTTPHandler's loop over h.routes() must do nothing but mux.Handle(route.pattern, route.handler)")
	}
}

func newHTTPHandlerBody(t *testing.T) *ast.BlockStmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "NewHTTPHandler" && fn.Body != nil {
			return fn.Body
		}
	}
	t.Fatal("http.go declares no NewHTTPHandler")
	return nil
}

func TestHTTPRouteTableIsMountedUnconditionallyOnTheServedMux(t *testing.T) {
	t.Parallel()
	body := newHTTPHandlerBody(t)
	var loop *ast.RangeStmt
	for _, statement := range body.List {
		if r, ok := statement.(*ast.RangeStmt); ok && isRoutesCall(r.X) {
			loop = r
		}
	}
	if loop == nil || len(loop.Body.List) != 1 {
		t.Fatal("NewHTTPHandler must range over h.routes() as a top-level statement of its body")
	}
	call := loop.Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr)
	receiver, ok := call.Fun.(*ast.SelectorExpr).X.(*ast.Ident)
	if !ok {
		t.Fatal("the loop must mount on a local mux")
	}
	last, ok := body.List[len(body.List)-1].(*ast.ReturnStmt)
	if !ok || len(last.Results) != 1 {
		t.Fatal("NewHTTPHandler must end by returning its handler")
	}
	served, ok := last.Results[0].(*ast.CallExpr)
	if !ok || len(served.Args) != 1 {
		t.Fatal("NewHTTPHandler must return the wrapped mux")
	}
	if arg, ok := served.Args[0].(*ast.Ident); !ok || arg.Name != receiver.Name {
		t.Fatalf("NewHTTPHandler mounts the routes on %q but serves something else", receiver.Name)
	}
}

func TestHTTPServesEveryRouteWithTheDaemonsConstructorArguments(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer, signet.HealthResponse{
		Status: "ok", Version: "v1.2.3", StartedAt: time.Date(2026, 8, 10, 12, 13, 14, 0, time.UTC),
	})
	open := map[string]bool{"GET /health": true, "POST /pairing": true, "POST /pairing/preview": true}
	remainder := regexp.MustCompile(`\{[^}]*\.\.\.\}`)
	segment := regexp.MustCompile(`\{[^}]*\}`)
	for _, pattern := range signet.HTTPRoutePatterns() {
		if open[pattern] {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		target := segment.ReplaceAllString(remainder.ReplaceAllString(strings.ReplaceAll(path, "{$}", ""), "x/x"), "x")
		if response := bearerRequest(t, handler, method, target, "", nil); response.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with the daemon's arguments = %d, want 401", method, target, response.Code)
		}
	}
	if response := bearerRequest(t, handler, http.MethodGet, "/health", "", nil); response.Code != http.StatusOK {
		t.Fatalf("GET /health with the daemon's arguments = %d, want 200", response.Code)
	}
	for _, path := range []string{"/pairing", "/pairing/preview"} {
		response := bearerRequest(t, handler, http.MethodPost, path, "", nil)
		if response.Code == http.StatusNotFound || response.Code == http.StatusMethodNotAllowed ||
			response.Code == http.StatusUnauthorized {
			t.Errorf("POST %s with the daemon's arguments = %d, want its own handler's answer", path, response.Code)
		}
	}
}
