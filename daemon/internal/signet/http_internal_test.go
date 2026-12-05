package signet

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

// TestWriteCommandErrorClassifiesAuthorityRejections pins the HTTP boundary
// for determinate recovery-decision rejections (issue #611, Codex round 6):
// each rolls its accepting transaction back with the item left open, so the
// client must receive an authoritative 400 (definitive no-effect, retry
// after repair) rather than a 500 it treats as possibly committed and
// replays. An unclassified error stays a 500 so a genuinely ambiguous
// failure keeps its pending slot.
func TestWriteCommandErrorClassifiesAuthorityRejections(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{
		ErrDoctorUnavailable,
		domain.ErrReviewConfigAdoptionIneffective,
		domain.ErrReviewConfigSupersessionInvalid,
		domain.ErrReviewConfigRecoveryBindingMissing,
		domain.ErrReviewConfigRecoveryBindingMismatch,
		domain.ErrReviewRecoveryBindingMissing,
		domain.ErrReviewRecoveryBindingMismatch,
		domain.ErrTransitionCommandMismatch,
		domain.ErrTransitionUnbacked,
	} {
		recorder := httptest.NewRecorder()
		writeCommandError(recorder, nil, fmt.Errorf("submit adopt: %w", sentinel))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%v -> %d, want %d", sentinel, recorder.Code, http.StatusBadRequest)
		}
		var body errorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Message == "" {
			t.Fatalf("%v body = %q, %v; want an error message", sentinel, recorder.Body.String(), err)
		}
	}
	recorder := httptest.NewRecorder()
	writeCommandError(recorder, nil, errors.New("disk unplugged"))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("ambiguous error -> %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
}

// TestWriteCommandErrorClassifiesUnavailableHooks: an operator hook the
// daemon has not bound refuses inside the command's transaction before any
// write, so its sentinels are a definite 400 with a message alone, matched
// through any wrapping, while an unclassified error stays an ambiguous 500.
func TestWriteCommandErrorClassifiesUnavailableHooks(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{ErrOperatorSettingUnavailable, ErrUsageOperationUnavailable} {
		recorder := httptest.NewRecorder()
		writeCommandError(recorder, nil, fmt.Errorf("submit command %q: %w", "command-1", fmt.Errorf("hook: %w", sentinel)))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%v -> %d, want %d", sentinel, recorder.Code, http.StatusBadRequest)
		}
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 || body["message"] == "" {
			t.Fatalf("%v body = %q, %v; want a message alone", sentinel, recorder.Body.String(), err)
		}
	}
	recorder := httptest.NewRecorder()
	writeCommandError(recorder, nil, errors.New("disk unplugged"))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("ambiguous error -> %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
}

// TestWriteCommandErrorClassifiesOversizedRequestChanges guards that an
// over-limit request_changes message, rejected by validateCommandContent
// before the write, is reported as a 400 rather than an ambiguous 500.
func TestWriteCommandErrorClassifiesOversizedRequestChanges(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writeCommandError(recorder, nil, fmt.Errorf("action %q message is too long: %w",
		domain.ActionRequestChanges, domain.ErrClaimTextTooLarge))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("oversized request_changes -> %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	var body errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Message == "" {
		t.Fatalf("body = %q, %v; want an error message", recorder.Body.String(), err)
	}
}

func TestWriteCommandErrorClassifiesInvalidAnswerRoute(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writeCommandError(recorder, nil, fmt.Errorf("submit answer: %w", domain.ErrInvalidAnswerRoute))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid answer route -> %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}

