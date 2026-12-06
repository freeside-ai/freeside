package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrSpecificationNotRetryable = errors.New("specification invocation is not retryable")

type SpecificationRetrySpec struct {
	SpecificationRunID domain.RunID
	Reason             string
}

type SpecificationRetry struct {
	Created             bool
	Run                 domain.Run
	StageID             domain.StageID
	InvocationID        domain.InvocationID
	RetriedInvocationID domain.InvocationID
	SourceArtifactID    domain.ArtifactID
	PolicyArtifactID    domain.ArtifactID
	PublicationDigest   domain.Digest
	CampaignID          domain.CampaignID
	Reason              string
}

type SpecificationRetryFact struct {
	InvocationID        domain.InvocationID
	RetriedInvocationID domain.InvocationID
	Reason              string
}

func RetrySpecificationRun(
	ctx context.Context, st *store.Store, spec SpecificationRetrySpec,
) (SpecificationRetry, error) {
	return retrySpecificationRun(ctx, st, spec, "")
}

func operatorSpecificationRetryReason(commandID string) string {
	return "operator retry " + commandID
}

func retrySpecificationRun(
	ctx context.Context, st *store.Store, spec SpecificationRetrySpec, commandID string,
) (SpecificationRetry, error) {
	if st == nil {
		return SpecificationRetry{}, errors.New("retry specification run: nil store")
	}
	if spec.SpecificationRunID == "" {
		return SpecificationRetry{}, errors.New("retry specification run: a specification run is required")
	}
	if spec.Reason == "" || spec.Reason != strings.TrimSpace(spec.Reason) {
		return SpecificationRetry{}, errors.New("retry specification run: a non-empty trimmed reason is required")
	}
	var out SpecificationRetry
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		run, err := tx.GetRun(ctx, spec.SpecificationRunID)
		if err != nil {
			return err
		}
		stage, ok := findSpecificationStage(run)
		if !ok || len(run.Stages) != 1 {
			return fmt.Errorf("run %q is not a specification run: %w", run.ID, ErrSpecificationNotRetryable)
		}
		requests, err := specificationRequests(ctx, &tx.ReadTx, run.ID)
		if err != nil {
			return err
		}
		if len(requests) == 0 {
			return fmt.Errorf("specification run %q has not started: %w", run.ID, ErrSpecificationNotRetryable)
		}
		latest := requests[len(requests)-1]
		if commandID != "" {
			for index, request := range requests {
				if index > 0 && request.RetryReason == spec.Reason {
					out = SpecificationRetry{
						Run: run, StageID: stage.ID, InvocationID: request.InvocationID,
						RetriedInvocationID: requests[index-1].InvocationID,
						SourceArtifactID:    request.InputArtifactIDs[0], PolicyArtifactID: request.PolicyArtifactID,
						PublicationDigest: request.PublicationDigest, CampaignID: request.CampaignID,
						Reason: spec.Reason,
					}
					return errReplay
				}
			}
		}
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, run.ID); err != nil {
			return err
		}
		verified, err := verifySpecificationChain(ctx, &tx.ReadTx, latest)
		if err != nil {
			return err
		}
		out = SpecificationRetry{
			Run: run, StageID: stage.ID,
			SourceArtifactID: latest.InputArtifactIDs[0], PolicyArtifactID: latest.PolicyArtifactID,
			PublicationDigest: latest.PublicationDigest, CampaignID: latest.CampaignID,
			Reason: spec.Reason,
		}
		terminal, ended, err := specificationTerminalFor(ctx, &tx.ReadTx, latest)
		if err != nil {
			return err
		}
		if !ended {
			if latest.RetryReason == spec.Reason {
				out.InvocationID = latest.InvocationID
				out.RetriedInvocationID = requests[len(requests)-2].InvocationID
				return errReplay
			}
			return fmt.Errorf("specification invocation %q has not ended: %w",
				latest.InvocationID, ErrSpecificationNotRetryable)
		}
		if !retryableSpecificationStatus(terminal.Status) {
			return fmt.Errorf("specification invocation %q ended %q: %w",
				latest.InvocationID, terminal.Status, ErrSpecificationNotRetryable)
		}
		card, err := tx.GetAttentionItem(ctx, specificationFailureItemID(latest.InvocationID))
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("specification invocation %q has no failure card: %w",
				latest.InvocationID, ErrSpecificationNotRetryable)
		}
		if err != nil {
			return err
		}
		if !specificationFailureCardBinds(card, run) {
			return fmt.Errorf("specification failure card %q binding disagrees: %w", card.ID, domain.ErrParentKeyMismatch)
		}
		if commandID != "" {
			if err := requireRetryCommandResolved(ctx, &tx.ReadTx, card, commandID); err != nil {
				return err
			}
		} else if card.Status != domain.StatusOpen {
			return fmt.Errorf("specification failure card %q is %q: %w", card.ID, card.Status, ErrSpecificationNotRetryable)
		}
		next := nextSpecificationRetryRequest(latest, spec.Reason)
		if next.Iteration-next.firstIteration()+1 > verified.settings.MaxIterations {
			return fmt.Errorf("specification iteration %d exceeds the policy maximum %d: %w",
				next.Iteration, verified.settings.MaxIterations, ErrSpecificationIterationsExhausted)
		}
		payload, err := encodeSpecificationRequest(next)
		if err != nil {
			return err
		}
		invocation, err := domain.NewAgentInvocation(next.InvocationID, next.InputArtifactIDs, nil, 0)
		if err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
			return err
		}
		stored, inserted, err := tx.EnqueueOutbox(ctx, string(next.InvocationID), KindSpecificationInvocationRequested, payload)
		if err != nil {
			return err
		}
		if !inserted && (stored.Kind != KindSpecificationInvocationRequested || !bytes.Equal(stored.Payload, payload)) {
			return fmt.Errorf("specification retry %q disagrees: %w", next.InvocationID, domain.ErrImmutableTransition)
		}
		if commandID == "" {
			card.Reason += fmt.Sprintf(
				" Superseded by specification iteration %d (retry reason: %s); no recovery choice is needed.",
				next.Iteration, spec.Reason)
			card.ItemVersion++
			card, err = card.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
				fmt.Sprintf("Superseded by specification iteration %d; no recovery choice is needed.", next.Iteration), nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, card); err != nil {
				return err
			}
		}
		if _, err := verifySpecificationChain(ctx, &tx.ReadTx, next); err != nil {
			return err
		}
		out.Created = true
		out.InvocationID = next.InvocationID
		out.RetriedInvocationID = latest.InvocationID
		return nil
	})
	if err != nil && !errors.Is(err, errReplay) {
		return SpecificationRetry{}, fmt.Errorf("retry specification run %q: %w", spec.SpecificationRunID, err)
	}
	return out, nil
}

