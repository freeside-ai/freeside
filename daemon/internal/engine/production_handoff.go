package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	productionHandoffStopKind    = "production_handoff_stop"
	productionHandoffStopVersion = "freeside.production-handoff-stop/v1"
)

type productionHandoffStop struct {
	Version   string            `json:"version"`
	TaskKey   string            `json:"task_key"`
	HeadSHA   string            `json:"head_sha"`
	TipSHA    string            `json:"tip_sha"`
	MergeSHA  string            `json:"merge_sha"`
	Artifacts []domain.Artifact `json:"artifacts"`
}

func handoffCheckpointKey(task productionPublicationTask) string {
	return productionVerificationCheckpointKey(task.RunID, task.HeadSHA, "") +
		"/handoff/" + string(task.handoffID())
}

func handoffStopKey(task productionPublicationTask) string {
	return productionVerificationCheckpointKey(task.RunID, task.HeadSHA, "") +
		"/handoff-stop/" + string(task.handoffID())
}

func handoffVerificationInvocationID(task productionPublicationTask) domain.InvocationID {
	return domain.InvocationID("verify-handoff-" + string(task.handoffID()))
}

func (w *productionPublicationWorkflow) reconcileHandoff(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkout PublicationCheckout,
	checkoutDir string,
	checkpoint productionVerificationCheckpoint,
) (domain.HandoffCheck, *productionTaskOutcome, error) {
	unsealed, err := w.unsealedCommittedIntent(ctx, task)
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	if unsealed {
		return domain.HandoffCheck{}, nil, fmt.Errorf(
			"publication %s has an intent committed before handoff checks and no sealed tip: %w",
			task.PublicationID, domain.ErrParentKeyMismatch)
	}
	check, sealedNow, err := w.sealHandoffTip(ctx, task, binding)
	if err != nil {
		outcome, err := w.publicationTransportFailure(ctx, task, "resolve the handoff tip", err)
		return domain.HandoffCheck{}, &outcome, err
	}
	if check.Proved() {
		return check, nil, nil
	}
	block := func(reason string, artifacts []domain.Artifact) (domain.HandoffCheck, *productionTaskOutcome, error) {
		outcome, err := w.blockHandoff(ctx, task, binding, checkpoint, artifacts, reason)
		return domain.HandoffCheck{}, &outcome, err
	}
	if task.HeadSHA == check.TipSHA {
		return block(productionBlockBaseAdvanced, checkpoint.Artifacts)
	}
	transport, ok := w.transport.(interface {
		ProspectiveMergeOnto(context.Context, PublicationCheckout, string, string) (string, error)
	})
	if !ok {
		return domain.HandoffCheck{}, nil, errors.New(
			"publication transport does not support a merge onto the handoff tip")
	}
	merge, err := transport.ProspectiveMergeOnto(ctx, checkout, check.TipSHA, task.HeadSHA)
	if err != nil {
		var conflict *publish.MergeConflictError
		if errors.As(err, &conflict) {
			return w.remediateHandoffConflict(ctx, task, binding, checkpoint, check, checkoutDir,
				handoffConflict{cause: domain.HandoffConflictTextual, merge: conflict})
		}
		if errors.Is(err, publish.ErrRemoteMissingBase) {
			if sealedNow {
				return domain.HandoffCheck{}, nil, productionPublicationRetryableError(
					fmt.Errorf("handoff tip %s is newer than this pass's checkout: %w", check.TipSHA, err))
			}
			return block(productionBlockBaseAdvanced, checkpoint.Artifacts)
		}
		outcome, err := w.publicationTransportFailure(ctx, task, "build the handoff merge", err)
		return domain.HandoffCheck{}, &outcome, err
	}
	identity := check.MergeIdentity()
	identity.MergeSHA = merge
	if err := identity.Validate(); err != nil {
		return domain.HandoffCheck{}, nil, fmt.Errorf("handoff merge: %w", errors.Join(err, domain.ErrParentKeyMismatch))
	}
	createdAt, err := w.taskRecordedAt(ctx, task)
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	cycle := binding
	cycle.admission.Base.BaseSHA = check.TipSHA
	cycle.evaluatedSHA = merge
	cycle.remediation = nil
	cycle.reentry = &reentryCycle{createdAt: createdAt, admittedBaseSHA: binding.admission.Base.BaseSHA}
	stop, stopped, err := w.loadHandoffStop(ctx, task, check)
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	if stopped {
		if stop.MergeSHA != merge {
			return domain.HandoffCheck{}, nil, fmt.Errorf(
				"handoff stop of %s names merge %s, the tip and head now merge to %s: %w",
				task.handoffID(), stop.MergeSHA, merge, domain.ErrParentKeyMismatch)
		}
		return block(productionBlockHandoffVerification, stop.Artifacts)
	}
	cycle, err = w.resolveCordonedCycleRecipe(ctx, cycle, checkoutDir)
	if err != nil {
		var unreadable *unreadableDefaultBranchRecipeError
		if errors.As(err, &unreadable) {
			reason := domain.PublicationBlockDefaultBranchRecipeUnreadable(unreadable.commit)
			if task.reentersInPlace() {
				reason = fmt.Sprintf(
					"Handoff check stopped because the default branch has no readable verification recipe at commit %s (%s). Add a readable .freeside/verify.json to the default branch and rerun the work.",
					unreadable.commit, reentryQuoted(unreadable.Error()))
			}
			return block(reason, checkpoint.Artifacts)
		}
		return domain.HandoffCheck{}, nil, err
	}
	if err := w.resolveVerificationImage(ctx, &cycle, merge); err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	verifyTask := task
	verifyTask.VerificationID = handoffVerificationInvocationID(task)
	key := handoffCheckpointKey(task)
	stored, found, err := w.loadReentryCheckpoint(ctx, key, verifyTask, cycle)
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	if !found {
		stored, err = w.verifyReentry(ctx, key, verifyTask, cycle, checkoutDir)
		if verificationMemoryLimit(err) {
			if err := w.recordVerificationStopped(ctx, verifyTask); err != nil {
				return domain.HandoffCheck{}, nil, err
			}
			return block(productionBlockMemoryLimit, checkpoint.Artifacts)
		}
		if account, stop := handoffStopAccount(task, check.TipSHA, merge, binding.image.ImageRef, err); stop {
			if err := w.recordVerificationStopped(ctx, verifyTask); err != nil {
				return domain.HandoffCheck{}, nil, err
			}
			artifacts, err := w.recordHandoffStop(ctx, task, cycle, check, merge, account, createdAt)
			if err != nil {
				return domain.HandoffCheck{}, nil, err
			}
			return block(productionBlockHandoffVerification, artifacts)
		}
		if err != nil {
			return domain.HandoffCheck{}, nil, err
		}
		if err := w.runAfterVerification("handoff verification"); err != nil {
			return domain.HandoffCheck{}, nil, err
		}
	}
	if stored.Outcome == domain.VerificationFailed {
		conflict := handoffConflict{
			cause: domain.HandoffConflictMergeVerificationFailed, verification: stored.Artifacts,
		}
		comparison, compared, err := w.loadBaseComparison(ctx, key, task, check.TipSHA)
		if err != nil {
			return domain.HandoffCheck{}, nil, err
		}
		if compared {
			conflict.comparison = &comparison
		}
		if conflict.tipAloneFails() {
			return block(conflict.blockReason(), conflict.blockArtifacts(checkpoint))
		}
		return w.remediateHandoffConflict(ctx, task, binding, checkpoint, check, checkoutDir, conflict)
	}
	if !stored.clean() {
		return block(productionBlockHandoffVerification, stored.Artifacts)
	}
	proved, err := w.proveHandoffMerge(ctx, cycle, check, identity)
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	return proved, nil, nil
}

