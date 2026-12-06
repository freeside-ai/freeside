package signet

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	PublicationReevaluationRequestedKind       = "production_publication_reevaluation_requested"
	PublicationReevaluationCompletedKind       = "production_publication_reevaluation_completed"
	publicationReevaluationKeyPrefix           = "production-reevaluation/"
	publicationReevaluationCompletionKeyPrefix = "production-reevaluation-completed/"
	publicationReevaluationItemPrefix          = "production-publish-blocked-reevaluation/"
	publicationReevaluationMilestonePrefix     = "publish-production-reevaluation/"
)

type PublicationReevaluationOutcome = domain.PublicationReevaluationOutcome

const (
	PublicationReevaluationPublished       = domain.PublicationReevaluationPublished
	PublicationReevaluationBlocked         = domain.PublicationReevaluationBlocked
	PublicationReevaluationReviewEscalated = domain.PublicationReevaluationReviewEscalated
	PublicationReevaluationReentered       = domain.PublicationReevaluationReentered
)

type PublicationReevaluationRequest = domain.PublicationReevaluationRequest

type PublicationReevaluationCompletion = domain.PublicationReevaluationCompletion

func PublicationReevaluationCompletionKey(commandID string) string {
	return publicationReevaluationCompletionKeyPrefix + commandID
}

func PublicationReevaluationTerminalInvocationID(commandID string) domain.InvocationID {
	return domain.InvocationID("production-reevaluation-terminal/" + commandID)
}

func PublicationReevaluationBlockedMilestoneInvocationID(
	runID domain.RunID, commandID string,
) domain.InvocationID {
	return domain.InvocationID(publicationReevaluationMilestonePrefix +
		encodedReevaluationRunID(runID) + "/" + commandID)
}

func publicationReevaluationBlockedMilestoneCoordinates(
	invocation domain.InvocationID,
) (domain.RunID, string, bool) {
	rest, ok := strings.CutPrefix(string(invocation), publicationReevaluationMilestonePrefix)
	if !ok {
		return "", "", false
	}
	encodedRunID, commandID, ok := strings.Cut(rest, "/")
	if !ok || encodedRunID == "" || commandID == "" {
		return "", "", false
	}
	runID, ok := decodeReevaluationRunID(encodedRunID)
	if !ok {
		return "", "", false
	}
	return runID, commandID, true
}

func publicationReevaluationCompletionCommandID(key string) (string, bool) {
	commandID, ok := strings.CutPrefix(key, publicationReevaluationCompletionKeyPrefix)
	return commandID, ok && commandID != ""
}

func EncodePublicationReevaluationCompletion(
	completion PublicationReevaluationCompletion,
) ([]byte, error) {
	if err := validatePublicationReevaluationCompletion(completion); err != nil {
		return nil, err
	}
	return json.Marshal(completion)
}

