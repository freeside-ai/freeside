package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func putArtifactIdempotent(ctx context.Context, tx *store.WriteTx, artifact domain.Artifact) error {
	existing, err := tx.GetArtifact(ctx, artifact.ID)
	if errors.Is(err, store.ErrNotFound) {
		return tx.PutArtifact(ctx, artifact)
	}
	if err != nil {
		return err
	}
	if existing.Digest != artifact.Digest {
		return fmt.Errorf("artifact %s digest %s, existing row %s: %w",
			artifact.ID, artifact.Digest, existing.Digest, store.ErrImmutableConflict)
	}
	return nil
}

const (
	KindOperatorFeedbackInvocationRequested = string(domain.OperatorFeedbackInvocationRequestedKind)
	operatorFeedbackRequestVersion          = domain.OperatorFeedbackInvocationIntentVersion
	operatorFeedbackInputVersion            = "freeside.operator-feedback-input/v1"
	specificationAnswerInputVersion         = "freeside.specification-answer-input/v1"
	operatorFeedbackInstruction             = "Use the operator feedback as recorded input. Preserve the existing candidate, apply the supplied patch when present, and return a complete revised candidate."
	operatorFeedbackMarkerQuarantinePrefix  = "operator-feedback-marker-quarantined-"
	operatorFeedbackQuarantineUnreadable    = "A stored operator-feedback marker could not be authenticated. The run is held out of the feedback lane, and resumes by itself once the marker reconstructs again."
)

var errOperatorFeedbackMarkerUnreadable = errors.New("operator-feedback marker unreadable")

type operatorFeedbackRequest = domain.OperatorFeedbackInvocationIntent

type operatorFeedbackInput struct {
	Version              string                     `json:"version"`
	RunID                domain.RunID               `json:"run_id"`
	Action               domain.Action              `json:"action"`
	Feedback             string                     `json:"feedback"`
	Instruction          string                     `json:"instruction"`
	BaseSHA              string                     `json:"base_sha,omitempty"`
	HeadSHA              string                     `json:"head_sha,omitempty"`
	CandidatePatchBase64 []byte                     `json:"candidate_patch_base64,omitempty"`
	Question             *domain.AgentQuestionFacts `json:"question,omitempty"`
}

func newOperatorFeedbackInput(
	runID domain.RunID,
	command domain.Command,
	base, head string,
	patch []byte,
	question *domain.AgentQuestionFacts,
) operatorFeedbackInput {
	return operatorFeedbackInput{
		Version: operatorFeedbackInputVersion, RunID: runID, Action: command.Action,
		Feedback: strings.TrimSpace(command.Message), Instruction: operatorFeedbackInstruction,
		BaseSHA: base, HeadSHA: head, CandidatePatchBase64: patch, Question: question,
	}
}

type specificationAnswerInput struct {
	Version  string                    `json:"version"`
	Question domain.AgentQuestionFacts `json:"question"`
	Answer   string                    `json:"answer"`
}

func newSpecificationAnswerInput(
	item domain.AttentionItem, command domain.Command,
) (specificationAnswerInput, error) {
	if item.AgentQuestion == nil || command.Action != domain.ActionAnswerAndRetry {
		return specificationAnswerInput{}, domain.ErrParentKeyMismatch
	}
	return specificationAnswerInput{
		Version:  specificationAnswerInputVersion,
		Question: *item.AgentQuestion,
		Answer:   strings.TrimSpace(command.Message),
	}, nil
}

func operatorFeedbackInvocationID(commandID string) domain.InvocationID {
	return domain.OperatorFeedbackInvocationID(commandID)
}

func operatorFeedbackStageID(invocationID domain.InvocationID) domain.StageID {
	return domain.StageID("operator-feedback-" + string(invocationID))
}

func operatorFeedbackArtifactID(commandID string) domain.ArtifactID {
	return domain.ArtifactID("operator-feedback-" + commandID)
}

func operatorFeedbackUndeliverableItemID(commandID string) domain.ItemID {
	return domain.ItemID("operator-feedback-undeliverable-" + commandID)
}

func operatorFeedbackInputIDs(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	root domain.AgentInvocation,
	source domain.InvocationID,
	current domain.ArtifactID,
) ([]domain.ArtifactID, error) {
	stage, found := productionStageForInvocation(run, source)
	if !found || len(root.InputIDs) != 1 {
		return nil, domain.ErrParentKeyMismatch
	}
	var admittedInput domain.Digest
	if source != root.ID {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, source)
		if err != nil {
			return nil, err
		}
		if admission.RunID != run.ID || admission.StageID != stage.ID ||
			admission.AttemptID != attemptIDFor(source) {
			return nil, domain.ErrParentKeyMismatch
		}
		admittedInput = admission.InputDigest
	}
	invocation, err := tx.GetAgentInvocation(ctx, source)
	if err != nil {
		return nil, err
	}
	if invocation.ConversationID != nil || invocation.ThroughSequence != 0 ||
		len(invocation.InputIDs) == 0 || invocation.InputIDs[0] != root.InputIDs[0] {
		return nil, domain.ErrParentKeyMismatch
	}
	if source != root.ID {
		inputDigest, err := invocation.ComputeInputDigest()
		if err != nil || inputDigest != admittedInput {
			return nil, errors.Join(err, domain.ErrParentKeyMismatch)
		}
	}
	return append(slices.Clone(invocation.InputIDs), current), nil
}

func encodeOperatorFeedbackRequest(request operatorFeedbackRequest) ([]byte, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(request)
}

func decodeOperatorFeedbackRequest(entry store.QueueEntry) (operatorFeedbackRequest, error) {
	if entry.Kind != KindOperatorFeedbackInvocationRequested {
		return operatorFeedbackRequest{}, errors.Join(
			errOperatorFeedbackMarkerUnreadable, domain.ErrParentKeyMismatch)
	}
	request, err := domain.DecodeOperatorFeedbackInvocationIntent(entry.Payload)
	if err != nil {
		return operatorFeedbackRequest{}, errors.Join(errOperatorFeedbackMarkerUnreadable, err)
	}
	if entry.IdempotencyKey != string(request.InvocationID) {
		return operatorFeedbackRequest{}, errors.Join(
			errOperatorFeedbackMarkerUnreadable, domain.ErrParentKeyMismatch)
	}
	return request, nil
}

func OperatorFeedbackInvocationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	if _, err := decodeOperatorFeedbackRequest(entry); err != nil {
		return nil, err
	}
	return nil, nil
}

func findOperatorFeedbackStage(run domain.Run, invocationID domain.InvocationID) (domain.Stage, bool) {
	want := operatorFeedbackStageID(invocationID)
	for _, stage := range run.Stages {
		if stage.ID == want && stage.Name == productionStageName {
			return stage, true
		}
	}
	return domain.Stage{}, false
}

func operatorFeedbackCommandMatchesItem(command domain.Command, item domain.AttentionItem) bool {
	return command.ItemID == item.ID && command.ItemVersion+1 == item.ItemVersion &&
		command.PRHeadSHA == item.PRHeadSHA &&
		slices.Equal(command.ArtifactDigests, item.ArtifactDigests) &&
		item.Status == domain.StatusSuperseded && item.DecidedAt != nil
}

func feedbackSourceInvocation(
	item domain.AttentionItem,
	accept func(domain.InvocationID) bool,
) (domain.InvocationID, error) {
	if item.Type == domain.AttentionAgentQuestion {
		if item.AgentQuestion == nil || !accept(item.AgentQuestion.InvocationID) {
			return "", domain.ErrParentKeyMismatch
		}
		return item.AgentQuestion.InvocationID, nil
	}
	seen := map[domain.InvocationID]struct{}{}
	for _, claim := range item.AgentClaims {
		id := claim.Provenance.ProducerInvocationID
		if accept(id) {
			seen[id] = struct{}{}
		}
	}
	if len(seen) != 1 {
		return "", domain.ErrParentKeyMismatch
	}
	for id := range seen {
		return id, nil
	}
	return "", domain.ErrParentKeyMismatch
}

func specificationSourceInvocation(item domain.AttentionItem, run domain.Run) (domain.InvocationID, error) {
	stage, ok := findSpecificationStage(run)
	if !ok {
		return "", domain.ErrParentKeyMismatch
	}
	return feedbackSourceInvocation(item, func(id domain.InvocationID) bool {
		for _, attempt := range stage.Attempts {
			if attempt.InvocationID == id {
				return true
			}
		}
		return false
	})
}

func implementationSourceInvocation(item domain.AttentionItem, run domain.Run) (domain.InvocationID, error) {
	return feedbackSourceInvocation(item, func(id domain.InvocationID) bool {
		_, ok := productionStageForInvocation(run, id)
		return ok
	})
}

func requireUnchangedFeedbackItem(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem,
) (domain.AttentionItem, error) {
	if _, err := tx.GetAttentionItem(ctx, item.ID); err != nil {
		return domain.AttentionItem{}, err
	}
	record, err := tx.GetAttentionItemRecord(ctx, item.ID)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	item.Timing = record.Timing
	if !reflect.DeepEqual(record, item) {
		return domain.AttentionItem{}, domain.ErrParentKeyMismatch
	}
	return record, nil
}

func (e *Engine) reconcileOperatorFeedback(ctx context.Context) (int, error) {
	return e.reconcileOperatorFeedbackActions(ctx, domain.ActionAnswerAndRetry)
}

func (e *Engine) reconcileOperatorFeedbackActions(
	ctx context.Context, actions ...domain.Action,
) (int, error) {
	var selected []domain.Command
	closedRuns := make(map[domain.RunID]struct{})
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		closures, err := tx.ListTaskWorkflowClosures(ctx)
		if err != nil {
			return err
		}
		for _, closure := range closures {
			for _, runID := range closure.RunIDs {
				closedRuns[runID] = struct{}{}
			}
		}
		selected, err = tx.ListCommandsForActions(ctx, actions...)
		return err
	}); err != nil {
		return 0, err
	}
	created := 0
	var joined error
	seen := make(map[domain.ItemID]struct{}, len(selected))
	for _, selectedCommand := range selected {
		if _, duplicate := seen[selectedCommand.ItemID]; duplicate {
			continue
		}
		seen[selectedCommand.ItemID] = struct{}{}
		var item domain.AttentionItem
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			item, err = tx.GetAttentionItemRecord(ctx, selectedCommand.ItemID)
			return err
		}); err != nil {
			joined = errors.Join(joined, fmt.Errorf(
				"operator feedback command %q: %w", selectedCommand.CommandID, err))
			continue
		}
		if item.AgentQuestion != nil && item.AgentQuestion.ScopeConflict != nil {
			continue
		}
		if item.Status != domain.StatusSuperseded || item.Subject.RunID == nil {
			continue
		}
		if _, closed := closedRuns[*item.Subject.RunID]; closed {
			continue
		}
		commands, err := e.commandsForOperatorFeedback(ctx, item)
		if err != nil {
			joined = errors.Join(joined, fmt.Errorf("operator feedback item %q: %w", item.ID, err))
			continue
		}
		commands = slices.DeleteFunc(commands, func(command domain.Command) bool {
			return !operatorFeedbackCommandMatchesItem(command, item) ||
				(command.Action != domain.ActionAnswerAndRetry && command.Action != domain.ActionReturnToAgent)
		})
		if len(commands) == 0 {
			continue
		}
		if len(commands) != 1 {
			joined = errors.Join(joined, fmt.Errorf(
				"operator feedback item %q has %d matching commands: %w",
				item.ID, len(commands), domain.ErrParentKeyMismatch))
			continue
		}
		command := commands[0]
		if item.Type == domain.AttentionAgentQuestion {
			var run domain.Run
			if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				run, err = tx.GetRun(ctx, *item.Subject.RunID)
				return err
			}); err != nil {
				joined = errors.Join(joined, fmt.Errorf(
					"operator feedback command %q: %w", command.CommandID, err))
				continue
			}
			if owned, err := e.ownsSpecificationRun(ctx, run); err != nil {
				joined = errors.Join(joined, fmt.Errorf(
					"operator feedback command %q: %w", command.CommandID, err))
				continue
			} else if owned {
				made, err := e.enqueueSpecificationAnswer(ctx, run, item, command)
				created += boolCount(made)
				if err != nil {
					joined = errors.Join(joined, fmt.Errorf(
						"operator feedback command %q: %w", command.CommandID, err))
				}
				continue
			}
			switch {
			case command.AnswerRoute != nil && *command.AnswerRoute == domain.AnswerRouteReviseSpecification:
				made, err := e.enqueueSpecificationRevisionCampaign(ctx, run, item, command)
				created += boolCount(made)
				if err != nil {
					joined = errors.Join(joined, fmt.Errorf(
						"operator feedback command %q: %w", command.CommandID, err))
				}
				continue
			case command.AnswerRoute != nil && *command.AnswerRoute == domain.AnswerRouteRetryImplementation:
			default:
				joined = errors.Join(joined, fmt.Errorf(
					"operator feedback command %q has no implementation answer route: %w",
					command.CommandID, domain.ErrParentKeyMismatch))
				continue
			}
		}
		made, err := e.enqueueImplementationFeedback(ctx, item, command)
		created += boolCount(made)
		if err != nil {
			joined = errors.Join(joined, fmt.Errorf(
				"operator feedback command %q: %w", command.CommandID, err))
		}
	}
	return created, joined
}