func (w *productionPublicationWorkflow) sealHandoffTip(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (check domain.HandoffCheck, sealedNow bool, err error) {
	check, found, err := w.loadHandoffCheck(ctx, task)
	if err != nil || found {
		return check, false, err
	}
	if w.publisher == nil {
		return domain.HandoffCheck{}, false, errors.New("handoff: no publisher to audit the target tip")
	}
	base := binding.admission.Base
	audit, err := w.publisher.AuditHandoffTip(ctx, base.Repo, base.BaseRef)
	if err != nil {
		return domain.HandoffCheck{}, false, err
	}
	check = domain.HandoffCheck{
		RunID: task.RunID, PublicationID: task.handoffID(), HeadSHA: task.HeadSHA,
		EvidenceBaseSHA: base.BaseSHA, TipSHA: audit.AuditedCommitSHA,
	}
	if err := w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		record, err := tx.RecordWorkflowAudit(ctx, audit)
		if err != nil {
			return fmt.Errorf("record handoff workflow audit: %w", err)
		}
		check.WorkflowAuditID = record.ID
		return tx.SealHandoffTip(ctx, check, w.now().UTC())
	}); err != nil {
		return domain.HandoffCheck{}, false, err
	}
	return check, true, nil
}

func (w *productionPublicationWorkflow) loadHandoffCheck(
	ctx context.Context, task productionPublicationTask,
) (check domain.HandoffCheck, found bool, err error) {
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		check, err = tx.GetHandoffCheck(ctx, task.RunID, task.handoffID())
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.HandoffCheck{}, false, nil
	}
	if err == nil && check.HeadSHA != task.HeadSHA {
		err = fmt.Errorf("handoff check of %s names head %s, task publishes %s: %w",
			task.handoffID(), check.HeadSHA, task.HeadSHA, domain.ErrParentKeyMismatch)
	}
	return check, err == nil, err
}

