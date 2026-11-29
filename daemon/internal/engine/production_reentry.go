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

// A re-entered cycle (plan §7, issue #502) re-earns readiness for a pull
// request that is already published, after its ready item was superseded
// because the base advanced or the head changed. It imports nothing, pushes
// nothing, and publishes nothing: it fetches the base its authority names,
// fetches the pull request's head, verifies and reviews that pair (through
// the prospective merge for a base advance), and writes a fresh ready item
// bound in place to the same pull request.

const (
	// v2 added TreeSHA, and v3 added ReusedInvocationID. The cycle still
	// accepts a v1 or v2 checkpoint, neither of which reuses a
	// verification: the inbox never replaces a row, so refusing one would
	// stall a cycle verified before the upgrade on every pass. Only a
	// remediation needs the tree, and loadReentryRemediationSourceTree
	// refuses a checkpoint without one.
	productionReentryCheckpointVersion   = "freeside.production-reentry-verification/v3"
	productionReentryCheckpointVersionV2 = "freeside.production-reentry-verification/v2"
	productionReentryCheckpointVersionV1 = "freeside.production-reentry-verification/v1"
	// A re-entered cycle's checkpoint has its own kind because it carries no
	// import account and no stored authorization, so a reader of the original
	// kind can never decode one as a publishable candidate.
	productionReentryCheckpointKind = "production_reentry_verification_checkpoint"
	// reentryQuotedTextLimit bounds, in bytes, one piece of quoted
	// tree-derived text in a stop item's reason.
	reentryQuotedTextLimit = 256
)

// reentryStopActions are the decisions on the item that ends a re-entered
// cycle. Rerunning trust evaluation is not offered: the cycle has no stored
// candidate authorization to re-evaluate.
var reentryStopActions = []domain.Action{
	domain.ActionInspectTrustFailure, domain.ActionOpenPR, domain.ActionStop,
}

// reentryCycle is the store-proven context of one re-entered cycle.
type reentryCycle struct {
	// predecessor is the superseded ready item's pull-request binding. The
	// cycle's own bindings restate its repository, pull request, producing
	// invocation, and publication identity.
	predecessor domain.ReadyItemPRBinding
	// branch is the pull request's head branch, from the publication record.
	branch string
	// createdAt is when the cycle's task row was recorded. It stands in for
	// the export time a first cycle stamps its evidence with, so a re-run
	// reproduces the same evidence bytes.
	createdAt time.Time
	// admittedBaseSHA is the base the predecessor's producer was admitted at.
	// The cycle reviews its own base, which a base advance moves past this
	// one; an external review cycle adjudicates only while the two agree.
	admittedBaseSHA string
}

// productionReentryCheckpoint is the durable verification result of one
// re-entered cycle. It is engine-private and carries what the review gate and
// the ready item read from a first cycle's candidate authorization, which a
// re-entered cycle does not record: the store keeps one authorization per
// repository, head, and trust profile, and a base-advance re-entry keeps its
// predecessor's head.
type productionReentryCheckpoint struct {
	Version string `json:"version"`
	TaskKey string `json:"task_key"`
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
	// TreeSHA is the tree of the commit the cycle verified, resolved in the
	// cycle's checkout: the head's, or the prospective merge's for a base
	// advance (issue #2058). The remediation an external review cycle starts
	// compares the remediator's imported tree with it, as an ordinary round
	// compares with the tree its importer recorded (issue #1767); that cycle
	// verifies its head.
	TreeSHA string `json:"tree_sha"`
	// EvaluatedSHA is the prospective merge a base advance verified in place
	// of its head, and empty for a head change.
	EvaluatedSHA           string                     `json:"evaluated_sha"`
	ProjectImage           domain.Digest              `json:"project_image"`
	Outcome                domain.VerificationOutcome `json:"outcome"`
	RecipeDigest           domain.Digest              `json:"recipe_digest"`
	EvidenceSnapshotDigest domain.Digest              `json:"evidence_snapshot_digest"`
	Findings               []domain.CandidateFinding  `json:"findings"`
	Artifacts              []domain.Artifact          `json:"artifacts"`
	DiffStats              *domain.DiffStats          `json:"diff_stats"`
	// ReusedInvocationID names the verification whose report the cycle
	// reused from its predecessor's ready item instead of verifying again,
	// and is empty when the cycle verified under its own invocation. Every
	// reader reads the report under it.
	ReusedInvocationID domain.InvocationID `json:"reused_invocation_id,omitempty"`
}