func (w *productionPublicationWorkflow) reconcileOperatorFeedback(ctx context.Context) (int, error) {
	e := &Engine{
		store: w.store, signet: w.signet, productionPublication: w,
		productionDeliveryValidator: w.validateDelivery,
		admission:                   w.feedbackAdmission,
	}
	created, err := e.reconcileOperatorFeedbackActions(ctx, domain.ActionReturnToAgent)
	if err != nil {
		return created, err
	}
	retried, err := e.reconcileOperatorFeedbackRetries(ctx)
	return created + retried, err
}

func (e *Engine) commandsForOperatorFeedback(
	ctx context.Context, item domain.AttentionItem,
) ([]domain.Command, error) {
	var commands []domain.Command
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		commands, err = tx.ListCommandsForItem(ctx, item.ID)
		return err
	})
	return commands, err
}

func (e *Engine) enqueueSpecificationAnswer(
	ctx context.Context, run domain.Run, item domain.AttentionItem, command domain.Command,
) (bool, error) {
	if e.specification == nil || !operatorFeedbackCommandMatchesItem(command, item) ||
		command.Action != domain.ActionAnswerAndRetry || strings.TrimSpace(command.Message) == "" {
		return false, domain.ErrParentKeyMismatch
	}
	source, err := specificationSourceInvocation(item, run)
	if err != nil {
		return false, err
	}
	var entry store.QueueEntry
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(ctx, string(source))
		return err
	}); err != nil {
		return false, err
	}
	request, binding, err := e.loadSpecificationBinding(ctx, entry)
	if err != nil || binding.run.ID != run.ID {
		return false, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	var resolved domain.ResolvedPolicy
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		resolved, err = tx.GetResolvedPolicy(ctx, run.ID)
		return err
	}); err != nil {
		return false, err
	}
	settings, err := specify.ParsePolicy(resolved)
	if err != nil {
		return false, err
	}
	if request.specifierCalls() >= settings.MaxIterations {
		return false, e.recordSpecificationRevisionFailure(ctx, run, request,
			domain.InterpretationFailureIterationsExhausted, ErrSpecificationIterationsExhausted.Error())
	}
	feedbackInput, err := newSpecificationAnswerInput(item, command)
	if err != nil {
		return false, err
	}
	feedbackBody, err := json.Marshal(feedbackInput)
	if err != nil {
		return false, err
	}
	digest := domain.Digest(contentaddr.Sum(feedbackBody))
	if _, err := e.specification.blobs.Put(digest, bytes.NewReader(feedbackBody)); err != nil {
		return false, err
	}
	feedbackID := domain.ArtifactID("answer-" + command.CommandID)
	feedback, err := domain.NewArtifact(domain.ArtifactInput{
		ID: feedbackID, Type: domain.ArtifactKindResearch, Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: source,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(feedbackBody)),
			CreatedAt: e.specification.now().UTC(), Source: domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, nil)
	if err != nil {
		return false, err
	}
	next := nextSpecificationAnswerRequest(request, feedbackID)
	payload, err := encodeSpecificationRequest(next)
	if err != nil {
		return false, err
	}
	invocation, err := domain.NewAgentInvocation(next.InvocationID, next.InputArtifactIDs, nil, 0)
	if err != nil {
		return false, err
	}
	if err := e.validateProspectiveDelivery(ctx, run, invocation,
		e.specification.promptPackage, true, map[domain.ArtifactID]domain.Artifact{feedback.ID: feedback}); err != nil {
		if errors.Is(err, ErrSpecificationInputUndeliverable) {
			return false, e.recordSpecificationRevisionFailure(ctx, run, request,
				domain.InterpretationFailureInputUndeliverable, err.Error())
		}
		return false, err
	}
	if err := runDurableTransitionHook(e.specification.transitionHook,
		DurableTransitionSpecificationAnswer, DurableTransitionBefore); err != nil {
		return false, err
	}
	inserted := false
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, run.ID); err != nil {
			return err
		}
		current, err := requireUnchangedFeedbackItem(ctx, &tx.ReadTx, item)
		if err != nil {
			return err
		}
		stored, err := tx.GetCommand(ctx, command.CommandID)
		if err != nil || !reflect.DeepEqual(stored, command) ||
			!operatorFeedbackCommandMatchesItem(stored, current) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		if err := putArtifactIdempotent(ctx, tx, feedback); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
			return err
		}
		queued, made, err := tx.EnqueueOutbox(
			ctx, string(next.InvocationID), KindSpecificationInvocationRequested, payload)
		if err != nil {
			return err
		}
		if !made && (queued.Kind != KindSpecificationInvocationRequested || !bytes.Equal(queued.Payload, payload)) {
			return domain.ErrImmutableTransition
		}
		inserted = made
		if !made {
			return errReplay
		}
		return nil
	})
	if errors.Is(err, errReplay) || workflowAdvancementFenced(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := runDurableTransitionHook(e.specification.transitionHook,
		DurableTransitionSpecificationAnswer, DurableTransitionAfter); err != nil {
		return false, err
	}
	return inserted, nil
}