func (w *productionPublicationWorkflow) unsealedCommittedIntent(
	ctx context.Context, task productionPublicationTask,
) (bool, error) {
	_, sealed, err := w.loadHandoffCheck(ctx, task)
	if err != nil || sealed {
		return false, err
	}
	return w.hasPendingPublicationIntent(ctx, task.PublicationID)
}

func (w *productionPublicationWorkflow) proveHandoffMerge(
	ctx context.Context,
	binding productionBinding,
	check domain.HandoffCheck,
	identity domain.ProspectiveMergeIdentity,
) (domain.HandoffCheck, error) {
	resolutions, err := productionReadinessResolutions(binding, w.store.VerificationFloorRegistryGeneration())
	if err != nil {
		return domain.HandoffCheck{}, err
	}
	var cleanVerification *domain.RequirementResolution
	for i := range resolutions {
		if resolutions[i].CheckClass == domain.CheckClassCleanVerification {
			cleanVerification = &resolutions[i]
		}
	}
	if cleanVerification == nil {
		return domain.HandoffCheck{}, fmt.Errorf("production readiness resolves no clean verification: %w",
			domain.ErrParentKeyMismatch)
	}
	tip := binding.admission.Base
	tip.BaseSHA = check.TipSHA
	recipe, err := binding.boundRecipe()
	if err != nil {
		return domain.HandoffCheck{}, err
	}
	proof, err := domain.NewProspectiveMergeCheckProof(*cleanVerification, identity, tip, recipe)
	if err != nil {
		return domain.HandoffCheck{}, err
	}
	merge := domain.HandoffMerge{MergeSHA: identity.MergeSHA, VerificationProofDigest: proof.Digest}
	if err := w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordRequirementResolution(ctx, *cleanVerification); err != nil {
			return err
		}
		if err := tx.RecordCheckProof(ctx, proof); err != nil {
			return err
		}
		return tx.ProveHandoffMerge(ctx, check.RunID, check.PublicationID, merge, w.now().UTC())
	}); err != nil {
		return domain.HandoffCheck{}, err
	}
	check.Merge = &merge
	return check, nil
}

func (w *productionPublicationWorkflow) blockHandoff(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	artifacts []domain.Artifact,
	reason string,
) (productionTaskOutcome, error) {
	if task.reentersInPlace() {
		return w.stopReentryCycle(ctx, task, binding.checksOnly(), reason, artifacts)
	}
	facts, err := definitivePublishBlockFacts(reason)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	return w.completeBlockedTask(ctx, task, binding.run, binding.checksOnly(), checkpoint.Imported, artifacts,
		reason, productionShadowStopBlockActions, facts)
}

