package signet

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxCommandBodyBytes = 1 << 20

const maxAttachmentBodyBytes = 32 << 20

type AuthorizedDevice struct {
	ID    domain.DeviceID
	Scope domain.DeviceScope
}

type RequestAuthorizer func(*http.Request) (AuthorizedDevice, bool)

type routeAccess int

const (
	operatorRoute routeAccess = iota
	submitOnlyRoute
)

func (a routeAccess) admits(scope domain.DeviceScope) bool {
	switch scope {
	case domain.DeviceScopeOperator:
		return true
	case domain.DeviceScopeSubmitOnly:
		return a == submitOnlyRoute
	}
	return false
}

func NewHTTPHandler(service *Service, authorize RequestAuthorizer, configuredHealth ...HealthResponse) http.Handler {
	health := HealthResponse{Status: "ok", Version: "devel", StartedAt: time.Now().UTC()}
	if len(configuredHealth) > 0 {
		health = configuredHealth[0]
	}
	health.Status = "ok"
	health.ContractDigest = APIContractDigest
	health.CompatibilityLevel = APIContractCompatibilityLevel
	health.CompatibilityFloor = APIContractCompatibilityFloor
	health.Features = slices.Clone(domain.AllDaemonFeatures)
	h := httpHandler{service: service, authorize: authorize, health: health}
	mux := http.NewServeMux()
	for _, route := range h.routes() {
		mux.Handle(route.pattern, route.handler)
	}
	return compressJSON(mux)
}

type httpRoute struct {
	pattern string
	handler http.Handler
}

func (h httpHandler) routes() []httpRoute {
	return []httpRoute{
		{"GET /health", http.HandlerFunc(h.getHealth)},
		{"POST /pairing", http.HandlerFunc(h.pairDevice)},
		{"POST /pairing/preview", http.HandlerFunc(h.previewPairing)},
		{"GET /devices", h.authenticated(h.listDevices)},
		{"POST /devices/{device_id}/revoke", h.authenticated(h.revokeDevice)},
		{"PUT /devices/{device_id}/notifications", h.authenticated(h.setDeviceNotifications)},
		{"POST /devices/{device_id}/test-notification", h.authenticated(h.sendDeviceTestNotification)},
		{"GET /sync/bootstrap", h.authenticated(h.getBootstrap)},
		{"GET /sync/revision", h.openToSubmitOnly(h.getRevision)},
		{"GET /restart-readiness", h.authenticated(h.getRestartReadiness)},
		{"GET /automations", h.authenticated(h.listAutomations)},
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
		{"POST /commands", h.openToSubmitOnly(h.submitCommand)},
		{"PUT /attachments/{digest}", h.authenticated(h.putAttachment)},
		{"GET /attachments/{digest}", h.authenticated(h.getAttachment)},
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

type scopedHandler func(http.ResponseWriter, *http.Request, AuthorizedDevice)

func (h httpHandler) authenticated(next authenticatedHandler) http.Handler {
	return h.gated(operatorRoute, func(w http.ResponseWriter, r *http.Request, device AuthorizedDevice) {
		next(w, r, device.ID)
	})
}

func (h httpHandler) openToSubmitOnly(next scopedHandler) http.Handler {
	return h.gated(submitOnlyRoute, next)
}

func (h httpHandler) gated(access routeAccess, next scopedHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		device, ok := h.admit(w, r, access)
		if !ok {
			return
		}
		h.service.recordDeviceActivity(r.Context(), device.ID)
		next(w, r, device)
	})
}

func (h httpHandler) admit(w http.ResponseWriter, r *http.Request, access routeAccess) (AuthorizedDevice, bool) {
	var device AuthorizedDevice
	ok := false
	if h.authorize != nil {
		device, ok = h.authorize(r)
	}
	if !ok || device.ID == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, errorResponse{Message: "unauthorized"})
		return AuthorizedDevice{}, false
	}
	if !access.admits(device.Scope) {
		writeJSON(w, http.StatusForbidden, errorResponse{Message: ErrDeviceScopeRefused.Error()})
		return AuthorizedDevice{}, false
	}
	return device, true
}

