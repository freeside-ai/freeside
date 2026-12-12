package engine

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	productionReentryCheckpointVersion   = "freeside.production-reentry-verification/v3"
	productionReentryCheckpointVersionV2 = "freeside.production-reentry-verification/v2"
	productionReentryCheckpointVersionV1 = "freeside.production-reentry-verification/v1"
	productionReentryCheckpointKind      = "production_reentry_verification_checkpoint"
	reentryQuotedTextLimit               = 256
)

var reentryStopActions = []domain.Action{
	domain.ActionInspectTrustFailure, domain.ActionOpenPR, domain.ActionStop,
}

type reentryCycle struct {
	predecessor     domain.ReadyItemPRBinding
	branch          string
	createdAt       time.Time
	admittedBaseSHA string
}

type productionReentryCheckpoint struct {
	Version                string                     `json:"version"`
	TaskKey                string                     `json:"task_key"`
	BaseSHA                string                     `json:"base_sha"`
	HeadSHA                string                     `json:"head_sha"`
	TreeSHA                string                     `json:"tree_sha"`
	EvaluatedSHA           string                     `json:"evaluated_sha"`
	ProjectImage           domain.Digest              `json:"project_image"`
	Outcome                domain.VerificationOutcome `json:"outcome"`
	RecipeDigest           domain.Digest              `json:"recipe_digest"`
	EvidenceSnapshotDigest domain.Digest              `json:"evidence_snapshot_digest"`
	Findings               []domain.CandidateFinding  `json:"findings"`
	Artifacts              []domain.Artifact          `json:"artifacts"`
	DiffStats              *domain.DiffStats          `json:"diff_stats"`
	ReusedInvocationID     domain.InvocationID        `json:"reused_invocation_id,omitempty"`
}

func (c productionReentryCheckpoint) reportInvocation(own domain.InvocationID) domain.InvocationID {
	if c.ReusedInvocationID != "" {
		return c.ReusedInvocationID
	}
	return own
}

func (c productionReentryCheckpoint) clean() bool {
	return c.Outcome == domain.VerificationPassed && len(c.Findings) == 0
}

func (c productionReentryCheckpoint) view(repo string) productionVerificationCheckpoint {
	return productionVerificationCheckpoint{
		Version: c.Version, TaskKey: c.TaskKey, HeadSHA: c.HeadSHA,
		ProjectImage: c.ProjectImage,
		Imported:     importer.Result{CommitSHA: c.HeadSHA},
		Authorization: domain.CandidateAuthorization{
			Repo: repo, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA,
			VerificationRecipeDigest: c.RecipeDigest,
			EvidenceSnapshotDigest:   c.EvidenceSnapshotDigest,
			VerificationOutcome:      c.Outcome,
		},
		Artifacts: c.Artifacts, DiffStats: c.DiffStats,
	}
}

func (t productionPublicationTask) reentersInPlace() bool {
	return t.Successor != nil && t.Successor.Reentry != nil && t.ProducingInvocationID == ""
}

func (t productionPublicationTask) handoffID() domain.InvocationID {
	if t.reentersInPlace() && t.Successor.HandsOffInPlace() {
		return t.Successor.InPlaceHandoffID()
	}
	return t.PublicationID
}

func (t productionPublicationTask) admittedBaseSHA() string {
	if t.reentersInPlace() {
		return t.Successor.Reentry.BaseSHA
	}
	return t.Replay.ObservedBaseSHA
}

func reentryVerificationInvocationID(successor domain.PublicationSuccessor) domain.InvocationID {
	return domain.InvocationID(
		"verify-" + strings.TrimPrefix(string(successor.PublicationID()), "publish-"))
}

func readinessReentryExhaustionItemID(successor domain.PublicationSuccessor) domain.ItemID {
	return domain.ItemID("production-readiness-review-exhaustion-" +
		strings.TrimPrefix(string(successor.PublicationID()), "publish-reentry-"))
}

func newReentryTask(
	projectID domain.ProjectID, successor domain.PublicationSuccessor,
) productionPublicationTask {
	return productionPublicationTask{
		Version: productionPublicationTaskVersion,
		RunID:   successor.RunID, ProjectID: projectID,
		VerificationID: reentryVerificationInvocationID(successor),
		PublicationID:  successor.PublicationID(),
		HeadSHA:        successor.Reentry.HeadSHA,
		Successor:      &successor,
	}
}

func (t productionPublicationTask) validateReentry() error {
	successor := *t.Successor
	if err := successor.Validate(); err != nil || successor.RunID != t.RunID {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if t.Version != productionPublicationTaskVersion || t.RunID == "" || t.ProjectID == "" ||
		t.VerificationID != reentryVerificationInvocationID(successor) ||
		t.PublicationID != successor.PublicationID() ||
		!validCommitSHA(t.HeadSHA) || t.HeadSHA != successor.Reentry.HeadSHA ||
		!validCommitSHA(successor.Reentry.BaseSHA) ||
		len(t.Artifacts) != 0 || t.Summary != "" ||
		!reflect.DeepEqual(t.Replay, ProductionReplay{}) ||
		!reflect.DeepEqual(t.Publication, ProductionPublication{}) {
		return fmt.Errorf("invalid production re-entry task: %w", domain.ErrParentKeyMismatch)
	}
	return nil
}

func (w *productionPublicationWorkflow) loadReentryBinding(
	ctx context.Context, task productionPublicationTask,
) (productionBinding, error) {
	var (
		binding    productionBinding
		profileErr error
		cycle      reentryCycle
		target     struct {
			headSHA  string
			prNumber int
		}
	)
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		binding.run, err = tx.GetRun(ctx, task.RunID)
		if err != nil {
			return err
		}
		if err := authenticateTaskSuccessor(ctx, tx, task); err != nil {
			return err
		}
		entry, err := tx.GetOutbox(ctx, task.intentKey())
		if err != nil {
			return err
		}
		cycle.createdAt = entry.CreatedAt.UTC()
		cycle.predecessor, err = tx.ReentryPredecessorBinding(ctx, *task.Successor)
		if err != nil {
			return err
		}
		published, err := tx.PublicationSuccessorTarget(ctx, task.RunID, task.PublicationID)
		if err != nil {
			return err
		}
		cycle.branch, target.headSHA, target.prNumber = published.Branch, published.HeadSHA, published.PRNumber
		binding.admission, err = tx.GetExecutionAdmissionRecord(
			ctx, cycle.predecessor.ProducingInvocationID)
		if err != nil {
			return err
		}
		if err := w.requireProjectRepository(ctx, tx, binding.run, binding.admission.Base); err != nil {
			return err
		}
		binding.resolvedPolicy, err = tx.GetResolvedPolicy(ctx, task.RunID)
		if err != nil {
			return err
		}
		declaration, declarationErr := tx.GetWorkUnitDeclarationByRun(ctx, task.RunID)
		switch {
		case declarationErr == nil:
			binding.declaration = &declaration
		case errors.Is(declarationErr, store.ErrNotFound):
		default:
			return declarationErr
		}
		if binding.admission.TrustProfileDigest == nil {
			binding.profile, err = tx.LatestTrustProfile(ctx, binding.admission.Base.Repo)
		} else {
			binding.profile, err = tx.GetTrustProfile(ctx, *binding.admission.TrustProfileDigest)
			profileErr, err = admittedProfileUnreadable(err)
		}
		if err != nil {
			return err
		}
		return bindAdmittedRecipe(ctx, tx, &binding)
	})
	if err != nil {
		return productionBinding{}, fmt.Errorf("load production re-entry authority: %w", err)
	}
	stage, stageFound := productionStageForInvocation(
		binding.run, cycle.predecessor.ProducingInvocationID)
	base := binding.admission.Base
	if binding.run.ID != task.RunID || binding.run.ProjectID != task.ProjectID ||
		binding.run.SpecDigest != binding.admission.SpecDigest ||
		binding.admission.RunID != task.RunID ||
		!stageFound || binding.admission.StageID != stage.ID ||
		cycle.predecessor.RunID != task.RunID ||
		cycle.predecessor.Repo != base.Repo ||
		cycle.predecessor.RepositoryID != base.RepositoryID ||
		cycle.predecessor.BaseRef != base.BaseRef ||
		cycle.createdAt.IsZero() || cycle.branch == "" ||
		target.prNumber != cycle.predecessor.PRNumber || target.headSHA != task.HeadSHA ||
		binding.resolvedPolicy.RunID != binding.run.ID ||
		binding.resolvedPolicy.Digest != binding.admission.PolicyDigest ||
		(profileErr == nil && ((binding.admission.TrustProfileDigest != nil &&
			binding.profile.ProfileDigest != *binding.admission.TrustProfileDigest) ||
			binding.profile.Repo != base.Repo ||
			binding.profile.RepositoryID != base.RepositoryID)) ||
		!binding.recipeSourceIn(base) {
		return productionBinding{}, fmt.Errorf(
			"production re-entry binding disagrees with durable authority: %w",
			domain.ErrParentKeyMismatch)
	}
	if profileErr != nil {
		return productionBinding{}, profileErr
	}
	cycle.admittedBaseSHA = base.BaseSHA
	binding.admission.Base.BaseSHA = task.Successor.Reentry.BaseSHA
	binding.reentry = &cycle
	return binding, nil
}