func handoffStopAccount(
	task productionPublicationTask, tipSHA, mergeSHA string, imageRef domain.ImageRef, err error,
) (string, bool) {
	subject := fmt.Sprintf("candidate %s merged into target tip %s (merge %s)", task.HeadSHA, tipSHA, mergeSHA)
	var refused *reentryRebuildRefusal
	if errors.As(err, &refused) {
		return fmt.Sprintf(
			"%s\n\n"+
				"Freeside did not verify %s. The merge's dependency manifests differ from the ones project image %s was built with, and Freeside rebuilds an image without a person only for a change inside the project's policy. No verification command ran, and nothing was published.\n\n"+
				"Rerun the work against the current base once the change is within the project's policy, or rebuild the project image.\n",
			rebuildRefusedLine(refused.refusal), subject, imageRef), true
	}
	var unavailable *hostVerificationUnavailable
	if errors.As(err, &unavailable) {
		return fmt.Sprintf(
			"%s\n\n"+
				"Freeside did not verify %s. No verification command ran, and nothing was published.\n\n"+
				"Configure and prove the executor (freesided -macverify-root and -run-conformance), then rerun the work against the current base.\n",
			hostVerificationRefusedLine(unavailable), subject), true
	}
	var history *selfCheckHistoryRefused
	if errors.As(err, &history) {
		return fmt.Sprintf(
			"%s\n\n"+
				"Freeside did not verify %s. No verification command ran, and nothing was published.\n\n"+
				"%s, then rerun the work against the current base.\n",
			selfCheckHistoryRefusedLine(history), subject, history.remedy()), true
	}
	if cause, ok := unverifiableTreeCause(err); ok {
		return fmt.Sprintf(
			"Handoff merge cannot be verified: %s (%s).\n\n"+
				"Freeside could not verify %s, and nothing was published.\n\n"+
				"Change the pull request so the merged tree can be verified, then rerun the work against the current base.\n",
			cause, reentryQuoted(err.Error()), subject), true
	}
	if errors.Is(err, domain.ErrProjectImageIncompatible) {
		return fmt.Sprintf(
			"Project image cannot serve target tip %s (%s).\n\n"+
				"Freeside did not verify %s, because no project image this run may verify with serves the tip (the run was admitted with project image %s). No verification command ran, and nothing was published.\n\n"+
				"Rerun the work with a project image that serves the tip.\n",
			tipSHA, reentryQuoted(err.Error()), subject, imageRef), true
	}
	return "", false
}

func (w *productionPublicationWorkflow) recordHandoffStop(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	check domain.HandoffCheck,
	mergeSHA, account string,
	createdAt time.Time,
) ([]domain.Artifact, error) {
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return nil, err
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return nil, err
	}
	evidence, err := daemonVerificationEvidence(handoffVerificationInvocationID(task), task.HeadSHA,
		recipe, account, createdAt, recipes)
	if err != nil {
		return nil, err
	}
	artifacts, err := w.storeVerificationEvidence([]verify.Evidence{evidence})
	if err != nil {
		return nil, err
	}
	stop := productionHandoffStop{
		Version: productionHandoffStopVersion, TaskKey: task.intentKey(),
		HeadSHA: task.HeadSHA, TipSHA: check.TipSHA, MergeSHA: mergeSHA,
		Artifacts: artifacts,
	}
	payload, err := json.Marshal(stop)
	if err != nil {
		return nil, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionBefore); err != nil {
		return nil, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, artifact := range artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		entry, _, err := tx.RecordInbox(ctx, handoffStopKey(task), productionHandoffStopKind, payload)
		if err != nil {
			return err
		}
		if entry.Kind != productionHandoffStopKind || !bytes.Equal(entry.Payload, payload) {
			return fmt.Errorf("handoff stop of %s disagrees with stored row: %w",
				task.handoffID(), domain.ErrImmutableTransition)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionAfter); err != nil {
		return nil, err
	}
	return artifacts, nil
}