func (h httpHandler) getBootstrap(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	snapshot, err := h.service.Bootstrap(r.Context())
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (h httpHandler) getRevision(w http.ResponseWriter, r *http.Request, _ AuthorizedDevice) {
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
		return
	}
	if err != nil {
		writeReadError(w, err)
		return
	}
	if _, ok := h.admit(w, r, submitOnlyRoute); !ok {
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

func (h httpHandler) reportDeliveryOpened(w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID) {
	attempt, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || attempt < 1 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "attempt must be a positive integer"})
		return
	}
	snapshot, err := h.service.ReportDeliveryOpened(r.Context(),
		domain.ItemID(r.PathValue("item_id")), deviceID, r.PathValue("channel"), attempt)
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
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

type attachmentReceipt struct {
	Digest domain.Digest `json:"digest"`
}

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
	_, _ = io.Copy(w, blob)
}

type clientCommandRequest struct {
	CommandID             string                    `json:"command_id"`
	DeviceID              domain.DeviceID           `json:"device_id"`
	ExpectedEntityVersion *int64                    `json:"expected_entity_version"`
	ExpectedBindings      *map[string]domain.Digest `json:"expected_bindings"`
	Payload               json.RawMessage           `json:"payload"`
}

type decisionPayloadRequest struct {
	Kind                        domain.CommandKind             `json:"kind"`
	ItemID                      domain.ItemID                  `json:"item_id"`
	Action                      domain.Action                  `json:"action"`
	ItemVersion                 int                            `json:"item_version"`
	PRHeadSHA                   *string                        `json:"pr_head_sha"`
	ArtifactDigests             *[]domain.Digest               `json:"artifact_digests"`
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

type effectProposalRevisionRequest struct {
	SourceIssueClosure *struct {
		Resolves *bool `json:"resolves"`
	} `json:"source_issue_closure"`
}

type submitTaskPayloadRequest struct {
	Kind        domain.CommandKind      `json:"kind"`
	ProjectID   domain.ProjectID        `json:"project_id"`
	Source      string                  `json:"source"`
	Name        *string                 `json:"name"`
	TaskLines   []domain.TaskLineChoice `json:"task_lines"`
	Attachments []TaskAttachmentInput   `json:"attachments"`

	RefuseUnfinishedDuplicate bool  `json:"refuse_unfinished_duplicate"`
	DependsOnIssues           []int `json:"depends_on_issues"`
}

func (h httpHandler) submitCommand(w http.ResponseWriter, r *http.Request, authenticatedDevice AuthorizedDevice) {
	var request clientCommandRequest
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCommandBodyBytes))
	if err == nil {
		err = strictjson.Decode(raw, &request, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxCommandBodyBytes))
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Message: "request body is too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "malformed command envelope"})
		return
	}
	if request.DeviceID != authenticatedDevice.ID {
		writeJSON(w, http.StatusForbidden, errorResponse{Message: "device_id does not match the authenticated device"})
		return
	}
	if len(request.Payload) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload is required"})
		return
	}
	var kindProbe struct {
		Kind domain.CommandKind `json:"kind"`
	}
	if err := json.Unmarshal(request.Payload, &kindProbe); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "payload.kind is invalid"})
		return
	}
	if !authenticatedDevice.Scope.MaySend(kindProbe.Kind) {
		writeJSON(w, http.StatusForbidden, errorResponse{Message: ErrDeviceScopeRefused.Error()})
		return
	}
	switch kindProbe.Kind {
	case domain.CommandKindControlAutomation:
		h.automationCommand(w, r, raw)
		return
	case domain.CommandKindStopTask:
		h.stopTaskCommand(w, r, request)
		return
	case domain.CommandKindCompleteTask:
		h.completeTaskCommand(w, r, request)
		return
	case domain.CommandKindDeleteTask:
		h.deleteTaskCommand(w, r, request)
		return
	case domain.CommandKindSubmitTask:
		h.submitTaskCommand(w, r, request, authenticatedDevice.Scope)
		return
	case domain.CommandKindRefreshUsage, domain.CommandKindSetPoolLimit, domain.CommandKindReassignCollector,
		domain.CommandKindChangeTaskLine, domain.CommandKindSetRoutingPolicy, domain.CommandKindMoveParkedTask,
		domain.CommandKindSetWorkflowPolicy, domain.CommandKindSendWriterMessage:
		h.operatorCommand(w, r, request, kindProbe.Kind)
		return
	case domain.CommandKindDecision, "":
		h.submitDecisionCommand(w, r, request)
		return
	}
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