// reportInvocation is the invocation whose verification report the
// checkpoint's artifacts hold: the reused one, or else own, the invocation
// the reader's cycle verifies under.
func (c productionReentryCheckpoint) reportInvocation(own domain.InvocationID) domain.InvocationID {
	if c.ReusedInvocationID != "" {
		return c.ReusedInvocationID
	}
	return own
}

// clean reports whether verification passed with nothing flagged, the same
// rule a candidate authorization applies before it authorizes publication.
func (c productionReentryCheckpoint) clean() bool {
	return c.Outcome == domain.VerificationPassed && len(c.Findings) == 0
}

// view presents the checkpoint in the shape the shared review gate and ready
// item read. It exists only in memory: the authorization it carries has no ID
// and is never stored, compared with a stored one, or offered to the
// publication gate.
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

// reentersInPlace reports whether the task re-earns readiness for an already
// published pull request. Such a task has no producing invocation: nothing
// was exported for it.
func (t productionPublicationTask) reentersInPlace() bool {
	return t.Successor != nil && t.Successor.Reentry != nil && t.ProducingInvocationID == ""
}

// handoffID names the record a task's handoff check, verification, and stop
// are keyed by. A hand-back cycle hands its adopted head off in place, before
// it re-earns readiness, under an ID of its own: a fix the cycle starts
// publishes under the cycle's publication ID and needs its own handoff check
// there (issue #3160).
func (t productionPublicationTask) handoffID() domain.InvocationID {
	if t.reentersInPlace() && t.Successor.HandsOffInPlace() {
		return t.Successor.InPlaceHandoffID()
	}
	return t.PublicationID
}

// admittedBaseSHA is the base the task's candidate was admitted at: the
// replay's observed base, and for a cycle that re-enters in place, which has
// no replay, the base its sealed authority names. A remediation an in-place
// cycle starts is admitted at that base; externalReviewMayAdjudicate lets
// the cycle start one only while it is the base the predecessor's producer
// was admitted at.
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

// A re-entry needs its own exhaustion identity: an earlier cycle may have
// resolved a different item at the hard-limit round. The predecessor key
// distinguishes cycles even when they start at the same review round.
func readinessReentryExhaustionItemID(successor domain.PublicationSuccessor) domain.ItemID {
	return domain.ItemID("production-readiness-review-exhaustion-" +
		strings.TrimPrefix(string(successor.PublicationID()), "publish-reentry-"))
}

// newReentryTask builds the task row of one re-entered cycle from its sealed
// authority. Every coordinate derives from the authority, so validateReentry
// can re-derive and compare each one on decode.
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

// loadReentryBinding rebuilds a re-entered cycle's authority from the store.
// The image, trust profile, and policy are the predecessor producer's; the
// base is the one the sealed authority names, which is why the returned
// admission carries it in place of the base the producer was admitted at.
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
	// The cycle keeps its producer's image and runs it on the re-entry base,
	// so that is the base the image must serve. verifyReentry checks it before
	// it builds a room; the predecessor's base decides nothing about the newer
	// one.
	binding.admission.Base.BaseSHA = task.Successor.Reentry.BaseSHA
	binding.reentry = &cycle
	return binding, nil
}