func (w *productionPublicationWorkflow) loadHandoffStop(
	ctx context.Context, task productionPublicationTask, check domain.HandoffCheck,
) (productionHandoffStop, bool, error) {
	var entry store.QueueEntry
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, handoffStopKey(task))
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return productionHandoffStop{}, false, nil
	}
	if err != nil {
		return productionHandoffStop{}, false, err
	}
	if entry.Kind != productionHandoffStopKind {
		return productionHandoffStop{}, false, fmt.Errorf("handoff stop of %s has kind %q: %w",
			task.handoffID(), entry.Kind, domain.ErrParentKeyMismatch)
	}
	var stop productionHandoffStop
	if err := strictjson.Decode(
		entry.Payload, &stop, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return productionHandoffStop{}, false, fmt.Errorf("decode handoff stop of %s: %w",
			task.handoffID(), errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if stop.Version != productionHandoffStopVersion || stop.TaskKey != task.intentKey() ||
		stop.HeadSHA != task.HeadSHA || stop.TipSHA != check.TipSHA ||
		!validCommitSHA(stop.MergeSHA) || len(stop.Artifacts) != 1 {
		return productionHandoffStop{}, false, fmt.Errorf("handoff stop of %s disagrees with task: %w",
			task.handoffID(), domain.ErrParentKeyMismatch)
	}
	for _, artifact := range stop.Artifacts {
		if err := verifyArtifactBlob(w.artifacts, artifact); err != nil {
			return productionHandoffStop{}, false, fmt.Errorf("verify handoff stop artifact: %w",
				retryableOrTerminal(ctx, err, domain.ErrParentKeyMismatch))
		}
	}
	return stop, true, nil
}

func (w *productionPublicationWorkflow) withPublishedHandoff(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	readiness productionReadiness,
) (productionReadiness, domain.HandoffCheck, error) {
	check, found, err := w.loadHandoffCheck(ctx, task)
	if err != nil {
		return productionReadiness{}, domain.HandoffCheck{}, err
	}
	if !found {
		return productionReadiness{}, domain.HandoffCheck{}, fmt.Errorf(
			"published %s has no sealed handoff check: %w", task.handoffID(), domain.ErrParentKeyMismatch)
	}
	if !check.Proved() {
		return productionReadiness{}, domain.HandoffCheck{}, fmt.Errorf(
			"published %s has an unproved handoff merge onto tip %s: %w",
			task.handoffID(), check.TipSHA, domain.ErrParentKeyMismatch)
	}
	merge := ""
	if check.Merge != nil {
		merge = check.Merge.MergeSHA
	}
	readiness, err = readiness.withHandoff(check.TipSHA, merge)
	if err != nil {
		return productionReadiness{}, domain.HandoffCheck{}, err
	}
	return readiness, check, nil
}

func (w *productionPublicationWorkflow) handoffBlockArtifacts(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) ([]domain.Artifact, error) {
	check, found, err := w.loadHandoffCheck(ctx, task)
	if err != nil {
		return nil, err
	}
	if !found || !check.Moved() || check.Merge != nil {
		return nil, fmt.Errorf("handoff verification block of %s has no failed merge: %w",
			task.handoffID(), domain.ErrParentKeyMismatch)
	}
	stop, stopped, err := w.loadHandoffStop(ctx, task, check)
	if err != nil {
		return nil, err
	}
	if stopped {
		return stop.Artifacts, nil
	}
	merge, recipe, err := w.loadHandoffCheckpointMerge(ctx, task)
	if err != nil {
		return nil, err
	}
	cycle := binding
	cycle.admission.Base.BaseSHA = check.TipSHA
	cycle.evaluatedSHA = merge
	cycle.remediation = nil
	if cycle.checksOnly() {
		cycle.cordonedRecipe = recipe
	}
	if err := w.resolveVerificationImage(ctx, &cycle, merge); err != nil {
		return nil, err
	}
	verifyTask := task
	verifyTask.VerificationID = handoffVerificationInvocationID(task)
	stored, found, err := w.loadReentryCheckpoint(ctx, handoffCheckpointKey(task), verifyTask, cycle)
	if err != nil {
		return nil, err
	}
	if !found || stored.clean() {
		return nil, fmt.Errorf("handoff verification block of %s has no failed verification: %w",
			task.handoffID(), domain.ErrParentKeyMismatch)
	}
	return w.withBaseComparison(ctx, handoffCheckpointKey(task), task, check.TipSHA, stored.Artifacts)
}

func (w *productionPublicationWorkflow) loadHandoffCheckpointMerge(
	ctx context.Context, task productionPublicationTask,
) (string, domain.Digest, error) {
	var (
		merge  string
		recipe domain.Digest
	)
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, handoffCheckpointKey(task))
		if err != nil {
			return err
		}
		var row struct {
			EvaluatedSHA string        `json:"evaluated_sha"`
			RecipeDigest domain.Digest `json:"recipe_digest"`
		}
		if entry.Kind != productionReentryCheckpointKind {
			return domain.ErrParentKeyMismatch
		}
		if err := json.Unmarshal(entry.Payload, &row); err != nil {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		merge = row.EvaluatedSHA
		recipe = row.RecipeDigest
		return nil
	})
	if err == nil && merge == "" {
		err = fmt.Errorf("handoff checkpoint of %s names no merge: %w", task.handoffID(), domain.ErrParentKeyMismatch)
	}
	return merge, recipe, err
}

func (w *productionPublicationWorkflow) taskRecordedAt(
	ctx context.Context, task productionPublicationTask,
) (recordedAt time.Time, err error) {
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, task.intentKey())
		if err != nil {
			return err
		}
		recordedAt = entry.CreatedAt.UTC()
		return nil
	})
	if err == nil && recordedAt.IsZero() {
		err = fmt.Errorf("task row %q has no recorded time: %w", task.intentKey(), domain.ErrParentKeyMismatch)
	}
	return recordedAt, err
}