func TestNoOpProposalRevisionHTTPMappingIsAuthoritative(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writeCommandError(recorder, nil, fmt.Errorf("submit revision: %w", ErrInvalidProposalDecisionPayload))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("no-op proposal revision -> %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}

func TestCapabilityManifestDigestHTTPMapping(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"command_id":"command-capability","device_id":"device-1",
		"expected_entity_version":1,"expected_bindings":{},
		"payload":{"item_id":"item-1","action":"retry_with_capabilities",
		"item_version":1,"pr_head_sha":"","artifact_digests":[],
		"capability_manifest_digest":"sha256:capability"}}
	`)
	var request clientCommandRequest
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	var arm decisionPayloadRequest
	if err := json.Unmarshal(request.Payload, &arm); err != nil {
		t.Fatal(err)
	}
	if arm.CapabilityManifestDigest == nil ||
		*arm.CapabilityManifestDigest != "sha256:capability" {
		t.Fatalf("capability manifest digest = %v", arm.CapabilityManifestDigest)
	}
}

func TestCapabilityManifestSelectionHTTPMappingsAreAuthoritative(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{
		ErrInvalidCapabilityRetryDecisionPayload,
		ErrCapabilityManifestNotOffered,
	} {
		recorder := httptest.NewRecorder()
		writeCommandError(recorder, nil, fmt.Errorf("submit capability retry: %w", sentinel))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%v -> %d, want %d", sentinel, recorder.Code, http.StatusBadRequest)
		}
		var body errorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Message == "" {
			t.Fatalf("%v body = %q, %v; want an error message", sentinel, recorder.Body.String(), err)
		}
	}
}

func TestSnoozedProposalHTTPMappingsAreAuthoritative(t *testing.T) {
	t.Parallel()
	command := httptest.NewRecorder()
	writeCommandError(command, nil, fmt.Errorf("submit: %w", ErrProposalSnoozed))
	if command.Code != http.StatusBadRequest {
		t.Fatalf("snoozed command -> %d, want %d", command.Code, http.StatusBadRequest)
	}
	read := httptest.NewRecorder()
	writeReadError(read, fmt.Errorf("get: %w", ErrProposalSnoozed))
	if read.Code != http.StatusNotFound {
		t.Fatalf("snoozed read -> %d, want %d", read.Code, http.StatusNotFound)
	}
}

// TestQuestionAnswerRequestDecodesTheClientsForms: decision_index is
// required, option_label is a string, or null or absent for an answer in the
// note, and the strict decode refuses an unknown member. The absent form is
// the one the app's generated client sends for "Other answer".
func TestQuestionAnswerRequestDecodesTheClientsForms(t *testing.T) {
	t.Parallel()
	decode := func(raw string) (domain.QuestionAnswer, error) {
		var request questionAnswerRequest
		if err := strictjson.Decode([]byte(raw), &request, strictjson.RejectInvalidUTF8, 1<<10); err != nil {
			return domain.QuestionAnswer{}, err
		}
		return request.answer()
	}
	if answer, err := decode(`{"decision_index":1,"option_label":"SQLite"}`); err != nil ||
		answer.DecisionIndex != 1 || answer.OptionLabel == nil || *answer.OptionLabel != "SQLite" {
		t.Fatalf("labelled answer = %#v, %v", answer, err)
	}
	for _, raw := range []string{`{"decision_index":0,"option_label":null}`, `{"decision_index":0}`} {
		if answer, err := decode(raw); err != nil || answer.OptionLabel != nil {
			t.Fatalf("decode %s = %#v, %v; want an answer in the note", raw, answer, err)
		}
	}
	for _, raw := range []string{
		`{"option_label":"SQLite"}`,
		`{"decision_index":0,"option_label":3}`,
		`{"decision_index":0,"option_label":"SQLite","note":"x"}`,
	} {
		if answer, err := decode(raw); err == nil {
			t.Fatalf("decode %s = %#v, want an error", raw, answer)
		}
	}
}

func TestWriteCommandErrorClassifiesQuestionAnswerRefusals(t *testing.T) {
	t.Parallel()
	for _, refusal := range []error{
		domain.ErrQuestionAnswerInvalid, domain.ErrQuestionAnswersIncomplete,
		domain.ErrQuestionAnswerOptionUnknown, domain.ErrQuestionAnswerNoteRequired,
	} {
		recorder := httptest.NewRecorder()
		writeCommandError(recorder, nil, fmt.Errorf("submit answer: %w", refusal))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%v -> %d, want %d", refusal, recorder.Code, http.StatusBadRequest)
		}
	}
}

func TestWriteCommandErrorAnswersEachDefiniteRefusalWith400(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{
		ErrActionSurfaceMismatch,
		ErrInvalidDigest,
		store.ErrEnrollmentNotOnPool,
		domain.ErrRoutingPolicyAgentUnknown,
		ErrTaskLineSelectionUnserved,
		domain.ErrRoutingPolicyDrainFirstUnknown,
		domain.ErrRoutingPolicyEnrollmentUnknown,
		domain.ErrRoutingPolicyEnrollmentDisabled,
		domain.ErrRoutingPolicyEnrollmentUnserved,
		domain.ErrRoutingPolicyRoleUnbound,
		domain.ErrWorkflowPolicyProjectUnserved,
		domain.ErrInvalidOperatorMessageText,
		domain.ErrInvalidOperatorMessageCommandID,
		ErrWriterMessageUnavailable,
		ErrNotACordonedWriter,
		ErrAlternateAgentNotQualified,
		ErrTaskNotParked,
		ErrTaskStopped,
		ErrHostLossStale,
		domain.ErrProjectNotReady,
	} {
		t.Run(sentinel.Error(), func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			writeCommandError(recorder, nil, fmt.Errorf("submit command %q: %w", "command-1", sentinel))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("%v -> %d, want %d", sentinel, recorder.Code, http.StatusBadRequest)
			}
		})
	}
}
