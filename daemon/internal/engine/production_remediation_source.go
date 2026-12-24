package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func (w *productionPublicationWorkflow) loadRemediationSourceTree(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir string,
) (string, error) {
	if binding.remediation == nil {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	request := binding.remediation.request
	round, ok := remediationRoundForInvocation(task.RunID, task.ProducingInvocationID)
	if !ok || request.Round != round {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	if task.Successor != nil && (remediatesExternalFindings(*task.Successor, request.Round) ||
		task.Successor.AdmitsCheckFailureRemediation(domain.RemediationInvocationIntent(request))) {
		return w.loadReentryRemediationSourceTree(ctx, task, binding, request, checkoutDir)
	}
	if task.Successor != nil && task.Successor.AdmitsHandoffConflictRemediation(domain.RemediationInvocationIntent(request)) {
		return w.reentryTreeSHA(ctx, checkoutDir, request.BaseSHA)
	}
	var entry store.QueueEntry
	sourceTaskKey := task.intentKey()
	sourceCheckpointKey := productionVerificationCheckpointKey(task.RunID, request.HeadSHA, "")
	var continuationVerification domain.InvocationID
	if task.Successor != nil && task.Successor.EffectiveOrigin() == domain.PublicationSuccessorRemediation {
		sourceCheckpointKey += "/continuation/" + task.Successor.CommandID
		if request.Round == task.Successor.ReviewRound-1 {
			if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
				r, _, err := tx.PublicationContinuationIntent(ctx, task.RunID, task.Successor.CommandID)
				if err != nil {
					return err
				}
				row, err := tx.GetOutbox(ctx, r.SourceTaskKey)
				if err != nil {
					return err
				}
				source, err := decodeProductionPublicationTask(row)
				if err != nil {
					return err
				}
				sourceTaskKey = signet.PublicationReevaluationKey(task.RunID, task.Successor.ReevaluationCommandID)
				sourceCheckpointKey = productionVerificationCheckpointKey(task.RunID, request.HeadSHA, task.Successor.ReevaluationCommandID)
				continuationVerification = domain.InvocationID(string(source.VerificationID) + "/reevaluation/" + task.Successor.ReevaluationCommandID)
				return nil
			}); err != nil {
				return "", errors.Join(errRemediationSourceIdentity, err)
			}
		}
	}
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, sourceCheckpointKey)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return "", errors.Join(errRemediationSourceIdentity, err)
	}
	if err != nil {
		return "", remediationSourceReadError(ctx, err)
	}
	if entry.Kind != productionVerificationCheckpointKind {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	var checkpoint productionVerificationCheckpoint
	if err := strictjson.Decode(
		entry.Payload, &checkpoint, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return "", fmt.Errorf("decode remediation source checkpoint: %w",
			errors.Join(errRemediationSourceIdentity, err, domain.ErrParentKeyMismatch))
	}
	importDigest, err := digestJSON(checkpoint.Imported)
	if err != nil {
		return "", errors.Join(errRemediationSourceIdentity, err)
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(checkpoint.Artifacts)
	if err != nil {
		return "", errors.Join(errRemediationSourceIdentity, err)
	}
	authorization := checkpoint.Authorization
	noImage := binding.recipeBinding != nil
	var (
		storedAuthorization domain.CandidateAuthorization
		sourceImage         domain.ProjectImage
		prePubFeedbackValid bool
	)
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		storedAuthorization, err = tx.GetCandidateAuthorization(ctx, authorization.ID)
		if err != nil {
			return err
		}
		if task.Successor == nil && continuationVerification == "" {
			if producer, ok := prePublicationFeedbackProducerFromVerificationID(authorization.InvocationID); ok {
				if err := authenticatePrePublicationFeedbackProducer(
					ctx, tx, task.RunID, producer, task.Publication,
				); err != nil {
					return err
				}
				exported, err := tx.GetExecutionExportRecord(ctx, producer)
				if err != nil {
					return err
				}
				if exported.HeadSHA == request.HeadSHA && exported.ObservedBaseSHA == request.BaseSHA &&
					authorization.InvocationID == productionVerificationInvocationIDForProducer(task.RunID, producer) {
					prePubFeedbackValid = true
				}
			}
		}
		if noImage {
			return nil
		}
		sourceImage, err = tx.GetProjectImage(ctx, checkpoint.ProjectImage)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return "", errors.Join(errRemediationSourceIdentity, err)
	}
	if err != nil {
		return "", remediationSourceReadError(ctx, err)
	}
	versionMatches := checkpoint.Version == productionVerificationVersion &&
		checkpoint.HeadSHA == request.HeadSHA
	sourceVerificationValid := validRemediationSourceVerificationID(task.RunID, round, authorization.InvocationID)
	if continuationVerification != "" {
		sourceVerificationValid = authorization.InvocationID == continuationVerification
	}
	if task.Successor != nil && authorization.InvocationID == productionVerificationInvocationIDForProducer(task.RunID, task.Successor.FeedbackInvocationID) {
		sourceVerificationValid = true
	}
	if prePubFeedbackValid {
		sourceVerificationValid = true
	}
	var sourceRecipeValid bool
	if noImage {
		wantRecipe, err := binding.boundRecipe()
		if err != nil {
			return "", err
		}
		sourceRecipeValid = checkpoint.ProjectImage == "" &&
			authorization.VerificationRecipeDigest == wantRecipe
	} else {
		wantRecipe := sourceImage.RecipeDigest
		if binding.checksOnly() {
			var err error
			wantRecipe, err = binding.boundRecipe()
			if err != nil {
				return "", err
			}
		}
		sourceRecipeValid = sourceImage.ID == checkpoint.ProjectImage && sourceImage.Repository == authorization.Repo &&
			sourceImage.RepositoryID == binding.admission.Base.RepositoryID &&
			authorization.VerificationRecipeDigest == wantRecipe
	}
	if !versionMatches || checkpoint.TaskKey != sourceTaskKey ||
		checkpoint.Imported.CommitSHA != request.HeadSHA ||
		!validCommitSHA(checkpoint.Imported.TreeSHA) ||
		!importer.AllAdvisory(checkpoint.Imported.Findings, binding.profile.CandidateAutomationChanges) ||
		authorization.Validate() != nil ||
		authorization.ValidateAdvisoryStance(binding.profile.CandidateAutomationChanges) != nil ||
		authorization.Repo != binding.admission.Base.Repo ||
		authorization.BaseSHA != request.BaseSHA || authorization.HeadSHA != request.HeadSHA ||
		authorization.ImportResultDigest != importDigest ||
		authorization.EvidenceSnapshotDigest != evidenceDigest ||
		authorization.VerificationOutcome != domain.VerificationPassed ||
		!sourceVerificationValid ||
		!reflect.DeepEqual(storedAuthorization, authorization) ||
		!sourceRecipeValid {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	for _, artifact := range checkpoint.Artifacts {
		if err := verifyArtifactBlob(w.artifacts, artifact); err != nil {
			return "", fmt.Errorf("verify remediation source checkpoint artifact: %w",
				retryableOrTerminal(ctx, err, errRemediationSourceIdentity))
		}
	}
	return checkpoint.Imported.TreeSHA, nil
}

func (w *productionPublicationWorkflow) loadReentryRemediationSourceTree(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	request remediationInvocationRequest,
	checkoutDir string,
) (string, error) {
	key := reentryCheckpointKey(task.RunID, request.HeadSHA, task.Successor.PublicationID())
	var entry store.QueueEntry
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, key)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return "", errors.Join(errRemediationSourceIdentity, err)
	}
	if err != nil {
		return "", remediationSourceReadError(ctx, err)
	}
	if entry.Kind != productionReentryCheckpointKind {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	var checkpoint productionReentryCheckpoint
	if err := strictjson.Decode(
		entry.Payload, &checkpoint, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return "", fmt.Errorf("decode re-entry remediation source checkpoint: %w",
			errors.Join(errRemediationSourceIdentity, err, domain.ErrParentKeyMismatch))
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(checkpoint.Artifacts)
	if err != nil {
		return "", errors.Join(errRemediationSourceIdentity, err)
	}
	versionAgrees := checkpoint.Version == productionReentryCheckpointVersion ||
		(checkpoint.Version == productionReentryCheckpointVersionV2 && checkpoint.ReusedInvocationID == "")
	if !versionAgrees ||
		checkpoint.TaskKey != task.intentKey() ||
		checkpoint.BaseSHA != request.BaseSHA || checkpoint.HeadSHA != request.HeadSHA ||
		checkpoint.EvaluatedSHA != "" || !checkpoint.clean() ||
		!validCommitSHA(checkpoint.TreeSHA) ||
		checkpoint.EvidenceSnapshotDigest != evidenceDigest {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	source := binding
	if err := w.resolveVerificationImage(ctx, &source, request.HeadSHA); err != nil {
		if errors.Is(err, domain.ErrParentKeyMismatch) {
			return "", errors.Join(errRemediationSourceIdentity, err)
		}
		return "", remediationSourceReadError(ctx, err)
	}
	wantRecipe, err := binding.boundRecipe()
	if err != nil {
		return "", err
	}
	if checkpoint.ProjectImage != source.verificationImage().ID ||
		checkpoint.RecipeDigest != wantRecipe {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	for _, artifact := range checkpoint.Artifacts {
		if err := verifyArtifactBlob(w.artifacts, artifact); err != nil {
			return "", fmt.Errorf("verify re-entry remediation source checkpoint artifact: %w",
				retryableOrTerminal(ctx, err, errRemediationSourceIdentity))
		}
	}
	raw, err := loadVerificationReport(w.artifacts, checkpoint.Artifacts,
		checkpoint.reportInvocation(reentryVerificationInvocationID(*task.Successor)))
	if err != nil {
		return "", fmt.Errorf("load re-entry remediation source report: %w",
			retryableOrTerminal(ctx, err, errRemediationSourceIdentity))
	}
	report, err := verify.ParseReport(raw)
	if err != nil || !checkpoint.reportAgrees(report, request.BaseSHA, request.HeadSHA, "") {
		return "", errors.Join(errRemediationSourceIdentity, err, domain.ErrParentKeyMismatch)
	}
	input, _, err := loadRemediationInput(w.artifacts, request.InputArtifactDigest)
	if err != nil {
		return "", fmt.Errorf("load re-entry remediation source input: %w",
			retryableOrTerminal(ctx, err, errRemediationSourceIdentity))
	}
	if input.BaseSHA != request.BaseSHA || input.HeadSHA != request.HeadSHA {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	scratch, err := os.MkdirTemp(w.workDir, ".remediation-source-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	_, rebuilt, err := patchedTree(ctx, scratch, checkoutDir, request.BaseSHA, input.CandidatePatchBase64)
	if err != nil {
		return "", fmt.Errorf("rebuild re-entry remediation source tree: %w",
			retryableOrTerminal(ctx, err, errRemediationSourceIdentity))
	}
	if rebuilt != checkpoint.TreeSHA {
		return "", errors.Join(errRemediationSourceIdentity, domain.ErrParentKeyMismatch)
	}
	return checkpoint.TreeSHA, nil
}

func retryableOrTerminal(ctx context.Context, err error, sentinel error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if productionPublicationRetryableFailure(err) {
		return err
	}
	return errors.Join(sentinel, err)
}

func remediationSourceReadError(ctx context.Context, err error) error {
	return retryableOrTerminal(ctx, err, errRemediationSourceIdentity)
}

func prePublicationFeedbackProducerFromVerificationID(
	verificationID domain.InvocationID,
) (domain.InvocationID, bool) {
	producer, ok := strings.CutPrefix(string(verificationID), "verify-")
	if !ok {
		return "", false
	}
	id := domain.InvocationID(producer)
	if !domain.HasOperatorFeedbackInvocationPrefix(id) {
		return "", false
	}
	return id, true
}

func validRemediationSourceVerificationID(
	runID domain.RunID,
	currentRound int,
	invocationID domain.InvocationID,
) bool {
	if invocationID == productionVerificationInvocationID(runID) {
		return true
	}
	for round := 1; round < currentRound; round++ {
		if invocationID == productionVerificationInvocationIDForProducer(
			runID, remediationInvocationID(runID, round),
		) {
			return true
		}
	}
	return false
}