func derefOutcome(outcome *productionTaskOutcome) productionTaskOutcome {
	if outcome == nil {
		return productionTaskOutcome{}
	}
	return *outcome
}

type handoffConflict struct {
	cause        domain.HandoffConflictCause
	merge        *publish.MergeConflictError
	verification []domain.Artifact
	comparison   *productionBaseComparison
}

func (c handoffConflict) tipAloneFails() bool {
	return c.comparison != nil && c.comparison.Outcome == verify.BaseOutcomeFailed
}

func (c handoffConflict) blockReason() string {
	if c.cause == domain.HandoffConflictTextual {
		return productionBlockHandoffConflict
	}
	return productionBlockHandoffVerification
}

func (c handoffConflict) blockArtifacts(checkpoint productionVerificationCheckpoint) []domain.Artifact {
	if c.cause == domain.HandoffConflictTextual {
		return checkpoint.Artifacts
	}
	if c.comparison == nil {
		return c.verification
	}
	return append(slices.Clone(c.verification), c.comparison.Artifact)
}

func (w *productionPublicationWorkflow) remediateHandoffConflict(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	check domain.HandoffCheck,
	checkoutDir string,
	conflict handoffConflict,
) (domain.HandoffCheck, *productionTaskOutcome, error) {
	block := func() (domain.HandoffCheck, *productionTaskOutcome, error) {
		outcome, err := w.blockHandoff(ctx, task, binding, checkpoint,
			conflict.blockArtifacts(checkpoint), conflict.blockReason())
		return domain.HandoffCheck{}, &outcome, err
	}
	successor, prior, ok, err := w.handoffConflictSuccessor(ctx, task, check, conflict.cause)
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	if !ok {
		return block()
	}
	intent, err := w.prepareHandoffConflictRemediation(ctx, task, successor, prior, check, checkoutDir, conflict)
	if errors.Is(err, ErrRemediationInputUndeliverable) {
		return block()
	}
	if err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return intent.persistHandoffConflict(ctx, tx, task, successor)
	}); err != nil {
		return domain.HandoffCheck{}, nil, err
	}
	return domain.HandoffCheck{}, &productionTaskOutcome{completed: true}, nil
}

func (w *productionPublicationWorkflow) handoffConflictSuccessor(
	ctx context.Context, task productionPublicationTask, check domain.HandoffCheck, cause domain.HandoffConflictCause,
) (domain.PublicationSuccessor, domain.ReviewRecord, bool, error) {
	none := domain.PublicationSuccessor{}
	if check.WorkflowAuditID == 0 || task.reevaluation != nil || task.continuation != nil ||
		(task.Successor != nil && task.Successor.CarriesForeignHead()) {
		return none, domain.ReviewRecord{}, false, nil
	}
	limit, err := w.reviewHardRoundLimit(ctx, task.RunID)
	if err != nil {
		return none, domain.ReviewRecord{}, false, err
	}
	var (
		prior domain.ReviewRecord
		taken bool
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		prior, err = tx.LatestReviewRecord(ctx, task.RunID)
		if err != nil {
			return err
		}
		_, err = tx.GetOutbox(ctx, string(remediationInvocationID(task.RunID, prior.Round)))
		taken = err == nil
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return none, domain.ReviewRecord{}, false, err
	}
	if prior.HeadSHA != task.HeadSHA || prior.BaseSHA != check.EvidenceBaseSHA {
		return none, domain.ReviewRecord{}, false, fmt.Errorf(
			"handoff conflict of %s: latest review covers %s at %s, the handoff checked %s at %s: %w",
			task.PublicationID, prior.HeadSHA, prior.BaseSHA, task.HeadSHA, check.EvidenceBaseSHA,
			domain.ErrParentKeyMismatch)
	}
	if taken || prior.Round+1 > limit {
		return none, domain.ReviewRecord{}, false, nil
	}
	successor := domain.PublicationSuccessor{
		Version: domain.PublicationHandoffConflictVersion, Origin: domain.PublicationSuccessorHandoffConflict,
		RunID: task.RunID, PredecessorItemID: task.readyItemID(),
		PriorReviewInvocationID: prior.InvocationID, ReviewRound: prior.Round + 1,
		Reentry:              &domain.PublicationSuccessorReentry{BaseSHA: check.TipSHA, HeadSHA: task.HeadSHA},
		HandoffConflictCause: cause,
		FirstPublication:     task.Successor == nil || task.Successor.MakesFirstPublication(),
	}
	return successor, prior, true, successor.Validate()
}

