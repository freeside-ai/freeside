package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func RecordExecutionExport(
	ctx context.Context,
	st *store.Store,
	executionExport domain.ExecutionExport,
	replay ProductionReplay,
	usage ClaudeUsageSink,
	logger *slog.Logger,
) error {
	if st == nil {
		return errors.New("record execution export: nil store")
	}
	var admission domain.ExecutionAdmission
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, executionExport.InvocationID)
		return err
	}); err != nil {
		return err
	}
	var operatorFeedback bool
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		operatorFeedback, err = authenticateOperatorFeedbackAttempt(
			ctx, tx, executionExport.InvocationID, admission.RunID, admission.StageID,
		)
		return err
	}); err != nil {
		return fmt.Errorf("authenticate operator-feedback export: %w", err)
	}
	if operatorFeedback {
		switch admission.OperatingMode {
		case domain.ModeAttendedDev:
			return recordExportOnly(ctx, st, executionExport, replay.Usage)
		case domain.ModeUnattended:
			return recordProductionExportAndReportUsage(ctx, st, executionExport, replay, usage, logger)
		}
		return fmt.Errorf("execution admission %q has invalid operating mode %q: %w",
			admission.InvocationID, admission.OperatingMode, domain.ErrInvalidOperatingMode)
	}
	switch admission.OperatingMode {
	case domain.ModeAttendedDev:
		return recordExportOnly(ctx, st, executionExport, replay.Usage)
	case domain.ModeUnattended:
		if IsSpecificationInvocationIdentity(
			executionExport.InvocationID, admission.RunID, admission.StageID,
		) {
			return recordExportOnly(ctx, st, executionExport, replay.Usage)
		}
		var discussion bool
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			discussion, err = authenticateSpecificationDiscussionExport(
				ctx, tx, executionExport.InvocationID, admission.RunID, admission.StageID,
			)
			return err
		}); err != nil {
			return fmt.Errorf("authenticate specification-discussion export: %w", err)
		}
		if discussion {
			return recordExportOnly(ctx, st, executionExport, replay.Usage)
		}
		var run domain.Run
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			run, err = tx.GetRun(ctx, admission.RunID)
			return err
		}); err != nil {
			return err
		}
		if _, err := (&productionPublicationWorkflow{store: st}).loadProductionRequest(ctx, run); err != nil {
			return err
		}
		return recordProductionExportAndReportUsage(ctx, st, executionExport, replay, usage, logger)
	}
	return fmt.Errorf("execution admission %q has invalid operating mode %q: %w",
		admission.InvocationID, admission.OperatingMode, domain.ErrInvalidOperatingMode)
}

func authenticateSpecificationDiscussionExport(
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
	if entry.Kind != KindSpecificationDiscussionRequested {
		return false, nil
	}
	return true, AuthenticateSpecificationDiscussionTransition(ctx, tx, entry, runID, stageID)
}

func recordProductionExportAndReportUsage(
	ctx context.Context,
	st *store.Store,
	executionExport domain.ExecutionExport,
	replay ProductionReplay,
	usage ClaudeUsageSink,
	logger *slog.Logger,
) error {
	if err := RecordProductionExecutionExport(ctx, st, executionExport, replay); err != nil {
		return err
	}
	reportClaudeUsageCapture(ctx, st, usage, logger, executionExport.InvocationID, replay.ClaudeUsage)
	return nil
}

func recordExportOnly(
	ctx context.Context,
	st *store.Store,
	executionExport domain.ExecutionExport,
	usage []exec.UsageMeasurement,
) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordExecutionExport(ctx, executionExport); err != nil {
			return err
		}
		_, err := tx.AppendUsageObservations(ctx, executionExport.InvocationID, usage)
		return err
	})
}

