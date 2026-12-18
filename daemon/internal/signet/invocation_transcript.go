package signet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const transcriptClaimLabel = "agent-transcript"

type InvocationTranscriptAvailability string

const (
	InvocationTranscriptAvailable   InvocationTranscriptAvailability = "available"
	InvocationTranscriptUnavailable InvocationTranscriptAvailability = "unavailable"
	InvocationTranscriptLive        InvocationTranscriptAvailability = "live"
	InvocationTranscriptWithheld    InvocationTranscriptAvailability = "withheld"
)

var AllInvocationTranscriptAvailabilities = []InvocationTranscriptAvailability{
	InvocationTranscriptAvailable, InvocationTranscriptUnavailable,
	InvocationTranscriptLive, InvocationTranscriptWithheld,
}

func (a InvocationTranscriptAvailability) valid() bool {
	switch a {
	case InvocationTranscriptAvailable, InvocationTranscriptUnavailable,
		InvocationTranscriptLive, InvocationTranscriptWithheld:
		return true
	default:
		return false
	}
}

type InvocationTranscriptFormat string

const (
	InvocationTranscriptClaudeStreamJSON      InvocationTranscriptFormat = "claude_stream_json"
	InvocationTranscriptCodexJSONL            InvocationTranscriptFormat = "codex_jsonl"
	InvocationTranscriptACP                   InvocationTranscriptFormat = "acp"
	InvocationTranscriptAntigravityStreamJSON InvocationTranscriptFormat = "antigravity_stream_json"
)

var AllInvocationTranscriptFormats = []InvocationTranscriptFormat{
	InvocationTranscriptClaudeStreamJSON, InvocationTranscriptCodexJSONL,
	InvocationTranscriptACP, InvocationTranscriptAntigravityStreamJSON,
}

func (f InvocationTranscriptFormat) valid() bool {
	switch f {
	case InvocationTranscriptClaudeStreamJSON, InvocationTranscriptCodexJSONL,
		InvocationTranscriptACP, InvocationTranscriptAntigravityStreamJSON:
		return true
	default:
		return false
	}
}

type InvocationTranscript struct {
	RunID            domain.RunID                     `json:"run_id"`
	InvocationID     domain.InvocationID              `json:"invocation_id"`
	Availability     InvocationTranscriptAvailability `json:"availability"`
	Format           InvocationTranscriptFormat       `json:"format"`
	Transcript       *domain.AgentClaim               `json:"transcript"`
	Live             *LiveTranscript                  `json:"live"`
	Prompt           *string                          `json:"prompt"`
	OperatorMessages []domain.OperatorMessage         `json:"operator_messages"`
}

type LiveTranscript struct {
	Start             int64  `json:"start"`
	End               int64  `json:"end"`
	Records           []byte `json:"records"`
	OmittedBefore     bool   `json:"omitted_before"`
	UnreadableRecords int    `json:"unreadable_records"`
}

var ErrLiveTranscriptOffset = errors.New("live transcript offset is not a record boundary")

