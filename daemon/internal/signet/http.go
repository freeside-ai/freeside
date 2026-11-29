package signet

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxCommandBodyBytes = 1 << 20

// maxAttachmentBodyBytes caps one attachment upload. 32 MiB covers the §4
// card-rendering payloads (screenshots, logs) with headroom; attachments are
// octet-stream blobs, so the JSON command cap does not apply to them.
const maxAttachmentBodyBytes = 32 << 20

// RequestAuthorizer validates the paired-device credential on an HTTP
// request and returns the credential's device identity. The device unit (#67)
// supplies the real implementation; requiring this dependency now keeps the
// first HTTP surface fail-closed and prevents one device from naming another
// device_id in a command body.
type RequestAuthorizer func(*http.Request) (domain.DeviceID, bool)

// NewHTTPHandler serves the currently implemented OpenAPI surface. Listener
// placement stays with daemon composition, which must bind only to loopback
// or the configured Tailscale address (plan §5.2). A nil authorizer denies
// every authenticated route; there is no fallback around those checks. JSON
// responses are gzipped for clients that accept it; attachments never are.
func NewHTTPHandler(service *Service, authorize RequestAuthorizer, configuredHealth ...HealthResponse) http.Handler {
	health := HealthResponse{Status: "ok", Version: "devel", StartedAt: time.Now().UTC()}
	if len(configuredHealth) > 0 {
		health = configuredHealth[0]
	}
	health.Status = "ok"
	// The contract digest identifies the compiled-in spec and must not be
	// overridable by a caller, the way Status is forced to "ok". The
	// compatibility level and floor come from the same spec: an app decides
	// from them whether it may talk to this daemon at all, so they state
	// only what this build is. The feature list is the build's registry for
	// the same reason: an app turns a surface on from it, so it names only
	// what this build serves.
	health.ContractDigest = APIContractDigest
	health.CompatibilityLevel = APIContractCompatibilityLevel
	health.CompatibilityFloor = APIContractCompatibilityFloor
	health.Features = domain.AllDaemonFeatures
	h := httpHandler{service: service, authorize: authorize, health: health}
	mux := http.NewServeMux()
	for _, route := range h.routes() {
		mux.Handle(route.pattern, route.handler)
	}
	return compressJSON(mux)
}

// httpRoute is one served pattern and the handler registered for it.
type httpRoute struct {
	pattern string
	handler http.Handler
}

// routes is the only place the HTTP surface is registered: NewHTTPHandler
// mounts exactly these entries, and the unauthenticated-route test reads the
// same table, so a route added here without h.authenticated fails that test
// unless it joins the test's explicit allowlist. Each entry writes its
// wrapping out instead of deriving it from a flag, so the test checks the
// handler that is served. A route registered anywhere else escapes the test.
func (h httpHandler) routes() []httpRoute {
	return []httpRoute{
		// GET /health, POST /pairing, and POST /pairing/preview are the
		// unauthenticated routes (api/openapi.yaml security: []). Health exposes
		// only process liveness; pairing and its preview use the short-lived
		// code as the authenticator.
		{"GET /health", http.HandlerFunc(h.getHealth)},
		{"POST /pairing", http.HandlerFunc(h.pairDevice)},
		{"POST /pairing/preview", http.HandlerFunc(h.previewPairing)},
		{"GET /devices", h.authenticated(h.listDevices)},
		{"POST /devices/{device_id}/revoke", h.authenticated(h.revokeDevice)},
		{"PUT /devices/{device_id}/notifications", h.authenticated(h.setDeviceNotifications)},
		{"POST /devices/{device_id}/test-notification", h.authenticated(h.sendDeviceTestNotification)},
		{"GET /sync/bootstrap", h.authenticated(h.getBootstrap)},
		{"GET /sync/revision", h.authenticated(h.getRevision)},
		{"GET /restart-readiness", h.authenticated(h.getRestartReadiness)},
		{"GET /execution-hosts", h.authenticated(h.listExecutionHosts)},
		{"GET /settings", h.authenticated(h.getSettings)},
		{"GET /work-hours", h.authenticated(h.getWorkHours)},
		{"GET /attention/items", h.authenticated(h.listAttentionItems)},
		{"GET /attention/items/{item_id}", h.authenticated(h.getAttentionItem)},
		{"GET /attention/items/{item_id}/task-proposal", h.authenticated(h.getTaskProposalFacts)},
		{"GET /attention/items/{item_id}/effect-proposal", h.authenticated(h.getEffectProposalFacts)},
		{"GET /attention/items/{item_id}/deliveries", h.authenticated(h.listAttentionItemDeliveries)},
		{"PUT /attention/items/{item_id}/deliveries/{channel}/{attempt}/opened", h.authenticated(h.reportDeliveryOpened)},
		{"GET /runs", h.authenticated(h.listRuns)},
		{"GET /schedules", h.authenticated(h.listSchedules)},
		{"GET /runs/{run_id}", h.authenticated(h.getRun)},
		{"GET /runs/{run_id}/timeline", h.authenticated(h.getRunTimeline)},
		{"GET /tasks/{task_id}/timeline", h.authenticated(h.getTaskTimeline)},
		{"GET /runs/{run_id}/review/{round}/evidence", h.authenticated(h.getReviewEvidence)},
		{"GET /runs/{run_id}/invocations/{invocation_id}/transcript", h.authenticated(h.getInvocationTranscript)},
		{"GET /conversations/{conversation_id}", h.authenticated(h.getConversation)},
		{"POST /commands", h.authenticated(h.submitCommand)},
		{"PUT /attachments/{digest}", h.authenticated(h.putAttachment)},
		{"GET /attachments/{digest}", h.authenticated(h.getAttachment)},
		// Comprehension telemetry (plan §8, §5.14): capability registration, the
		// daemon-derived action surface, and event ingestion. Each is deliberately
		// not a ClientCommand, like reportDeliveryOpened. The device is always the
		// bearer credential's; the capability path device must equal it (else 404).
		{"PUT /devices/{device_id}/capability-contract", h.authenticated(h.registerCapabilityContract)},
		{"GET /attention/items/{item_id}/action-surface", h.authenticated(h.getActionSurface)},
		{"PUT /telemetry/comprehension/{event_id}", h.authenticated(h.recordComprehensionEvent)},
	}
}