func DecodePublicationReevaluationCompletion(payload []byte) (PublicationReevaluationCompletion, error) {
	var completion PublicationReevaluationCompletion
	if err := strictjson.Decode(payload, &completion, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		return PublicationReevaluationCompletion{}, fmt.Errorf(
			"decode publication reevaluation completion: %w",
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if err := validatePublicationReevaluationCompletion(completion); err != nil {
		return PublicationReevaluationCompletion{}, err
	}
	return completion, nil
}

func validatePublicationReevaluationCompletion(completion PublicationReevaluationCompletion) error {
	if completion.Validate() != nil {
		return fmt.Errorf("publication reevaluation completion is incomplete: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}

func PublicationReevaluationKey(runID domain.RunID, commandID string) string {
	return publicationReevaluationKeyPrefix + encodedReevaluationRunID(runID) + "/" + commandID
}

func PublicationReevaluationCoordinates(key string) (domain.RunID, string, bool) {
	rest, ok := strings.CutPrefix(key, publicationReevaluationKeyPrefix)
	if !ok {
		return "", "", false
	}
	encodedRunID, commandID, ok := strings.Cut(rest, "/")
	if !ok || encodedRunID == "" || commandID == "" {
		return "", "", false
	}
	runID, ok := decodeReevaluationRunID(encodedRunID)
	if !ok {
		return "", "", false
	}
	return runID, commandID, true
}

func ReevaluatedBlockedItemID(runID domain.RunID, commandID string) domain.ItemID {
	return domain.ItemID(publicationReevaluationItemPrefix +
		encodedReevaluationRunID(runID) + "/" + commandID)
}

func ReevaluatedBlockedItemCoordinates(itemID domain.ItemID) (domain.RunID, string, bool) {
	rest, ok := strings.CutPrefix(string(itemID), publicationReevaluationItemPrefix)
	if !ok {
		return "", "", false
	}
	encodedRunID, commandID, ok := strings.Cut(rest, "/")
	if !ok || encodedRunID == "" || commandID == "" {
		return "", "", false
	}
	runID, ok := decodeReevaluationRunID(encodedRunID)
	if !ok {
		return "", "", false
	}
	return runID, commandID, true
}

func encodedReevaluationRunID(runID domain.RunID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(runID))
}

func decodeReevaluationRunID(encoded string) (domain.RunID, bool) {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(decoded) == 0 || encodedReevaluationRunID(domain.RunID(decoded)) != encoded {
		return "", false
	}
	return domain.RunID(decoded), true
}

func DecodePublicationReevaluationRequest(payload []byte) (PublicationReevaluationRequest, error) {
	var request PublicationReevaluationRequest
	if err := strictjson.Decode(payload, &request, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return PublicationReevaluationRequest{}, fmt.Errorf(
				"publication reevaluation request has trailing content: %w", domain.ErrParentKeyMismatch)
		}
		return PublicationReevaluationRequest{}, fmt.Errorf(
			"decode publication reevaluation request: %w", errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if request.RunID == "" || request.ItemID == "" || request.ItemVersion < 1 ||
		request.CommandID == "" || request.PRHeadSHA == "" ||
		request.TrustProfileDigest == "" || request.ReviewRound < 1 {
		return PublicationReevaluationRequest{}, fmt.Errorf(
			"publication reevaluation request is incomplete: %w", domain.ErrParentKeyMismatch)
	}
	return request, nil
}

func PublicationReevaluationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	request, err := DecodePublicationReevaluationRequest(entry.Payload)
	if err != nil {
		return nil, err
	}
	keyRunID, keyCommandID, ok := PublicationReevaluationCoordinates(entry.IdempotencyKey)
	if !ok || entry.Kind != PublicationReevaluationRequestedKind ||
		keyRunID != request.RunID || keyCommandID != request.CommandID {
		return nil, domain.ErrParentKeyMismatch
	}
	return nil, nil
}

func PublicationReevaluationCompletionBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	completion, err := DecodePublicationReevaluationCompletion(entry.Payload)
	if err != nil {
		return nil, err
	}
	commandID, ok := publicationReevaluationCompletionCommandID(entry.IdempotencyKey)
	if !ok || entry.Kind != PublicationReevaluationCompletedKind || !entry.Dispatched() ||
		commandID != completion.CommandID {
		return nil, domain.ErrParentKeyMismatch
	}
	return nil, nil
}

func AuthenticatedRunConclusion(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
	publicationReadyAuthenticated bool,
) (domain.RunConclusion, error) {
	if domain.ConcludeRun(observation).Outcome == domain.RunOutcomeCompleted {
		publication, err := tx.PublishedPublicationInvocationID(ctx, run.ID)
		if err != nil {
			return domain.RunConclusion{}, err
		}
		published, err := PublicationCycleObservation(ctx, tx, observation, publication)
		if err != nil {
			return domain.RunConclusion{}, err
		}
		return authenticatedCompletedConclusion(ctx, tx, run, published, publicationReadyAuthenticated)
	}
	successor, err := tx.CurrentPublicationSuccessor(ctx, run.ID)
	if err != nil {
		return domain.RunConclusion{}, err
	}
	currentItem := domain.ProductionReadyItemID(run.ID)
	if successor != nil {
		currentItem = successor.ReadyItemID()
		observation, err = PublicationCycleObservation(ctx, tx, observation, successor.PublicationID())
		if err != nil {
			return domain.RunConclusion{}, err
		}
	}
	if item, err := tx.GetAttentionItemRecord(ctx, currentItem); err == nil && item.Status == domain.StatusSuperseded {
		return domain.RunConclusion{Outcome: domain.RunOutcomePending}, nil
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return domain.RunConclusion{}, err
	}
	conclusion := domain.ConcludeRun(observation)
	if conclusion.Outcome == domain.RunOutcomeCompleted {
		return authenticatedCompletedConclusion(ctx, tx, run, observation, publicationReadyAuthenticated)
	}
	if conclusion.Outcome != domain.RunOutcomeBlocked {
		return conclusion, nil
	}
	readyAfterBlock, readyBeforeLastBlock := publicationReadyOrder(observation)
	if readyBeforeLastBlock {
		return domain.RunConclusion{}, fmt.Errorf(
			"run %q records publication_ready before its last publication_blocked: %w",
			run.ID, domain.ErrParentKeyMismatch,
		)
	}
	resolved, err := publicationBlockResolutionAuthenticated(
		ctx, tx, run, observation, readyAfterBlock,
	)
	if errors.Is(err, errPublicationReevaluationLive) {
		return domain.RunConclusion{Outcome: domain.RunOutcomePending}, nil
	}
	if err != nil {
		return domain.RunConclusion{}, err
	}
	if readyAfterBlock {
		if !resolved || !publicationReadyAuthenticated {
			return domain.RunConclusion{}, fmt.Errorf(
				"run %q has unauthenticated ready-after-blocked authority: %w",
				run.ID, domain.ErrParentKeyMismatch,
			)
		}
		return domain.RunConclusion{Outcome: domain.RunOutcomePublished, Final: true}, nil
	}
	if resolved {
		return domain.RunConclusion{Outcome: domain.RunOutcomePending}, nil
	}
	return conclusion, nil
}

func PublicationCycleObservation(ctx context.Context, tx *store.ReadTx, observation domain.RunObservation, publication domain.InvocationID) (domain.RunObservation, error) {
	root, err := publicationCycleBlockedItem(ctx, tx, observation.RunID, publication)
	if err != nil {
		return domain.RunObservation{}, err
	}
	chain, err := tx.PublicationSuccessorChain(ctx, observation.RunID)
	if err != nil {
		return domain.RunObservation{}, err
	}
	known := map[domain.InvocationID]bool{domain.ProductionPublicationInvocationID(observation.RunID): true}
	for _, successor := range chain {
		known[successor.PublicationID()] = true
	}
	filtered := observation
	filtered.Milestones = nil
	for _, milestone := range observation.Milestones {
		if (milestone.Kind == domain.MilestonePublicationReady || milestone.Kind == domain.MilestonePublicationBlocked) &&
			*milestone.InvocationID != publication {
			if known[*milestone.InvocationID] {
				continue
			}
			milestoneRun, commandID, ok := publicationReevaluationBlockedMilestoneCoordinates(*milestone.InvocationID)
			if !ok || milestoneRun != observation.RunID || milestone.Kind != domain.MilestonePublicationBlocked {
				return domain.RunObservation{}, domain.ErrParentKeyMismatch
			}
			actualRoot, err := publicationReevaluationRoot(ctx, tx, observation.RunID, commandID)
			if err != nil {
				return domain.RunObservation{}, err
			}
			if actualRoot != root {
				continue
			}
		}
		filtered.Milestones = append(filtered.Milestones, milestone)
	}
	return filtered, nil
}

func publicationCycleBlockedItem(ctx context.Context, tx *store.ReadTx, runID domain.RunID, publication domain.InvocationID) (domain.ItemID, error) {
	if publication == domain.ProductionPublicationInvocationID(runID) {
		return domain.ProductionBlockedItemID(runID), nil
	}
	successor, err := tx.GetPublicationSuccessor(ctx, runID, publication)
	return successor.BlockedItemID(), err
}

func authenticatedCompletedConclusion(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
	publicationReadyAuthenticated bool,
) (domain.RunConclusion, error) {
	if !publicationReadyAuthenticated {
		return domain.RunConclusion{}, fmt.Errorf(
			"run %q completed without authenticated publication_ready authority: %w",
			run.ID, domain.ErrParentKeyMismatch,
		)
	}
	attempts := runAttemptBindings(run)
	for _, milestone := range observation.Milestones {
		if milestone.Kind != domain.MilestoneWorkUnitCompleted {
			continue
		}
		if _, err := authenticatedCompletionMilestone(ctx, tx, run, milestone, attempts); err != nil {
			return domain.RunConclusion{}, err
		}
	}
	completed := domain.RunConclusion{Outcome: domain.RunOutcomeCompleted, Final: true}
	if !publicationBlockedMilestone(observation) {
		return completed, nil
	}
	readyAfterBlock, readyBeforeLastBlock := publicationReadyOrder(observation)
	if readyBeforeLastBlock || !readyAfterBlock {
		return domain.RunConclusion{}, fmt.Errorf(
			"run %q completed without publication_ready after its last publication_blocked: %w",
			run.ID, domain.ErrParentKeyMismatch,
		)
	}
	resolved, err := publicationBlockResolutionAuthenticated(ctx, tx, run, observation, readyAfterBlock)
	if errors.Is(err, errPublicationReevaluationLive) {
		return domain.RunConclusion{}, fmt.Errorf(
			"run %q completed while its publication reevaluation is live: %w",
			run.ID, domain.ErrParentKeyMismatch,
		)
	}
	if err != nil {
		return domain.RunConclusion{}, err
	}
	if !resolved {
		return domain.RunConclusion{}, fmt.Errorf(
			"run %q completed over an unresolved publication block: %w",
			run.ID, domain.ErrParentKeyMismatch,
		)
	}
	return completed, nil
}

func publicationBlockedMilestone(observation domain.RunObservation) bool {
	for _, milestone := range observation.Milestones {
		if milestone.Kind == domain.MilestonePublicationBlocked {
			return true
		}
	}
	return false
}

var errPublicationReevaluationLive = errors.New("publication reevaluation remains live")

func publicationBlockResolutionAuthenticated(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
	readyAfterBlock bool,
) (bool, error) {
	publication, err := tx.CurrentPublicationInvocationID(ctx, run.ID)
	if err != nil {
		return false, err
	}
	if domain.ConcludeRun(observation).Outcome == domain.RunOutcomeCompleted {
		publication, err = tx.PublishedPublicationInvocationID(ctx, run.ID)
		if err != nil {
			return false, err
		}
	}
	itemID, err := publicationCycleBlockedItem(ctx, tx, run.ID, publication)
	if err != nil {
		return false, err
	}
	rootItemID := itemID
	visited := make(map[domain.ItemID]bool)
	matchedReasons := make(map[domain.RunHoldReason]bool)
	var predecessorRequest PublicationReevaluationRequest
	for {
		if visited[itemID] {
			return false, domain.ErrParentKeyMismatch
		}
		visited[itemID] = true
		item, err := tx.GetAttentionItemRecord(ctx, itemID)
		if errors.Is(err, store.ErrNotFound) {
			if itemID == rootItemID {
				return false, fmt.Errorf("run %q publication block has no durable item: %w",
					run.ID, domain.ErrParentKeyMismatch)
			}
			if predecessorRequest.CommandID != "" {
				completion, found, completionErr := authenticatePublicationReevaluationCompletion(
					ctx, tx, run, predecessorRequest,
				)
				if completionErr != nil {
					return false, completionErr
				}
				if !found {
					if !publicationBlockReasonsMatch(observation, matchedReasons) {
						return false, domain.ErrParentKeyMismatch
					}
					if readyAfterBlock {
						return false, errPublicationReevaluationLive
					}
					return true, nil
				}
				switch completion.Outcome {
				case PublicationReevaluationPublished:
					if !readyAfterBlock {
						return false, domain.ErrParentKeyMismatch
					}
					return true, nil
				case PublicationReevaluationReviewEscalated:
					if readyAfterBlock ||
						!publicationBlockReasonsMatch(observation, matchedReasons) {
						return false, domain.ErrParentKeyMismatch
					}
					return false, nil
				case PublicationReevaluationBlocked:
					return false, fmt.Errorf(
						"run %q completed blocked reevaluation has no durable item: %w",
						run.ID, domain.ErrParentKeyMismatch)
				case PublicationReevaluationReentered:
					return false, fmt.Errorf(
						"run %q reentered reevaluation still owns its publication cycle: %w",
						run.ID, domain.ErrParentKeyMismatch)
				}
			}
			if !publicationBlockReasonsMatch(observation, matchedReasons) {
				return false, fmt.Errorf("run %q publication block reason has no accepted item: %w",
					run.ID, domain.ErrParentKeyMismatch)
			}
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if item.ProjectID != run.ProjectID || item.Subject.RunID == nil ||
			*item.Subject.RunID != run.ID || item.Subject.Type != domain.SubjectRun ||
			item.Subject.ID != domain.SubjectID(run.ID) ||
			item.Type != domain.AttentionPublishBlocked {
			return false, domain.ErrParentKeyMismatch
		}
		reason, definitive := domain.DefinitivePublicationBlockReason(item.Reason)
		if !definitive {
			if predecessorRequest.CommandID != "" {
				completion, found, completionErr := authenticatePublicationReevaluationCompletion(
					ctx, tx, run, predecessorRequest,
				)
				if completionErr != nil {
					return false, completionErr
				}
				if found {
					if completion.Outcome != PublicationReevaluationPublished ||
						!readyAfterBlock || item.Status != domain.StatusSuperseded ||
						!PublicationHoldDecision(item) ||
						!publicationBlockReasonsMatch(observation, matchedReasons) {
						return false, domain.ErrParentKeyMismatch
					}
					return true, nil
				}
				if readyAfterBlock {
					if !PublicationHoldDecision(item) ||
						(item.Status != domain.StatusOpen && item.Status != domain.StatusSuperseded) ||
						!publicationBlockReasonsMatch(observation, matchedReasons) {
						return false, domain.ErrParentKeyMismatch
					}
					return false, errPublicationReevaluationLive
				}
			}
			if !publicationHoldItemAuthenticated(run, observation, item) ||
				!publicationBlockReasonsMatch(observation, matchedReasons) {
				return false, domain.ErrParentKeyMismatch
			}
			return true, nil
		}
		legacyActions := []domain.Action{domain.ActionInspectTrustFailure, domain.ActionStop}
		rerunnableActions := []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		}
		if predecessorRequest.CommandID != "" {
			completion, found, completionErr := authenticatePublicationReevaluationCompletion(
				ctx, tx, run, predecessorRequest,
			)
			if completionErr != nil {
				return false, completionErr
			}
			if !found {
				matchedReasons[reason] = true
				if item.ID != ReevaluatedBlockedItemID(run.ID, predecessorRequest.CommandID) ||
					(!slices.Equal(item.RequestedDecision, legacyActions) &&
						!slices.Equal(item.RequestedDecision, rerunnableActions)) ||
					!publicationBlockReasonsMatch(observation, matchedReasons) {
					return false, domain.ErrParentKeyMismatch
				}
				if item.Status != domain.StatusOpen {
					command, rerun, err := definitiveBlockRerunCommand(ctx, tx, item)
					if err != nil {
						return false, err
					}
					if !rerun {
						return false, domain.ErrParentKeyMismatch
					}
					if _, _, err := authenticatePublicationReevaluationIntent(
						ctx, tx, run, item, command,
					); err != nil {
						return false, err
					}
				}
				return false, errPublicationReevaluationLive
			}
			if completion.Outcome != PublicationReevaluationBlocked ||
				item.ID != ReevaluatedBlockedItemID(run.ID, predecessorRequest.CommandID) {
				return false, domain.ErrParentKeyMismatch
			}
			predecessorRequest = PublicationReevaluationRequest{}
		}
		matchedReasons[reason] = true
		if item.Status == domain.StatusOpen {
			if !publicationBlockReasonsMatch(observation, matchedReasons) {
				return false, domain.ErrParentKeyMismatch
			}
			return false, nil
		}
		if !slices.Equal(item.RequestedDecision, legacyActions) &&
			!slices.Equal(item.RequestedDecision, rerunnableActions) {
			return false, domain.ErrParentKeyMismatch
		}
		command, rerun, err := definitiveBlockRerunCommand(ctx, tx, item)
		if err != nil {
			return false, err
		}
		if !rerun {
			if !publicationBlockReasonsMatch(observation, matchedReasons) {
				return false, domain.ErrParentKeyMismatch
			}
			return false, nil
		}
		_, predecessorRequest, err = authenticatePublicationReevaluationIntent(
			ctx, tx, run, item, command,
		)
		if err != nil {
			return false, err
		}
		itemID = ReevaluatedBlockedItemID(run.ID, command.CommandID)
	}
}

func publicationReevaluationRoot(ctx context.Context, tx *store.ReadTx, runID domain.RunID, commandID string) (domain.ItemID, error) {
	seen := make(map[string]bool)
	for {
		if seen[commandID] {
			return "", domain.ErrParentKeyMismatch
		}
		seen[commandID] = true
		command, err := tx.GetCommand(ctx, commandID)
		if err != nil || command.Action != domain.ActionRerunTrustEvaluation {
			return "", errors.Join(err, domain.ErrParentKeyMismatch)
		}
		carrierRun, previous, ok := ReevaluatedBlockedItemCoordinates(command.ItemID)
		if !ok {
			return command.ItemID, nil
		}
		if carrierRun != runID {
			return "", domain.ErrParentKeyMismatch
		}
		commandID = previous
	}
}

func AuthenticatePublicationReevaluationCompletion(ctx context.Context, tx *store.ReadTx, run domain.Run, request PublicationReevaluationRequest) (PublicationReevaluationCompletion, bool, error) {
	return authenticatePublicationReevaluationCompletion(ctx, tx, run, request)
}

func authenticatePublicationReevaluationCompletion(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	request PublicationReevaluationRequest,
) (PublicationReevaluationCompletion, bool, error) {
	key := PublicationReevaluationCompletionKey(request.CommandID)
	entry, err := tx.GetOutbox(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return PublicationReevaluationCompletion{}, false, nil
	}
	if err != nil {
		return PublicationReevaluationCompletion{}, false, err
	}
	completion, err := DecodePublicationReevaluationCompletion(entry.Payload)
	if err != nil {
		return PublicationReevaluationCompletion{}, false, err
	}
	commandID, keyOK := publicationReevaluationCompletionCommandID(entry.IdempotencyKey)
	if !keyOK || entry.Kind != PublicationReevaluationCompletedKind || !entry.Dispatched() ||
		commandID != request.CommandID || completion.RunID != run.ID ||
		completion.CommandID != request.CommandID ||
		completion.IntentKey != PublicationReevaluationKey(run.ID, request.CommandID) ||
		completion.PRHeadSHA != request.PRHeadSHA {
		return PublicationReevaluationCompletion{}, false, domain.ErrParentKeyMismatch
	}

	command, _, err := tx.GetCommandSnapshot(ctx, request.CommandID)
	if err != nil {
		return PublicationReevaluationCompletion{}, false, err
	}
	sourceItem, err := tx.GetAttentionItemRecord(ctx, request.ItemID)
	if err != nil {
		return PublicationReevaluationCompletion{}, false, err
	}
	if _, authenticatedRequest, err := authenticatePublicationReevaluationIntent(
		ctx, tx, run, sourceItem, command,
	); err != nil || authenticatedRequest != request {
		return PublicationReevaluationCompletion{}, false,
			errors.Join(err, domain.ErrParentKeyMismatch)
	}

	evidenceItem, err := tx.GetAttentionItemRecord(ctx, completion.EvidenceItemID)
	if err != nil {
		return PublicationReevaluationCompletion{}, false, err
	}
	if evidenceItem.ID != completion.EvidenceItemID ||
		evidenceItem.ItemVersion != completion.EvidenceItemVersion ||
		evidenceItem.ProjectID != run.ProjectID || evidenceItem.PRHeadSHA != request.PRHeadSHA ||
		evidenceItem.Subject.Type != domain.SubjectRun ||
		evidenceItem.Subject.ID != domain.SubjectID(run.ID) ||
		evidenceItem.Subject.RunID == nil || *evidenceItem.Subject.RunID != run.ID {
		return PublicationReevaluationCompletion{}, false, domain.ErrParentKeyMismatch
	}
	if evidenceItem.ID != request.ItemID {
		return PublicationReevaluationCompletion{}, false, domain.ErrParentKeyMismatch
	}

	terminalEntry, err := tx.GetInbox(ctx, string(completion.TerminalInvocationID))
	if err != nil {
		return PublicationReevaluationCompletion{}, false, err
	}
	var terminal struct {
		InvocationID domain.InvocationID `json:"invocation_id"`
		RunID        domain.RunID        `json:"run_id"`
		StageID      domain.StageID      `json:"stage_id"`
		Status       string              `json:"status"`
		HeadSHA      string              `json:"head_sha,omitempty"`
		Artifacts    []domain.Digest     `json:"artifacts,omitempty"`
		Summary      string              `json:"summary,omitempty"`
	}
	if terminalEntry.Kind != "production_stage_terminal" ||
		terminalEntry.IdempotencyKey != string(completion.TerminalInvocationID) {
		return PublicationReevaluationCompletion{}, false, domain.ErrParentKeyMismatch
	}
	if err := strictjson.Decode(terminalEntry.Payload, &terminal,
		strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		return PublicationReevaluationCompletion{}, false,
			errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if terminal.InvocationID != completion.TerminalInvocationID ||
		terminal.RunID != run.ID || terminal.Status != "completed" ||
		terminal.HeadSHA != request.PRHeadSHA {
		return PublicationReevaluationCompletion{}, false, domain.ErrParentKeyMismatch
	}
	return completion, true, nil
}

func PublicationHoldDecision(item domain.AttentionItem) bool {
	if slices.Equal(item.RequestedDecision, []domain.Action{domain.ActionInspectTrustFailure}) {
		return true
	}
	return item.PRReference != nil && slices.Equal(item.RequestedDecision,
		[]domain.Action{domain.ActionInspectTrustFailure, domain.ActionOpenPR})
}

func publicationHoldItemAuthenticated(
	run domain.Run, observation domain.RunObservation, item domain.AttentionItem,
) bool {
	if !PublicationHoldDecision(item) {
		return false
	}
	switch item.Status {
	case domain.StatusOpen:
		return observation.Hold != nil && observation.Hold.RunID == run.ID &&
			observation.Hold.InvocationID != nil &&
			*observation.Hold.InvocationID == domain.ProductionPublicationInvocationID(run.ID)
	case domain.StatusSuperseded:
		return true
	case domain.StatusResolved, domain.StatusDismissed, domain.StatusExpired:
		return false
	}
	return false
}

func publicationBlockReasonsMatch(
	observation domain.RunObservation,
	matched map[domain.RunHoldReason]bool,
) bool {
	for _, milestone := range observation.Milestones {
		if milestone.Kind == domain.MilestonePublicationBlocked &&
			(milestone.Reason == nil || !matched[*milestone.Reason]) {
			return false
		}
	}
	return true
}

func publicationReadyOrder(observation domain.RunObservation) (bool, bool) {
	lastBlock := -1
	lastReady := -1
	for index, milestone := range observation.Milestones {
		switch milestone.Kind {
		case domain.MilestonePublicationReady:
			lastReady = index
		case domain.MilestonePublicationBlocked:
			lastBlock = index
		case domain.MilestoneRunSubmitted, domain.MilestoneInvocationAdmitted,
			domain.MilestoneInvocationStarted, domain.MilestoneExecutionExportRecorded,
			domain.MilestoneExecutionOutcomeRecorded, domain.MilestoneTerminalRecorded,
			domain.MilestoneWorkUnitCompleted, domain.MilestoneVerificationStarted,
			domain.MilestoneVerificationPassed, domain.MilestoneVerificationFailed:
		}
	}
	if lastBlock < 0 || lastReady < 0 {
		return false, false
	}
	return lastReady > lastBlock, lastReady < lastBlock
}

func authenticatePublicationReevaluationIntent(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	item domain.AttentionItem,
	command domain.Command,
) (bool, PublicationReevaluationRequest, error) {
	key := PublicationReevaluationKey(run.ID, command.CommandID)
	entry, err := tx.GetOutbox(ctx, key)
	if err != nil {
		return false, PublicationReevaluationRequest{}, err
	}
	request, err := DecodePublicationReevaluationRequest(entry.Payload)
	if err != nil {
		return false, PublicationReevaluationRequest{}, err
	}
	keyRunID, keyCommandID, ok := PublicationReevaluationCoordinates(entry.IdempotencyKey)
	if !ok || entry.Kind != PublicationReevaluationRequestedKind || entry.Quarantined() ||
		keyRunID != run.ID || keyCommandID != command.CommandID ||
		request.RunID != run.ID || request.ItemID != item.ID ||
		request.ItemVersion != command.ItemVersion || request.CommandID != command.CommandID ||
		request.PRHeadSHA != command.PRHeadSHA {
		return false, PublicationReevaluationRequest{}, domain.ErrParentKeyMismatch
	}
	project, err := tx.GetProject(ctx, run.ProjectID)
	if err != nil {
		return false, PublicationReevaluationRequest{}, err
	}
	profile, err := tx.GetTrustProfile(ctx, request.TrustProfileDigest)
	if err != nil {
		return false, PublicationReevaluationRequest{}, err
	}
	if project.ID != run.ProjectID || project.RepositoryID != profile.RepositoryID ||
		project.Repo != profile.Repo || request.TrustProfileDigest != profile.ProfileDigest {
		return false, PublicationReevaluationRequest{}, domain.ErrParentKeyMismatch
	}
	return entry.Dispatched(), request, nil
}

func (s *Service) applyRerunTrustEvaluation(
	ctx context.Context, tx *store.WriteTx,
	command domain.Command, item domain.AttentionItem, status domain.ItemStatus,
) error {
	if item.Type != domain.AttentionPublishBlocked || item.Subject.RunID == nil {
		return concludeItem(ctx, tx, command, item, status, s.now().UTC())
	}
	runID := *item.Subject.RunID
	identityValid := item.ID == domain.ProductionBlockedItemID(runID)
	if !identityValid {
		var err error
		identityValid, err = AuthenticateReevaluatedBlockedItemIdentity(
			ctx, &tx.ReadTx, item.ID, runID, item.ProjectID,
		)
		if err != nil {
			return err
		}
	}
	if !identityValid {
		return concludeItem(ctx, tx, command, item, status, s.now().UTC())
	}
	if _, definitive := domain.DefinitivePublicationBlockReason(item.Reason); !definitive ||
		!slices.Equal(item.RequestedDecision, []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		}) {
		return domain.ErrParentKeyMismatch
	}
	project, err := tx.GetProject(ctx, item.ProjectID)
	if err != nil {
		return err
	}
	profile, err := tx.LatestTrustProfile(ctx, project.Repo)
	if err != nil {
		return err
	}
	if profile.RepositoryID != project.RepositoryID {
		return domain.ErrParentKeyMismatch
	}
	authorizations, err := tx.ListCandidateAuthorizations(ctx, project.Repo, item.PRHeadSHA)
	if err != nil {
		return err
	}
	for _, authorization := range authorizations {
		if authorization.TrustProfileDigest == profile.ProfileDigest {
			return fmt.Errorf(
				"trust profile %q already evaluated for %s@%s: %w",
				profile.ProfileDigest, project.Repo, item.PRHeadSHA, domain.ErrDuplicate,
			)
		}
	}
	reviewRound, err := nextPublicationReviewRound(ctx, &tx.ReadTx, runID)
	if err != nil {
		return err
	}
	if err := concludeItem(ctx, tx, command, item, status, s.now().UTC()); err != nil {
		return err
	}
	request := PublicationReevaluationRequest{
		RunID: runID, ItemID: item.ID, ItemVersion: command.ItemVersion,
		CommandID: command.CommandID, PRHeadSHA: command.PRHeadSHA,
		TrustProfileDigest: profile.ProfileDigest, ReviewRound: reviewRound,
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	key := PublicationReevaluationKey(request.RunID, request.CommandID)
	entry, _, err := tx.EnqueueOutbox(ctx, key, PublicationReevaluationRequestedKind, payload)
	if err != nil {
		return err
	}
	if entry.Kind != PublicationReevaluationRequestedKind || !bytes.Equal(entry.Payload, payload) {
		return fmt.Errorf("publication reevaluation intent %q: %w", key, store.ErrImmutableConflict)
	}
	return nil
}

func nextPublicationReviewRound(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) (int, error) {
	round := 1
	record, err := tx.LatestReviewRecord(ctx, runID)
	if err == nil {
		round = record.Round + 1
	} else if !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	failure, err := tx.LatestReviewFailure(ctx, runID)
	if err == nil && failure.Round >= round {
		round = failure.Round + 1
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	return round, nil
}