func (e *Engine) enqueueSpecificationRevisionCampaign(
	ctx context.Context, blockedRun domain.Run, item domain.AttentionItem, command domain.Command,
) (bool, error) {
	if e.specification == nil || item.AgentQuestion == nil ||
		item.AgentQuestion.Stage != domain.StageNameImplementation ||
		!operatorFeedbackCommandMatchesItem(command, item) ||
		command.Action != domain.ActionAnswerAndRetry || command.AnswerRoute == nil ||
		*command.AnswerRoute != domain.AnswerRouteReviseSpecification ||
		item.Subject.RunID == nil || *item.Subject.RunID != blockedRun.ID {
		return false, domain.ErrParentKeyMismatch
	}
	answer := strings.TrimSpace(command.Message)
	if answer == "" {
		return false, domain.ErrParentKeyMismatch
	}
	if parked, err := e.operatorFeedbackUndeliverableRecorded(ctx, item, command); err != nil || parked {
		return false, err
	}
	newImplRunID := derivedRevisionImplementationRunID(command.CommandID)
	newSpecRunID, err := SpecificationRunIDForImplementation(newImplRunID)
	if err != nil {
		return false, err
	}
	newCampaignID, err := ProductionCampaignIDForImplementation(newImplRunID)
	if err != nil {
		return false, err
	}
	feedbackBody := specificationRevisionFeedbackBody(*item.AgentQuestion, answer)
	if len(feedbackBody) > domain.MaxSpecRevisionCommentBytes {
		return false, fmt.Errorf(
			"specification revision feedback exceeds the comment bound: %w", domain.ErrParentKeyMismatch)
	}
	feedbackDigest := domain.Digest(contentaddr.Sum([]byte(feedbackBody)))
	feedbackID := domain.SpecificationFeedbackArtifactID(command.CommandID)
	feedback, err := domain.NewArtifact(domain.ArtifactInput{
		ID: feedbackID, Type: domain.ArtifactKindResearch, Digest: feedbackDigest,
		Provenance: domain.Provenance{
			ProducerClass:        domain.ProducerDaemon,
			ProducerInvocationID: specificationInvocationID(newSpecRunID, 2),
			HeadBinding:          domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaTextPlain, SizeBytes: int64(len(feedbackBody)),
			CreatedAt: e.specification.now().UTC(), Source: domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, nil)
	if err != nil {
		return false, err
	}
	if _, err := e.specification.blobs.Put(feedbackDigest, strings.NewReader(feedbackBody)); err != nil {
		return false, err
	}
	inserted := false
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		currentItem, err := requireUnchangedFeedbackItem(ctx, &tx.ReadTx, item)
		if err != nil {
			return err
		}
		storedCommand, err := tx.GetCommand(ctx, command.CommandID)
		if err != nil || !reflect.DeepEqual(storedCommand, command) ||
			!operatorFeedbackCommandMatchesItem(storedCommand, currentItem) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		var (
			parentRun      domain.Run
			parentPolicy   domain.ResolvedPolicy
			blockedRequest specificationRequest
			sourceArtifact domain.Artifact
			policyArtifact domain.Artifact
		)
		if err := loadReattemptInputs(ctx, tx, blockedRun.ID, &parentRun, &parentPolicy,
			&blockedRequest, &sourceArtifact, &policyArtifact); err != nil {
			return err
		}
		if parentRun.TaskID == "" {
			return fmt.Errorf("blocked run %q carries no task: %w", blockedRun.ID, domain.ErrParentKeyMismatch)
		}
		blockedInvocation, err := tx.GetAgentInvocation(ctx, productionInvocationID(blockedRun.ID))
		if err != nil {
			return err
		}
		if len(blockedInvocation.InputIDs) == 0 {
			return domain.ErrParentKeyMismatch
		}
		priorSpecID := blockedInvocation.InputIDs[0]
		newSpecPolicy, err := domain.NewResolvedPolicy(newSpecRunID, parentPolicy.Keys)
		if err != nil {
			return err
		}
		spec := SpecificationRunSpec{
			SpecificationRunID: newSpecRunID, ImplementationRunID: newImplRunID,
			ProjectID: parentRun.ProjectID, SourceArtifactID: blockedRequest.InputArtifactIDs[0],
			PolicyArtifactID: blockedRequest.PolicyArtifactID, ResolvedPolicy: newSpecPolicy,
			Publication: blockedRequest.Publication, PublicationDigest: blockedRequest.PublicationDigest,
			WorkUnit:   cloneSpecificationWorkUnit(blockedRequest.WorkUnit),
			CampaignID: newCampaignID, AttemptNumber: 1,
		}
		seed := specificationRunSeed{
			taskID: parentRun.TaskID, priorSpecArtifactID: priorSpecID,
			feedbackArtifactIDs: []domain.ArtifactID{feedbackID}, startIteration: 2,
			revisesRunID: blockedRun.ID, revisionCommandID: command.CommandID,
		}
		request, _ := specificationFirstRequest(spec, &seed)
		payload, err := encodeSpecificationRequest(request)
		if err != nil {
			return err
		}
		invocation, err := domain.NewAgentInvocation(request.InvocationID, request.InputArtifactIDs, nil, 0)
		if err != nil {
			return err
		}
		_, artErr := tx.GetArtifact(ctx, feedback.ID)
		if artErr != nil && !errors.Is(artErr, store.ErrNotFound) {
			return artErr
		}
		artifactCreated := errors.Is(artErr, store.ErrNotFound)
		if err := putArtifactIdempotent(ctx, tx, feedback); err != nil {
			return err
		}
		_, getErr := tx.GetRun(ctx, newSpecRunID)
		existed := getErr == nil
		if getErr != nil && !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}
		if !existed {
			if err := tx.RequireRunWorkflowOpen(ctx, blockedRun.ID); err != nil {
				return err
			}
			task, err := tx.GetTask(ctx, parentRun.TaskID)
			if err != nil {
				return err
			}
			if taskStartAbandoned(task) {
				return store.ErrTaskWorkflowClosed
			}
		}
		if _, err := submitSpecificationRunTx(ctx, tx, spec, request, invocation, payload, &seed); err != nil {
			return err
		}
		inserted = !existed
		if !artifactCreated && existed {
			return errReplay
		}
		return nil
	})
	if errors.Is(err, errReplay) || errors.Is(err, store.ErrTaskWorkflowClosed) {
		return false, nil
	}
	if errors.Is(err, domain.ErrClaimTextTooLarge) {
		return e.recordSpecificationRevisionUndeliverable(ctx, item, command)
	}
	if err != nil {
		return false, err
	}
	return inserted, nil
}