type httpHandler struct {
	service   *Service
	authorize RequestAuthorizer
	health    HealthResponse
}

// HealthResponse is the deliberately minimal unauthenticated liveness
// response from plan §5.2. Status is fixed at "ok", ContractDigest at the
// compiled-in APIContractDigest, CompatibilityLevel and CompatibilityFloor
// at the compiled-in APIContractCompatibilityLevel and
// APIContractCompatibilityFloor, and Features at domain.AllDaemonFeatures
// by the HTTP boundary; richer operational state remains behind
// authenticated routes. The daemon reports its level and floor and reads
// no client's: the app decides whether it can talk to this daemon, and the
// daemon serves every paired client (api/README.md, Compatibility Level).
type HealthResponse struct {
	Status             string                 `json:"status"`
	ContractDigest     string                 `json:"contract_digest"`
	CompatibilityLevel int                    `json:"compatibility_level"`
	CompatibilityFloor int                    `json:"compatibility_floor"`
	Features           []domain.DaemonFeature `json:"features"`
	Version            string                 `json:"version"`
	StartedAt          time.Time              `json:"started_at"`
}

func (h httpHandler) getHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, h.health)
}

type authenticatedHandler func(http.ResponseWriter, *http.Request, domain.DeviceID)

func (h httpHandler) authenticated(next authenticatedHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.authorize == nil {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, errorResponse{Message: "unauthorized"})
			return
		}
		deviceID, ok := h.authorize(r)
		if !ok || deviceID == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, errorResponse{Message: "unauthorized"})
			return
		}
		// Recorded before the handler runs, so a device listing the devices
		// sees its own request.
		h.service.recordDeviceActivity(r.Context(), deviceID)
		next(w, r, deviceID)
	})
}

func (h httpHandler) getBootstrap(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	snapshot, err := h.service.Bootstrap(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

// getRevision serves the heartbeat, or with ?after=N its long poll
// (RevisionAfter). The authenticated wrapper checks the credential only before
// a wait that can last RevisionWaitBound, so the long poll re-runs the check
// before answering: a device revoked during the wait gets 401, not state.
func (h httpHandler) getRevision(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	raw, waits := r.URL.Query()["after"]
	if !waits {
		revision, err := h.service.Revision(r.Context())
		if err != nil {
			writeReadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, revision)
		return
	}
	after, err := strconv.ParseInt(raw[0], 10, 64)
	if err != nil || after < 0 || len(raw) > 1 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "after must be a non-negative integer"})
		return
	}
	revision, err := h.service.RevisionAfter(r.Context(), after)
	if r.Context().Err() != nil {
		// The client went away during the wait; nobody reads a response.
		return
	}
	if err != nil {
		writeReadError(w, err)
		return
	}
	if deviceID, ok := h.authorize(r); !ok || deviceID == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, errorResponse{Message: "unauthorized"})
		return
	}
	writeJSON(w, http.StatusOK, revision)
}