func (w *productionPublicationWorkflow) prepareHandoffConflictRemediation(
	ctx context.Context,
	task productionPublicationTask,
	successor domain.PublicationSuccessor,
	prior domain.ReviewRecord,
	check domain.HandoffCheck,
	checkoutDir string,
	conflict handoffConflict,
) (*preparedRemediationIntent, error) {
	var initial domain.AgentInvocation
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		initial, err = tx.GetAgentInvocation(ctx, productionInvocationID(task.RunID))
		return err
	}); err != nil {
		return nil, err
	}
	if len(initial.InputIDs) != 1 {
		return nil, domain.ErrParentKeyMismatch
	}
	account, err := w.handoffConflictAccount(check, conflict, handoffVerificationInvocationID(task))
	if err != nil {
		return nil, err
	}
	patch, err := remediationCandidatePatch(ctx, w.workDir, checkoutDir, check.EvidenceBaseSHA, task.HeadSHA)
	if err != nil {
		return nil, err
	}
	input := remediationInput{
		Version: remediationInputVersion, RunID: task.RunID, Round: prior.Round,
		BaseSHA: check.TipSHA, HeadSHA: task.HeadSHA,
		Instruction:          handoffConflictInstruction,
		CandidatePatchBase64: patch,
		Findings:             []domain.Finding{},
		HandoffConflict:      &account,
	}
	intent, err := w.prepareUnadjudicatedRemediation(task, initial, prior, input, successor, "handoff")
	if err != nil {
		return nil, err
	}
	if !successor.AdmitsHandoffConflictRemediation(domain.RemediationInvocationIntent(intent.request)) {
		return nil, fmt.Errorf("handoff remediation request outside its authority: %w", domain.ErrParentKeyMismatch)
	}
	return intent, nil
}

func (w *productionPublicationWorkflow) prepareUnadjudicatedRemediation(
	task productionPublicationTask,
	initial domain.AgentInvocation,
	review domain.ReviewRecord,
	input remediationInput,
	successor domain.PublicationSuccessor,
	label string,
) (*preparedRemediationIntent, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > exec.ProductionMaxInputBytes {
		return nil, errors.Join(ErrRemediationInputUndeliverable, fmt.Errorf(
			"%s remediation input is %d bytes, limit %d: %w",
			label, len(body), exec.ProductionMaxInputBytes, strictjson.ErrLimitExceeded))
	}
	digest := domain.Digest(contentaddr.Sum(body))
	if _, err := w.artifacts.Put(digest, bytes.NewReader(body)); err != nil {
		return nil, fmt.Errorf("store %s remediation input: %w", label, err)
	}
	artifactID := remediationInputArtifactID(task.RunID, input.Round)
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: artifactID, Type: domain.ArtifactKindEvidence, Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: review.InvocationID,
			HeadBinding: domain.HeadBound, SourceHeadSHA: input.HeadSHA,
			SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(body)),
			CreatedAt: w.now().UTC(), Source: domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, w.operatorRecipes)
	if err != nil {
		return nil, err
	}
	invocationID := remediationInvocationID(task.RunID, input.Round)
	invocation, err := domain.NewAgentInvocation(
		invocationID, []domain.ArtifactID{initial.InputIDs[0], artifactID}, nil, 0)
	if err != nil {
		return nil, err
	}
	request := remediationInvocationRequest{
		Version: remediationRequestVersion, InvocationID: invocationID,
		RunID: task.RunID, StageID: remediationStageID(task.RunID, input.Round),
		Round: input.Round, ReviewInvocationID: review.InvocationID,
		InputArtifactID: artifactID, InputArtifactDigest: digest,
		BaseSHA: input.BaseSHA, HeadSHA: input.HeadSHA,
		SuccessorPublicationID: successor.PublicationID(),
	}
	payload, err := encodeRemediationRequest(request)
	if err != nil {
		return nil, err
	}
	return &preparedRemediationIntent{
		request: request, payload: payload, artifact: artifact, invocation: invocation,
		stage:        domain.Stage{ID: request.StageID, RunID: request.RunID, Name: productionStageName},
		publication:  task,
		reviewRecord: review,
	}, nil
}