func RecordProductionExecutionExport(
	ctx context.Context,
	st *store.Store,
	executionExport domain.ExecutionExport,
	replay ProductionReplay,
) error {
	if st == nil {
		return errors.New("record production execution export: nil store")
	}
	if replay.InvocationID != executionExport.InvocationID ||
		replay.ObservedBaseSHA != executionExport.ObservedBaseSHA ||
		replay.HeadSHA != executionExport.HeadSHA ||
		replay.ManifestDigest != executionExport.ManifestDigest ||
		!sameOptionalDigest(replay.EvidenceManifestDigest, executionExport.EvidenceManifestDigest) ||
		(replay.CommitPlanDigest != nil) != executionExport.CommitPlanPresent ||
		!productionReplayPrecedesCompletion(replay.ImportOptions.CommitDate, executionExport.RecordedAt) {
		return fmt.Errorf("production replay disagrees with execution export: %w", domain.ErrParentKeyMismatch)
	}
	if err := validateProductionReplayRecord(replay); err != nil {
		return err
	}

	var (
		admission              domain.ExecutionAdmission
		run                    domain.Run
		publication            ProductionPublication
		remediation            *remediationInvocationRequest
		transition             authenticatedRemediationTransition
		previousTask           *productionPublicationTask
		alreadyReplaced        bool
		continuationFirst      bool
		prePublicationFeedback bool
		successor              *domain.PublicationSuccessor
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, executionExport.InvocationID)
		if err != nil {
			return err
		}
		run, err = tx.GetRun(ctx, admission.RunID)
		if err != nil {
			return err
		}
		if domain.HasOperatorFeedbackInvocationPrefix(executionExport.InvocationID) {
			entry, err := tx.GetOutbox(ctx, string(executionExport.InvocationID))
			if err != nil {
				return err
			}
			_, inherited, err := authenticateOperatorFeedbackTransition(ctx, tx, entry, run.ID, admission.StageID)
			if err != nil {
				return err
			}
			publication = inherited
			_, _, publishedParent, err := tx.FeedbackPublicationParent(ctx, executionExport.InvocationID)
			if err != nil {
				return err
			}
			if publishedParent {
				successor, err = preparePublicationSuccessor(ctx, tx, executionExport.InvocationID)
				return err
			}
			if err := authenticatePrePublicationFeedbackProducer(
				ctx, tx, run.ID, executionExport.InvocationID, publication,
			); err != nil {
				return err
			}
			prePublicationFeedback = true
			return nil
		}
		if round, ok := remediationRoundForInvocation(run.ID, executionExport.InvocationID); ok {
			entry, err := tx.GetOutbox(ctx, string(executionExport.InvocationID))
			if err != nil {
				return err
			}
			verified, err := authenticateRemediationInvocationTransition(
				ctx, tx, entry, run.ID, admission.StageID,
			)
			if err != nil || verified.request.Round != round {
				return errors.Join(err, domain.ErrParentKeyMismatch)
			}
			request := verified.request
			latestReview, err := tx.LatestReviewRecord(ctx, run.ID)
			if err != nil || latestReview.InvocationID != request.ReviewInvocationID ||
				latestReview.Round != request.Round || !verified.admitsReviewOutcome(latestReview.Outcome) {
				return errors.Join(err, domain.ErrParentKeyMismatch)
			}
			remediation, transition = &request, verified
			taskEntry, err := productionTaskForInvocation(ctx, tx, run.ID, executionExport.InvocationID)
			if errors.Is(err, store.ErrNotFound) && request.SuccessorPublicationID != "" {
				cycle, readErr := tx.GetPublicationSuccessor(ctx, run.ID, request.SuccessorPublicationID)
				if readErr != nil {
					return readErr
				}
				starts := cycle.EffectiveOrigin() == domain.PublicationSuccessorRemediation || cycle.RemediatesHandoffConflict()
				if starts && request.Round == cycle.ReviewRound-1 && cycle.AllowsRemediation(domain.RemediationInvocationIntent(request)) {
					publication, successor, continuationFirst = verified.publication, &cycle, true
					return nil
				}
			}
			if err != nil {
				return err
			}
			current, err := decodeProductionPublicationTask(taskEntry)
			if err != nil {
				return err
			}
			if current.reentersInPlace() {
				if !remediatesExternalFindings(*current.Successor, round) &&
					!current.Successor.AdmitsCheckFailureRemediation(domain.RemediationInvocationIntent(request)) {
					return domain.ErrImmutableTransition
				}
				publication, successor = verified.publication, current.Successor
				previous := current
				previousTask = &previous
				return nil
			}
			if !reflect.DeepEqual(current.Publication, verified.publication) {
				return domain.ErrParentKeyMismatch
			}
			publication = verified.publication
			successor = current.Successor
			switch current.ProducingInvocationID {
			case executionExport.InvocationID:
				alreadyReplaced = true
			case productionInvocationID(run.ID):
				previous := current
				previousTask = &previous
			default:
				if current.Successor != nil && current.ProducingInvocationID == current.Successor.FeedbackInvocationID {
					previous := current
					previousTask = &previous
					return nil
				}
				if current.Successor == nil && domain.HasOperatorFeedbackInvocationPrefix(current.ProducingInvocationID) {
					if err := authenticatePrePublicationFeedbackProducer(
						ctx, tx, run.ID, current.ProducingInvocationID, current.Publication,
					); err != nil {
						return err
					}
					previous := current
					previousTask = &previous
					return nil
				}
				if priorRound, ok := remediationRoundForInvocation(run.ID, current.ProducingInvocationID); !ok || priorRound >= round {
					return domain.ErrImmutableTransition
				}
				previous := current
				previousTask = &previous
			}
			return nil
		}
		entry, err := tx.GetOutbox(ctx, string(productionInvocationID(run.ID)))
		if err != nil {
			return err
		}
		request, err := authenticateProductionMarker(entry, run.ID)
		if err != nil {
			return err
		}
		publication = request.Publication
		return nil
	}); err != nil {
		return err
	}
	if remediation != nil {
		if admission.StageID != remediation.StageID ||
			remediation.BaseSHA != replay.ObservedBaseSHA {
			return fmt.Errorf("remediation export disagrees with its request: %w", domain.ErrParentKeyMismatch)
		}
		if previousTask != nil && (previousTask.HeadSHA != remediation.HeadSHA ||
			previousTask.admittedBaseSHA() != remediation.BaseSHA) {
			return fmt.Errorf("remediation export does not supersede the current candidate: %w",
				domain.ErrParentKeyMismatch)
		}
	} else if successor != nil {
		if executionExport.InvocationID != successor.FeedbackInvocationID ||
			admission.StageID != operatorFeedbackStageID(executionExport.InvocationID) {
			return domain.ErrParentKeyMismatch
		}
	} else if prePublicationFeedback {
		if admission.StageID != operatorFeedbackStageID(executionExport.InvocationID) {
			return domain.ErrParentKeyMismatch
		}
	} else if admission.StageID != productionStageID(run.ID) ||
		executionExport.InvocationID != productionInvocationID(run.ID) {
		return fmt.Errorf("production export disagrees with its initial stage: %w", domain.ErrParentKeyMismatch)
	}
	artifacts := make([]domain.Digest, 0, len(replay.Evidence.Entries))
	for _, entry := range replay.Evidence.Entries {
		artifacts = append(artifacts, domain.Digest(entry.Digest))
	}
	task := productionPublicationTask{
		Version: productionPublicationTaskVersion, RunID: run.ID, ProjectID: run.ProjectID,
		ProducingInvocationID: executionExport.InvocationID,
		VerificationID: productionVerificationInvocationIDForProducer(
			run.ID, executionExport.InvocationID),
		PublicationID: domain.ProductionPublicationInvocationID(run.ID),
		HeadSHA:       executionExport.HeadSHA, Artifacts: artifacts,
		Replay: replay, Publication: publication,
		Summary: fmt.Sprintf("Imported candidate %s over base %s.",
			executionExport.HeadSHA, executionExport.ObservedBaseSHA),
	}
	if successor != nil {
		task.Successor = successor
		task.PublicationID = successor.PublicationID()
	}
	if err := task.validate(); err != nil {
		return err
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	w := &productionPublicationWorkflow{store: st}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		currentAdmission, err := tx.GetExecutionAdmissionRecord(ctx, task.ProducingInvocationID)
		if err != nil {
			return err
		}
		currentRun, err := tx.GetRun(ctx, task.RunID)
		if err != nil {
			return err
		}
		expectedStage, stageFound := productionStageForInvocation(currentRun, task.ProducingInvocationID)
		if currentAdmission.ID != admission.ID || currentAdmission.RunID != task.RunID ||
			!stageFound || currentAdmission.StageID != expectedStage.ID {
			return fmt.Errorf("production publication admission disagrees with task: %w",
				domain.ErrParentKeyMismatch)
		}
		if currentRun.ProjectID != task.ProjectID {
			return fmt.Errorf("production publication run disagrees with task: %w",
				domain.ErrParentKeyMismatch)
		}
		resolvedPolicy, err := tx.GetResolvedPolicy(ctx, task.RunID)
		if err != nil {
			return err
		}
		if currentAdmission.TrustProfileDigest == nil {
			return fmt.Errorf("unattended production admission has no trust profile: %w",
				domain.ErrParentKeyMismatch)
		}
		profile, err := tx.GetTrustProfile(ctx, *currentAdmission.TrustProfileDigest)
		if err != nil {
			return err
		}
		if err := validateProductionReplayOptions(productionBinding{
			run: currentRun, admission: currentAdmission,
			resolvedPolicy: resolvedPolicy, profile: profile, replay: task.Replay,
		}, task.Publication); err != nil {
			return err
		}
		if err := tx.RecordExecutionExportRecord(ctx, executionExport); err != nil {
			return err
		}
		if _, err := tx.AppendUsageObservations(
			ctx, executionExport.InvocationID, replay.Usage,
		); err != nil {
			return err
		}
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, task.RunID); err != nil {
			if workflowAdvancementFenced(err) {
				return nil
			}
			return err
		}
		if task.Successor != nil {
			if err := tx.RecordPublicationSuccessor(ctx, *task.Successor); err != nil {
				return err
			}
		}
		reservation, err := publish.NewReservation(task.PublicationID, task.RunID)
		if err != nil {
			return err
		}
		if err := publish.ClaimInvocation(ctx, tx, reservation); err != nil {
			return err
		}
		key := task.intentKey()
		if remediation == nil {
			entry, _, err := tx.EnqueueOutbox(
				ctx, key, KindProductionPublicationRequested, payload)
			if err != nil {
				return err
			}
			if entry.Kind != KindProductionPublicationRequested || !bytes.Equal(entry.Payload, payload) {
				return fmt.Errorf("production publication task disagrees with stored row: %w",
					domain.ErrImmutableTransition)
			}
			return nil
		}
		requestEntry, err := tx.GetOutbox(ctx, string(remediation.InvocationID))
		if err != nil {
			return err
		}
		currentRequest, err := decodeRemediationRequest(requestEntry)
		if err != nil || !reflect.DeepEqual(currentRequest, *remediation) || !requestEntry.Dispatched() {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		latestReview, err := tx.LatestReviewRecord(ctx, task.RunID)
		if err != nil || latestReview.InvocationID != remediation.ReviewInvocationID ||
			latestReview.Round != remediation.Round || !transition.admitsReviewOutcome(latestReview.Outcome) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		currentEntry, err := tx.GetOutbox(ctx, key)
		if continuationFirst {
			if !errors.Is(err, store.ErrNotFound) {
				return errors.Join(err, domain.ErrImmutableTransition)
			}
			entry, _, err := tx.EnqueueOutbox(ctx, key, KindProductionPublicationRequested, payload)
			if err != nil || entry.Kind != KindProductionPublicationRequested || !bytes.Equal(entry.Payload, payload) {
				return errors.Join(err, domain.ErrImmutableTransition)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if alreadyReplaced {
			if currentEntry.Kind != KindProductionPublicationRequested ||
				!bytes.Equal(currentEntry.Payload, payload) {
				return domain.ErrImmutableTransition
			}
			return nil
		}
		if previousTask == nil || currentEntry.Dispatched() {
			return domain.ErrImmutableTransition
		}
		previousPayload, err := json.Marshal(previousTask)
		if err != nil || !bytes.Equal(currentEntry.Payload, previousPayload) {
			return errors.Join(err, domain.ErrImmutableTransition)
		}
		if _, promoted, err := tx.PromoteOutbox(
			ctx, key, KindProductionPublicationRequested, productionPublicationSupersedingKind,
			previousPayload, previousPayload,
		); err != nil || !promoted {
			return errors.Join(err, domain.ErrImmutableTransition)
		}
		entry, promoted, err := tx.PromoteOutbox(
			ctx, key, productionPublicationSupersedingKind, KindProductionPublicationRequested,
			previousPayload, payload,
		)
		if err != nil || !promoted || entry.Kind != KindProductionPublicationRequested ||
			!bytes.Equal(entry.Payload, payload) {
			return errors.Join(err, domain.ErrImmutableTransition)
		}
		return nil
	})
}