func (h httpHandler) listAttentionItems(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	items, err := h.service.ListAttentionItems(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (h httpHandler) getAttentionItem(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	item, err := h.service.GetAttentionItem(r.Context(), domain.ItemID(r.PathValue("item_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (h httpHandler) getTaskProposalFacts(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	facts, err := h.service.GetTaskProposalFacts(r.Context(), domain.ItemID(r.PathValue("item_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, facts)
}

func (h httpHandler) getEffectProposalFacts(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	facts, err := h.service.GetEffectProposalFacts(r.Context(), domain.ItemID(r.PathValue("item_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, facts)
}

func (h httpHandler) listAttentionItemDeliveries(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	deliveries, err := h.service.ListAttentionItemDeliveries(r.Context(), domain.ItemID(r.PathValue("item_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deliveries)
}

// reportDeliveryOpened is the one client write on the deliveries surface
// (api/openapi.yaml reportDeliveryOpened): the attempt's identity comes from
// the path, the device solely from the authenticated credential — a device
// can open only its own deliveries, and another device's attempt is a plain
// 404. The request body is deliberately ignored (the spec declares none).
func (h httpHandler) reportDeliveryOpened(w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID) {
	attempt, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || attempt < 1 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "attempt must be a positive integer"})
		return
	}
	snapshot, err := h.service.ReportDeliveryOpened(r.Context(),
		domain.ItemID(r.PathValue("item_id")), deviceID, r.PathValue("channel"), attempt)
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (h httpHandler) listRuns(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	runs, err := h.service.ListRuns(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (h httpHandler) listSchedules(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	schedules, err := h.service.ListSchedules(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, schedules)
}

func (h httpHandler) getRun(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	run, err := h.service.GetRun(r.Context(), domain.RunID(r.PathValue("run_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h httpHandler) getTaskTimeline(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	timeline, err := h.service.GetTaskTimeline(r.Context(), domain.TaskID(r.PathValue("task_id")))
	if errors.Is(err, ErrRunObservationIntegrity) {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, timeline)
}

func (h httpHandler) getRunTimeline(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	timeline, err := h.service.GetRunTimeline(
		r.Context(), domain.RunID(r.PathValue("run_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, timeline)
}

func (h httpHandler) getConversation(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	conversation, err := h.service.GetConversation(r.Context(), domain.ConversationID(r.PathValue("conversation_id")))
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, conversation)
}

// attachmentReceipt mirrors the API's AttachmentReceipt.
type attachmentReceipt struct {
	Digest domain.Digest `json:"digest"`
}

// putAttachment is the digest-addressed upload (api/openapi.yaml PUT
// /attachments/{digest}; §5.14 sync test 10): 201 on first store, 200 when
// the digest was already present and the (verified) body converged on the
// existing bytes, 422 on a body that does not hash to the path digest.
func (h httpHandler) putAttachment(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	if h.service.blobs == nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "attachments are not available"})
		return
	}
	digest := domain.Digest(r.PathValue("digest"))
	body := http.MaxBytesReader(w, r.Body, maxAttachmentBodyBytes)
	created, err := h.service.blobs.Put(digest, body)
	switch {
	case err == nil:
	case errors.Is(err, ErrInvalidDigest):
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	case errors.Is(err, ErrDigestMismatch):
		writeJSON(w, http.StatusUnprocessableEntity, errorResponse{Message: err.Error()})
		return
	default:
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "attachment body is too large"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, attachmentReceipt{Digest: digest})
}

// getAttachment streams the stored bytes (api/openapi.yaml GET
// /attachments/{digest}): opaque octet-stream, immutable per digest.
func (h httpHandler) getAttachment(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	if h.service.blobs == nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "attachments are not available"})
		return
	}
	digest := domain.Digest(r.PathValue("digest"))
	blob, err := h.service.blobs.Open(digest)
	switch {
	case err == nil:
	case errors.Is(err, ErrInvalidDigest):
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	case errors.Is(err, ErrBlobNotFound):
		writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
		return
	default:
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	defer func() { _ = blob.Close() }()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	// The connection is the failure surface once the status is written; a
	// copy error here cannot be reported over the same response.
	_, _ = io.Copy(w, blob)
}

type clientCommandRequest struct {
	CommandID string          `json:"command_id"`
	DeviceID  domain.DeviceID `json:"device_id"`
	// The envelope fields are pointers so their presence can be detected: a
	// decision command requires both, a submit_task command carries neither and
	// is rejected as malformed if it does. Payload is decoded per kind below,
	// so it is captured raw here and the kind is probed before the strict arm
	// decode (strictjson rejects unknown fields, so the shared kind cannot be
	// decoded into either arm before the payload is routed).
	ExpectedEntityVersion *int64                    `json:"expected_entity_version"`
	ExpectedBindings      *map[string]domain.Digest `json:"expected_bindings"`
	Payload               json.RawMessage           `json:"payload"`
}

type decisionPayloadRequest struct {
	// Kind is the payload discriminator; accepted here so the strict arm decode
	// does not reject a decision payload that carries it. A missing kind is
	// treated as a decision for older clients.
	Kind            domain.CommandKind `json:"kind"`
	ItemID          domain.ItemID      `json:"item_id"`
	Action          domain.Action      `json:"action"`
	ItemVersion     int                `json:"item_version"`
	PRHeadSHA       *string            `json:"pr_head_sha"`
	ArtifactDigests *[]domain.Digest   `json:"artifact_digests"`
	// Message and Attachments are optional on the wire (api/openapi.yaml:
	// pure decisions omit them); the service's per-action content policy
	// decides whether their presence or absence is an error, so nil maps to
	// the zero values rather than a required-field 400 here.
	Message                     *string                        `json:"message"`
	Attachments                 *[]domain.Digest               `json:"attachments"`
	TaskProposalRevision        *TaskProposalRevisionInput     `json:"task_proposal_revision"`
	EffectProposalRevision      *effectProposalRevisionRequest `json:"effect_proposal_revision"`
	SnoozeUntil                 *time.Time                     `json:"snooze_until"`
	AlternativeChoices          []AlternativeChoice            `json:"alternative_choices"`
	FindingRoutes               []FindingRouteChoice           `json:"finding_routes"`
	TaskLines                   []domain.TaskLineChoice        `json:"task_lines"`
	CapabilityManifestDigest    *domain.Digest                 `json:"capability_manifest_digest"`
	AlternateAgentChoice        *AlternateAgentChoice          `json:"alternate_agent_choice"`
	AnswerRoute                 *domain.AnswerRoute            `json:"answer_route"`
	QuestionAnswers             []questionAnswerRequest        `json:"question_answers"`
	DecisionActionSurfaceDigest *domain.Digest                 `json:"decision_action_surface_digest"`
}

// questionAnswerRequest is the wire shape of one QuestionAnswer. decision_index
// is required. option_label is null or absent for an answer written in the
// note: the app's generated client omits a nil optional instead of writing
// null, so the two forms can't be told apart on the wire.
type questionAnswerRequest struct {
	DecisionIndex *int    `json:"decision_index"`
	OptionLabel   *string `json:"option_label"`
}

func (r questionAnswerRequest) answer() (domain.QuestionAnswer, error) {
	if r.DecisionIndex == nil {
		return domain.QuestionAnswer{}, errors.New("decision_index is required")
	}
	return domain.QuestionAnswer{DecisionIndex: *r.DecisionIndex, OptionLabel: r.OptionLabel}, nil
}

// effectProposalRevisionRequest is the wire shape of effect_proposal_revision:
// a kind-keyed arm carrying only the resolve flag. The daemon-internal
// EffectProposalRevisionInput is flat ({resolves}) because the store's revise
// path stores that exact canonical message; http.go maps between the two.
// strictjson rejects unknown fields inside the arm.
type effectProposalRevisionRequest struct {
	SourceIssueClosure *struct {
		// Resolves is a pointer so an absent member is distinguished from an
		// explicit false. openapi.yaml declares it required, but strictjson
		// rejects only unknown fields, not missing ones, so a request with an
		// empty source_issue_closure would otherwise decode resolves to false
		// and be accepted as an explicit revision to non-resolving.
		Resolves *bool `json:"resolves"`
	} `json:"source_issue_closure"`
}

type submitTaskPayloadRequest struct {
	Kind      domain.CommandKind `json:"kind"`
	ProjectID domain.ProjectID   `json:"project_id"`
	Source    string             `json:"source"`
	Name      *string            `json:"name"`
	// TaskLines is nil when absent and empty when the client sent an empty
	// list; the service refuses the empty list, so the two stay distinct.
	TaskLines []domain.TaskLineChoice `json:"task_lines"`
	// Attachments is nil when absent and empty when the client sent an
	// empty list, as TaskLines is; the service refuses the empty list.
	Attachments []TaskAttachmentInput `json:"attachments"`
}

func (h httpHandler) submitCommand(w http.ResponseWriter, r *http.Request, authenticatedDevice domain.DeviceID) {
	var request clientCommandRequest
	if err := decodeRequest(w, r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if request.DeviceID != authenticatedDevice {
		writeJSON(w, http.StatusForbidden, errorResponse{Message: "device_id does not match the authenticated device"})
		return
	}
	if len(request.Payload) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload is required"})
		return
	}
	// The payload's kind selects the arm. It is probed from the raw payload
	// before the strict arm decode: strictjson rejects unknown fields, so the
	// shared kind cannot be decoded into either typed arm first.
	var kindProbe struct {
		Kind domain.CommandKind `json:"kind"`
	}
	if err := json.Unmarshal(request.Payload, &kindProbe); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.kind is invalid"})
		return
	}
	// No default: the exhaustive linter makes a newly registered kind take an
	// arm here, so a kind this build serves never reaches the refusal below,
	// which tells the app to drop the command.
	switch kindProbe.Kind {
	case domain.CommandKindStopTask:
		h.stopTaskCommand(w, r, request)
		return
	case domain.CommandKindSubmitTask:
		h.submitTaskCommand(w, r, request)
		return
	case domain.CommandKindRefreshUsage, domain.CommandKindReassignCollector,
		domain.CommandKindChangeTaskLine, domain.CommandKindSetRoutingPolicy, domain.CommandKindMoveParkedTask,
		domain.CommandKindSetWorkflowPolicy, domain.CommandKindSendWriterMessage:
		h.operatorCommand(w, r, request, kindProbe.Kind)
		return
	case domain.CommandKindDecision, "":
		// A missing kind is treated as a decision for clients that predate the
		// discriminator; the decision arm is otherwise unchanged.
		h.submitDecisionCommand(w, r, request)
		return
	}
	// A newer app may send a kind this build predates. The typed reason lets
	// it drop the command instead of retrying; nothing is applied or
	// recorded, so the refusal is the same on every retry.
	writeJSON(w, http.StatusBadRequest, commandRequestRejection{
		Message: "payload.kind is not a command kind this daemon serves",
		Reason:  domain.CommandRequestRejectionUnknownCommandKind,
	})
}

func (h httpHandler) submitDecisionCommand(w http.ResponseWriter, r *http.Request, request clientCommandRequest) {
	var arm decisionPayloadRequest
	if err := strictjson.Decode(request.Payload, &arm, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if request.ExpectedEntityVersion == nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "expected_entity_version is required"})
		return
	}
	if request.ExpectedBindings == nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "expected_bindings is required"})
		return
	}
	for _, digest := range *request.ExpectedBindings {
		if digest == "" {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: "expected_bindings values must be non-empty digests"})
			return
		}
	}
	if arm.PRHeadSHA == nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.pr_head_sha is required"})
		return
	}
	if arm.ArtifactDigests == nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.artifact_digests is required"})
		return
	}
	payload := DecisionPayload{
		ItemID: arm.ItemID, Action: arm.Action,
		ItemVersion: arm.ItemVersion, PRHeadSHA: *arm.PRHeadSHA,
		ArtifactDigests:      *arm.ArtifactDigests,
		TaskProposalRevision: arm.TaskProposalRevision,
		SnoozeUntil:          arm.SnoozeUntil,
		AlternativeChoices:   arm.AlternativeChoices,
		FindingRoutes:        arm.FindingRoutes,
		TaskLines:            arm.TaskLines,
	}
	if arm.EffectProposalRevision != nil {
		if arm.EffectProposalRevision.SourceIssueClosure == nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{
				Message: "payload.effect_proposal_revision.source_issue_closure is required",
			})
			return
		}
		if arm.EffectProposalRevision.SourceIssueClosure.Resolves == nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{
				Message: "payload.effect_proposal_revision.source_issue_closure.resolves is required",
			})
			return
		}
		payload.EffectProposalRevision = &EffectProposalRevisionInput{
			Resolves: *arm.EffectProposalRevision.SourceIssueClosure.Resolves,
		}
	}
	if arm.CapabilityManifestDigest != nil {
		digest := *arm.CapabilityManifestDigest
		payload.CapabilityManifestDigest = &digest
	}
	if arm.AlternateAgentChoice != nil {
		choice := *arm.AlternateAgentChoice
		payload.AlternateAgentChoice = &choice
	}
	if arm.AnswerRoute != nil {
		route := *arm.AnswerRoute
		payload.AnswerRoute = &route
	}
	if arm.QuestionAnswers != nil {
		payload.QuestionAnswers = make([]domain.QuestionAnswer, 0, len(arm.QuestionAnswers))
		for index, request := range arm.QuestionAnswers {
			answer, err := request.answer()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, errorResponse{
					Message: "payload.question_answers[" + strconv.Itoa(index) + "]." + err.Error(),
				})
				return
			}
			payload.QuestionAnswers = append(payload.QuestionAnswers, answer)
		}
	}
	if arm.DecisionActionSurfaceDigest != nil {
		digest := *arm.DecisionActionSurfaceDigest
		payload.DecisionActionSurfaceDigest = &digest
	}
	if arm.Message != nil {
		payload.Message = *arm.Message
	}
	if arm.Attachments != nil {
		payload.Attachments = *arm.Attachments
	}
	result, err := h.service.Submit(r.Context(), ClientCommand{
		CommandID: request.CommandID, DeviceID: request.DeviceID,
		Kind:                  domain.CommandKindDecision,
		ExpectedEntityVersion: *request.ExpectedEntityVersion,
		Payload:               payload,
	})
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, normalizeCommandResult(result))
}