func taskStartAbandoned(task domain.Task) bool {
	start := task.CurrentStart()
	return start != nil && slices.ContainsFunc(task.LifecycleFacts, func(fact domain.TaskLifecycleFact) bool {
		return fact.Kind == domain.TaskLifecycleAbandoned && fact.SourceID == domain.AbandonSourceID(*start)
	})
}

func (e *Engine) recordSpecificationRevisionUndeliverable(
	ctx context.Context, source domain.AttentionItem, command domain.Command,
) (bool, error) {
	if e.productionPublication == nil || !operatorFeedbackCommandMatchesItem(command, source) ||
		source.Subject.RunID == nil {
		return false, domain.ErrParentKeyMismatch
	}
	return e.recordOperatorFeedbackFailure(ctx, source, command,
		"The revised specification request exceeds the specification contract size "+
			"limit, so a revision campaign cannot be started from this answer.")
}

func (e *Engine) enqueueImplementationFeedback(
	ctx context.Context, item domain.AttentionItem, command domain.Command,
) (bool, error) {
	if e.productionPublication == nil || !operatorFeedbackCommandMatchesItem(command, item) ||
		strings.TrimSpace(command.Message) == "" || item.Subject.RunID == nil {
		return false, domain.ErrParentKeyMismatch
	}
	parked, err := e.operatorFeedbackUndeliverableRecorded(ctx, item, command)
	if err != nil || parked {
		return false, err
	}
	recorded, err := e.operatorFeedbackInvocationRecorded(ctx, item, command)
	if err != nil || recorded {
		return false, err
	}
	runID := *item.Subject.RunID
	var (
		run        domain.Run
		root       domain.AgentInvocation
		source     domain.InvocationID
		task       *productionPublicationTask
		base, head string
	)
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		root, err = tx.GetAgentInvocation(ctx, productionInvocationID(runID))
		if err != nil {
			return err
		}
		if command.Action == domain.ActionReturnToAgent {
			entry, err := productionTaskForReadyItem(ctx, tx, runID, item.ID)
			if err != nil {
				return err
			}
			decoded, err := decodeProductionPublicationTask(entry)
			if err != nil || !entry.Dispatched() || decoded.HeadSHA != item.PRHeadSHA ||
				decoded.reentersInPlace() {
				return errors.Join(err, domain.ErrParentKeyMismatch)
			}
			task = &decoded
			source, base, head = decoded.ProducingInvocationID, decoded.Replay.ObservedBaseSHA, decoded.HeadSHA
			return nil
		}
		source, err = implementationSourceInvocation(item, run)
		return err
	})
	if err != nil || len(root.InputIDs) != 1 {
		return false, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	patch := []byte(nil)
	if task != nil {
		patch, err = e.productionPublication.operatorFeedbackPatch(ctx, *task)
		if errors.Is(err, errAdmittedTrustProfileUnreadable) {
			return e.recordOperatorFeedbackUndeliverable(ctx, item, command)
		}
		if err != nil {
			return false, err
		}
	}
	return e.persistImplementationFeedback(
		ctx, item, command, run, root, source, base, head, patch,
	)
}

const closureReturnedToAgentReason = "Superseded because the pull request was returned to the agent."