func (w *productionPublicationWorkflow) reentryPullRequest(
	ctx context.Context, task productionPublicationTask,
) (*recordedPullRequest, error) {
	var predecessor domain.ReadyItemPRBinding
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		predecessor, err = tx.ReentryPredecessorBinding(ctx, *task.Successor)
		return err
	}); err != nil {
		return nil, fmt.Errorf("load re-entry pull request: %w", err)
	}
	if predecessor.RunID != task.RunID {
		return nil, fmt.Errorf("re-entry predecessor binding names another run: %w",
			domain.ErrParentKeyMismatch)
	}
	return &recordedPullRequest{
		identity: predecessor.PublicationIdentity,
		base: domain.BaseRevision{
			Repo: predecessor.Repo, RepositoryID: predecessor.RepositoryID,
			BaseRef: predecessor.BaseRef,
		},
		number:   predecessor.PRNumber,
		producer: predecessor.ProducingInvocationID,
	}, nil
}

func (w *productionPublicationWorkflow) reconcileReentryTask(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (productionTaskOutcome, error) {
	cycle := binding.reentry
	base := binding.admission.Base
	held := importer.Result{CommitSHA: task.HeadSHA}
	scratch, err := os.MkdirTemp(w.workDir, ".production-publication-")
	if err != nil {
		return productionTaskOutcome{}, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // run-owned scratch
	checkout, checkoutDir, err := w.fetchAdmittedBase(ctx, scratch, base)
	var fetchErr *publicationBaseFetchError
	if errors.As(err, &fetchErr) {
		return w.publicationTransportFailure(ctx, task, "fetch exact re-entry base", fetchErr.err)
	}
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if done, err := w.proveReentryRebase(ctx, task, checkout, cycle.predecessor); err != nil || done {
		return productionTaskOutcome{}, err
	}
	if merged, err := w.reentryPullMerged(ctx, task); err != nil || merged {
		if err != nil {
			return productionTaskOutcome{}, err
		}
		return productionTaskOutcome{}, w.endReentryCycleQuietly(ctx, task, reentryPullMergedReason, nil)
	}
	fetched, err := w.transport.FetchHead(ctx, checkout, cycle.branch, task.HeadSHA)
	if err != nil {
		if errors.Is(err, publish.ErrRemoteMissingHead) {
			return w.stopReentryCycle(ctx, task, binding.checksOnly(), reentryMissingHeadReason(task, cycle.branch), nil)
		}
		return w.publicationTransportFailure(ctx, task, "fetch pull request head", err)
	}
	if !fetched.DescendsFromBase {
		if task.answersExternalReview() && !task.Successor.HandsBack() {
			return w.stopReentryCycle(ctx, task, binding.checksOnly(), fmt.Sprintf(
				"Freeside did not review pull request head %s again because it does not descend from the reviewed base %s. That is expected after the base advanced: the last review covered their merge, and this cycle reviews only the head.",
				task.HeadSHA, base.BaseSHA), nil)
		}
		return w.stopReentryCycle(ctx, task, binding.checksOnly(), reentryUndescendedHeadReason(task, base.BaseSHA), nil)
	}
	reviewInstructions, heldOutcome, err := w.exactBaseReviewInstructions(
		ctx, task, checkout, filepath.Join(scratch, "base-instructions"), base.BaseSHA)
	if err != nil || heldOutcome != nil {
		if heldOutcome != nil {
			return *heldOutcome, nil
		}
		return productionTaskOutcome{}, err
	}
	binding, err = w.resolveCordonedCycleRecipe(ctx, binding, checkoutDir)
	if err != nil {
		var unreadable *unreadableDefaultBranchRecipeError
		if errors.As(err, &unreadable) {
			return w.stopReentryCycle(ctx, task, binding.checksOnly(), fmt.Sprintf(
				"Readiness re-entry stopped because the default branch has no readable verification recipe at commit %s (%s). Add a readable .freeside/verify.json to the default branch and rerun the work.",
				unreadable.commit, reentryQuoted(unreadable.Error())), nil)
		}
		return productionTaskOutcome{}, err
	}
	if err := w.resolveVerificationImage(ctx, &binding, reentryWorkspaceSHA(task, binding)); err != nil {
		return productionTaskOutcome{}, err
	}
	stored, found, err := w.loadReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, binding)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	readyExists, err := w.hasReadyItemRecord(ctx, task)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if readyExists && !found {
		return productionTaskOutcome{}, fmt.Errorf(
			"ready item %q has no verification checkpoint: %w",
			task.readyItemID(), domain.ErrParentKeyMismatch)
	}
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return productionTaskOutcome{}, err
	}
	recipe, err := binding.boundRecipe()
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if !readyExists && !recipes[recipe] {
		return w.holdBlockedTask(ctx, task, held,
			"Readiness re-entry is durably held because current trust no longer approves the admitted project-image recipe. Restore that approval to resume.",
			domain.HoldRecipeRevoked)
	}
	if !found {
		var reused bool
		stored, reused, err = w.reuseReentryVerification(ctx, task, binding, checkoutDir)
		if err == nil && !reused {
			stored, err = w.verifyReentry(ctx, task.reentryCheckpointKey(), task, binding, checkoutDir)
		}
		if reason, stop := reentryVerificationStopReason(task, base.BaseSHA, err); stop {
			if err := w.recordVerificationStopped(ctx, task); err != nil {
				return productionTaskOutcome{}, err
			}
			return w.stopReentryCycle(ctx, task, binding.checksOnly(), reason, nil)
		}
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if !reused {
			if err := w.runAfterVerification("production verification"); err != nil {
				return productionTaskOutcome{}, err
			}
		}
	}
	if !stored.clean() {
		artifacts, err := w.withBaseComparison(
			ctx, task.reentryCheckpointKey(), task, base.BaseSHA, stored.Artifacts)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		return w.stopReentryCycle(ctx, task, binding.checksOnly(), fmt.Sprintf(
			"Readiness re-entry stopped because verification of pull request head %s against base %s did not pass cleanly. Inspect the verification evidence.",
			task.HeadSHA, base.BaseSHA), artifacts)
	}
	checkpoint := stored.view(base.Repo)
	reviewState, err := w.reconcileReviewGate(
		ctx, task, binding, checkpoint, checkout, reviewInstructions)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	switch reviewState {
	case productionReviewPending:
		return productionTaskOutcome{}, nil
	case productionReviewEscalated:
		if err := w.supersedeBlockedHold(ctx, task,
			"Superseded when the re-entered review went to a person; the retry this hold described will not run.", nil); err != nil {
			return productionTaskOutcome{}, err
		}
		if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.ClearRunHold(ctx, task.RunID)
		}); err != nil {
			return productionTaskOutcome{}, err
		}
		return productionTaskOutcome{}, w.finishTask(ctx, task)
	case productionReviewPassed:
	case productionReviewContinue:
		return productionTaskOutcome{}, fmt.Errorf(
			"review continuation escaped the review gate: %w", domain.ErrParentKeyMismatch)
	}
	return w.completeReentryTask(ctx, task, binding, checkpoint, checkout, checkoutDir, reviewInstructions)
}