func (s *Service) GetInvocationTranscript(
	ctx context.Context, runID domain.RunID, invocationID domain.InvocationID, after int64, omitPrompt bool,
) (InvocationTranscript, error) {
	var claim *domain.AgentClaim
	var servedLive bool
	var format InvocationTranscriptFormat
	var messages []domain.OperatorMessage
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := visibleRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		var admittedRun domain.RunID
		var reviewer bool
		admittedRun, reviewer, format, err = admittedInvocation(ctx, tx, invocationID)
		if err != nil {
			return err
		}
		if admittedRun != runID {
			return fmt.Errorf("invocation %s is admitted for another run: %w", invocationID, store.ErrNotFound)
		}
		claims, err := tx.GetAgentClaims(ctx, invocationID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			if claim, err = transcriptClaim(invocationID, claims); err != nil {
				return err
			}
		}
		servedLive = reviewer || recordedWriter(run, invocationID)
		messages, err = tx.OperatorMessages(ctx, invocationID)
		return err
	})
	if err != nil {
		return InvocationTranscript{}, err
	}
	out := InvocationTranscript{
		RunID: runID, InvocationID: invocationID, Availability: InvocationTranscriptUnavailable,
		Format: format, OperatorMessages: messages,
	}
	if out.OperatorMessages == nil {
		out.OperatorMessages = []domain.OperatorMessage{}
	}
	if claim != nil && blobAvailability(s.blobs, claim.Digest) == domain.EvidenceAvailable {
		claim.Metadata.Availability = domain.EvidenceAvailable
		out.Availability, out.Transcript = InvocationTranscriptAvailable, claim
	}
	if claim == nil && servedLive {
		if out.Availability, out.Live, err = s.liveTranscript(ctx, invocationID, after); err != nil {
			return InvocationTranscript{}, err
		}
	}
	if omitPrompt {
		return out, nil
	}
	out.Prompt, err = s.invocationPrompt(ctx, invocationID)
	return out, err
}

func admittedInvocation(
	ctx context.Context, tx *store.ReadTx, id domain.InvocationID,
) (runID domain.RunID, reviewer bool, format InvocationTranscriptFormat, err error) {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err == nil {
		var harness domain.HarnessClientKind
		if admission.AgentBinding != nil {
			harness = admission.AgentBinding.HarnessClient
		}
		format, err = executionTranscriptFormat(id, harness)
		return admission.RunID, false, format, err
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", false, "", err
	}
	review, reviewErr := tx.GetReviewAdmission(ctx, id)
	if errors.Is(reviewErr, store.ErrNotFound) {
		return "", false, "", err
	}
	if reviewErr != nil {
		return "", false, "", reviewErr
	}
	format, err = reviewTranscriptFormat(id, review.AgentBinding.HarnessClient)
	return review.RunID, true, format, err
}

func executionTranscriptFormat(
	id domain.InvocationID, harness domain.HarnessClientKind,
) (InvocationTranscriptFormat, error) {
	switch harness {
	case "", domain.HarnessClientClaudeCode:
		return InvocationTranscriptClaudeStreamJSON, nil
	case domain.HarnessClientCodexCLI:
		return InvocationTranscriptCodexJSONL, nil
	case domain.HarnessClientAntigravityCLI:
		return InvocationTranscriptACP, nil
	}
	return "", fmt.Errorf("invocation %s admission records harness %q: %w",
		id, harness, domain.ErrInvalidHarnessClientKind)
}

func reviewTranscriptFormat(
	id domain.InvocationID, harness domain.HarnessClientKind,
) (InvocationTranscriptFormat, error) {
	switch harness {
	case "", domain.HarnessClientClaudeCode:
		return InvocationTranscriptClaudeStreamJSON, nil
	case domain.HarnessClientCodexCLI:
		return InvocationTranscriptCodexJSONL, nil
	case domain.HarnessClientAntigravityCLI:
		return InvocationTranscriptAntigravityStreamJSON, nil
	}
	return "", fmt.Errorf("review %s admission records harness %q: %w",
		id, harness, domain.ErrInvalidHarnessClientKind)
}

func recordedWriter(run domain.Run, id domain.InvocationID) bool {
	for _, stage := range run.Stages {
		if role, err := domain.CanonicalStageRole(stage.Name); err != nil || !liveWriterStage(role) {
			continue
		}
		for _, attempt := range stage.Attempts {
			if attempt.InvocationID == id {
				return liveWriterPurpose(attempt.Purpose)
			}
		}
	}
	return false
}

func liveWriterStage(role domain.StageName) bool {
	switch role {
	case domain.StageNameSpecification, domain.StageNameImplementation:
		return true
	case domain.StageNameReview, domain.StageNameVerification:
	}
	return false
}