func (e *Engine) persistImplementationFeedback(
	ctx context.Context,
	item domain.AttentionItem,
	command domain.Command,
	run domain.Run,
	root domain.AgentInvocation,
	source domain.InvocationID,
	base, head string,
	patch []byte,
) (bool, error) {
	runID := run.ID
	if !operatorFeedbackCommandMatchesItem(command, item) || item.Subject.RunID == nil ||
		*item.Subject.RunID != runID || item.ProjectID != run.ProjectID {
		return false, domain.ErrParentKeyMismatch
	}
	var inputIDs []domain.ArtifactID
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		inputIDs, err = operatorFeedbackInputIDs(
			ctx, tx, run, root, source, operatorFeedbackArtifactID(command.CommandID),
		)
		return err
	}); err != nil {
		return false, err
	}
	input := newOperatorFeedbackInput(runID, command, base, head, patch, item.AgentQuestion)
	body, err := json.Marshal(input)
	if err != nil {
		return false, err
	}
	if int64(len(body)) > exec.ProductionMaxInputBytes {
		return e.recordOperatorFeedbackUndeliverable(ctx, item, command)
	}
	digest := domain.Digest(contentaddr.Sum(body))
	request := operatorFeedbackRequest{
		Version: operatorFeedbackRequestVersion, InvocationID: operatorFeedbackInvocationID(command.CommandID),
		RunID: runID, CommandID: command.CommandID, ItemID: item.ID,
		SourceInvocationID: source, InputArtifactID: operatorFeedbackArtifactID(command.CommandID),
		InputArtifactDigest: digest, BaseSHA: base, HeadSHA: head,
	}
	request.StageID = operatorFeedbackStageID(request.InvocationID)
	payload, err := encodeOperatorFeedbackRequest(request)
	if err != nil {
		return false, err
	}
	provenance := domain.Provenance{
		ProducerClass: domain.ProducerDaemon, ProducerInvocationID: source,
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
	if command.Action == domain.ActionReturnToAgent {
		provenance.HeadBinding = domain.HeadBound
		provenance.SourceHeadSHA = head
	}
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: request.InputArtifactID, Type: domain.ArtifactKindEvidence, Digest: digest,
		Provenance: provenance,
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(body)),
			CreatedAt: e.productionPublication.now().UTC(), Source: domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, e.productionPublication.operatorRecipes)
	if err != nil {
		return false, err
	}
	invocation, err := domain.NewAgentInvocation(
		request.InvocationID, inputIDs, nil, 0)
	if err != nil {
		return false, err
	}
	if _, err := e.productionPublication.artifacts.Put(digest, bytes.NewReader(body)); err != nil {
		return false, err
	}
	if err := e.validateOperatorFeedbackDelivery(ctx, run, invocation, artifact); err != nil {
		if errors.Is(err, ErrProductionInputUndeliverable) {
			return e.recordOperatorFeedbackUndeliverable(ctx, item, command)
		}
		return false, err
	}
	stage := domain.Stage{ID: request.StageID, RunID: runID, Name: productionStageName}
	if err := runDurableTransitionHook(e.productionPublication.transitionHook,
		DurableTransitionOperatorFeedback, DurableTransitionBefore); err != nil {
		return false, err
	}
	inserted := false
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, runID); err != nil {
			return err
		}
		current, err := requireUnchangedFeedbackItem(ctx, &tx.ReadTx, item)
		if err != nil {
			return err
		}
		stored, err := tx.GetCommand(ctx, command.CommandID)
		if err != nil || !reflect.DeepEqual(stored, command) ||
			!operatorFeedbackCommandMatchesItem(stored, current) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		currentRun, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		if existing, found := findOperatorFeedbackStage(currentRun, request.InvocationID); found {
			if existing.ID != stage.ID {
				return domain.ErrParentKeyMismatch
			}
		} else {
			currentRun.Stages = append(currentRun.Stages, stage)
			if err := tx.PutRun(ctx, currentRun); err != nil {
				return err
			}
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
			return err
		}
		queued, made, err := tx.EnqueueOutbox(
			ctx, string(request.InvocationID), KindOperatorFeedbackInvocationRequested, payload)
		if err != nil {
			return err
		}
		if !made && (queued.Kind != KindOperatorFeedbackInvocationRequested || !bytes.Equal(queued.Payload, payload)) {
			return domain.ErrImmutableTransition
		}
		inserted = made
		if !made {
			return errReplay
		}
		if command.Action == domain.ActionReturnToAgent {
			if _, err := tx.RetireOpenClosureProposals(ctx, runID,
				closureReturnedToAgentReason, e.productionPublication.now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errReplay) || workflowAdvancementFenced(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := runDurableTransitionHook(e.productionPublication.transitionHook,
		DurableTransitionOperatorFeedback, DurableTransitionAfter); err != nil {
		return false, err
	}
	return inserted, nil
}

func (e *Engine) validateOperatorFeedbackDelivery(
	ctx context.Context, run domain.Run, invocation domain.AgentInvocation, artifact domain.Artifact,
) error {
	if e.productionDeliveryValidator == nil {
		return nil
	}
	inputDigest, err := invocation.ComputeInputDigest()
	if err != nil {
		return err
	}
	snapshot, err := e.stageInputSnapshotWithArtifacts(
		ctx, invocationBinding{run: run, invocation: invocation}, inputDigest,
		e.productionPublication.remediationPromptPackage, false, true,
		map[domain.ArtifactID]domain.Artifact{artifact.ID: artifact},
	)
	if errors.Is(err, errOperatorInputsUndeliverable) {
		return errors.Join(ErrProductionInputUndeliverable, err)
	}
	if err != nil {
		return err
	}
	return e.productionDeliveryValidator(ctx, exec.StartSpec{
		InputDigest: inputDigest, SpecDigest: run.SpecDigest,
		PolicyDigest: run.PolicyDigest, StageInputs: &snapshot,
	})
}

func (e *Engine) operatorFeedbackUndeliverableRecorded(
	ctx context.Context, source domain.AttentionItem, command domain.Command,
) (bool, error) {
	itemID := operatorFeedbackUndeliverableItemID(command.CommandID)
	recorded := false
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := verifyOperatorFeedbackUndeliverableItem(item, source, command); err != nil {
			return err
		}
		recorded = true
		return nil
	}); err != nil {
		return false, err
	}
	return recorded, nil
}

func (e *Engine) operatorFeedbackInvocationRecorded(
	ctx context.Context, item domain.AttentionItem, command domain.Command,
) (bool, error) {
	if item.Subject.RunID == nil {
		return false, domain.ErrParentKeyMismatch
	}
	invocationID := operatorFeedbackInvocationID(command.CommandID)
	recorded := false
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, string(invocationID))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		request, _, err := authenticateOperatorFeedbackTransition(
			ctx, tx, entry, *item.Subject.RunID, operatorFeedbackStageID(invocationID),
		)
		if err != nil || request.CommandID != command.CommandID || request.ItemID != item.ID {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		recorded = true
		return nil
	})
	return recorded, err
}

func (e *Engine) recordOperatorFeedbackUndeliverable(
	ctx context.Context, source domain.AttentionItem, command domain.Command,
) (bool, error) {
	if e.productionPublication == nil || !operatorFeedbackCommandMatchesItem(command, source) ||
		source.Subject.RunID == nil {
		return false, domain.ErrParentKeyMismatch
	}
	return e.recordOperatorFeedbackDeliveryFailure(ctx, source, command)
}

func (e *Engine) recordOperatorFeedbackDeliveryFailure(ctx context.Context, source domain.AttentionItem, command domain.Command) (bool, error) {
	return e.recordOperatorFeedbackFailure(ctx, source, command,
		"Operator feedback input cannot be delivered to the implementation agent because the cumulative input exceeds delivery limits.")
}

func (e *Engine) recordOperatorFeedbackFailure(ctx context.Context, source domain.AttentionItem, command domain.Command, reason string) (bool, error) {
	itemID := operatorFeedbackUndeliverableItemID(command.CommandID)
	created := false
	err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		existing, err := tx.GetAttentionItem(ctx, itemID)
		if err == nil {
			if err := verifyOperatorFeedbackUndeliverableItem(existing, source, command); err != nil {
				return err
			}
			return errReplay
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		runID := *source.Subject.RunID
		subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
		names, err := tx.DisplayNamesFor(ctx, source.ProjectID, subject)
		if err != nil {
			return err
		}
		createdAt := e.productionPublication.attentionCreatedAt()
		advisory := domain.HealthPostureAdvisory
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: itemID, ProjectID: source.ProjectID,
			Subject: subject, Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
			Reason:            reason,
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic: &domain.HealthDiagnostic{
				Code: "operator_feedback_undeliverable", Impairs: domain.ImpairedCapabilityNone,
			},
			ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
			CreatedAt: &createdAt, DisplayNames: names, Status: domain.StatusOpen, Posture: &advisory,
		}, e.productionPublication.operatorRecipes)
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		created = true
		return nil
	})
	if errors.Is(err, errReplay) || errors.Is(err, store.ErrTaskWorkflowClosed) {
		return false, nil
	}
	return created, err
}