func (w *productionPublicationWorkflow) publicationTransportFailure(
	ctx context.Context, task productionPublicationTask, step string, err error,
) (productionTaskOutcome, error) {
	held := importer.Result{CommitSHA: task.HeadSHA}
	if isDefinitiveTrustRefusal(err) {
		return w.holdBlockedTask(ctx, task, held, productionBlockTrust, domain.HoldTrustBlocked)
	}
	if productionPublicationPermanentExternalFailure(err) {
		return w.holdBlockedTask(ctx, task, held, productionBlockExternal, domain.HoldExternalConflict)
	}
	if productionPublicationRetryableFailure(err) {
		err = productionPublicationRetryableError(err)
	}
	return productionTaskOutcome{}, fmt.Errorf("%s: %w", step, err)
}

func reentryUndescendedHeadReason(task productionPublicationTask, baseSHA string) string {
	if task.Successor.Reentry.Reason == domain.ReadinessInvalidationBaseAdvanced {
		return fmt.Sprintf(
			"Readiness re-entry stopped because it began when the base advanced to %s, and Freeside no longer re-verifies a handed-off pull request when its base moves (plan revision 110). Pull request head %s is the head that was reviewed; decide on it as you would at handoff.",
			baseSHA, task.HeadSHA)
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because the pull request head %s does not descend from the reviewed base %s. Inspect the pull request.",
		task.HeadSHA, baseSHA)
}

func reentryMissingHeadReason(task productionPublicationTask, branch string) string {
	return fmt.Sprintf(
		"Readiness re-entry stopped because pull request branch %s does not contain the head commit %s it must evaluate. Inspect the pull request.",
		strconv.Quote(branch), task.HeadSHA)
}

func reentryQuoted(text string) string {
	return quotedWithin(text, reentryQuotedTextLimit)
}

func quotedWithin(text string, limit int) string {
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "..."
	}
	return strconv.Quote(text)
}

func reentryVerificationStopReason(task productionPublicationTask, baseSHA string, err error) (string, bool) {
	for _, classify := range []func(productionPublicationTask, string, error) (string, bool){
		reentryUnverifiableTreeReason, reentryRebuildRefusedReason,
		reentryHostVerificationRefusedReason, reentryHistoryRefusedReason,
		reentryUnservedBaseReason, reentryMemoryLimitReason,
	} {
		if reason, stop := classify(task, baseSHA, err); stop {
			return reason, true
		}
	}
	return "", false
}

func reentryUnverifiableTreeReason(
	task productionPublicationTask, baseSHA string, err error,
) (string, bool) {
	cause, ok := unverifiableTreeCause(err)
	if !ok {
		return "", false
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because pull request head %s cannot be verified against base %s: %s (%s). Change the pull request so its tree can be verified.",
		task.HeadSHA, baseSHA, cause, reentryQuoted(err.Error())), true
}

func unverifiableTreeCause(err error) (string, bool) {
	switch {
	case errors.Is(err, verify.ErrSymlinkEntrypoint):
		return "a verification command's entrypoint is a symbolic link in its tree", true
	case errors.Is(err, verify.ErrMalformedTree):
		return "its tree holds paths that cannot be materialized safely", true
	case errors.Is(err, verify.ErrHistoryUnavailable) && !errors.Is(err, verify.ErrGitPlumbing):
		return "the head shares more than one merge base with the commit it is verified against, so a verification command cannot be given exactly the head's commits", true
	case errors.Is(err, verify.ErrWorkspaceMismatch):
		return "its tree did not materialize faithfully on this host", true
	default:
		return "", false
	}
}

func reentryUnservedBaseReason(
	task productionPublicationTask, baseSHA string, err error,
) (string, bool) {
	if !errors.Is(err, domain.ErrProjectImageIncompatible) {
		return "", false
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because the project image this run was admitted with cannot serve base %s, so pull request head %s was not verified against it (%s). Rerun the work with a project image that serves that base.",
		baseSHA, task.HeadSHA, reentryQuoted(err.Error())), true
}

func reentryMemoryLimitReason(
	task productionPublicationTask, baseSHA string, err error,
) (string, bool) {
	if !verificationMemoryLimit(err) {
		return "", false
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because the verification container was killed at its declared memory limit while verifying pull request head %s against base %s. Raise execution.verification_memory_mib and rerun the work.",
		task.HeadSHA, baseSHA), true
}