func liveWriterPurpose(purpose *domain.AttemptPurpose) bool {
	if purpose == nil {
		return true
	}
	switch *purpose {
	case domain.AttemptPurposeFirstDraft, domain.AttemptPurposeResearchContinuation,
		domain.AttemptPurposeQuestionAnswer, domain.AttemptPurposeRevision, domain.AttemptPurposeRetry:
		return true
	case domain.AttemptPurposeDiscussionReply:
	}
	return false
}

func (s *Service) liveTranscript(
	ctx context.Context, id domain.InvocationID, after int64,
) (InvocationTranscriptAvailability, *LiveTranscript, error) {
	if s.liveTranscripts == nil {
		return InvocationTranscriptUnavailable, nil, nil
	}
	reader := s.liveTranscripts()
	if reader == nil {
		return InvocationTranscriptUnavailable, nil, nil
	}
	availability, live, err := reader.LiveTranscript(ctx, id, after)
	if err != nil {
		return "", nil, err
	}
	switch availability {
	case InvocationTranscriptLive:
		if live == nil {
			return "", nil, errors.New("live transcript reader answered live without records")
		}
		if live.Records == nil {
			live.Records = []byte{}
		}
		return availability, live, nil
	case InvocationTranscriptWithheld, InvocationTranscriptUnavailable:
		return availability, nil, nil
	case InvocationTranscriptAvailable:
	}
	return "", nil, fmt.Errorf("live transcript reader answered %q", availability)
}

func transcriptClaim(invocationID domain.InvocationID, claims []domain.AgentClaim) (*domain.AgentClaim, error) {
	var found *domain.AgentClaim
	for _, claim := range claims {
		if claim.Label != transcriptClaimLabel {
			continue
		}
		if claim.Provenance.ProducerInvocationID != invocationID ||
			claim.Provenance.SensitivityClass != domain.SensitivitySensitive ||
			claim.Provenance.HeadBinding != domain.HeadIndependent || claim.Text != nil {
			return nil, fmt.Errorf("transcript claim disagrees with invocation %s: %w",
				invocationID, domain.ErrParentKeyMismatch)
		}
		if found != nil {
			return nil, fmt.Errorf("invocation %s records more than one transcript claim: %w",
				invocationID, domain.ErrParentKeyMismatch)
		}
		found = &claim
	}
	return found, nil
}

func (s *Service) invocationPrompt(ctx context.Context, invocationID domain.InvocationID) (*string, error) {
	if s.invocationPrompts == nil {
		return nil, nil
	}
	reader := s.invocationPrompts()
	if reader == nil {
		return nil, nil
	}
	prompt, found, err := reader.InvocationPrompt(ctx, invocationID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		s.logger.Warn("serve invocation transcript without its prompt",
			"invocation_id", invocationID, "error", err)
		return nil, nil
	}
	if !found {
		return nil, nil
	}
	return &prompt, nil
}

func (h httpHandler) getInvocationTranscript(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	query := r.URL.Query()
	var after int64
	if raw, given := query["after"]; given {
		parsed, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || parsed < 0 || len(raw) > 1 {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: "after must be a non-negative integer"})
			return
		}
		after = parsed
	}
	var omitPrompt bool
	if raw, given := query["omit_prompt"]; given {
		if len(raw) != 1 || (raw[0] != "true" && raw[0] != "false") {
			writeJSON(w, http.StatusBadRequest, errorResponse{Message: "omit_prompt must be true or false"})
			return
		}
		omitPrompt = raw[0] == "true"
	}
	transcript, err := h.service.GetInvocationTranscript(r.Context(),
		domain.RunID(r.PathValue("run_id")), domain.InvocationID(r.PathValue("invocation_id")), after, omitPrompt)
	if errors.Is(err, ErrLiveTranscriptOffset) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "after is not a record boundary of the live transcript"})
		return
	}
	if err != nil {
		writeReadError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, transcript)
}