// reentryPullRequest is the pull request a re-entered cycle's holds carry: the
// one its predecessor's ready binding already proves.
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
	// A proof needs neither the branch, which a lander may have deleted, nor
	// the merge fact, so it runs before both are consulted.
	if done, err := w.proveReentryRebase(ctx, task, checkout, cycle.predecessor); err != nil || done {
		return productionTaskOutcome{}, err
	}
	if merged, err := w.reentryPullMerged(ctx, task); err != nil || merged {
		if err != nil {
			return productionTaskOutcome{}, err
		}
		return productionTaskOutcome{}, w.endReentryCycleQuietly(ctx, task, reentryPullMergedReason, nil)
	}
	// The head is a commit Freeside did not produce. The transport proves the
	// branch holds exactly the commit the authority names, and nothing below
	// evaluates any other commit of that branch.
	fetched, err := w.transport.FetchHead(ctx, checkout, cycle.branch, task.HeadSHA)
	if err != nil {
		// A missing head also matches the transport class, so it is read first.
		if errors.Is(err, publish.ErrRemoteMissingHead) {
			return w.stopReentryCycle(ctx, task, reentryMissingHeadReason(task, cycle.branch), nil)
		}
		return w.publicationTransportFailure(ctx, task, "fetch pull request head", err)
	}
	// A cycle evaluates its head and nothing else. A base_advanced authority
	// sealed before plan revision 110 once evaluated the head's merge into the
	// advanced base; one still in flight now evaluates its head like any
	// other, so a head built on the old base stops below for a person.
	if !fetched.DescendsFromBase {
		if task.answersExternalReview() && !task.Successor.HandsBack() {
			// The last review covered the head's merge into an advanced base.
			// The external review authority admits no prospective merge, so
			// this cycle has nothing it may review.
			return w.stopReentryCycle(ctx, task, fmt.Sprintf(
				"Freeside did not review pull request head %s again because it does not descend from the reviewed base %s. That is expected after the base advanced: the last review covered their merge, and this cycle reviews only the head.",
				task.HeadSHA, base.BaseSHA), nil)
		}
		return w.stopReentryCycle(ctx, task, reentryUndescendedHeadReason(task, base.BaseSHA), nil)
	}
	reviewInstructions, heldOutcome, err := w.exactBaseReviewInstructions(
		ctx, task, checkout, filepath.Join(scratch, "base-instructions"), base.BaseSHA)
	if err != nil || heldOutcome != nil {
		if heldOutcome != nil {
			return *heldOutcome, nil
		}
		return productionTaskOutcome{}, err
	}
	// The commit this cycle verifies is known only now, so its image binding
	// is resolved here and not in the loader, as a first cycle's is.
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
	// New readiness needs a still-approved recipe; an item that is already
	// durably ready finishes without re-deriving its proofs (issue #527).
	recipes, err := w.recipes(ctx, task.RunID)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if !readyExists && !recipes[binding.boundRecipe()] {
		return w.holdBlockedTask(ctx, task, held,
			"Readiness re-entry is durably held because current trust no longer approves the admitted project-image recipe. Restore that approval to resume.",
			domain.HoldRecipeRevoked)
	}
	if !found {
		// A cycle whose predecessor already verified exactly this input
		// reuses that verification; the tree and diff it still resolves in
		// its own checkout stop the cycle on the same causes as a fresh one.
		var reused bool
		stored, reused, err = w.reuseReentryVerification(ctx, task, binding, checkoutDir)
		if err == nil && !reused {
			stored, err = w.verifyReentry(ctx, task.reentryCheckpointKey(), task, binding, checkoutDir)
		}
		if reason, stop := reentryVerificationStopReason(task, base.BaseSHA, err); stop {
			if err := w.recordVerificationStopped(ctx, task); err != nil {
				return productionTaskOutcome{}, err
			}
			return w.stopReentryCycle(ctx, task, reason, nil)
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
		return w.stopReentryCycle(ctx, task, fmt.Sprintf(
			"Readiness re-entry stopped because verification of pull request head %s against base %s did not pass cleanly. Inspect the verification evidence.",
			task.HeadSHA, base.BaseSHA), stored.Artifacts)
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
		// The review item is the durable surface for a person. No terminal is
		// recorded: the run already published, and a re-entered cycle starts no
		// remediation. A hold an earlier pass recorded describes a retry that
		// will not happen, so it ends with the task.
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

// publicationTransportFailure classifies a failed transport call on any
// publication path (forward, reentry, and handoff): a definitive refusal
// holds the run, and anything else is retried or surfaced under step.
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

// reentryUndescendedHeadReason names why a cycle stops on a head that does
// not descend from the cycle's base. A base_advanced cycle sealed before plan
// revision 110 carries the advanced tip as its base and the unchanged
// reviewed head, so its reason says the advance alone stopped it rather than
// asking a person to look for a problem in the pull request.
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

// reentryQuoted quotes text that carries tree paths from a branch anyone with
// push access can write, cut to a bounded length first: a stop item's reason
// is stored and synced, and git bounds neither a path nor a tree's size.
func reentryQuoted(text string) string {
	return quotedWithin(text, reentryQuotedTextLimit)
}

// quotedWithin quotes text nobody at Freeside wrote, cut to limit bytes first.
// The cut can split a character, so the tail is repaired before quoting.
func quotedWithin(text string, limit int) string {
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "..."
	}
	return strconv.Quote(text)
}

// reentryUnverifiableTreeReason reports a verification refusal that the
// evaluated tree itself causes, with the reason the cycle stops on. On a
// first cycle the importer refuses such a tree before verification and builds
// the candidate on its admitted base, so there these classes contradict stored
// state and stop the lane. A re-entry evaluates a commit the importer never
// saw: returned, the error would stop the lane for every run, on every pass,
// for as long as the push stands.
// reentryVerificationStopReason is the reason a re-entry verification error
// stops the cycle, from the first of the stop classifiers that matches.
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

// unverifiableTreeCause names a verification refusal the evaluated tree
// itself causes, as a person reads it. Any other refusal is not one.
//
// A history request refused because the head and the base share more than one
// merge base counts: the pushed head's history causes it. The malformed-tree
// case comes first because the verifier's .git path refusal wraps both
// sentinels and is about the tree. A refusal that also wraps ErrGitPlumbing is
// a failed git merge-base, not the head's history, so it stays a lane error.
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

// reentryUnservedBaseReason reports the stop for a cycle whose base neither
// its producer's image nor any recorded image serves, with nothing pending in
// image upkeep (bindBaseServingImage, unservedReentryBase). A base advance is
// ordinary, so this ends the one cycle on an item a person can read. As a lane
// error it would stop publication for every run on each pass.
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

// reentryMemoryLimitReason reports the stop for a cycle whose verification
// room was killed at its declared memory limit. A retry runs at the same
// size and meets the same limit, so this ends the cycle on an item a person
// can read instead of holding it.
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

// stopReentryCycle ends a re-entered cycle on a condition no retry can clear:
// it raises a durable item that carries the pull request and retires the task.
// Unlike a hold it records no run hold and is not retried.
func (w *productionPublicationWorkflow) stopReentryCycle(
	ctx context.Context,
	task productionPublicationTask,
	reason string,
	artifacts []domain.Artifact,
) (productionTaskOutcome, error) {
	// A merge observed mid-cycle answers whatever stopped it, and the branch
	// a lander deletes after merging is the usual cause of the stop.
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
	recipes, err := w.recipes(ctx, task.RunID)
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
		// An earlier hold of this cycle owns the identity. The stop is its
		// next version, never a second item.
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
		// A pass that lost its process after writing the cycle's ready item
		// can reach a stop only because the pull request changed before the
		// next pass. The item then claims a readiness the stop denies.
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
		// A hold an earlier pass recorded describes a retry that will not happen.
		return tx.ClearRunHold(ctx, task.RunID)
	}); err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.finishTask(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{blocked: !found}, nil
}