func (w *productionPublicationWorkflow) handoffConflictAccount(
	check domain.HandoffCheck, conflict handoffConflict, verification domain.InvocationID,
) (handoffConflictInput, error) {
	account := handoffConflictInput{TipSHA: check.TipSHA, Cause: conflict.cause}
	switch conflict.cause {
	case domain.HandoffConflictTextual:
		paths := conflict.merge.Paths
		account.PathsTruncated = conflict.merge.Truncated
		if len(paths) > handoffConflictPathLimit {
			paths, account.PathsTruncated = paths[:handoffConflictPathLimit], true
		}
		for _, path := range paths {
			account.ConflictedPaths = append(account.ConflictedPaths, quotedWithin(path, handoffConflictPathBytes))
		}
		return account, nil
	case domain.HandoffConflictMergeVerificationFailed:
		raw, err := loadVerificationReport(w.artifacts, conflict.verification, verification)
		if err != nil {
			return handoffConflictInput{}, err
		}
		report, err := verify.ParseReport(raw)
		if err != nil {
			return handoffConflictInput{}, errors.Join(err, domain.ErrParentKeyMismatch)
		}
		account.ReportDigest = domain.Digest(contentaddr.Sum(raw))
		account.VerificationSteps = report.Steps
		account.TranscriptTruncated = report.TranscriptTruncated
		for _, artifact := range conflict.verification {
			if artifact.Type != domain.ArtifactKindCommandTranscript {
				continue
			}
			if account.TranscriptDigest != "" || artifact.Provenance.ProducerInvocationID != verification {
				return handoffConflictInput{}, fmt.Errorf(
					"handoff verification transcript count or invocation mismatch: %w", domain.ErrParentKeyMismatch)
			}
			transcript, err := loadArtifactBlob(w.artifacts, artifact.Digest)
			if err != nil {
				return handoffConflictInput{}, err
			}
			if len(transcript) > handoffConflictTranscriptBytes {
				transcript, account.TranscriptTruncated = transcript[len(transcript)-handoffConflictTranscriptBytes:], true
			}
			account.TranscriptDigest = artifact.Digest
			account.VerificationTranscript = strings.ToValidUTF8(string(transcript), "")
		}
		return account, nil
	}
	return handoffConflictInput{}, fmt.Errorf("handoff conflict cause %q: %w", conflict.cause, domain.ErrParentKeyMismatch)
}

func (intent *preparedRemediationIntent) persistHandoffConflict(
	ctx context.Context, tx *store.WriteTx, task productionPublicationTask, successor domain.PublicationSuccessor,
) error {
	if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, intent.request.RunID); err != nil {
		return err
	}
	latest, err := tx.LatestReviewRecord(ctx, intent.request.RunID)
	if err != nil || !reflect.DeepEqual(latest, intent.reviewRecord) {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	taskEntry, err := tx.GetOutbox(ctx, task.intentKey())
	if err != nil {
		return err
	}
	currentTask, err := decodeProductionPublicationTask(taskEntry)
	if err != nil {
		return err
	}
	task.scopeDecision = nil
	if taskEntry.Dispatched() || !reflect.DeepEqual(currentTask, task) {
		return domain.ErrImmutableTransition
	}
	if _, err := tx.GetOutbox(ctx, successor.TaskKey()); !errors.Is(err, store.ErrNotFound) {
		return errors.Join(err, domain.ErrImmutableTransition)
	}
	if err := tx.RecordPublicationSuccessor(ctx, successor); err != nil {
		return err
	}
	if err := tx.MarkOutboxDispatched(ctx, task.intentKey()); err != nil {
		return err
	}
	return intent.commitFirstRound(ctx, tx)
}

func (intent *preparedRemediationIntent) commitFirstRound(ctx context.Context, tx *store.WriteTx) error {
	run, err := tx.GetRun(ctx, intent.request.RunID)
	if err != nil {
		return err
	}
	if _, found := findRemediationStage(run, intent.request.Round); found {
		return domain.ErrImmutableTransition
	}
	run.Stages = append(run.Stages, intent.stage)
	if err := tx.PutRun(ctx, run); err != nil {
		return err
	}
	if err := tx.PutArtifact(ctx, intent.artifact); err != nil {
		return err
	}
	if err := tx.PutAgentInvocation(ctx, intent.invocation); err != nil {
		return err
	}
	entry, created, err := tx.EnqueueOutbox(
		ctx, string(intent.request.InvocationID), KindRemediationInvocationRequested, intent.payload)
	if err != nil {
		return err
	}
	if !created || entry.Kind != KindRemediationInvocationRequested || !bytes.Equal(entry.Payload, intent.payload) {
		return domain.ErrImmutableTransition
	}
	return nil
}