func (w *productionPublicationWorkflow) stopReentryCycle(
	ctx context.Context,
	task productionPublicationTask,
	checksOnly bool,
	reason string,
	artifacts []domain.Artifact,
) (productionTaskOutcome, error) {
	if merged, err := w.reentryPullMerged(ctx, task); err != nil || merged {
		if err != nil {
			return productionTaskOutcome{}, err
		}
		return productionTaskOutcome{}, w.endReentryCycleQuietly(ctx, task, reentryPullMergedReason, nil)
	}
	reason, err := w.withExternalReviewFindings(ctx, task, reason)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	pull, err := w.reentryPullRequest(ctx, task)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	reference := pull.reference()
	recipes, err := w.recipes(ctx, task.RunID, checksOnly)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	item, err := w.newBlockedItem(
		ctx, task, importer.Result{CommitSHA: task.HeadSHA}, artifacts, reason,
		reentryStopActions, recipes, nil, &reference,
	)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	var current domain.AttentionItem
	currentErr := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		current, err = tx.GetAttentionItemRecord(ctx, item.ID)
		return err
	})
	if currentErr != nil && !errors.Is(currentErr, store.ErrNotFound) {
		return productionTaskOutcome{}, currentErr
	}
	found := currentErr == nil
	if found {
		if current.ProjectID != item.ProjectID || current.Subject.Type != item.Subject.Type ||
			current.Subject.ID != item.Subject.ID || current.Subject.RunID == nil ||
			*current.Subject.RunID != task.RunID || current.Type != item.Type ||
			current.PRHeadSHA != item.PRHeadSHA || current.Status != domain.StatusOpen {
			return productionTaskOutcome{}, fmt.Errorf(
				"production re-entry stop %q disagrees with task: %w",
				item.ID, domain.ErrParentKeyMismatch)
		}
		unchanged := current.Reason == item.Reason &&
			slices.Equal(current.RequestedDecision, item.RequestedDecision) &&
			reflect.DeepEqual(current.PRReference, item.PRReference)
		if !unchanged {
			item.ItemVersion = current.ItemVersion + 1
			item.Timing = current.Timing
			item.ConversationID = current.ConversationID
			item.CreatedAt = current.CreatedAt
			item.ExpiresWhen = current.ExpiresWhen
			if err := w.attention.PutItem(ctx, item); err != nil {
				return productionTaskOutcome{}, err
			}
		}
	} else if err := w.attention.PutItem(ctx, item); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.recordHeldItemPRBinding(ctx, task, *pull); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.recordWorkUnitPRBinding(ctx, task, pull.base, pull.number); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		ready, err := tx.GetAttentionItem(ctx, task.readyItemID())
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case ready.Status == domain.StatusOpen:
			ready.ItemVersion++
			ready, err = ready.ConcludeByDaemon(domain.ConcludedBySupersession, w.now().UTC(),
				"Superseded because the pull request changed and the re-entry cycle stopped.", nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, ready); err != nil {
				return err
			}
		}
		return tx.ClearRunHold(ctx, task.RunID)
	}); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.finishTask(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{blocked: !found}, nil
}

func (w *productionPublicationWorkflow) escalateReentryFindings(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord,
) (productionReviewGateState, error) {
	if err := w.removeReviewWorkspace(record.InvocationID); err != nil {
		return productionReviewPending, err
	}
	if err := w.putReviewAttentionWithID(
		ctx, task, record,
		"Review found blocking findings after the pull request's readiness was invalidated. A re-entered cycle starts no remediation, so a person must decide.",
		domain.AttentionReviewDispute,
		productionReviewItemID(task.RunID, record.Round),
	); err != nil {
		return productionReviewPending, err
	}
	return productionReviewEscalated, nil
}

func reentryWorkspaceSHA(task productionPublicationTask, binding productionBinding) string {
	if binding.evaluatedSHA != "" {
		return binding.evaluatedSHA
	}
	return task.HeadSHA
}

func (w *productionPublicationWorkflow) bindReentryImage(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	checkoutDir, workspaceSHA string,
) (productionBinding, error) {
	if binding.checksOnly() {
		return binding, nil
	}
	baseSHA := binding.admission.Base.BaseSHA
	repair, err := w.repairVerification(ctx, binding, baseSHA)
	if err != nil {
		return productionBinding{}, err
	}
	if repair {
		bound, refusal, err := w.bindRepairVerificationImage(ctx, task, binding, checkoutDir, workspaceSHA)
		if err != nil {
			return productionBinding{}, err
		}
		if refusal != nil {
			return productionBinding{}, &reentryRebuildRefusal{refusal: *refusal}
		}
		binding = bound
	} else if refused := requireProjectImageServesBase(
		ctx, binding.image, checkoutDir, baseSHA, w.preparationDigest,
	); refused != nil {
		if !errors.Is(refused, domain.ErrProjectImageIncompatible) || workspaceSHA == task.HeadSHA {
			return productionBinding{}, refused
		}
		served, found, err := w.bindBaseServingImage(ctx, binding, checkoutDir, baseSHA, workspaceSHA)
		if err != nil {
			return productionBinding{}, err
		}
		if !found {
			return productionBinding{}, w.unservedReentryBase(
				ctx, binding.admission.Base.RepositoryID, baseSHA, refused)
		}
		binding = served
	} else {
		bound, refusal, err := w.bindVerificationImage(ctx, task, binding, checkoutDir, baseSHA, workspaceSHA)
		if err != nil {
			return productionBinding{}, err
		}
		if refusal != nil {
			return productionBinding{}, &reentryRebuildRefusal{refusal: *refusal}
		}
		binding = bound
	}
	return binding, nil
}