// escalateReentryFindings sends a re-entered cycle's blocking findings to a
// person (issue #502, decision 3). No adjudicator or remediation runs, so the
// item is the review-dispute escalation the gate already raises when no
// automatic path remains, and the cycle ends there.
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

// reentryWorkspaceSHA is the commit a cycle verifies: the prospective merge
// a handoff verifies (production_handoff.go), the head otherwise.
func reentryWorkspaceSHA(task productionPublicationTask, binding productionBinding) string {
	if binding.evaluatedSHA != "" {
		return binding.evaluatedSHA
	}
	return task.HeadSHA
}

// bindReentryImage binds the image a re-entry or handoff verifies
// workspaceSHA in, after the gates that admit it. A run with no project image
// has no image to bind and no gate to take: it returns the binding as it is.
func (w *productionPublicationWorkflow) bindReentryImage(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	checkoutDir, workspaceSHA string,
) (productionBinding, error) {
	if binding.recipeBinding != nil {
		return binding, nil
	}
	baseSHA := binding.admission.Base.BaseSHA
	repair, err := w.repairVerification(ctx, binding, baseSHA)
	if err != nil {
		return productionBinding{}, err
	}
	// The cycle's own base, not the one its producer was admitted at. When
	// the admitted image cannot serve it, a recorded image that does
	// verifies the cycle instead; with none, the caller turns the refusal
	// into this cycle's stop, or the lane holds it while image upkeep has a
	// resolution pending. A maintenance task's cycle still at its refusal's
	// tip takes the first cycle's repair gate instead.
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
		// A cycle that verifies the head itself shares the rebuild row key
		// (run, head) with the run's first cycle, so binding another image
		// there would rebind that cycle's checkpoint. Only a prospective
		// merge, a commit of this cycle's own, takes the fallback.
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
		// The same gate a first cycle takes, at the commit this cycle verifies.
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

// verifyReentry verifies the cycle's workspace commit in the networkless room
// and persists the result under checkpointKey. The checkout already holds
// every commit involved. A handoff verifies its merge with it too.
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
	binding, err = w.bindReentryImage(ctx, task, binding, checkoutDir, workspaceSHA)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	recipes, err := w.recipes(ctx, task.RunID)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	// The room reserves its memory as a first cycle's does, under this
	// task's verification invocation: the cycle's own, or a handoff's.
	end, err := w.reserveVerification(ctx, task, binding)
	if err != nil {
		return productionReentryCheckpoint{}, err
	}
	defer end()
	room, recipe, err := w.verificationRoomAndRecipe(ctx, task, binding, checkoutDir)
	if err != nil {
		return productionReentryCheckpoint{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, err))
	}
	// A refused host executor returns *hostVerificationUnavailable, and a
	// no-image recipe that asks for history *selfCheckHistoryRefused, which
	// the caller stops the cycle on: nothing ran, and a re-entry records no
	// failed checkpoint without a verifier report.
	rooms, err := w.verificationRooms(ctx, task, binding, room, recipe, changes, workspaceSHA)
	if err != nil {
		return productionReentryCheckpoint{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, nil))
	}
	if err := w.recordVerificationStarted(ctx, task); err != nil {
		return productionReentryCheckpoint{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, nil),
			w.releaseRoomChecks(ctx, rooms))
	}
	verified, err := verify.Verify(ctx, checkoutDir, verify.Options{
		HeadSHA: task.HeadSHA, BaseSHA: baseSHA, EvaluatedSHA: binding.evaluatedSHA,
		InvocationID: task.verificationInvocationID(), RecipeSource: verify.ConfigRecipe(recipe),
		RecipePath:      verify.DefaultRecipePath,
		Rooms:           rooms.rooms,
		ScratchParent:   w.verifyScratchDir,
		ApprovedRecipes: recipes, Changes: changes,
		BuildCache: w.verificationBuildCache(ctx, binding, checkoutDir, baseSHA),
		// A stable per-cycle time, as on a first cycle: the evidence is
		// content-addressed and write-once, so a re-run must reproduce it.
		Now: binding.reentry.createdAt,
		Policy: verify.Policy{ExtraVerificationControlPatterns: slices.Clone(
			binding.profile.ProtectedPaths.ExtraVerificationControlPatterns,
		)},
	})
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
	if verified.HeadSHA != task.HeadSHA || verified.RecipeDigest != binding.boundRecipe() {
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
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionBefore); err != nil {
		return productionReentryCheckpoint{}, err
	}
	if err := w.persistReentryCheckpoint(ctx, checkpointKey, task, checkpoint, commands); err != nil {
		return productionReentryCheckpoint{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionAfter); err != nil {
		return productionReentryCheckpoint{}, err
	}
	return checkpoint, nil
}