func verifyOperatorFeedbackUndeliverableItem(
	item domain.AttentionItem, source domain.AttentionItem, command domain.Command,
) error {
	validSubject := source.Subject.RunID != nil && item.Subject.Type == domain.SubjectRun &&
		item.Subject.ID == domain.SubjectID(*source.Subject.RunID) && item.Subject.RunID != nil &&
		*item.Subject.RunID == *source.Subject.RunID
	if item.ID != operatorFeedbackUndeliverableItemID(command.CommandID) ||
		item.Type != domain.AttentionSystemHealth ||
		item.Posture == nil || *item.Posture != domain.HealthPostureAdvisory ||
		item.ProjectID != source.ProjectID || !validSubject {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (w *productionPublicationWorkflow) operatorFeedbackPatch(
	ctx context.Context, task productionPublicationTask,
) ([]byte, error) {
	binding, err := w.loadBinding(ctx, task)
	if err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp(w.workDir, ".operator-feedback-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	_, checkoutDir, err := w.fetchAdmittedBase(ctx, scratch, binding.admission.Base)
	if err != nil {
		return nil, err
	}
	handoffDir := filepath.Join(scratch, "handoff")
	if err := w.materializeReplay(task.Replay, handoffDir); err != nil {
		return nil, err
	}
	imported, err := importer.Import(ctx, handoffDir, checkoutDir, task.Replay.ImportOptions)
	if err != nil {
		return nil, err
	}
	if imported.CommitSHA != task.HeadSHA {
		return nil, domain.ErrParentKeyMismatch
	}
	return remediationCandidatePatch(
		ctx, w.workDir, checkoutDir, task.Replay.ObservedBaseSHA, task.HeadSHA)
}

func authenticateOperatorFeedbackTransition(
	ctx context.Context, tx *store.ReadTx, entry store.QueueEntry,
	runID domain.RunID, stageID domain.StageID,
) (operatorFeedbackRequest, ProductionPublication, error) {
	request, err := decodeOperatorFeedbackRequest(entry)
	if err != nil || request.RunID != runID || request.StageID != stageID {
		return operatorFeedbackRequest{}, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if request.Retry != nil {
		verified, err := tx.OperatorFeedbackIntent(ctx, request.InvocationID)
		if err != nil || !reflect.DeepEqual(verified, request) {
			return request, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
		}
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, err
	}
	if _, found := findOperatorFeedbackStage(run, request.InvocationID); !found {
		return operatorFeedbackRequest{}, ProductionPublication{}, domain.ErrParentKeyMismatch
	}
	item, err := tx.GetAttentionItemRecord(ctx, request.ItemID)
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, err
	}
	command, err := tx.GetCommand(ctx, request.CommandID)
	if err != nil || !operatorFeedbackCommandMatchesItem(command, item) ||
		(command.Action != domain.ActionAnswerAndRetry && command.Action != domain.ActionReturnToAgent) ||
		item.Subject.RunID == nil || *item.Subject.RunID != runID {
		return operatorFeedbackRequest{}, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	invocation, err := tx.GetAgentInvocation(ctx, request.InvocationID)
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	artifact, err := tx.GetArtifact(ctx, request.InputArtifactID)
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	initial, err := tx.GetAgentInvocation(ctx, productionInvocationID(runID))
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, err
	}
	if len(initial.InputIDs) != 1 {
		return operatorFeedbackRequest{}, ProductionPublication{}, domain.ErrParentKeyMismatch
	}
	initialInput, err := tx.GetArtifact(ctx, initial.InputIDs[0])
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, err
	}
	expectedInputs, err := operatorFeedbackInputIDs(
		ctx, tx, run, initial, request.SourceInvocationID, request.InputArtifactID,
	)
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, err
	}
	provenance := artifact.Provenance
	wantHeadBinding := domain.HeadIndependent
	wantSourceHead := ""
	if command.Action == domain.ActionReturnToAgent {
		wantHeadBinding = domain.HeadBound
		wantSourceHead = request.HeadSHA
	}
	if invocation.ConversationID != nil || initial.ConversationID != nil ||
		!slices.Equal(invocation.InputIDs, expectedInputs) ||
		initialInput.Type != domain.ArtifactKindSpecification || initialInput.Digest != run.SpecDigest ||
		artifact.Type != domain.ArtifactKindEvidence || artifact.Digest != request.InputArtifactDigest ||
		provenance.ProducerClass != domain.ProducerDaemon ||
		provenance.ProducerInvocationID != request.SourceInvocationID ||
		provenance.HeadBinding != wantHeadBinding || provenance.SourceHeadSHA != wantSourceHead ||
		provenance.SensitivityClass != domain.SensitivityNormal {
		return operatorFeedbackRequest{}, ProductionPublication{}, domain.ErrParentKeyMismatch
	}
	rootEntry, err := tx.GetOutbox(ctx, string(productionInvocationID(runID)))
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, err
	}
	rootMarker, err := authenticateProductionMarker(rootEntry, runID)
	if err != nil {
		return operatorFeedbackRequest{}, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if command.Action == domain.ActionReturnToAgent {
		taskEntry, err := productionTaskForReadyItem(ctx, tx, runID, item.ID)
		if err != nil {
			return operatorFeedbackRequest{}, ProductionPublication{}, err
		}
		task, err := decodeProductionPublicationTask(taskEntry)
		if err != nil || !taskEntry.Dispatched() || task.ProducingInvocationID != request.SourceInvocationID ||
			task.HeadSHA != request.HeadSHA || task.Replay.ObservedBaseSHA != request.BaseSHA {
			return operatorFeedbackRequest{}, ProductionPublication{}, errors.Join(err, domain.ErrParentKeyMismatch)
		}
	} else {
		if request.BaseSHA != "" || request.HeadSHA != "" {
			return operatorFeedbackRequest{}, ProductionPublication{}, domain.ErrParentKeyMismatch
		}
		if stage, ok := productionStageForInvocation(run, request.SourceInvocationID); !ok || stage.ID == request.StageID {
			return operatorFeedbackRequest{}, ProductionPublication{}, domain.ErrParentKeyMismatch
		}
	}
	return request, rootMarker.Publication, nil
}

func AuthenticateOperatorFeedbackInvocationTransition(
	ctx context.Context, tx *store.ReadTx, entry store.QueueEntry,
	runID domain.RunID, stageID domain.StageID,
) (ProductionPublication, error) {
	_, publication, err := authenticateOperatorFeedbackTransition(ctx, tx, entry, runID, stageID)
	return publication, err
}

func authenticateOperatorFeedbackAttempt(
	ctx context.Context,
	tx *store.ReadTx,
	invocationID domain.InvocationID,
	runID domain.RunID,
	stageID domain.StageID,
) (bool, error) {
	entry, err := tx.GetOutbox(ctx, string(invocationID))
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if entry.Kind != KindOperatorFeedbackInvocationRequested {
		return false, nil
	}
	_, _, err = authenticateOperatorFeedbackTransition(ctx, tx, entry, runID, stageID)
	return true, err
}

func (e *Engine) loadOperatorFeedbackBinding(
	ctx context.Context, entry store.QueueEntry,
) (operatorFeedbackRequest, invocationBinding, error) {
	request, err := decodeOperatorFeedbackRequest(entry)
	if err != nil {
		return operatorFeedbackRequest{}, invocationBinding{}, err
	}
	var binding invocationBinding
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, _, err := authenticateOperatorFeedbackTransition(
			ctx, tx, entry, request.RunID, request.StageID); err != nil {
			return err
		}
		var err error
		binding.run, err = tx.GetRun(ctx, request.RunID)
		if err != nil {
			return err
		}
		binding.item, err = tx.GetAttentionItemRecord(ctx, request.ItemID)
		if err != nil {
			return err
		}
		binding.invocation, err = tx.GetAgentInvocation(ctx, request.InvocationID)
		return err
	})
	if err == nil {
		err = e.authenticateOperatorFeedbackInput(ctx, request)
	}
	return request, binding, classifyOperatorFeedbackMarkerError(err)
}