func (w *productionPublicationWorkflow) verifyReentry(
	ctx context.Context,
	checkpointKey string,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir string,
) (productionReentryCheckpoint, error) {
	baseSHA := binding.admission.Base.BaseSHA
	workspaceSHA := reentryWorkspaceSHA(task, binding)
	changes, diffStats, err := w.reentryDiff(ctx, checkoutDir, baseSHA, workspaceSHA, task.HeadSHA)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	treeSHA, err := w.reentryTreeSHA(ctx, checkoutDir, workspaceSHA)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	if !binding.checksOnly() || binding.cordonedRecipe == "" {
		if binding, err = w.resolveCordonedCycleRecipe(ctx, binding, checkoutDir); err != nil {
			return productionReentryCheckpoint{}, err
		}
	}
	binding, err = w.bindReentryImage(ctx, task, binding, checkoutDir, workspaceSHA)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	end, err := w.reserveVerification(ctx, task, binding)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	defer end()
	room, recipe, err := w.verificationRoomAndRecipe(ctx, task, binding, checkoutDir)
	if err != nil {
		return productionReentryCheckpoint{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, err))
	}
	rooms, err := w.verificationRooms(ctx, task, binding, room, recipe, changes, workspaceSHA)
	if err != nil {
		return productionReentryCheckpoint{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, nil))
	}
	if err := w.recordVerificationStarted(ctx, task); err != nil {
		return productionReentryCheckpoint{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, nil),
			w.releaseRoomChecks(ctx, rooms))
	}
	reportStep, endStep := w.verificationProgress.begin(task.RunID, w.clock())
	verified, err := verify.Verify(ctx, checkoutDir, verify.Options{
		HeadSHA: task.HeadSHA, BaseSHA: baseSHA, EvaluatedSHA: binding.evaluatedSHA,
		InvocationID: task.verificationInvocationID(), RecipeSource: verify.ConfigRecipe(recipe),
		RecipePath:      verify.DefaultRecipePath,
		Rooms:           rooms.rooms,
		ScratchParent:   w.verifyScratchDir,
		ApprovedRecipes: recipes, Changes: changes,
		BuildCache: w.verificationBuildCache(ctx, binding, checkoutDir, baseSHA),
		Now:        binding.reentry.createdAt,
		Policy: verify.Policy{ExtraVerificationControlPatterns: slices.Clone(
			binding.profile.ProtectedPaths.ExtraVerificationControlPatterns,
		)},
		Progress: reportStep,
	})
	endStep()
	if releaseErr := errors.Join(w.releaseVerification(ctx, task, binding.run, err),
		w.releaseRoomChecks(ctx, rooms)); releaseErr != nil {
		return productionReentryCheckpoint{}, errors.Join(err, releaseErr)
	}
	if retireErr := w.retireHostSlotsNotice(ctx, task, rooms.rooms, err); retireErr != nil {
		return productionReentryCheckpoint{}, errors.Join(err, retireErr)
	}
	if err != nil {
		if !productionVerificationStateContradiction(err) && !verificationMemoryLimit(err) {
			err = productionPublicationRetryableError(err)
		}
		return productionReentryCheckpoint{}, fmt.Errorf("clean re-entry verification: %w", err)
	}
	wantRecipe, err := binding.boundRecipe()
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	if verified.HeadSHA != task.HeadSHA || verified.RecipeDigest != wantRecipe {
		return productionReentryCheckpoint{}, fmt.Errorf(
			"re-entry verification disagrees with project-image binding: %w",
			domain.ErrParentKeyMismatch)
	}
	artifacts, err := w.storeVerificationEvidence(verified.Evidence)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	commands, err := verificationCommands(task.verificationInvocationID(), task.RunID, verified.Evidence)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	checkpoint := productionReentryCheckpoint{
		Version: productionReentryCheckpointVersion,
		TaskKey: task.intentKey(),
		BaseSHA: baseSHA, HeadSHA: task.HeadSHA, TreeSHA: treeSHA, EvaluatedSHA: binding.evaluatedSHA,
		ProjectImage: binding.verificationImage().ID,
		Outcome:      reentryOutcome(verified.Outcome), RecipeDigest: verified.RecipeDigest,
		EvidenceSnapshotDigest: evidenceDigest,
		Findings:               verificationCandidateFindings(verified.Findings),
		Artifacts:              artifacts, DiffStats: diffStats,
	}
	comparison, err := w.prepareBaseComparison(checkpointKey, task, verified.BaseComparison,
		verified.RecipeDigest, recipes, binding.reentry.createdAt)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionBefore); err != nil {
		return productionReentryCheckpoint{}, err
	}
	if err := w.persistReentryCheckpoint(ctx, checkpointKey, task, checkpoint, commands, comparison); err != nil {
		return productionReentryCheckpoint{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionAfter); err != nil {
		return productionReentryCheckpoint{}, err
	}
	return checkpoint, nil
}

func (w *productionPublicationWorkflow) reuseReentryVerification(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir string,
) (productionReentryCheckpoint, bool, error) {
	baseSHA := binding.admission.Base.BaseSHA
	predecessor := binding.reentry.predecessor
	if task.Successor.HandsBack() || binding.evaluatedSHA != "" ||
		binding.admission.TrustProfileDigest == nil || predecessor.HeadSHA != task.HeadSHA {
		return productionReentryCheckpoint{}, false, nil
	}
	repair, err := w.repairVerification(ctx, binding, baseSHA)
	if err != nil || repair {
		return productionReentryCheckpoint{}, false, err
	}
	var item domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(ctx, predecessor.ItemID)
		return err
	}); err != nil {
		return productionReentryCheckpoint{}, false, fmt.Errorf("load re-entry predecessor ready item: %w", err)
	}
	if item.Type != domain.AttentionReadyForFinalReview || item.PRHeadSHA != task.HeadSHA {
		return productionReentryCheckpoint{}, false, nil
	}
	var report *domain.Artifact
	for index, artifact := range item.EvidenceSnapshot {
		if artifact.Type != domain.ArtifactKindVerificationReport {
			continue
		}
		if report != nil {
			return productionReentryCheckpoint{}, false, nil
		}
		report = &item.EvidenceSnapshot[index]
	}
	if report == nil {
		return productionReentryCheckpoint{}, false, nil
	}
	for _, artifact := range item.EvidenceSnapshot {
		if err := verifyArtifactBlob(w.artifacts, artifact); err != nil {
			return productionReentryCheckpoint{}, false, fmt.Errorf(
				"verify re-entry predecessor evidence: %w",
				retryableOrTerminal(ctx, err, domain.ErrParentKeyMismatch))
		}
	}
	reused := report.Provenance.ProducerInvocationID
	raw, err := loadVerificationReport(w.artifacts, item.EvidenceSnapshot, reused)
	if err != nil {
		return productionReentryCheckpoint{}, false, productionPublicationRetryableError(err)
	}
	verified, err := verify.ParseReport(raw)
	if err != nil {
		return productionReentryCheckpoint{}, false, fmt.Errorf(
			"re-entry predecessor verification report: %w", errors.Join(err, domain.ErrParentKeyMismatch))
	}
	wantRecipe, err := binding.boundRecipe()
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	if verified.HeadSHA != task.HeadSHA || verified.BaseSHA != baseSHA || verified.EvaluatedSHA != "" ||
		verified.RecipeDigest != wantRecipe ||
		verified.Outcome != verify.OutcomePassed || len(verified.Findings) != 0 {
		return productionReentryCheckpoint{}, false, nil
	}
	_, diffStats, err := w.reentryDiff(ctx, checkoutDir, baseSHA, task.HeadSHA, task.HeadSHA)
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	treeSHA, err := w.reentryTreeSHA(ctx, checkoutDir, task.HeadSHA)
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	artifacts := slices.Clone(item.EvidenceSnapshot)
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	checkpoint := productionReentryCheckpoint{
		Version: productionReentryCheckpointVersion,
		TaskKey: task.intentKey(),
		BaseSHA: baseSHA, HeadSHA: task.HeadSHA, TreeSHA: treeSHA,
		ProjectImage: binding.verificationImage().ID,
		Outcome:      reentryOutcome(verified.Outcome), RecipeDigest: verified.RecipeDigest,
		EvidenceSnapshotDigest: evidenceDigest,
		Findings:               verificationCandidateFindings(verified.Findings),
		Artifacts:              artifacts, DiffStats: diffStats,
		ReusedInvocationID: reused,
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionBefore); err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	if err := w.persistReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, checkpoint, nil, nil); err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionAfter); err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	if w.logger != nil {
		w.logger.Info("re-entry reused its predecessor's verification",
			"run_id", task.RunID, "publication_id", task.PublicationID,
			"head_sha", task.HeadSHA, "base_sha", baseSHA, "reused_invocation_id", reused)
	}
	return checkpoint, true, nil
}