func (h httpHandler) stopTaskCommand(w http.ResponseWriter, r *http.Request, request clientCommandRequest) {
	if request.ExpectedEntityVersion == nil || request.ExpectedBindings != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "stop_task requires expected_entity_version and forbids expected_bindings"})
		return
	}
	var arm struct {
		Kind domain.CommandKind `json:"kind"`
		StopTaskPayload
	}
	if err := strictjson.Decode(request.Payload, &arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	result, err := h.service.Submit(r.Context(), ClientCommand{CommandID: request.CommandID, DeviceID: request.DeviceID, Kind: domain.CommandKindStopTask, ExpectedEntityVersion: *request.ExpectedEntityVersion, StopTask: arm.StopTaskPayload})
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h httpHandler) submitTaskCommand(w http.ResponseWriter, r *http.Request, request clientCommandRequest) {
	// A submit_task command binds to no entity, so the decision envelope must be
	// absent; carrying it is malformed (api/openapi.yaml).
	if request.ExpectedEntityVersion != nil || request.ExpectedBindings != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{
			Message: "submit_task command must not carry expected_entity_version or expected_bindings",
		})
		return
	}
	var arm submitTaskPayloadRequest
	// RejectInvalidUTF8, not TolerateInvalidUTF8: an operator name must be valid
	// UTF-8, and tolerating would substitute U+FFFD for invalid bytes before
	// operatorTaskName sees them, storing a name the reject-invalid-UTF-8
	// contract forbids. This also requires valid UTF-8 for project_id and
	// source, which submit_task equally expects.
	if err := strictjson.Decode(request.Payload, &arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if arm.ProjectID == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.project_id is required"})
		return
	}
	if arm.Source == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.source is required"})
		return
	}
	name := ""
	if arm.Name != nil {
		if *arm.Name == "" {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.name must be non-empty when present"})
			return
		}
		name = *arm.Name
	}
	result, err := h.service.Submit(r.Context(), ClientCommand{
		CommandID: request.CommandID, DeviceID: request.DeviceID,
		Kind: domain.CommandKindSubmitTask,
		SubmitTask: SubmitTaskPayload{
			ProjectID: arm.ProjectID, Source: arm.Source, Name: name,
			TaskLines: arm.TaskLines, Attachments: arm.Attachments,
		},
	})
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, normalizeCommandResult(result))
}