func (h httpHandler) completeTaskCommand(w http.ResponseWriter, r *http.Request, request clientCommandRequest) {
	if request.ExpectedEntityVersion == nil || request.ExpectedBindings != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "complete_task requires expected_entity_version and forbids expected_bindings"})
		return
	}
	var arm struct {
		Kind domain.CommandKind `json:"kind"`
		CompleteTaskPayload
	}
	if err := strictjson.Decode(request.Payload, &arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	result, err := h.service.Submit(r.Context(), ClientCommand{
		CommandID: request.CommandID, DeviceID: request.DeviceID, Kind: domain.CommandKindCompleteTask,
		ExpectedEntityVersion: *request.ExpectedEntityVersion, CompleteTask: arm.CompleteTaskPayload,
	})
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h httpHandler) deleteTaskCommand(w http.ResponseWriter, r *http.Request, request clientCommandRequest) {
	if request.ExpectedEntityVersion == nil || request.ExpectedBindings != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "delete_task requires expected_entity_version and forbids expected_bindings"})
		return
	}
	var arm struct {
		Kind domain.CommandKind `json:"kind"`
		DeleteTaskPayload
	}
	if err := strictjson.Decode(request.Payload, &arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	result, err := h.service.Submit(r.Context(), ClientCommand{
		CommandID: request.CommandID, DeviceID: request.DeviceID, Kind: domain.CommandKindDeleteTask,
		ExpectedEntityVersion: *request.ExpectedEntityVersion, DeleteTask: arm.DeleteTaskPayload,
	})
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h httpHandler) submitTaskCommand(
	w http.ResponseWriter, r *http.Request, request clientCommandRequest, scope domain.DeviceScope,
) {
	if request.ExpectedEntityVersion != nil || request.ExpectedBindings != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{
			Message: "submit_task command must not carry expected_entity_version or expected_bindings",
		})
		return
	}
	var arm submitTaskPayloadRequest
	if err := strictjson.Decode(request.Payload, &arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if len(arm.Attachments) != 0 && !scope.MayNameAttachments() {
		writeJSON(w, http.StatusForbidden, errorResponse{Message: ErrDeviceScopeRefused.Error()})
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
			RefuseUnfinishedDuplicate: arm.RefuseUnfinishedDuplicate,
			DependsOnIssues:           arm.DependsOnIssues,
		},
	})
	if err != nil {
		writeCommandError(w, h.service, err)
		return
	}
	writeJSON(w, http.StatusOK, normalizeCommandResult(result))
}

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
	case domain.CommandKindSetPoolLimit:
		arm = &struct {
			Kind domain.CommandKind `json:"kind"`
			*SetPoolLimitPayload
		}{SetPoolLimitPayload: &in.SetPoolLimit}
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
	case domain.CommandKindDecision, domain.CommandKindSubmitTask, domain.CommandKindStopTask,
		domain.CommandKindCompleteTask, domain.CommandKindDeleteTask, domain.CommandKindControlAutomation:
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	if err := strictjson.Decode(request.Payload, arm, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	if kind == domain.CommandKindSetPoolLimit {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(request.Payload, &fields); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: "limits must be integers"})
			return
		}
		for name, value := range fields {
			if string(value) == "null" && (strings.EqualFold(name, "max_parallel_executions") || strings.EqualFold(name, "max_calls_per_site")) {
				writeJSON(w, http.StatusBadRequest, errorResponse{Message: "limits must be integers"})
				return
			}
		}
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
		if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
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