func (w *productionPublicationWorkflow) bindBaseServingImage(
	ctx context.Context, binding productionBinding, checkoutDir, baseSHA, verifiedSHA string,
) (productionBinding, bool, error) {
	layout := binding.image.InputLayout()
	observe := func(commit string) (domain.ProjectImageBaseInputs, bool, error) {
		inputs, err := projectimage.ObserveBaseInputs(ctx, "git", checkoutDir, commit, layout)
		if errors.Is(err, verify.ErrCommitFileUnreadable) {
			return domain.ProjectImageBaseInputs{}, false, nil
		}
		if err != nil {
			return domain.ProjectImageBaseInputs{}, false, fmt.Errorf("observe project-image inputs at %s: %w", commit, err)
		}
		return inputs, true, nil
	}
	base, ok, err := observe(baseSHA)
	if err != nil || !ok {
		return binding, false, err
	}
	head, ok, err := observe(verifiedSHA)
	if err != nil || !ok {
		return binding, false, err
	}
	serves := func(image domain.ProjectImage) bool {
		return rebuiltImageServes(image, binding.image, base, w.preparationDigest) == nil &&
			rebuiltImageServes(image, binding.image, head, w.preparationDigest) == nil
	}
	if binding.rebuilt != nil {
		return binding, serves(*binding.rebuilt), nil
	}
	var images []domain.ProjectImage
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		images, err = tx.ListProjectImages(ctx, binding.image.RepositoryID)
		return err
	}); err != nil {
		return binding, false, err
	}
	for _, image := range images {
		if !serves(image) {
			continue
		}
		if err := w.recordRebuildRow(ctx, productionRebuildImageKind, binding.run.ID, verifiedSHA,
			productionRebuildRecord{
				Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: verifiedSHA,
				AdmittedImage: binding.image.ID, ProjectImage: image.ID,
			}); err != nil {
			return binding, false, err
		}
		binding.rebuilt = &image
		return binding, true, nil
	}
	return binding, false, nil
}

func (w *productionPublicationWorkflow) unservedReentryBase(
	ctx context.Context, repositoryID int64, baseSHA string, refusal error,
) error {
	if w.imageUpkeepPending == nil {
		return refusal
	}
	hold, err := w.imageUpkeepPending(ctx, repositoryID)
	if err != nil {
		return productionPublicationRetryableError(
			fmt.Errorf("read image upkeep's pending resolution for base %s: %w", baseSHA, err))
	}
	if hold == nil {
		return refusal
	}
	return productionPublicationRetryableError(fmt.Errorf(
		"no recorded project image serves re-entry base %s (%s): %w",
		baseSHA, refusal.Error(), &ImageUpkeepPendingError{Hold: *hold}))
}

func reentryOutcome(outcome verify.Outcome) domain.VerificationOutcome {
	if outcome == verify.OutcomePassed {
		return domain.VerificationPassed
	}
	return domain.VerificationFailed
}

func (w *productionPublicationWorkflow) reentryTreeSHA(
	ctx context.Context, checkoutDir, commitSHA string,
) (string, error) {
	scratch, err := os.MkdirTemp(w.workDir, ".reentry-tree-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return "", err
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return "", fmt.Errorf("bind re-entry tree checkout: %w", err)
	}
	out, err := runner.Run(ctx, nil, "rev-parse", "--verify", commitSHA+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("resolve re-entry head tree: %w", err)
	}
	tree := strings.TrimSpace(string(out))
	if !validCommitSHA(tree) {
		return "", fmt.Errorf("resolve re-entry head tree: %q: %w", tree, domain.ErrParentKeyMismatch)
	}
	return tree, nil
}

func (w *productionPublicationWorkflow) reentryDiff(
	ctx context.Context, checkoutDir, baseSHA, workspaceSHA, headSHA string,
) ([]importer.Change, *domain.DiffStats, error) {
	scratch, err := os.MkdirTemp(w.workDir, ".diff-stats-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return nil, nil, err
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return nil, nil, fmt.Errorf("bind re-entry diff checkout: %w", err)
	}
	out, err := runner.Run(
		ctx, nil, "diff", "--name-status", "--no-renames", "-z", "--no-ext-diff", "--no-textconv",
		baseSHA, workspaceSHA, "--",
	)
	if err != nil {
		return nil, nil, fmt.Errorf("derive re-entry changes: %w", err)
	}
	changes, err := parseNameStatus(out)
	if err != nil {
		return nil, nil, err
	}
	stats, err := numstatDiffStats(ctx, runner, baseSHA, baseSHA, workspaceSHA)
	if err != nil {
		return nil, nil, err
	}
	stats.HeadSHA = headSHA
	if err := stats.Validate(); err != nil {
		return nil, nil, err
	}
	return changes, stats, nil
}