// operatorCommand decodes one operator command's payload strictly and submits
// it. None carries the decision envelope. An omitted agent or
// expected_revision decodes as null, as an omitted pr_head_sha does for a
// decision: the generated client leaves a nil member out of the body.
func (h httpHandler) operatorCommand(
	w http.ResponseWriter, r *http.Request, request clientCommandRequest, kind domain.CommandKind,
) {
	if request.ExpectedEntityVersion != nil || request.ExpectedBindings != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{
			Message: string(kind) + " command must not carry expected_entity_version or expected_bindings",
		})
		return
	}
	in := ClientCommand{CommandID: request.CommandID, DeviceID: request.DeviceID, Kind: kind}
	var arm any
	switch kind {
	case domain.CommandKindRefreshUsage:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*RefreshUsagePayload
		}{RefreshUsagePayload: &in.RefreshUsage}
	case domain.CommandKindReassignCollector:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*ReassignCollectorPayload
		}{ReassignCollectorPayload: &in.ReassignCollector}
	case domain.CommandKindChangeTaskLine:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*ChangeTaskLinePayload
		}{ChangeTaskLinePayload: &in.ChangeTaskLine}
	case domain.CommandKindSetRoutingPolicy:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*SetRoutingPolicyPayload
		}{SetRoutingPolicyPayload: &in.SetRoutingPolicy}
	case domain.CommandKindMoveParkedTask:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*MoveParkedTaskPayload
		}{MoveParkedTaskPayload: &in.MoveParkedTask}
	case domain.CommandKindSetWorkflowPolicy:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*SetWorkflowPolicyPayload
		}{SetWorkflowPolicyPayload: &in.SetWorkflowPolicy}
	case domain.CommandKindSendWriterMessage:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*SendWriterMessagePayload
		}{SendWriterMessagePayload: &in.SendWriterMessage}
	case domain.CommandKindDecision, domain.CommandKindSubmitTask, domain.CommandKindStopTask:
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	if err := strictjson.Decode(request.Payload, arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	result, err := h.service.Submit(r.Context(), in)
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type capabilityContractRequest struct {
	Actions []domain.Action `json:"actions"`
}

// registerCapabilityContract records the actions the authenticated device's app
// build can present. The path device must equal the bearer credential's device
// (else a plain 404, the deliveries posture): a device registers only its own
// contract.
func (h httpHandler) registerCapabilityContract(w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID) {
	if domain.DeviceID(r.PathValue("device_id")) != deviceID {
		writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
		return
	}
	var request capabilityContractRequest
	if err := decodeRequest(w, r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	contract, err := h.service.RegisterClientCapability(r.Context(), deviceID, request.Actions)
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
			return
		}
		if errors.Is(err, domain.ErrEmptyField) || errors.Is(err, domain.ErrInvalidAction) ||
			errors.Is(err, domain.ErrActionsNotCanonical) || errors.Is(err, domain.ErrEmptyID) {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, contract)
}

// getActionSurface derives the action surface the authenticated device is
// offered for one item's current decision surface. A device that has registered
// no capability contract earns 409; a missing item is 404.
func (h httpHandler) getActionSurface(w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID) {
	surface, err := h.service.DeriveActionSurface(r.Context(), deviceID, domain.ItemID(r.PathValue("item_id")))
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
			return
		}
		if errors.Is(err, ErrCapabilityNotRegistered) {
			writeJSON(w, http.StatusConflict, errorResponse{Message: err.Error()})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, surface)
}