func (h httpHandler) getActionSurface(w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID) {
	surface, err := h.service.DeriveActionSurface(r.Context(), deviceID, domain.ItemID(r.PathValue("item_id")))
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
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
		if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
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
		if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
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

type commandRequestRejection struct {
	Message string                               `json:"message"`
	Reason  domain.CommandRequestRejectionReason `json:"reason"`
}

func writeCommandError(w http.ResponseWriter, service *Service, err error) {
	var duplicate *UnfinishedDuplicateError
	if errors.As(err, &duplicate) {
		writeJSON(w, http.StatusConflict, struct {
			Message string        `json:"message"`
			Reason  string        `json:"reason"`
			TaskID  domain.TaskID `json:"task_id"`
		}{Message: duplicate.Error(), Reason: "unfinished_duplicate", TaskID: duplicate.TaskID})
		return
	}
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
	if errors.Is(err, ErrDeviceNotActive) || errors.Is(err, ErrDeviceScopeRefused) {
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
		ErrActionSurfaceMismatch,
		domain.ErrClaimTextTooLarge,
		ErrInvalidDigest,
		store.ErrActionNotOffered, store.ErrImmutableConflict,
		ErrInvalidSubmitTaskPayload, ErrInvalidStopTaskPayload, ErrInvalidCompleteTaskPayload, ErrInvalidDeleteTaskPayload, ErrInvalidOperatorCommandPayload,
		store.ErrTaskNotStarted, store.ErrTaskCompletionRecorded,
		store.ErrEnrollmentNotOnPool, domain.ErrRoutingPolicyAgentUnknown, ErrTaskLineSelectionUnserved,
		domain.ErrRoutingPolicyDrainFirstUnknown, domain.ErrRoutingPolicyEnrollmentUnknown,
		domain.ErrRoutingPolicyEnrollmentDisabled, domain.ErrRoutingPolicyEnrollmentUnserved,
		domain.ErrRoutingPolicyRoleUnbound,
		domain.ErrWorkflowPolicyProjectUnserved,
		ErrOperatorSettingUnavailable, ErrUsageOperationUnavailable,
		domain.ErrInvalidOperatorMessageText, domain.ErrInvalidOperatorMessageCommandID,
		ErrWriterMessageUnavailable, ErrNotACordonedWriter,
		domain.ErrEmptyID, domain.ErrEmptyField, domain.ErrInvalidAction, domain.ErrInvalidAnswerRoute,
		domain.ErrNonPositive, domain.ErrDigestsNotCanonical, domain.ErrDuplicate,
		domain.ErrPrerequisiteOwnIssue, domain.ErrPrerequisiteRepositoryUnbound,
		domain.ErrQuestionAnswerInvalid, domain.ErrQuestionAnswersIncomplete,
		domain.ErrQuestionAnswerOptionUnknown, domain.ErrQuestionAnswerNoteRequired,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func isCommandAuthorityRejection(err error) bool {
	for _, target := range []error{
		ErrDoctorUnavailable,
		ErrAlternateAgentNotQualified, ErrTaskNotParked,
		ErrTaskStopped,
		ErrRerunNeedsRevisedTrustProfile,
		ErrProposalSnoozed,
		ErrImagePolicyAdoptionStale,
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
		store.ErrPublicationCompleted,
		domain.ErrTransitionCommandMismatch,
		domain.ErrTransitionUnbacked,
		domain.ErrProjectNotReady,
		ErrIssueClaimed,
		ErrIssueClaimUnchecked,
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