// reuseReentryVerification records the cycle's checkpoint from the
// verification its predecessor's ready item already holds, when that
// verification covers exactly the input this cycle would verify, and reports
// whether it did. A cycle that answers an external review on an unchanged
// pull request otherwise verifies the same head on the same base again
// (issue #3445). A mismatch is no reuse, never an error; a read failure is
// an error, so a flaky disk is never mistaken for different input.
//
// It re-checks, against the predecessor item's evidence and the verifier's
// own report in it: the item is the cycle's predecessor ready item for the
// cycle's head; the evidence holds exactly one verification report, and
// every artifact's bytes match its digest; and the report names the cycle's
// head and base, no prospective merge, the recipe the cycle's image binds,
// and a pass with no findings. The predecessor item is read through the
// store's current-policy evidence gate, and the caller has already held the
// cycle when current trust no longer approves that recipe.
//
// The image needs no comparison of its own. A cycle that verifies its head
// binds the image from the run's write-once rebuild row for that head, or
// else the admitted image of the predecessor's producer
// (resolveVerificationImage), so a verification of the same head in the
// same run resolved the same image. The repair path binds its image by
// upkeep's gate instead, so it is excluded, as is a cycle that verifies a
// prospective merge. The verifier's control patterns come from the trust
// profile, which is the same only while the admission pins it; a legacy
// admission that reads the latest profile is excluded too. A hand-back is
// excluded because its predecessor binding is the latest published ready
// item at or before its admission, which need not be the cycle's own
// predecessor, and it adopts a head no Freeside invocation produced.
//
// The checkpoint is the cycle's own, under its own key: the tree and diff
// are resolved in this cycle's checkout, never copied, and the reused
// report's invocation is recorded so every reader reads that report.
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
	if verified.HeadSHA != task.HeadSHA || verified.BaseSHA != baseSHA || verified.EvaluatedSHA != "" ||
		verified.RecipeDigest != binding.boundRecipe() ||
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
	if err := w.persistReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, checkpoint, nil); err != nil {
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

// bindBaseServingImage binds a cycle whose admitted image cannot serve its
// base to the first recorded image that can (plan §5.7, Project-image
// upkeep): one that keeps what the admitted image binds and serves both the
// base and the commit the cycle verifies. Serving both means the candidate
// changed no dependency manifest the base holds, so the image verifies no
// change the run's rebuild policy would have to judge; a candidate that did
// change one is left unserved.
//
// The choice is recorded as the run's rebuild binding for verifiedSHA, the
// row every later reader of this cycle's checkpoint resolves
// (resolveVerificationImage). The row is write-once, so first-recorded order
// keeps a retry choosing the same image, and a binding a previous pass
// recorded is kept only while it still serves. found is false when nothing
// serves.
func (w *productionPublicationWorkflow) bindBaseServingImage(
	ctx context.Context, binding productionBinding, checkoutDir, baseSHA, verifiedSHA string,
) (productionBinding, bool, error) {
	layout := binding.image.InputLayout()
	observe := func(commit string) (domain.ProjectImageBaseInputs, bool, error) {
		inputs, err := projectimage.ObserveBaseInputs(ctx, "git", checkoutDir, commit, layout)
		if errors.Is(err, verify.ErrCommitFileUnreadable) {
			// A manifest no image can have baked: nothing serves the commit.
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

// unservedReentryBase is a re-entry's answer when no recorded image serves
// its base. It asks the upkeep of repositoryID, the run's admitted
// repository. While image upkeep has a resolution pending, which may record an
// image that does, it is a retryable ImageUpkeepPendingError the lane holds
// the task under. Otherwise it is the refusal itself, which stops the cycle
// as it always has. The pending error does not wrap the refusal, so the
// caller's stop never matches it.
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

// reentryTreeSHA resolves the tree of the cycle's workspace commit in its
// checkout, which already holds that commit.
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

// reentryDiff derives what the workspace commit changes against the cycle's
// base: the change list the verification-control check reads, and the diff
// stats the ready item shows. For a base advance the workspace is the merge,
// so the count is what the pull request would change on the new base; the
// stats still name the pull request's head, which is the commit a person
// sees.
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

// parseNameStatus reads `git diff --name-status --no-renames -z` output: a
// status and a path per change, each NUL-terminated. Without rename
// detection only added, modified, type-changed, and deleted appear; anything
// else is refused rather than guessed at.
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

// persistReentryCheckpoint stores a cycle's checkpoint, its evidence, and
// where each of its commands ran (verificationCommands), in one transaction.
// A reused verification passes no commands: its predecessor recorded them.
func (w *productionPublicationWorkflow) persistReentryCheckpoint(
	ctx context.Context,
	checkpointKey string,
	task productionPublicationTask,
	checkpoint productionReentryCheckpoint,
	commands []domain.VerificationCommand,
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
		// A reused verification ran no verifier in this cycle, so it records
		// no result; the predecessor's verifier recorded its own.
		if checkpoint.ReusedInvocationID != "" {
			return nil
		}
		return tx.AppendRunMilestone(ctx, verificationResultMilestone(task, checkpoint.Outcome, w.now().UTC()))
	})
}

// loadReentryCheckpoint reads the cycle's checkpoint at checkpointKey and
// re-binds it to the task and to the commits this pass resolved. The evaluated commit is the
// merge the caller just rebuilt, so a recorded merge that the same base and
// head no longer reproduce is a contradiction, never reused evidence.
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
	if !versionAgrees ||
		checkpoint.TaskKey != task.intentKey() ||
		checkpoint.ProjectImage != binding.verificationImage().ID ||
		checkpoint.BaseSHA != baseSHA || checkpoint.HeadSHA != task.HeadSHA ||
		checkpoint.EvaluatedSHA != binding.evaluatedSHA ||
		(checkpoint.Outcome != domain.VerificationPassed &&
			checkpoint.Outcome != domain.VerificationFailed) ||
		checkpoint.RecipeDigest != binding.boundRecipe() ||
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
	// The outcome and findings decide readiness, so they are read back from
	// the verifier's own report, never trusted as the row decoded them. A
	// first cycle compares its checkpoint with the stored candidate
	// authorization; this cycle records none, so the report is its witness.
	// A reused verification's report is read under the invocation that
	// produced it, and is held to this cycle's commits like its own.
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

// reportAgrees reports whether the verifier's own report names the commits
// the reader holds and gives the recipe, outcome, and findings the checkpoint
// records. Every reader of a re-entry checkpoint asks it: the row has no
// stored authorization to witness what it decoded.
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

// completeReentryTask re-earns readiness in place. It mirrors the tail of a
// first cycle's completion, without a terminal record or a publication: the
// run already published, and this cycle's durable result is the ready item.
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
			return w.stopReentryCycle(ctx, task,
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
		// A hand-back cycle adopted a head no Freeside handoff checked, so
		// it hands that head off onto the target's tip before it is ready
		// (issue #3160). A check_failure cycle hands its head off before it
		// fixes it, so the fix is never asked to answer a conflict as well
		// (issue #3598). A conflict there starts the conflict's remediation,
		// and a failed merge stops the cycle.
		if _, outcome, err := w.reconcileHandoff(
			ctx, task, binding, checkout, checkoutDir, checkpoint); err != nil || outcome != nil {
			if outcome == nil {
				return productionTaskOutcome{}, err
			}
			return *outcome, err
		}
		if task.Successor.ReworksCheckFailure() {
			return w.remediateCheckFailure(ctx, task, checkoutDir)
		}
		readiness, _, err = w.withPublishedHandoff(ctx, task, binding, readiness)
	} else {
		// The cycle verified the head on the base its authority names, and
		// ran no handoff of its own: the sealed check under this publication
		// ID is the original publication's and names the old head.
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
		ready, err := w.readyItem(ctx, task, checkpoint, published, readiness, yieldHistory)
		if err != nil {
			return productionTaskOutcome{}, err
		}
		// The cycle evaluated the head its authority sealed. A head pushed
		// while it ran makes that evidence stale before the item exists.
		live, err := w.transport.FetchHead(ctx, checkout, cycle.branch, task.HeadSHA)
		if err != nil {
			if errors.Is(err, publish.ErrRemoteMissingHead) {
				return w.stopReentryCycle(ctx, task, reentryMissingHeadReason(task, cycle.branch), nil)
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
			// The cycle produced no readiness, and its task row is already
			// retired with the item.
			return productionTaskOutcome{}, nil
		}
	}
	// Everything below converges on every pass through here, so a crash
	// between the item and any later record heals on the next pass.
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

// recordReentryReadyBinding binds the cycle's ready item in place to the pull
// request its predecessor published. It is write-once like every ready
// binding: a repeated pass restates the same record.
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

// supersedeMovedReentry ends a cycle whose head moved while it ran. The
// cycle's evidence is for a head the pull request no longer has, so its ready
// item must never be open; but the store seals the next re-entry only from a
// superseded ready item whose head the latest review covered. So one
// transaction writes the item already superseded with the head_changed fact
// (its only version; it is never open), records its binding, starts the next
// cycle, and retires this task, so no later pass re-runs this cycle beside
// the next one.
//
// While the project is not ready the next cycle is refused, so the
// transaction writes nothing and the refusal is retryable: the task is held
// under blocking_system_health and the first pass after the project is
// ready supersedes the item and starts the cycle (#3205).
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
		// No ready milestone is appended for an item that was never open, so
		// the hold that milestone would clear is cleared here.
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

// supersedeOpenBlockedHold is supersedeBlockedHold inside the caller's
// transaction.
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