type comprehensionEventRequest struct {
	ItemID                      domain.ItemID                 `json:"item_id"`
	Kind                        domain.ComprehensionEventKind `json:"kind"`
	ItemDecisionSurfaceDigest   domain.Digest                 `json:"item_decision_surface_digest"`
	DecisionActionSurfaceDigest *domain.Digest                `json:"decision_action_surface_digest"`
	CommandID                   string                        `json:"command_id"`
	OccurredAt                  time.Time                     `json:"occurred_at"`
	Sequence                    int                           `json:"sequence"`
}

// recordComprehensionEvent ingests one typed decision-path event. The device is
// the bearer credential's and the event_id is the path idempotency key, so the
// body carries neither. A malformed event or an unbacked action reference is a
// 400; a revoked device is 403; a missing item is 404.
func (h httpHandler) recordComprehensionEvent(w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID) {
	var request comprehensionEventRequest
	if err := decodeRequest(w, r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	event, err := h.service.RecordComprehensionEvent(r.Context(), domain.ComprehensionEventInput{
		DeviceID: deviceID, EventID: r.PathValue("event_id"), ItemID: request.ItemID,
		Kind: request.Kind, ItemDecisionSurfaceDigest: request.ItemDecisionSurfaceDigest,
		DecisionActionSurfaceDigest: request.DecisionActionSurfaceDigest,
		CommandID:                   request.CommandID, OccurredAt: request.OccurredAt, Sequence: request.Sequence,
	})
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
			return
		}
		if isComprehensionRequestError(err) {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, event)
}