func parseNameStatus(out []byte) ([]importer.Change, error) {
	fields := bytes.Split(out, []byte{0})
	if len(fields) > 0 && len(fields[len(fields)-1]) == 0 {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("parse git diff --name-status output: %w", domain.ErrCardFactInconsistent)
	}
	changes := make([]importer.Change, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		var change importer.Change
		switch string(fields[i]) {
		case "A":
			change.Kind = importer.ChangeAdded
		case "M", "T":
			change.Kind = importer.ChangeModified
		case "D":
			change.Kind = importer.ChangeDeleted
		default:
			return nil, fmt.Errorf("parse git diff --name-status status %q: %w",
				fields[i], domain.ErrCardFactInconsistent)
		}
		path := fields[i+1]
		if len(path) == 0 {
			return nil, fmt.Errorf("parse git diff --name-status path: %w",
				domain.ErrCardFactInconsistent)
		}
		if utf8.Valid(path) {
			change.Path = string(path)
		} else {
			change.PathHex = hex.EncodeToString(path)
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (w *productionPublicationWorkflow) persistReentryCheckpoint(
	ctx context.Context,
	checkpointKey string,
	task productionPublicationTask,
	checkpoint productionReentryCheckpoint,
	commands []domain.VerificationCommand,
	comparison *preparedBaseComparison,
) error {
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, artifact := range checkpoint.Artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		if err := tx.RecordVerificationCommands(ctx, commands); err != nil {
			return err
		}
		entry, _, err := tx.RecordInbox(
			ctx, checkpointKey, productionReentryCheckpointKind, payload)
		if err != nil {
			return err
		}
		if entry.Kind != productionReentryCheckpointKind || !bytes.Equal(entry.Payload, payload) {
			return fmt.Errorf("production re-entry checkpoint disagrees with stored row: %w",
				domain.ErrImmutableTransition)
		}
		if err := comparison.persist(ctx, tx); err != nil {
			return err
		}
		if checkpoint.ReusedInvocationID != "" {
			return nil
		}
		return tx.AppendRunMilestone(ctx, verificationResultMilestone(task, checkpoint.Outcome, w.now().UTC()))
	})
}

func (w *productionPublicationWorkflow) loadReentryCheckpoint(
	ctx context.Context,
	checkpointKey string,
	task productionPublicationTask,
	binding productionBinding,
) (productionReentryCheckpoint, bool, error) {
	var entry store.QueueEntry
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, checkpointKey)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return productionReentryCheckpoint{}, false, nil
	}
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	if entry.Kind != productionReentryCheckpointKind {
		return productionReentryCheckpoint{}, false, domain.ErrParentKeyMismatch
	}
	var checkpoint productionReentryCheckpoint
	if err := strictjson.Decode(
		entry.Payload, &checkpoint, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return productionReentryCheckpoint{}, false, fmt.Errorf(
				"production re-entry checkpoint has trailing content: %w",
				domain.ErrParentKeyMismatch)
		}
		return productionReentryCheckpoint{}, false, fmt.Errorf(
			"decode durable production re-entry checkpoint: %w",
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(checkpoint.Artifacts)
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	baseSHA := binding.admission.Base.BaseSHA
	versionAgrees := (checkpoint.Version == productionReentryCheckpointVersion &&
		validCommitSHA(checkpoint.TreeSHA)) ||
		(checkpoint.Version == productionReentryCheckpointVersionV2 &&
			validCommitSHA(checkpoint.TreeSHA) && checkpoint.ReusedInvocationID == "") ||
		(checkpoint.Version == productionReentryCheckpointVersionV1 &&
			checkpoint.TreeSHA == "" && checkpoint.ReusedInvocationID == "")
	wantRecipe, err := binding.boundRecipe()
	if err != nil {
		return productionReentryCheckpoint{}, false, err
	}
	if !versionAgrees ||
		checkpoint.TaskKey != task.intentKey() ||
		checkpoint.ProjectImage != binding.verificationImage().ID ||
		checkpoint.BaseSHA != baseSHA || checkpoint.HeadSHA != task.HeadSHA ||
		checkpoint.EvaluatedSHA != binding.evaluatedSHA ||
		(checkpoint.Outcome != domain.VerificationPassed &&
			checkpoint.Outcome != domain.VerificationFailed) ||
		checkpoint.RecipeDigest != wantRecipe ||
		checkpoint.EvidenceSnapshotDigest != evidenceDigest {
		return productionReentryCheckpoint{}, false, fmt.Errorf(
			"production re-entry checkpoint disagrees with task: %w", domain.ErrParentKeyMismatch)
	}
	if checkpoint.DiffStats != nil {
		if err := checkpoint.DiffStats.Validate(); err != nil ||
			checkpoint.DiffStats.BaseSHA != baseSHA ||
			checkpoint.DiffStats.HeadSHA != task.HeadSHA {
			return productionReentryCheckpoint{}, false, fmt.Errorf(
				"production re-entry checkpoint diff stats disagree with task: %w",
				domain.ErrParentKeyMismatch)
		}
	}
	for _, artifact := range checkpoint.Artifacts {
		if err := verifyArtifactBlob(w.artifacts, artifact); err != nil {
			return productionReentryCheckpoint{}, false, fmt.Errorf(
				"verify durable production re-entry checkpoint artifact: %w",
				retryableOrTerminal(ctx, err, domain.ErrParentKeyMismatch))
		}
	}
	raw, err := loadVerificationReport(w.artifacts, checkpoint.Artifacts,
		checkpoint.reportInvocation(task.verificationInvocationID()))
	if err != nil {
		return productionReentryCheckpoint{}, false, productionPublicationRetryableError(err)
	}
	report, err := verify.ParseReport(raw)
	if err != nil {
		return productionReentryCheckpoint{}, false, fmt.Errorf(
			"production re-entry checkpoint report: %w", errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if !checkpoint.reportAgrees(report, baseSHA, task.HeadSHA, binding.evaluatedSHA) {
		return productionReentryCheckpoint{}, false, fmt.Errorf(
			"production re-entry checkpoint disagrees with its verification report: %w",
			domain.ErrParentKeyMismatch)
	}
	return checkpoint, true, nil
}

func (c productionReentryCheckpoint) reportAgrees(
	report verify.Report, baseSHA, headSHA, evaluatedSHA string,
) bool {
	return report.HeadSHA == headSHA && report.BaseSHA == baseSHA &&
		report.EvaluatedSHA == evaluatedSHA &&
		report.RecipeDigest == c.RecipeDigest &&
		reentryOutcome(report.Outcome) == c.Outcome &&
		slices.EqualFunc(verificationCandidateFindings(report.Findings), c.Findings,
			func(reported, stored domain.CandidateFinding) bool {
				return reflect.DeepEqual(reported, stored)
			})
}

func (w *productionPublicationWorkflow) completeReentryTask(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	checkout PublicationCheckout,
	checkoutDir string,
	reviewInstructions exec.ReviewInstructionBinding,
) (productionTaskOutcome, error) {
	cycle := binding.reentry
	readiness, persistReadiness, err := w.assertReviewedCandidate(
		ctx, task, binding, checkpoint, reviewInstructions)
	if err != nil {
		if errors.Is(err, errShadowReviewStopped) {
			return w.stopReentryCycle(ctx, task, binding.checksOnly(),
				"Readiness re-entry stopped because an operator stopped the run on a shadow review finding.",
				nil)
		}
		if errors.Is(err, errShadowReviewBlocksReady) {
			return productionTaskOutcome{}, nil
		}
		if errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
			return w.holdReviewConfigurationMismatch(ctx, task, checkpoint.Imported, err)
		}
		if errors.Is(err, domain.ErrParentKeyMismatch) {
			return w.holdBlockedTask(
				ctx, task, checkpoint.Imported,
				"Readiness re-entry is durably held because the complete current verification requirement set is not ready under its exact policy, base, and registry bindings.",
				domain.HoldTrustBlocked,
			)
		}
		return productionTaskOutcome{}, err
	}
	if task.Successor.HandsOffInPlace() {
		if _, outcome, err := w.reconcileHandoff(
			ctx, task, binding, checkout, checkoutDir, checkpoint); err != nil || outcome != nil {
			if outcome == nil {
				return productionTaskOutcome{}, err
			}
			return *outcome, err
		}
		if task.Successor.ReworksCheckFailure() {
			return w.remediateCheckFailure(ctx, task, binding.checksOnly(), checkoutDir)
		}
		readiness, _, err = w.withPublishedHandoff(ctx, task, binding, readiness)
	} else {
		readiness, err = readiness.withHandoff(binding.admission.Base.BaseSHA, "")
	}
	if err != nil {
		return productionTaskOutcome{}, err
	}
	yieldHistory, err := w.reviewYieldHistory(ctx, task.RunID)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	published := publish.Result{PRNumber: cycle.predecessor.PRNumber}
	readyExists, err := w.hasCompatibleReadyItem(
		ctx, task, binding, checkpoint, published, readiness, yieldHistory)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if !readyExists {
		if err := persistReadiness(ctx); err != nil {
			return productionTaskOutcome{}, err
		}
		ready, err := w.readyItem(ctx, task, binding.checksOnly(), checkpoint, published, readiness, yieldHistory)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		live, err := w.transport.FetchHead(ctx, checkout, cycle.branch, task.HeadSHA)
		if err != nil {
			if errors.Is(err, publish.ErrRemoteMissingHead) {
				return w.stopReentryCycle(ctx, task, binding.checksOnly(), reentryMissingHeadReason(task, cycle.branch), nil)
			}
			return w.publicationTransportFailure(ctx, task, "observe pull request head before readiness", err)
		}
		if err := runDurableTransitionHook(w.transitionHook,
			DurableTransitionReadyItem, DurableTransitionBefore); err != nil {
			return productionTaskOutcome{}, err
		}
		moved := live.TipSHA != task.HeadSHA
		if moved {
			err = w.supersedeMovedReentry(ctx, task, cycle, ready, live.TipSHA)
		} else {
			err = w.attention.PutItem(ctx, ready)
		}
		if err != nil {
			return productionTaskOutcome{}, err
		}
		if err := runDurableTransitionHook(w.transitionHook,
			DurableTransitionReadyItem, DurableTransitionAfter); err != nil {
			return productionTaskOutcome{}, err
		}
		if moved {
			return productionTaskOutcome{}, nil
		}
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return w.recordReentryReadyBinding(ctx, tx, task, cycle)
	}); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.recordWorkUnitPRBinding(
		ctx, task, binding.admission.Base, cycle.predecessor.PRNumber); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.armReadyItemWatches(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.appendPublicationMilestone(ctx, task, domain.MilestonePublicationReady, nil); err != nil {
		return productionTaskOutcome{}, err
	}
	if w.afterReady != nil {
		if err := w.afterReady(); err != nil {
			return productionTaskOutcome{}, fmt.Errorf("after production ready item: %w",
				errors.Join(err, errProductionCrashSeam))
		}
	}
	readyID := task.readyItemID()
	if err := w.supersedeBlockedHold(ctx, task, blockedHoldReadyReason, &readyID); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.finishTask(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{
		completed: true, readiness: &readiness.verdict, prNumber: cycle.predecessor.PRNumber,
	}, nil
}

func (w *productionPublicationWorkflow) recordReentryReadyBinding(
	ctx context.Context,
	tx *store.WriteTx,
	task productionPublicationTask,
	cycle *reentryCycle,
) error {
	record := domain.ReadyItemPRBinding{
		ItemID:                  task.readyItemID(),
		RunID:                   task.RunID,
		ProducingInvocationID:   cycle.predecessor.ProducingInvocationID,
		PublicationInvocationID: task.PublicationID,
		PublicationIdentity:     cycle.predecessor.PublicationIdentity,
		Repo:                    cycle.predecessor.Repo,
		RepositoryID:            cycle.predecessor.RepositoryID,
		PRNumber:                cycle.predecessor.PRNumber,
		BaseRef:                 cycle.predecessor.BaseRef,
		HeadSHA:                 task.HeadSHA,
		RecordedAt:              w.now().UTC(),
	}
	existing, err := tx.GetReadyItemPRBinding(ctx, record.ItemID)
	switch {
	case err == nil:
		want := record
		want.RecordedAt = existing.RecordedAt
		if want != existing {
			return fmt.Errorf("stored ready-item pr binding disagrees with the re-entered cycle: %w",
				store.ErrImmutableConflict)
		}
		return nil
	case errors.Is(err, store.ErrNotFound):
		return tx.RecordReadyItemPRBinding(ctx, record)
	default:
		return err
	}
}

func (w *productionPublicationWorkflow) supersedeMovedReentry(
	ctx context.Context,
	task productionPublicationTask,
	cycle *reentryCycle,
	ready domain.AttentionItem,
	tipSHA string,
) error {
	if err := signet.ValidateItemIntake(ready); err != nil {
		return err
	}
	err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		now := w.now().UTC()
		superseded, err := ready.ConcludeByDaemon(domain.ConcludedBySupersession, now,
			"Superseded because the pull request head moved while the re-entry cycle ran.", nil)
		if err != nil {
			return err
		}
		superseded.ReadinessInvalidation = &domain.ReadinessInvalidation{
			Reason: domain.ReadinessInvalidationHeadChanged,
			Bound:  task.HeadSHA, Observed: tipSHA,
			ObservedAt: now,
		}
		if err := tx.PutAttentionItem(ctx, superseded); err != nil {
			return err
		}
		if err := w.recordReentryReadyBinding(ctx, tx, task, cycle); err != nil {
			return err
		}
		if _, err := StartReadinessReentry(ctx, tx, superseded, w.readinessGate); err != nil {
			return err
		}
		if err := supersedeOpenBlockedHold(ctx, tx, task, now); err != nil {
			return err
		}
		if err := tx.ClearRunHold(ctx, task.RunID); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(ctx, task.intentKey())
	})
	if errors.Is(err, domain.ErrProjectNotReady) {
		return productionPublicationRetryableError(err)
	}
	return err
}

func supersedeOpenBlockedHold(
	ctx context.Context, tx *store.WriteTx, task productionPublicationTask, now time.Time,
) error {
	item, err := tx.GetAttentionItemRecord(ctx, task.blockedItemID())
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.ProjectID != task.ProjectID || item.Subject.Type != domain.SubjectRun ||
		item.Subject.ID != domain.SubjectID(task.RunID) || item.Subject.RunID == nil ||
		*item.Subject.RunID != task.RunID || item.Type != domain.AttentionPublishBlocked {
		return fmt.Errorf(
			"production publication hold %q disagrees with task: %w",
			item.ID, domain.ErrParentKeyMismatch)
	}
	if item.Status != domain.StatusOpen {
		return nil
	}
	item.ItemVersion++
	item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, now,
		"Superseded because the pull request head moved and a new re-entry cycle started.", nil)
	if err != nil {
		return err
	}
	if err := signet.ValidateItemIntake(item); err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}