func SpecificationRetries(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) ([]SpecificationRetryFact, error) {
	facts := []SpecificationRetryFact{}
	key, present, err := tx.FirstSpecificationMarkerKey(ctx, runID)
	if err != nil || !present {
		return facts, err
	}
	first, err := strconv.Atoi(strings.TrimPrefix(key, domain.SpecificationInvocationIDPrefix(runID)))
	if err != nil {
		return nil, fmt.Errorf("specification marker key %q: %w", key, domain.ErrParentKeyMismatch)
	}
	if _, err := tx.GetOutbox(ctx, string(specificationInvocationID(runID, first+1))); errors.Is(err, store.ErrNotFound) {
		return facts, nil
	} else if err != nil {
		return nil, err
	}
	requests, err := specificationRequests(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	if _, err := verifySpecificationChain(ctx, tx, requests[len(requests)-1]); err != nil {
		return nil, err
	}
	for i, request := range requests {
		if request.RetryReason == "" {
			continue
		}
		facts = append(facts, SpecificationRetryFact{
			InvocationID: request.InvocationID, RetriedInvocationID: requests[i-1].InvocationID,
			Reason: request.RetryReason,
		})
	}
	return facts, nil
}

func specificationRequests(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) ([]specificationRequest, error) {
	key, present, err := tx.FirstSpecificationMarkerKey(ctx, runID)
	if err != nil || !present {
		return nil, err
	}
	var requests []specificationRequest
	for {
		entry, err := tx.GetOutbox(ctx, key)
		if errors.Is(err, store.ErrNotFound) && len(requests) > 0 {
			return requests, nil
		}
		if err != nil {
			return nil, err
		}
		request, err := decodeSpecificationRequest(entry)
		if err != nil {
			return nil, err
		}
		requests = append(requests, request)
		key = string(specificationInvocationID(runID, request.Iteration+1))
	}
}

func specificationTerminalFor(
	ctx context.Context, tx *store.ReadTx, request specificationRequest,
) (specificationTerminal, bool, error) {
	entry, err := tx.GetInbox(ctx, string(request.InvocationID))
	if errors.Is(err, store.ErrNotFound) {
		return specificationTerminal{}, false, nil
	}
	if err != nil {
		return specificationTerminal{}, false, err
	}
	terminal, err := decodeSpecificationTerminal(entry)
	if err != nil {
		return specificationTerminal{}, false, err
	}
	if terminal.InvocationID != request.InvocationID || terminal.Iteration != request.Iteration {
		return specificationTerminal{}, false, fmt.Errorf(
			"specification terminal %q disagrees with its request: %w", request.InvocationID, domain.ErrParentKeyMismatch)
	}
	return terminal, true, nil
}

func retryableSpecificationStatus(status exec.Status) bool {
	switch status {
	case exec.StatusFailed, exec.StatusCanceled, exec.StatusGone:
		return true
	case exec.StatusPending, exec.StatusRunning, exec.StatusCompleted, exec.StatusBlocked:
		return false
	}
	return false
}

func authenticateSpecificationRetryTransition(
	ctx context.Context, tx *store.ReadTx, run domain.Run, request, next specificationRequest,
) error {
	if next.RetryReason == "" ||
		!sameSpecificationRequest(next, nextSpecificationRetryRequest(request, next.RetryReason)) {
		return fmt.Errorf("specification request %q is not a retry of %q: %w",
			next.InvocationID, request.InvocationID, domain.ErrParentKeyMismatch)
	}
	card, err := tx.GetAttentionItem(ctx, specificationFailureItemID(request.InvocationID))
	if err != nil {
		return err
	}
	if !specificationFailureCardBinds(card, run) {
		return fmt.Errorf("specification retry %q failure card binding disagrees: %w",
			next.InvocationID, domain.ErrParentKeyMismatch)
	}
	if card.Status == domain.StatusSuperseded &&
		card.Conclusion != nil && card.Conclusion.Cause == domain.ConcludedBySupersession {
		return nil
	}
	if decision := card.Conclusion; decision != nil && decision.Decision != nil &&
		next.RetryReason == operatorSpecificationRetryReason(decision.Decision.CommandID) {
		return requireRetryCommandResolved(ctx, tx, card, decision.Decision.CommandID)
	}
	return fmt.Errorf("specification retry %q has no superseded failure card: %w",
		next.InvocationID, domain.ErrParentKeyMismatch)
}

func requireRetryCommandResolved(
	ctx context.Context, tx *store.ReadTx, card domain.AttentionItem, commandID string,
) error {
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return err
	}
	if !retryCommandResolved(command, card) {
		return fmt.Errorf("retry command %q did not resolve failure card %q: %w",
			commandID, card.ID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func retryCommandResolved(command domain.Command, card domain.AttentionItem) bool {
	return command.Action == domain.ActionRetry && command.ItemID == card.ID &&
		command.ItemVersion+1 == card.ItemVersion && command.PRHeadSHA == card.PRHeadSHA &&
		slices.Equal(command.ArtifactDigests, card.ArtifactDigests) &&
		command.Message == "" && len(command.Attachments) == 0 &&
		card.Type == domain.AttentionExecutionFailure && card.ExecutionFailure != nil &&
		card.ExecutionFailure.OffersSameAgentRetry() && card.Offers(domain.ActionRetry) &&
		card.Status == domain.StatusResolved && card.DecidedAt != nil &&
		card.Conclusion != nil && card.Conclusion.Cause == domain.ConcludedByDecision &&
		card.Conclusion.Decision != nil && card.Conclusion.Decision.CommandID == command.CommandID &&
		card.Conclusion.Decision.Action == domain.ActionRetry
}

func specificationRetryWithinBudget(
	ctx context.Context, tx *store.ReadTx, request specificationRequest,
) (bool, error) {
	verified, err := verifySpecificationChain(ctx, tx, request)
	if err != nil {
		return false, err
	}
	next := nextSpecificationRetryRequest(request, "budget")
	return next.Iteration-next.firstIteration()+1 <= verified.settings.MaxIterations, nil
}

func specificationFailureItemID(invocationID domain.InvocationID) domain.ItemID {
	return domain.ExecutionFailureItemID(invocationID)
}

func specificationFailureCardBinds(card domain.AttentionItem, run domain.Run) bool {
	return card.Type == domain.AttentionExecutionFailure && card.ProjectID == run.ProjectID &&
		card.Subject.Type == domain.SubjectRun && card.Subject.ID == domain.SubjectID(run.ID) &&
		card.Subject.RunID != nil && *card.Subject.RunID == run.ID
}