// isComprehensionRequestError classifies the deterministic invalid-client-input
// rejections of comprehension ingestion as 400.
func isComprehensionRequestError(err error) bool {
	for _, target := range []error{
		ErrComprehensionEventUnbacked,
		domain.ErrInvalidComprehensionEventKind, domain.ErrComprehensionEventInconsistent,
		domain.ErrInvalidDigest, domain.ErrEmptyID, domain.ErrNonPositive,
		domain.ErrMissingTimestamp, domain.ErrTimestampNotUTC,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

type pairingRequest struct {
	PairingCode *string `json:"pairing_code"`
	DisplayName *string `json:"display_name"`
}

func (h httpHandler) pairDevice(w http.ResponseWriter, r *http.Request) {
	var request pairingRequest
	if err := decodeRequest(w, r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if request.PairingCode == nil || *request.PairingCode == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "pairing_code is required"})
		return
	}
	if request.DisplayName == nil || *request.DisplayName == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "display_name is required"})
		return
	}
	grant, err := h.service.Pair(r.Context(), *request.PairingCode, *request.DisplayName)
	if err != nil {
		if errors.Is(err, ErrPairingRejected) {
			// One undifferentiated rejection (api/openapi.yaml POST /pairing
			// 403): the response never says whether the code was unknown,
			// expired, or consumed, so a caller cannot probe code validity.
			writeJSON(w, http.StatusForbidden, errorResponse{Message: "pairing rejected"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusCreated, grant)
}

type pairingPreviewRequest struct {
	PairingCode *string `json:"pairing_code"`
}

func (h httpHandler) previewPairing(w http.ResponseWriter, r *http.Request) {
	var request pairingPreviewRequest
	if err := decodeRequest(w, r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if request.PairingCode == nil || *request.PairingCode == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "pairing_code is required"})
		return
	}
	facts, err := h.service.PreviewPairing(r.Context(), *request.PairingCode)
	if err != nil {
		if errors.Is(err, ErrPairingRejected) {
			// The same undifferentiated 403 as pairDevice (api/openapi.yaml
			// POST /pairing/preview): a preview must not be a finer validity
			// oracle than redemption.
			writeJSON(w, http.StatusForbidden, errorResponse{Message: "pairing rejected"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, facts)
}

func (h httpHandler) listDevices(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	devices, err := h.service.ListDevices(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, devices)
}

func (h httpHandler) revokeDevice(w http.ResponseWriter, r *http.Request, authenticatedDevice domain.DeviceID) {
	snapshot, err := h.service.Revoke(r.Context(), authenticatedDevice, domain.DeviceID(r.PathValue("device_id")))
	if err != nil {
		// The caller's in-tx gate can reject a device revoked after the
		// middleware authorized it; that is a credential failure, not a
		// missing target.
		if errors.Is(err, ErrDeviceNotActive) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func decodeRequest(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxCommandBodyBytes)
	err := strictjson.DecodeReader(
		r.Body, dst, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxCommandBodyBytes),
	)
	if errors.Is(err, strictjson.ErrTrailingData) {
		return errors.New("request body must contain exactly one JSON object")
	}
	return err
}

type staleVersionResponse struct {
	Message         string                `json:"message"`
	ReplacementItem AttentionItemSnapshot `json:"replacement_item"`
}

type errorResponse struct {
	Message string `json:"message"`
}

// commandRequestRejection is a POST /commands 400 whose reason the client
// acts on (api/openapi.yaml CommandRequestRejection). Every other 400 there
// is an errorResponse, the same shape without a reason.
type commandRequestRejection struct {
	Message string                               `json:"message"`
	Reason  domain.CommandRequestRejectionReason `json:"reason"`
}

func writeCommandError(w http.ResponseWriter, service *Service, err error) {
	var roleRunning *TaskLineChangeRejectionError
	if errors.As(err, &roleRunning) {
		writeJSON(w, http.StatusConflict, struct {
			Message string `json:"message"`
			*TaskLineChangeRejectionError
		}{Message: roleRunning.Error(), TaskLineChangeRejectionError: roleRunning})
		return
	}
	var policyChanged *RoutingPolicyRejectionError
	if errors.As(err, &policyChanged) {
		writeJSON(w, http.StatusConflict, struct {
			Message string `json:"message"`
			*RoutingPolicyRejectionError
		}{Message: policyChanged.Error(), RoutingPolicyRejectionError: policyChanged})
		return
	}
	var workflowChanged *WorkflowPolicyRejectionError
	if errors.As(err, &workflowChanged) {
		writeJSON(w, http.StatusConflict, struct {
			Message string `json:"message"`
			*WorkflowPolicyRejectionError
		}{Message: workflowChanged.Error(), WorkflowPolicyRejectionError: workflowChanged})
		return
	}
	var staleTask *StaleTaskError
	if errors.As(err, &staleTask) {
		writeJSON(w, http.StatusConflict, struct {
			Message string `json:"message"`
			*StaleTaskError
		}{Message: err.Error(), StaleTaskError: staleTask})
		return
	}
	var stale *StaleVersionError
	if errors.As(err, &stale) {
		writeJSON(w, http.StatusConflict, staleVersionResponse{
			Message: err.Error(), ReplacementItem: service.itemSnapshot(stale.Replacement, stale.Snapshot),
		})
		return
	}
	var closed *ClosedItemError
	if errors.As(err, &closed) {
		writeJSON(w, http.StatusConflict, staleVersionResponse{
			Message: err.Error(), ReplacementItem: service.itemSnapshot(closed.Item, closed.Snapshot),
		})
		return
	}
	var pending *AgentPendingError
	if errors.As(err, &pending) {
		writeJSON(w, http.StatusConflict, staleVersionResponse{
			Message: err.Error(), ReplacementItem: service.itemSnapshot(pending.Item, pending.Snapshot),
		})
		return
	}
	if errors.Is(err, ErrDeviceNotActive) {
		writeJSON(w, http.StatusForbidden, errorResponse{Message: err.Error()})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
		return
	}
	if isCommandRequestError(err) || isCommandAuthorityRejection(err) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
}

func isCommandRequestError(err error) bool {
	for _, target := range []error{
		ErrActionNotAllowedForType, ErrUnsupportedAction,
		ErrInvalidProposalDecisionPayload, ErrInvalidFindingAdjudicationDecisionPayload,
		ErrAlternativeNotOffered, ErrInvalidCapabilityRetryDecisionPayload,
		ErrInvalidReviewDisputeDecisionPayload, ErrFindingRouteNotOffered, ErrFindingRoutesIncomplete,
		ErrFindingRouteReasonInvalid, ErrFindingRouteReasonUnpublishable,
		ErrCapabilityManifestNotOffered,
		ErrInvalidAlternateAgentDecisionPayload, ErrAlternateAgentNotOffered, ErrAlternateAgentSelectionUnserved,
		ErrMessageRequired, ErrContentNotAllowed, ErrAnswerRouteRequired, ErrAttachmentNotStored,
		// A referenced action surface that does not match the command is
		// deterministic invalid client input (a foreign/stale/unknown surface),
		// rejected before the write, so it is a 400 like the cases beside it.
		ErrActionSurfaceMismatch,
		// An over-limit request_changes message is deterministic invalid
		// client input, rejected by validateCommandContent before the write,
		// so it is a 400 like the empty-message and content-not-allowed cases
		// beside it, never an ambiguous 500.
		domain.ErrClaimTextTooLarge,
		// A malformed attachment digest in the payload surfaces from the
		// blob-store gate through validateCommandContent: the client sent
		// it, so it is a request error like the unstored-digest case.
		ErrInvalidDigest,
		store.ErrActionNotOffered, store.ErrImmutableConflict,
		ErrInvalidSubmitTaskPayload, ErrInvalidStopTaskPayload, ErrInvalidOperatorCommandPayload,
		// A collector must be enrolled on its pool; a policy orders only
		// roles the lineup binds and enrollments the daemon holds on an
		// enabled identity that serve the role's lineup model, named by
		// enrollment or tree agent, and a drain-first account one of them
		// is on; and a task line selection names an enrollment the daemon
		// holds and a model and effort it serves: each is the client's
		// request.
		store.ErrEnrollmentNotOnPool, domain.ErrRoutingPolicyAgentUnknown, ErrTaskLineSelectionUnserved,
		domain.ErrRoutingPolicyDrainFirstUnknown, domain.ErrRoutingPolicyEnrollmentUnknown,
		domain.ErrRoutingPolicyEnrollmentDisabled, domain.ErrRoutingPolicyEnrollmentUnserved,
		domain.ErrRoutingPolicyRoleUnbound,
		// A workflow policy change names a project the daemon serves.
		domain.ErrWorkflowPolicyProjectUnserved,
		// An operator hook the daemon has not bound, such as one that needs
		// a committed agent tree, is returned inside the command's
		// transaction before anything is written: the transaction rolls
		// back and nothing is recorded, so the outcome is definite, and the
		// refusal may clear once the daemon's state changes. That makes it
		// a 400, never an ambiguous 500.
		ErrOperatorSettingUnavailable, ErrUsageOperationUnavailable,
		// An operator message is refused before it is recorded for its
		// text or command ID, an unbound sender, or an invocation that
		// isn't a cordoned writer: nothing is written, so the outcome is
		// definite.
		domain.ErrInvalidOperatorMessageText, domain.ErrInvalidOperatorMessageCommandID,
		ErrWriterMessageUnavailable, ErrNotACordonedWriter,
		domain.ErrEmptyID, domain.ErrEmptyField, domain.ErrInvalidAction, domain.ErrInvalidAnswerRoute,
		domain.ErrNonPositive, domain.ErrDigestsNotCanonical, domain.ErrDuplicate,
		// question_answers that don't answer the question exactly are the
		// client's request, refused before the write.
		domain.ErrQuestionAnswerInvalid, domain.ErrQuestionAnswersIncomplete,
		domain.ErrQuestionAnswerOptionUnknown, domain.ErrQuestionAnswerNoteRequired,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// isCommandAuthorityRejection classifies the determinate recovery-decision
// rejections a Submit can earn from the signet gates and the store's write
// re-gate: the accepting transaction rolled back and the item stays open, so
// the client must see an authoritative no-effect 4xx (a definitive rejection
// it can retry past once the operator repairs the state) rather than a
// possibly-committed 5xx that holds its pending slot and replays forever.
func isCommandAuthorityRejection(err error) bool {
	for _, target := range []error{
		ErrDoctorUnavailable,
		// The offer or park the client acted on no longer holds: the agent
		// stopped qualifying, or the parked attempt started or closed.
		ErrAlternateAgentNotQualified, ErrTaskNotParked,
		// The task has a Stop, so no retry on its failure cards can start.
		ErrTaskStopped,
		ErrProposalSnoozed,
		ErrImagePolicyAdoptionStale,
		// The host answered, was declared lost, or holds other launches now.
		ErrHostLossStale,
		domain.ErrReviewConfigAdoptionIneffective,
		domain.ErrReviewConfigSupersessionInvalid,
		domain.ErrReviewConfigRecoveryBindingMissing,
		domain.ErrReviewConfigRecoveryBindingMismatch,
		domain.ErrReviewRecoveryBindingMissing,
		domain.ErrReviewRecoveryBindingMismatch,
		domain.ErrCodexReenrollmentBindingMissing,
		domain.ErrCodexReenrollmentBindingMismatch,
		domain.ErrCodexReenrollmentMarkerMismatch,
		store.ErrCodexReenrollmentNotVerified,
		store.ErrCodexReenrollmentLeaseMismatch,
		store.ErrCodexReenrollmentOutcomeConflict,
		domain.ErrTransitionCommandMismatch,
		domain.ErrTransitionUnbacked,
		// The project's readiness gate refused new work; the message names
		// the checks that did not pass (#3205).
		domain.ErrProjectNotReady,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func writeReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrProposalSnoozed) {
		writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