func (e *Engine) authenticateOperatorFeedbackInput(
	ctx context.Context,
	request operatorFeedbackRequest,
) error {
	if e.productionPublication == nil || e.productionPublication.artifacts == nil {
		return errors.New("operator-feedback artifact store is unavailable")
	}
	var (
		command domain.Command
		item    domain.AttentionItem
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		command, err = tx.GetCommand(ctx, request.CommandID)
		if err != nil {
			return err
		}
		item, err = tx.GetAttentionItemRecord(ctx, request.ItemID)
		if err != nil {
			return err
		}
		if command.Action != domain.ActionReturnToAgent {
			return nil
		}
		entry, err := productionTaskForReadyItem(ctx, tx, request.RunID, item.ID)
		if err != nil {
			return err
		}
		decoded, err := decodeProductionPublicationTask(entry)
		if err != nil || !entry.Dispatched() ||
			decoded.ProducingInvocationID != request.SourceInvocationID ||
			decoded.Replay.ObservedBaseSHA != request.BaseSHA || decoded.HeadSHA != request.HeadSHA {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		return nil
	}); err != nil {
		return classifyOperatorFeedbackMarkerError(err)
	}
	body, err := loadArtifactBlob(
		e.productionPublication.artifacts, request.InputArtifactDigest)
	if err != nil {
		return classifyOperatorFeedbackMarkerError(err)
	}
	return authenticateOperatorFeedbackInputBody(request, command, item, body)
}

func authenticateOperatorFeedbackInputBody(
	request operatorFeedbackRequest,
	command domain.Command,
	item domain.AttentionItem,
	body []byte,
) error {
	var stored operatorFeedbackInput
	if err := strictjson.Decode(
		body, &stored, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return errors.Join(errOperatorFeedbackMarkerUnreadable, err)
	}
	if command.Action != domain.ActionReturnToAgent && len(stored.CandidatePatchBase64) > 0 {
		return errors.Join(errOperatorFeedbackMarkerUnreadable, domain.ErrParentKeyMismatch)
	}
	expected, err := json.Marshal(newOperatorFeedbackInput(
		request.RunID, command, request.BaseSHA, request.HeadSHA, stored.CandidatePatchBase64,
		item.AgentQuestion,
	))
	if err != nil {
		return err
	}
	if domain.Digest(contentaddr.Sum(expected)) != request.InputArtifactDigest ||
		!bytes.Equal(body, expected) {
		return errors.Join(errOperatorFeedbackMarkerUnreadable, domain.ErrParentKeyMismatch)
	}
	return nil
}

func classifyOperatorFeedbackMarkerError(err error) error {
	if err == nil || errors.Is(err, errOperatorFeedbackMarkerUnreadable) {
		return err
	}
	if errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, domain.ErrParentKeyMismatch) ||
		errors.Is(err, domain.ErrImmutableTransition) ||
		errors.Is(err, signet.ErrBlobNotFound) ||
		errors.Is(err, signet.ErrInvalidDigest) ||
		errors.Is(err, signet.ErrDigestMismatch) {
		return errors.Join(errOperatorFeedbackMarkerUnreadable, err)
	}
	return err
}

func (e *Engine) quarantinePendingOperatorFeedbackMarker(
	ctx context.Context, entry store.QueueEntry, cause error,
) (bool, error) {
	if !errors.Is(cause, errOperatorFeedbackMarkerUnreadable) {
		return false, nil
	}
	commandID, ok := domain.OperatorFeedbackCommandID(domain.InvocationID(entry.IdempotencyKey))
	if !ok {
		return false, nil
	}
	var (
		item domain.AttentionItem
		run  domain.Run
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		command, err := tx.GetCommand(ctx, commandID)
		if err != nil {
			return err
		}
		item, err = tx.GetAttentionItemRecord(ctx, command.ItemID)
		if err != nil || item.Subject.RunID == nil {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		run, err = tx.GetRun(ctx, *item.Subject.RunID)
		if err != nil || run.ProjectID != item.ProjectID {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		return nil
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, domain.ErrParentKeyMismatch) {
			return false, nil
		}
		return false, err
	}
	return true, recordProductionQuarantine(
		ctx, e.store, e.signet, operatorFeedbackMarkerQuarantinePrefix,
		run.ID, run.ProjectID, operatorFeedbackQuarantineUnreadable)
}
