package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/diffscope"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type productionReviewGateState uint8

const (
	productionReviewPending productionReviewGateState = iota
	productionReviewPassed
	productionReviewEscalated
	productionReviewContinue
)

func (w *productionPublicationWorkflow) productionReviewRequest(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	id domain.InvocationID,
	round int,
	instructions exec.ReviewInstructionBinding,
	admission domain.ReviewAdmission,
) (exec.ReviewRequest, domain.Digest, error) {
	reviewWorkspace, err := w.reviewWorkspacePath(id)
	if err != nil {
		return exec.ReviewRequest{}, "", err
	}
	artifactDigests := make([]domain.Digest, len(checkpoint.Artifacts))
	for i := range checkpoint.Artifacts {
		artifactDigests[i] = checkpoint.Artifacts[i].Digest
	}
	verification, err := exec.NewReviewVerificationEvidence(
		exec.ReviewVerificationEvidence{
			Outcome:                checkpoint.Authorization.VerificationOutcome,
			RecipeDigest:           checkpoint.Authorization.VerificationRecipeDigest,
			EvidenceSnapshotDigest: checkpoint.Authorization.EvidenceSnapshotDigest,
			ArtifactDigests:        artifactDigests,
		},
	)
	if err != nil {
		return exec.ReviewRequest{}, "", err
	}
	inputs, err := w.reviewInputFiles(ctx, task.RunID)
	if err != nil {
		return exec.ReviewRequest{}, "", err
	}
	request := exec.ReviewRequest{
		RunID: task.RunID, Round: round,
		Repo: binding.admission.Base.Repo, RepositoryID: binding.admission.Base.RepositoryID,
		BaseRef: binding.admission.Base.BaseRef,
		BaseSHA: binding.admission.Base.BaseSHA, HeadSHA: task.HeadSHA,
		Workspace: reviewWorkspace, Verification: verification,
		Instructions: instructions, Admission: admission, Inputs: inputs, RequestedAt: w.now().UTC(),
	}
	authority, err := request.AuthorityDigest()
	return request, authority, err
}

func (w *productionPublicationWorkflow) reviewInputFiles(
	ctx context.Context, runID domain.RunID,
) ([]domain.StageInputAttachment, error) {
	var files []domain.StageInputAttachment
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return fmt.Errorf("read reviewed run: %w", err)
		}
		if run.TaskID == "" {
			return fmt.Errorf("run %q names no task: %w", runID, domain.ErrEmptyID)
		}
		files, err = taskInputFiles(ctx, tx, run.TaskID)
		return err
	}); err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, nil
	}
	return files, nil
}

func ProductionReviewInvocationID(runID domain.RunID, round int) domain.InvocationID {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", runID, round)))
	return domain.InvocationID(fmt.Sprintf("review-%x", sum[:12]))
}

func (w *productionPublicationWorkflow) reviewWorkspacePath(
	id domain.InvocationID,
) (string, error) {
	name := string(id)
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return "", fmt.Errorf("review workspace invocation %q: %w", id, domain.ErrPathBoundaryMismatch)
	}
	return filepath.Join(w.workDir, "review-workspaces", name), nil
}

func findingAdjudicationBaseWorkspaceID(id domain.InvocationID) domain.InvocationID {
	return domain.InvocationID(string(id) + "-adjudication-base")
}

func (w *productionPublicationWorkflow) ensureReviewWorkspace(
	ctx context.Context, id domain.InvocationID, checkout PublicationCheckout, headSHA string,
) (string, error) {
	target, err := w.reviewWorkspacePath(id)
	if err != nil {
		return "", err
	}
	targetExists := false
	if info, err := os.Lstat(target); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("review workspace %q is not an owned directory: %w",
				target, domain.ErrPathBoundaryMismatch)
		}
		targetExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	if err := reclaimReviewWorkspaceStaging(parent, id); err != nil {
		return "", err
	}
	staging, err := claimReviewWorkspaceStaging(parent, id)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging) //nolint:errcheck // best-effort staging cleanup
	staged := filepath.Join(staging, reviewWorkspaceStagingWorkspace)
	if err := w.transport.RetainWorktree(ctx, checkout, staged, headSHA); err != nil {
		return "", fmt.Errorf("materialize review workspace: %w", err)
	}
	if targetExists {
		if err := os.RemoveAll(target); err != nil {
			return "", fmt.Errorf("replace review workspace: %w", err)
		}
	}
	if err := os.Rename(staged, target); err != nil {
		return "", fmt.Errorf("retain review workspace: %w", err)
	}
	return target, nil
}

func (w *productionPublicationWorkflow) removeReviewWorkspace(id domain.InvocationID) error {
	target, err := w.reviewWorkspacePath(id)
	if err != nil {
		return err
	}
	targetExists := false
	if info, err := os.Lstat(target); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refuse to remove unowned review workspace %q: %w",
				target, domain.ErrPathBoundaryMismatch)
		}
		targetExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := reclaimReviewWorkspaceStaging(filepath.Dir(target), id); err != nil {
		return err
	}
	if targetExists {
		if err := os.RemoveAll(target); err != nil {
			return fmt.Errorf("remove review workspace %q: %w", target, err)
		}
	}
	return nil
}

func reviewedDiffScope(
	ctx context.Context, workDir, candidateRoot, baseSHA, headSHA string,
) (diffscope.Diff, error) {
	scratch, err := os.MkdirTemp(workDir, ".review-diffscope-")
	if err != nil {
		return diffscope.Diff{}, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return diffscope.Diff{}, err
	}
	if _, err := runner.PinCheckout(ctx, candidateRoot); err != nil {
		return diffscope.Diff{}, fmt.Errorf("bind reviewed-diff candidate checkout: %w", err)
	}
	diff, err := runner.Run(
		ctx, nil, "diff", "-U0", "--no-renames", "--no-color", "--no-ext-diff", "--no-textconv",
		baseSHA, headSHA, "--",
	)
	if err != nil {
		return diffscope.Diff{}, fmt.Errorf("render reviewed diff: %w", err)
	}
	scope, err := diffscope.Parse(string(diff))
	if err != nil {
		return diffscope.Diff{}, fmt.Errorf("parse reviewed diff: %w", err)
	}
	nameStatus, err := runner.Run(
		ctx, nil, "diff", "--name-status", "-z", "--no-renames", "--no-color",
		"--no-ext-diff", "--no-textconv", baseSHA, headSHA, "--",
	)
	if err != nil {
		return diffscope.Diff{}, fmt.Errorf("render reviewed name-status diff: %w", err)
	}
	if err := scope.MergeNameStatusZ(string(nameStatus)); err != nil {
		return diffscope.Diff{}, fmt.Errorf("merge reviewed name-status diff: %w", err)
	}
	return scope, nil
}

func (w *productionPublicationWorkflow) reconcileReviewGate(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	workspace PublicationCheckout,
	reviewInstructions exec.ReviewInstructionBinding,
) (productionReviewGateState, error) {
	if binding.profile.Review.Mode != domain.ReviewFreesideInvoked {
		return productionReviewPending, fmt.Errorf(
			"production profile review mode %q cannot satisfy readiness: %w",
			binding.profile.Review.Mode, domain.ErrInvalidReviewMode,
		)
	}
	sel, err := w.selectReviewState(ctx, task)
	if err != nil {
		return productionReviewPending, err
	}
	recoveredContradiction, state, done, err := w.recoverReviewContradiction(ctx, task, binding, sel)
	if done {
		return state, err
	}
	state, done, err = w.gateReviewConfiguration(ctx, task, binding, sel)
	if done {
		return state, err
	}
	state, done, err = w.reconcileCurrentReviewRecord(
		ctx, task, binding, checkpoint, workspace, reviewInstructions, sel)
	if done {
		return state, err
	}
	round, state, done, err := w.chooseReviewRound(ctx, task, binding, sel, recoveredContradiction)
	if done {
		return state, err
	}
	inv, state, done, err := w.requestReviewRound(ctx, task, binding, checkpoint, reviewInstructions, round)
	if done {
		return state, err
	}
	state, done, err = w.launchReviewRound(ctx, task, binding, workspace, inv)
	if done {
		return state, err
	}
	result, state, done, err := w.pollReviewRound(ctx, task, binding, inv)
	if done {
		return state, err
	}
	record, remediationOutcome, err := w.recordReviewRound(ctx, task, binding, checkpoint, inv, result)
	if err != nil {
		return productionReviewPending, err
	}
	return w.settleReviewRound(
		ctx, task, binding, checkpoint, workspace, reviewInstructions, inv, record, remediationOutcome)
}

type reviewGateSelection struct {
	record       *domain.ReviewRecord
	failure      *domain.ReviewFailure
	minimumRound int
}

type reviewRoundInvocation struct {
	id        domain.InvocationID
	round     int
	admission domain.ReviewAdmission
	req       exec.ReviewRequest
	authority domain.Digest
	verifier  exec.ReviewRequestAuthorityVerifier
}

func (w *productionPublicationWorkflow) selectReviewState(
	ctx context.Context, task productionPublicationTask,
) (reviewGateSelection, error) {
	latestRecord, latestFailure, err := w.latestReviewState(ctx, task.RunID)
	if err != nil {
		return reviewGateSelection{}, err
	}
	minimumRound := 1
	if task.Successor != nil {
		minimumRound = task.Successor.ReviewRound
		if latestRecord != nil && latestRecord.Round < minimumRound {
			latestRecord = nil
		}
		if latestFailure != nil && latestFailure.Round < minimumRound {
			latestFailure = nil
		}
	}
	if task.reevaluation != nil {
		minimumRound = task.reevaluation.ReviewRound
		if latestRecord != nil && latestRecord.Round < minimumRound {
			latestRecord = nil
		}
		if latestFailure != nil && latestFailure.Round < minimumRound {
			latestFailure = nil
		}
	}
	if latestRecord != nil && latestRecord.Outcome != domain.ReviewFindings {
		if err := w.removeReviewWorkspace(latestRecord.InvocationID); err != nil {
			return reviewGateSelection{}, err
		}
	}
	if latestFailure != nil {
		if err := w.removeReviewWorkspace(latestFailure.InvocationID); err != nil {
			return reviewGateSelection{}, err
		}
	}
	return reviewGateSelection{
		record: latestRecord, failure: latestFailure, minimumRound: minimumRound,
	}, nil
}

func (w *productionPublicationWorkflow) recoverReviewContradiction(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	sel reviewGateSelection,
) (bool, productionReviewGateState, bool, error) {
	latestRecord, latestFailure := sel.record, sel.failure
	if latestFailure != nil && latestFailure.Class == domain.ReviewFailureContradiction &&
		(latestRecord == nil || latestFailure.Round > latestRecord.Round) {
		if latestFailure.BaseSHA != binding.admission.Base.BaseSHA ||
			latestFailure.HeadSHA != task.HeadSHA {
			return false, productionReviewPending, true, fmt.Errorf(
				"latest review failure is bound to a different candidate: %w",
				domain.ErrParentKeyMismatch,
			)
		}
		recovered, err := w.reviewContradictionRecovered(ctx, *latestFailure)
		if err != nil {
			return false, productionReviewPending, true, err
		}
		if !recovered {
			if err := w.putReviewContradictionAttention(ctx, task, *latestFailure); err != nil {
				return false, productionReviewPending, true, err
			}
			return false, productionReviewPending, true, nil
		}
		if err := w.abortRecoveredReview(ctx, latestFailure.InvocationID); err != nil {
			return false, productionReviewPending, true, err
		}
		return true, productionReviewPending, false, nil
	}
	return false, productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) gateReviewConfiguration(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	sel reviewGateSelection,
) (productionReviewGateState, bool, error) {
	latestRecord, latestFailure, minimumRound := sel.record, sel.failure, sel.minimumRound
	if binding.profile.Review.ConfigDigest != w.reviewConfigurationDigest {
		approved, err := w.reviewConfigurationApproved(ctx, binding)
		if err != nil {
			return productionReviewPending, true, err
		}
		if !approved {
			if latestFailure != nil && latestFailure.Class == domain.ReviewFailureConfiguration &&
				(latestRecord == nil || latestFailure.Round > latestRecord.Round) {
				state, err := w.parkReviewConfiguration(ctx, task, binding, *latestFailure)
				return state, true, err
			}
			round := minimumRound
			if latestRecord != nil {
				round = latestRecord.Round + 1
			}
			if latestFailure != nil && latestFailure.Round >= round {
				round = latestFailure.Round + 1
			}
			state, err := w.recordReviewSourceFailure(ctx, task,
				ProductionReviewInvocationID(task.RunID, round), round,
				binding.admission.Base.BaseSHA, task.HeadSHA,
				&exec.ReviewSourceFailure{
					Class: domain.ReviewFailureConfiguration,
					Err: reviewConfigurationUnapprovedError(
						binding.profile.Review.ConfigDigest,
						w.reviewConfigurationDigest,
					),
				})
			return state, true, err
		}
	}
	return productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) reconcileCurrentReviewRecord(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	workspace PublicationCheckout,
	reviewInstructions exec.ReviewInstructionBinding,
	sel reviewGateSelection,
) (productionReviewGateState, bool, error) {
	latestRecord, latestFailure := sel.record, sel.failure
	var latestAdmission domain.ReviewAdmission
	if latestRecord != nil {
		stored, found, err := w.storedReviewAdmission(
			ctx, domain.RoleReviewer, task.RunID, latestRecord.InvocationID)
		if err != nil {
			return productionReviewPending, true, err
		}
		if !found || !latestRecord.Admission.Equal(stored) {
			return productionReviewPending, true, fmt.Errorf(
				"review record %s carries an admission the daemon did not store for it: %w",
				latestRecord.InvocationID, domain.ErrReviewAdmissionMismatch)
		}
		latestAdmission = stored
	}
	advanceReview := false
	if latestRecord != nil && latestRecord.ConfigurationDigest == w.reviewConfigurationDigest &&
		(latestFailure == nil || latestRecord.Round > latestFailure.Round) {
		if latestRecord.BaseSHA != binding.admission.Base.BaseSHA || latestRecord.HeadSHA != task.HeadSHA {
			superseded, err := w.remediationSupersedesReview(ctx, task, *latestRecord)
			if err != nil {
				return productionReviewPending, true, err
			}
			if !superseded {
				return productionReviewPending, true, fmt.Errorf(
					"latest review record is bound to a different candidate: %w", domain.ErrParentKeyMismatch,
				)
			}
		} else if latestRecord.InstructionDigest == reviewInstructions.ResultDigest {
			var remediationOutcome remediationReviewOutcome
			if _, remediated := remediationRoundForInvocation(
				task.RunID, task.ProducingInvocationID,
			); remediated {
				findings, err := w.reviewRecordFindings(ctx, *latestRecord)
				if err != nil {
					return productionReviewPending, true, err
				}
				remediationOutcome, err = w.reconcileRemediationReview(
					ctx, task, *latestRecord, findings, checkpoint.Imported.Claims)
				if err != nil {
					return productionReviewPending, true, err
				}
				if remediationOutcome.attention != "" {
					if err := w.putReviewAttentionWithActionsAndID(
						ctx, task, *latestRecord, remediationOutcome.attention,
						domain.AttentionReviewDispute,
						productionReviewItemID(task.RunID, latestRecord.Round),
						[]domain.Action{domain.ActionDiscuss, domain.ActionStop},
						remediationOutcome.claims,
					); err != nil {
						return productionReviewPending, true, err
					}
					return productionReviewEscalated, true, nil
				}
			}
			shadowComplete, err := w.reconcileShadowReview(
				ctx, task, binding, checkpoint, workspace, reviewInstructions, *latestRecord,
			)
			if err != nil {
				return productionReviewPending, true, err
			}
			if !shadowComplete {
				return productionReviewPending, true, nil
			}
			adjudicatesExternal, err := w.adjudicatesExternalReview(ctx, task, binding, *latestRecord)
			if err != nil {
				return productionReviewPending, true, err
			}
			if task.answersExternalReview() && !adjudicatesExternal {
				state, err := w.escalateExternalReviewFindings(ctx, task, *latestRecord)
				return state, true, err
			}
			if latestRecord.Outcome == domain.ReviewFindings && task.reentersInPlace() &&
				!adjudicatesExternal {
				state, err := w.escalateReentryFindings(ctx, task, *latestRecord)
				return state, true, err
			}
			if latestRecord.Outcome == domain.ReviewFindings || adjudicatesExternal {
				candidateWorkspace, err := w.ensureReviewWorkspace(
					ctx, latestRecord.InvocationID, workspace, task.HeadSHA)
				if err != nil {
					return productionReviewPending, true, err
				}
				baseWorkspaceID := findingAdjudicationBaseWorkspaceID(latestRecord.InvocationID)
				baseWorkspace, err := w.ensureReviewWorkspace(
					ctx, baseWorkspaceID, workspace, binding.admission.Base.BaseSHA)
				if err != nil {
					return productionReviewPending, true, err
				}
				var state productionReviewGateState
				if remediationOutcome.dissent != nil {
					state, err = w.reenterFindingAdjudication(
						ctx, task, binding, *latestRecord, baseWorkspace,
						candidateWorkspace, *remediationOutcome.dissent)
				} else {
					state, err = w.reconcileFindingAdjudication(
						ctx, task, binding, *latestRecord, baseWorkspace, candidateWorkspace)
				}
				if err != nil {
					return productionReviewPending, true, err
				}
				if err := w.removeReviewWorkspace(latestRecord.InvocationID); err != nil {
					return productionReviewPending, true, err
				}
				if err := w.removeReviewWorkspace(baseWorkspaceID); err != nil {
					return productionReviewPending, true, err
				}
				if state != productionReviewContinue {
					return state, true, nil
				}
				advanceReview = true
			}
			if !advanceReview {
				state, err := w.passCurrentReviewRecord(
					ctx, task, binding, checkpoint, reviewInstructions, latestRecord, latestAdmission)
				return state, true, err
			}
		}
	}
	return productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) passCurrentReviewRecord(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	latestRecord *domain.ReviewRecord,
	latestAdmission domain.ReviewAdmission,
) (productionReviewGateState, error) {
	_, requestAuthority, err := w.productionReviewRequest(
		ctx, task, binding, checkpoint, latestRecord.InvocationID,
		latestRecord.Round, reviewInstructions, latestAdmission,
	)
	if err != nil {
		return productionReviewPending, err
	}
	authorityVerifier, ok := w.reviewSource.(exec.ReviewRequestAuthorityVerifier)
	if !ok {
		return productionReviewPending, errors.New(
			"review source cannot re-gate persisted request authority")
	}
	if err := authorityVerifier.VerifyRequestAuthority(
		ctx, latestRecord.InvocationID, requestAuthority,
	); err != nil {
		return productionReviewPending, fmt.Errorf(
			"re-gate persisted review instruction authority: %w", err)
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.DeleteReviewRetry(ctx, task.RunID)
	}); err != nil {
		return productionReviewPending, err
	}
	w.clearReviewRetryDeadline(task.RunID)
	return productionReviewPassed, nil
}

func (w *productionPublicationWorkflow) chooseReviewRound(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	sel reviewGateSelection,
	recoveredContradiction bool,
) (int, productionReviewGateState, bool, error) {
	latestRecord, latestFailure, minimumRound := sel.record, sel.failure, sel.minimumRound
	round := minimumRound
	if latestRecord != nil {
		round = latestRecord.Round + 1
	}
	if latestFailure != nil && latestFailure.Round >= round {
		if latestFailure.BaseSHA != binding.admission.Base.BaseSHA ||
			latestFailure.HeadSHA != task.HeadSHA {
			return 0, productionReviewPending, true, fmt.Errorf(
				"latest review failure is bound to a different candidate: %w",
				domain.ErrParentKeyMismatch,
			)
		}
		round = latestFailure.Round + 1
		if latestFailure.Class == domain.ReviewFailureQuota {
			record := domain.ReviewRecord{
				InvocationID: latestFailure.InvocationID, RunID: latestFailure.RunID,
				Round: latestFailure.Round, BaseSHA: latestFailure.BaseSHA, HeadSHA: latestFailure.HeadSHA,
			}
			if err := w.putReviewAttention(ctx, task, record,
				fmt.Sprintf("Review stopped because of a %s failure.", latestFailure.Class),
				domain.AttentionReviewDispute,
			); err != nil {
				return 0, productionReviewPending, true, err
			}
			return 0, productionReviewEscalated, true, nil
		}
		if latestFailure.Class == domain.ReviewFailureConfiguration {
			adopted, err := w.reviewConfigurationRecovered(ctx, binding, *latestFailure)
			if err != nil {
				return 0, productionReviewPending, true, err
			}
			if !adopted {
				state, err := w.parkReviewConfiguration(ctx, task, binding, *latestFailure)
				return 0, state, true, err
			}
			recoveredContradiction = true
		}
		if latestFailure.Class == domain.ReviewFailureTransient {
			retryAt := latestFailure.ObservedAt.Add(reviewRetryDelay(latestFailure.Round))
			if w.now().Before(retryAt) {
				w.setReviewRetryDeadline(task.RunID, retryAt)
			}
		}
	}
	hardLimit, err := w.reviewHardRoundLimit(ctx, task.RunID)
	if err != nil {
		return 0, productionReviewPending, true, err
	}
	if round > hardLimit {
		record := domain.ReviewRecord{
			RunID: task.RunID, Round: hardLimit,
			BaseSHA: binding.admission.Base.BaseSHA, HeadSHA: task.HeadSHA,
		}
		itemID := productionReviewHardLimitItemID(task.RunID, hardLimit, recoveredContradiction)
		if task.answersExternalReview() {
			itemID = externalReviewExhaustionItemID(task.RunID, task.Successor.ReviewRound)
		} else if task.reentersInPlace() {
			itemID = readinessReentryExhaustionItemID(*task.Successor)
		}
		if err := w.putReviewAttentionWithID(ctx, task, record,
			fmt.Sprintf("Review exhausted the resolved hard limit of %d rounds.", hardLimit),
			domain.AttentionReviewDiminishing, itemID,
		); err != nil {
			return 0, productionReviewPending, true, err
		}
		return 0, productionReviewEscalated, true, nil
	}
	if retryAt, ok := w.reviewRetryDeadline(task.RunID); ok {
		if w.now().Before(retryAt) {
			return 0, productionReviewPending, true, nil
		}
	} else {
		pending, err := w.reconstructReviewRetryDeadline(ctx, task, binding, round)
		if err != nil {
			return 0, productionReviewPending, true, err
		}
		if pending {
			return 0, productionReviewPending, true, nil
		}
	}
	return round, productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) requestReviewRound(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	round int,
) (reviewRoundInvocation, productionReviewGateState, bool, error) {
	id := ProductionReviewInvocationID(task.RunID, round)
	admission, err := w.ensureReviewAdmission(ctx, domain.RoleReviewer, task.RunID, id)
	if err != nil {
		var refusal *exec.ReviewSourceFailure
		if errors.As(err, &refusal) {
			state, err := w.retryOrRecordReviewFailure(ctx, task, id, round,
				binding.admission.Base.BaseSHA, task.HeadSHA, err)
			return reviewRoundInvocation{}, state, true, err
		}
		if reviewCapacityRefusal(err) || reviewLaunchRefusal(err) {
			return reviewRoundInvocation{}, productionReviewPending, true,
				w.holdReviewForCapacity(ctx, task.RunID, id, err)
		}
		if launchMemoryRefusal(err) {
			return reviewRoundInvocation{}, productionReviewPending, true, noticeLaunchMemoryRefusal(
				ctx, w.store, w.attention, &w.holdPace, task.RunID, id, task.ProjectID, err)
		}
		return reviewRoundInvocation{}, productionReviewPending, true, err
	}
	if err := releaseProductionQuarantine(ctx, w.store, w.attention, launchMemoryRefusedPrefix, task.RunID); err != nil {
		return reviewRoundInvocation{}, productionReviewPending, true, err
	}
	req, requestAuthority, err := w.productionReviewRequest(
		ctx, task, binding, checkpoint, id, round, reviewInstructions, admission,
	)
	if err != nil {
		return reviewRoundInvocation{}, productionReviewPending, true, err
	}
	if err := w.recordReviewRequest(ctx, id, req); err != nil {
		return reviewRoundInvocation{}, productionReviewPending, true, err
	}
	authorityVerifier, ok := w.reviewSource.(exec.ReviewRequestAuthorityVerifier)
	if !ok {
		state, err := w.recordReviewSourceFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			&exec.ReviewSourceFailure{
				Class: domain.ReviewFailureConfiguration,
				Err:   errors.New("review source cannot verify request authority"),
			},
		)
		return reviewRoundInvocation{}, state, true, err
	}
	if supersessionVerifier, ok := w.reviewSource.(exec.ReviewRequestSupersessionVerifier); ok {
		if err := supersessionVerifier.VerifyReviewRequestSupersession(ctx, id, req); err != nil &&
			!errors.Is(err, exec.ErrUnknownInvocation) {
			if errors.Is(err, exec.ErrSupersededReviewRequest) {
				state, err := w.recordReviewSourceFailure(ctx, task, id, round,
					binding.admission.Base.BaseSHA, task.HeadSHA,
					&exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err})
				return reviewRoundInvocation{}, state, true, err
			}
			state, err := w.retryOrRecordReviewFailure(ctx, task, id, round,
				binding.admission.Base.BaseSHA, task.HeadSHA, err)
			return reviewRoundInvocation{}, state, true, err
		}
	}
	if err := authorityVerifier.VerifyRequestAuthority(ctx, id, requestAuthority); err != nil &&
		!errors.Is(err, exec.ErrUnknownInvocation) {
		state, err := w.retryOrRecordReviewFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA, err)
		return reviewRoundInvocation{}, state, true, err
	}
	return reviewRoundInvocation{
		id: id, round: round, admission: admission, req: req,
		authority: requestAuthority, verifier: authorityVerifier,
	}, productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) launchReviewRound(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	workspace PublicationCheckout,
	inv reviewRoundInvocation,
) (productionReviewGateState, bool, error) {
	id, round, req := inv.id, inv.round, inv.req
	reviewWorkspace := req.Workspace
	if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
		return productionReviewPending, true, err
	}
	status, err := w.reviewSource.Inspect(ctx, id)
	if errors.Is(err, exec.ErrUnknownInvocation) {
		retainedWorkspace, workspaceErr := w.ensureReviewWorkspace(ctx, id, workspace, req.HeadSHA)
		if workspaceErr != nil {
			if errors.Is(workspaceErr, publish.ErrMaterializationRefused) {
				state, err := w.recordReviewSourceFailure(ctx, task, id, round,
					binding.admission.Base.BaseSHA, task.HeadSHA,
					&exec.ReviewSourceFailure{
						Class: domain.ReviewFailureConfiguration,
						Err:   workspaceErr,
					},
				)
				return state, true, err
			}
			return productionReviewPending, true, workspaceErr
		}
		if retainedWorkspace != reviewWorkspace {
			return productionReviewPending, true, fmt.Errorf(
				"retained review workspace changed: %w", domain.ErrPathBoundaryMismatch,
			)
		}
		if err := runDurableTransitionHook(w.transitionHook,
			DurableTransitionReviewRequest, DurableTransitionBefore); err != nil {
			return productionReviewPending, true, err
		}
		if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
			return productionReviewPending, true, err
		}
		if err := w.reviewSource.RequestReview(ctx, id, req); err != nil {
			state, err := w.retryOrRecordReviewFailure(ctx, task, id, round, req.BaseSHA, req.HeadSHA, err)
			return state, true, err
		}
		if err := runDurableTransitionHook(w.transitionHook,
			DurableTransitionReviewRequest, DurableTransitionAfter); err != nil {
			return productionReviewPending, true, err
		}
		if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
			return productionReviewPending, true, err
		}
		status, err = w.reviewSource.Inspect(ctx, id)
		if err != nil {
			state, err := w.retryOrRecordReviewFailure(ctx, task, id, round, req.BaseSHA, req.HeadSHA, err)
			return state, true, err
		}
	}
	if err != nil {
		state, err := w.retryOrRecordReviewFailure(
			ctx, task, id, round, binding.admission.Base.BaseSHA, task.HeadSHA, err,
		)
		return state, true, err
	}
	if err := w.observeReviewInvocation(ctx, task.RunID, id, status); err != nil {
		return productionReviewPending, true, err
	}
	if status == exec.StatusPending || status == exec.StatusRunning {
		return productionReviewPending, true, nil
	}
	return productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) pollReviewRound(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	inv reviewRoundInvocation,
) (exec.ReviewResult, productionReviewGateState, bool, error) {
	id, round, req, admission := inv.id, inv.round, inv.req, inv.admission
	requestAuthority, authorityVerifier := inv.authority, inv.verifier
	reviewWorkspace := req.Workspace
	result, err := w.reviewSource.Poll(ctx, id)
	if errors.Is(err, exec.ErrNoResult) {
		err = normalizeTerminalReviewFailure(err)
	} else if err != nil {
		scheduled, schedErr := w.scheduleReviewInvocationRetry(
			ctx, id, task.RunID, round, binding.admission.Base.BaseSHA, task.HeadSHA, err)
		if schedErr != nil {
			return exec.ReviewResult{}, productionReviewPending, true, schedErr
		}
		if scheduled {
			return exec.ReviewResult{}, productionReviewPending, true, nil
		}
	}
	if errors.Is(err, exec.ErrResultNotReady) {
		return exec.ReviewResult{}, productionReviewPending, true, nil
	}
	if err != nil {
		state, err := w.recordReviewSourceFailure(
			ctx, task, id, round, binding.admission.Base.BaseSHA, task.HeadSHA, err,
		)
		return exec.ReviewResult{}, state, true, err
	}
	if err := result.Validate(); err != nil {
		state, err := w.recordReviewSourceFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			reviewSourceFailureWithUsage(domain.ReviewFailureContradiction, err, result.Usage),
		)
		return exec.ReviewResult{}, state, true, err
	}
	if result.InvocationID != id || result.BaseSHA != binding.admission.Base.BaseSHA ||
		result.HeadSHA != task.HeadSHA || result.ConfigurationDigest != w.reviewConfigurationDigest {
		state, err := w.recordReviewSourceFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			reviewSourceFailureWithUsage(
				domain.ReviewFailureContradiction, domain.ErrParentKeyMismatch, result.Usage),
		)
		return exec.ReviewResult{}, state, true, err
	}
	if result.InstructionDigest != req.Instructions.ResultDigest {
		state, err := w.recordReviewSourceFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			reviewSourceFailureWithUsage(
				domain.ReviewFailureContradiction, domain.ErrParentKeyMismatch, result.Usage),
		)
		return exec.ReviewResult{}, state, true, err
	}
	if !result.Admission.Equal(admission) {
		state, err := w.recordReviewSourceFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			reviewSourceFailureWithUsage(domain.ReviewFailureContradiction,
				fmt.Errorf("review result %s: %w", id, domain.ErrReviewAdmissionMismatch), result.Usage),
		)
		return exec.ReviewResult{}, state, true, err
	}
	if err := authorityVerifier.VerifyRequestAuthority(ctx, id, requestAuthority); err != nil {
		state, err := w.retryOrRecordReviewFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			preserveReviewSourceFailureUsage(err, result.Usage),
		)
		return exec.ReviewResult{}, state, true, err
	}
	if err := w.reviewSource.Verify(ctx, id, binding.admission.Base.BaseSHA, task.HeadSHA); err != nil {
		scheduled, schedErr := w.scheduleReviewInvocationRetry(
			ctx, id, task.RunID, round, binding.admission.Base.BaseSHA, task.HeadSHA,
			preserveReviewSourceFailureUsage(err, result.Usage))
		if schedErr != nil {
			return exec.ReviewResult{}, productionReviewPending, true, schedErr
		}
		if scheduled || errors.Is(err, exec.ErrResultNotReady) {
			return exec.ReviewResult{}, productionReviewPending, true, nil
		}
		state, err := w.recordReviewSourceFailure(ctx, task, id, round,
			binding.admission.Base.BaseSHA, task.HeadSHA,
			preserveReviewSourceFailureUsage(err, result.Usage),
		)
		return exec.ReviewResult{}, state, true, err
	}
	for _, finding := range result.Findings {
		if finding.RunID != task.RunID {
			state, err := w.recordReviewSourceFailure(ctx, task, id, round,
				binding.admission.Base.BaseSHA, task.HeadSHA,
				reviewSourceFailureWithUsage(
					domain.ReviewFailureContradiction, domain.ErrParentKeyMismatch, result.Usage),
			)
			return exec.ReviewResult{}, state, true, err
		}
	}
	if len(result.Findings) > 0 {
		scope, err := reviewedDiffScope(
			ctx, w.workDir, reviewWorkspace, binding.admission.Base.BaseSHA, req.HeadSHA)
		if err != nil {
			return exec.ReviewResult{}, productionReviewPending, true, err
		}
		for _, finding := range result.Findings {
			if scope.Overlaps(finding.Location) {
				continue
			}
			locText := "<none>"
			if finding.Location != nil {
				locText = finding.Location.String()
			}
			state, err := w.recordReviewSourceFailure(ctx, task, id, round,
				binding.admission.Base.BaseSHA, task.HeadSHA,
				reviewSourceFailureWithUsage(
					domain.ReviewFailureContradiction, fmt.Errorf(
						"review finding %s location %s does not overlap the reviewed diff: %w",
						finding.ID, locText, domain.ErrParentKeyMismatch), result.Usage),
			)
			return exec.ReviewResult{}, state, true, err
		}
	}
	return result, productionReviewPending, false, nil
}

func (w *productionPublicationWorkflow) recordReviewRound(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	inv reviewRoundInvocation,
	result exec.ReviewResult,
) (domain.ReviewRecord, remediationReviewOutcome, error) {
	id, round, admission := inv.id, inv.round, inv.admission
	reviewWorkspace := inv.req.Workspace
	outcome := domain.ReviewClean
	findingIDs := make([]domain.FindingID, len(result.Findings))
	if len(result.Findings) > 0 {
		outcome = domain.ReviewFindings
		for i := range result.Findings {
			findingIDs[i] = result.Findings[i].ID
		}
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: id, RunID: task.RunID, Round: round,
		Admission:           &admission,
		ConfigurationDigest: result.ConfigurationDigest,
		InstructionDigest:   result.InstructionDigest,
		BaseSHA:             result.BaseSHA, HeadSHA: result.HeadSHA,
		CompletedAt: result.CompletedAt, CompletionEvidence: result.CompletionEvidence,
		Outcome: outcome, FindingIDs: findingIDs,
	})
	if err != nil {
		return domain.ReviewRecord{}, remediationReviewOutcome{}, err
	}
	remediationOutcome, err := w.reconcileRemediationReview(
		ctx, task, record, result.Findings, checkpoint.Imported.Claims)
	if err != nil {
		return domain.ReviewRecord{}, remediationReviewOutcome{}, err
	}
	diffMetrics, err := w.reviewRoundDiffMetrics(ctx, task, binding, reviewWorkspace, record)
	if err != nil {
		return domain.ReviewRecord{}, remediationReviewOutcome{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionReviewResult, DurableTransitionBefore); err != nil {
		return domain.ReviewRecord{}, remediationReviewOutcome{}, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.AppendUsageObservations(ctx, id, result.Usage); err != nil {
			return err
		}
		_, err := tx.GetReviewRecord(ctx, id)
		created := errors.Is(err, store.ErrNotFound)
		if err != nil && !created {
			return err
		}
		if err := tx.PutReviewRecord(ctx, record, result.Findings); err != nil {
			return err
		}
		if created && diffMetrics != nil {
			if err := tx.PutReviewRoundDiffMetrics(
				ctx, task.RunID, record.Round, *diffMetrics); err != nil {
				return err
			}
		}
		for _, disposition := range remediationOutcome.dispositions {
			if err := tx.PutFindingDisposition(ctx, disposition); err != nil {
				return err
			}
		}
		for _, disposition := range remediationOutcome.externalDispositions {
			if err := tx.PutExternalFindingDisposition(ctx, disposition); err != nil {
				return err
			}
		}
		return tx.DeleteReviewRetry(ctx, task.RunID)
	}); err != nil {
		return domain.ReviewRecord{}, remediationReviewOutcome{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionReviewResult, DurableTransitionAfter); err != nil {
		return domain.ReviewRecord{}, remediationReviewOutcome{}, err
	}
	return record, remediationOutcome, nil
}

func (w *productionPublicationWorkflow) settleReviewRound(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	workspace PublicationCheckout,
	reviewInstructions exec.ReviewInstructionBinding,
	inv reviewRoundInvocation,
	record domain.ReviewRecord,
	remediationOutcome remediationReviewOutcome,
) (productionReviewGateState, error) {
	id := inv.id
	reviewWorkspace := inv.req.Workspace
	shadowComplete, err := w.reconcileShadowReview(
		ctx, task, binding, checkpoint, workspace, reviewInstructions, record,
	)
	if err != nil {
		return productionReviewPending, err
	}
	if !shadowComplete {
		return productionReviewPending, nil
	}
	if remediationOutcome.attention != "" {
		if err := w.putReviewAttentionWithActionsAndID(
			ctx, task, record, remediationOutcome.attention, domain.AttentionReviewDispute,
			productionReviewItemID(task.RunID, record.Round),
			[]domain.Action{domain.ActionDiscuss, domain.ActionStop},
			remediationOutcome.claims,
		); err != nil {
			return productionReviewPending, err
		}
		return productionReviewEscalated, nil
	}
	adjudicatesExternal, err := w.adjudicatesExternalReview(ctx, task, binding, record)
	if err != nil {
		return productionReviewPending, err
	}
	if task.answersExternalReview() && !adjudicatesExternal {
		return w.escalateExternalReviewFindings(ctx, task, record)
	}
	if record.Outcome == domain.ReviewFindings && task.reentersInPlace() && !adjudicatesExternal {
		return w.escalateReentryFindings(ctx, task, record)
	}
	if record.Outcome == domain.ReviewFindings || adjudicatesExternal {
		baseWorkspaceID := findingAdjudicationBaseWorkspaceID(id)
		baseWorkspace, err := w.ensureReviewWorkspace(
			ctx, baseWorkspaceID, workspace, binding.admission.Base.BaseSHA)
		if err != nil {
			return productionReviewPending, err
		}
		var state productionReviewGateState
		if remediationOutcome.dissent != nil {
			state, err = w.reenterFindingAdjudication(
				ctx, task, binding, record, baseWorkspace, reviewWorkspace,
				*remediationOutcome.dissent)
		} else {
			state, err = w.reconcileFindingAdjudication(
				ctx, task, binding, record, baseWorkspace, reviewWorkspace)
		}
		if err != nil {
			return productionReviewPending, err
		}
		if err := w.removeReviewWorkspace(id); err != nil {
			return productionReviewPending, err
		}
		if err := w.removeReviewWorkspace(baseWorkspaceID); err != nil {
			return productionReviewPending, err
		}
		if state == productionReviewContinue {
			return productionReviewPending, nil
		}
		return state, nil
	}
	if err := w.removeReviewWorkspace(id); err != nil {
		return productionReviewPending, err
	}
	return productionReviewPassed, nil
}

func (w *productionPublicationWorkflow) classifyReviewFindings(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord,
) (bool, error) {
	if w.inference == nil || record.Outcome != domain.ReviewFindings {
		return false, nil
	}
	requiresAttention := false
	for _, findingID := range record.FindingIDs {
		var (
			finding        domain.Finding
			classification domain.Classification
			classified     bool
		)
		if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			finding, err = tx.GetFinding(ctx, findingID)
			if err != nil {
				return err
			}
			classification, err = tx.GetClassification(ctx, findingID, record.Round)
			if err == nil {
				classified = true
				return nil
			}
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}); err != nil {
			return true, err
		}
		if classified {
			persistedAttention, err := w.inference.EvaluateClassification(finding, classification)
			if err != nil {
				return true, err
			}
			requiresAttention = requiresAttention || persistedAttention
			continue
		}
		if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
			return true, err
		}
		decision, err := w.inference.ClassifyFinding(
			ctx, string(task.ProjectID), string(task.RunID), finding, record.Round,
		)
		if err != nil {
			return true, err
		}
		requiresAttention = requiresAttention || decision.RequiresAttention
		if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.PutClassification(ctx, decision.Classification)
		}); err != nil {
			return true, err
		}
	}
	return requiresAttention, nil
}

func normalizeTerminalReviewFailure(err error) error {
	var failure *exec.ReviewSourceFailure
	if errors.As(err, &failure) {
		return err
	}
	return &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
}

func reviewRetryDelay(round int) time.Duration {
	return time.Second << min(round-1, 8)
}

func (w *productionPublicationWorkflow) scheduleReviewInvocationRetry(
	ctx context.Context, id domain.InvocationID, runID domain.RunID, round int,
	baseSHA, headSHA string, cause error,
) (bool, error) {
	if exec.ClassifyReviewSourceFailure(cause) != domain.ReviewFailureTransient {
		return false, nil
	}
	observedAt := w.now().UTC()
	w.setReviewRetryDeadline(runID, observedAt.Add(reviewRetryDelay(round)))
	retry := domain.ReviewRetry{
		RunID: runID, InvocationID: id, Round: round,
		BaseSHA: baseSHA, HeadSHA: headSHA, ObservedAt: observedAt, Reason: cause.Error(),
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewRetry(ctx, retry)
	}); err != nil {
		return true, fmt.Errorf("persist review retry %q: %w", id, err)
	}
	return true, nil
}

func (w *productionPublicationWorkflow) retryOrRecordReviewFailure(
	ctx context.Context, task productionPublicationTask, id domain.InvocationID,
	round int, baseSHA, headSHA string, cause error,
) (productionReviewGateState, error) {
	scheduled, err := w.scheduleReviewInvocationRetry(ctx, id, task.RunID, round, baseSHA, headSHA, cause)
	if err != nil {
		return productionReviewPending, err
	}
	if scheduled {
		return productionReviewPending, nil
	}
	return w.recordReviewSourceFailure(ctx, task, id, round, baseSHA, headSHA, cause)
}

func (w *productionPublicationWorkflow) reconstructReviewRetryDeadline(
	ctx context.Context, task productionPublicationTask, binding productionBinding, round int,
) (bool, error) {
	var retry domain.ReviewRetry
	found := false
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetReviewRetry(ctx, task.RunID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		retry = got
		found = true
		return nil
	}); err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if retry.Round != round ||
		retry.InvocationID != ProductionReviewInvocationID(task.RunID, round) ||
		retry.BaseSHA != binding.admission.Base.BaseSHA || retry.HeadSHA != task.HeadSHA {
		if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.DeleteReviewRetry(ctx, task.RunID)
		}); err != nil {
			return false, err
		}
		return false, nil
	}
	retryAt := retry.ObservedAt.Add(reviewRetryDelay(retry.Round))
	if w.now().Before(retryAt) {
		w.setReviewRetryDeadline(task.RunID, retryAt)
		return true, nil
	}
	return false, nil
}

func (w *productionPublicationWorkflow) latestReviewState(
	ctx context.Context, runID domain.RunID,
) (*domain.ReviewRecord, *domain.ReviewFailure, error) {
	var record *domain.ReviewRecord
	var failure *domain.ReviewFailure
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		gotRecord, err := tx.LatestReviewRecord(ctx, runID)
		if err == nil {
			record = &gotRecord
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		gotFailure, err := tx.LatestReviewFailure(ctx, runID)
		if err == nil {
			failure = &gotFailure
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	})
	return record, failure, err
}

func (w *productionPublicationWorkflow) reviewHardRoundLimit(
	ctx context.Context, runID domain.RunID,
) (int, error) {
	var policy store.ReviewConvergencePolicy
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		policy, err = tx.ReviewConvergencePolicy(ctx, runID)
		return err
	}); err != nil {
		return 0, err
	}
	return policy.HardRoundLimit, nil
}

func (w *productionPublicationWorkflow) recordReviewSourceFailure(
	ctx context.Context,
	task productionPublicationTask,
	id domain.InvocationID,
	round int,
	baseSHA, headSHA string,
	sourceErr error,
) (productionReviewGateState, error) {
	class := exec.ClassifyReviewSourceFailure(sourceErr)
	failure := domain.ReviewFailure{
		InvocationID: id, RunID: task.RunID, Round: round,
		BaseSHA: baseSHA, HeadSHA: headSHA, Class: class,
		Reason: sourceErr.Error(), ObservedAt: w.now().UTC(),
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.AppendUsageObservations(
			ctx, id, exec.ReviewSourceFailureUsage(sourceErr),
		); err != nil {
			return err
		}
		if err := tx.PutReviewFailure(ctx, failure); err != nil {
			return err
		}
		return tx.DeleteReviewRetry(ctx, task.RunID)
	}); err != nil {
		return productionReviewPending, err
	}
	w.endReviewTranscript(id)
	if err := w.removeReviewWorkspace(id); err != nil {
		return productionReviewPending, err
	}
	switch class {
	case domain.ReviewFailureTransient:
		w.setReviewRetryDeadline(task.RunID, w.now().Add(reviewRetryDelay(round)))
		return productionReviewPending, nil
	case domain.ReviewFailureQuota:
		record := domain.ReviewRecord{
			InvocationID: failure.InvocationID, RunID: failure.RunID,
			Round: failure.Round, BaseSHA: failure.BaseSHA, HeadSHA: failure.HeadSHA,
		}
		if err := w.putReviewAttention(ctx, task, record,
			fmt.Sprintf("Review stopped because of a %s failure.", class),
			domain.AttentionReviewDispute,
		); err != nil {
			return productionReviewPending, err
		}
		return productionReviewEscalated, nil
	case domain.ReviewFailureConfiguration:
		return productionReviewPending, nil
	case domain.ReviewFailureContradiction:
		if err := w.putReviewContradictionAttention(ctx, task, failure); err != nil {
			return productionReviewPending, err
		}
		return productionReviewPending, nil
	}
	return productionReviewPending, fmt.Errorf("review invocation %q has invalid failure class: %w",
		id, domain.ErrInvalidReviewFailureClass)
}

func (w *productionPublicationWorkflow) reviewContradictionRecovered(
	ctx context.Context, failure domain.ReviewFailure,
) (bool, error) {
	var recovered bool
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		digest, err := tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
		if err != nil {
			return err
		}
		transition, found, err := tx.LatestReviewRecoveryTransition(ctx, failure.RunID)
		if err != nil {
			return err
		}
		recovered = found && transition.Binding().Matches(failure, digest)
		return nil
	})
	return recovered, err
}

func (w *productionPublicationWorkflow) abortRecoveredReview(
	ctx context.Context, id domain.InvocationID,
) error {
	adapter, ok := w.reviewSource.(interface {
		AbortRecoveredReview(context.Context, domain.InvocationID) error
	})
	if !ok {
		return errors.New("review source has no recovered-review abort adapter")
	}
	err := adapter.AbortRecoveredReview(ctx, id)
	if err == nil || errors.Is(err, exec.ErrUnknownInvocation) {
		w.endReviewTranscript(id)
		return nil
	}
	err = fmt.Errorf("abort recovered review %q: %w", id, err)
	if exec.ClassifyReviewSourceFailure(err) == domain.ReviewFailureTransient {
		return productionPublicationRetryableError(err)
	}
	return err
}

func (w *productionPublicationWorkflow) putReviewContradictionAttention(
	ctx context.Context, task productionPublicationTask, failure domain.ReviewFailure,
) error {
	var digest domain.Digest
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		digest, err = tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
		return err
	}); err != nil {
		return err
	}
	binding := domain.ReviewRecoveryBinding{
		RunID: failure.RunID, InvocationID: failure.InvocationID, Round: failure.Round,
		BaseSHA: failure.BaseSHA, HeadSHA: failure.HeadSHA, FailureDigest: digest,
	}
	runID := task.RunID
	createdAt := w.attentionCreatedAt()
	subject := domain.Subject{
		Type: domain.SubjectRun, ID: domain.SubjectID(task.RunID), RunID: &runID,
	}
	names, err := displayNames(ctx, w.store, task.ProjectID, subject)
	if err != nil {
		return err
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: productionReviewItemID(task.RunID, failure.Round), ProjectID: task.ProjectID,
		Subject: subject,
		Type:    domain.AttentionReviewContradiction, Priority: domain.PriorityHigh,
		Reason:            fmt.Sprintf("Review contradicted its execution contract: %s", failure.Reason),
		RequestedDecision: []domain.Action{domain.ActionRecoverReview},
		PRHeadSHA:         failure.HeadSHA, ReviewRecoveryBinding: &binding,
		DisplayNames: names,
		ItemVersion:  1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Status:    domain.StatusOpen,
	}, w.operatorRecipes)
	if err != nil {
		return err
	}
	var existing *domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAttentionItem(ctx, item.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		existing = &got
		return nil
	}); err != nil {
		return err
	}
	if existing != nil {
		item.CreatedAt = existing.CreatedAt
		if item.Subject.TaskID == nil {
			item.Subject.TaskID = existing.Subject.TaskID
		}
		comparable := *existing
		comparable.ItemVersion = item.ItemVersion
		comparable.Timing = item.Timing
		comparable.Recommendation = item.Recommendation
		comparable.DecisionSurface = item.DecisionSurface
		if !reflect.DeepEqual(comparable, item) {
			return fmt.Errorf("review contradiction item %q diverges from failure %q: %w",
				item.ID, failure.InvocationID, domain.ErrReviewRecoveryBindingMismatch)
		}
		return nil
	}
	return w.attention.PutItem(ctx, item)
}

func (w *productionPublicationWorkflow) reviewConfigurationAdoption(
	ctx context.Context, binding productionBinding,
) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
	var (
		transition domain.ReviewConfigurationRecoveryTransition
		found      bool
	)
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		transition, found, err = tx.LatestReviewConfigurationRecoveryTransition(ctx, binding.run.ID)
		if err != nil {
			if errors.Is(err, domain.ErrReviewConfigRecoveryIneffective) {
				found = false
				return nil
			}
			return err
		}
		if !found {
			return nil
		}
		if transition.SupersededProfileDigest != binding.profile.ProfileDigest ||
			transition.Repo != binding.admission.Base.Repo ||
			transition.RepositoryID != binding.admission.Base.RepositoryID {
			found = false
			return nil
		}
		superseding, err := tx.GetTrustProfile(ctx, transition.SupersedingProfileDigest)
		if err != nil {
			return err
		}
		if superseding.Review.Mode != domain.ReviewFreesideInvoked ||
			superseding.Review.ConfigDigest != w.reviewConfigurationDigest {
			found = false
		}
		return nil
	})
	if err != nil || !found {
		return domain.ReviewConfigurationRecoveryTransition{}, false, err
	}
	return transition, true, nil
}

func reviewConfigurationUnapprovedError(pinned, effective domain.Digest) error {
	return fmt.Errorf(
		"profile pins %s, daemon effective is %s: %w",
		pinned, effective, domain.ErrReviewConfigurationUnapproved,
	)
}

func (w *productionPublicationWorkflow) reviewConfigurationApproved(
	ctx context.Context, binding productionBinding,
) (bool, error) {
	if binding.profile.Review.ConfigDigest == w.reviewConfigurationDigest {
		return true, nil
	}
	_, adopted, err := w.reviewConfigurationAdoption(ctx, binding)
	return adopted, err
}

func (w *productionPublicationWorkflow) reviewConfigurationRecovered(
	ctx context.Context, binding productionBinding, failure domain.ReviewFailure,
) (bool, error) {
	transition, adopted, err := w.reviewConfigurationAdoption(ctx, binding)
	if err != nil || !adopted {
		return false, err
	}
	var digest domain.Digest
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		digest, err = tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
		return err
	}); err != nil {
		return false, err
	}
	return transition.Binding().Matches(failure, digest), nil
}

func (w *productionPublicationWorkflow) parkReviewConfiguration(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	failure domain.ReviewFailure,
) (productionReviewGateState, error) {
	if binding.admission.TrustProfileDigest == nil {
		record := domain.ReviewRecord{
			InvocationID: failure.InvocationID, RunID: failure.RunID,
			Round: failure.Round, BaseSHA: failure.BaseSHA, HeadSHA: failure.HeadSHA,
		}
		if err := w.putReviewAttention(ctx, task, record,
			"Review stopped because of a configuration failure.",
			domain.AttentionReviewDispute,
		); err != nil {
			return productionReviewPending, err
		}
		return productionReviewEscalated, nil
	}
	itemID := productionReviewItemID(task.RunID, failure.Round)
	var existing *domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAttentionItem(ctx, itemID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		existing = &got
		return nil
	}); err != nil {
		return productionReviewPending, err
	}
	if existing != nil && existing.Type == domain.AttentionReviewConfiguration &&
		existing.Status != domain.StatusOpen {
		var digest domain.Digest
		var adopted bool
		if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			digest, err = tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
			if err != nil {
				return err
			}
			adopted, err = tx.HasReviewConfigurationRecoveryTransition(
				ctx, failure.RunID, failure.InvocationID, digest)
			return err
		}); err != nil {
			return productionReviewPending, err
		}
		if adopted {
			return productionReviewPending, nil
		}
		return productionReviewEscalated, nil
	}
	if err := w.putReviewConfigurationAttention(ctx, task, binding, failure); err != nil {
		return productionReviewPending, err
	}
	return productionReviewPending, nil
}

func (w *productionPublicationWorkflow) putReviewConfigurationAttention(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	failure domain.ReviewFailure,
) error {
	var digest domain.Digest
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		digest, err = tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
		return err
	}); err != nil {
		return err
	}
	recovery := domain.ReviewConfigurationRecoveryBinding{
		RunID: failure.RunID, InvocationID: failure.InvocationID, Round: failure.Round,
		BaseSHA: failure.BaseSHA, HeadSHA: failure.HeadSHA, FailureDigest: digest,
		Repo: binding.admission.Base.Repo, RepositoryID: binding.admission.Base.RepositoryID,
		SupersededProfileDigest: binding.profile.ProfileDigest,
	}
	runID := task.RunID
	createdAt := w.attentionCreatedAt()
	subject := domain.Subject{
		Type: domain.SubjectRun, ID: domain.SubjectID(task.RunID), RunID: &runID,
	}
	names, err := displayNames(ctx, w.store, task.ProjectID, subject)
	if err != nil {
		return err
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: productionReviewItemID(task.RunID, failure.Round), ProjectID: task.ProjectID,
		Subject: subject,
		Type:    domain.AttentionReviewConfiguration, Priority: domain.PriorityHigh,
		Reason: fmt.Sprintf(
			"Review parked on a reviewer configuration the trust profile no longer approves: %s",
			failure.Reason),
		RequestedDecision: []domain.Action{
			domain.ActionAdoptReviewConfiguration, domain.ActionDiscuss, domain.ActionStop,
		},
		PRHeadSHA: failure.HeadSHA, ReviewConfigurationRecovery: &recovery,
		DisplayNames: names,
		ItemVersion:  1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &createdAt,
		Status:    domain.StatusOpen,
	}, w.operatorRecipes)
	if err != nil {
		return err
	}
	var existing *domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAttentionItem(ctx, item.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		existing = &got
		return nil
	}); err != nil {
		return err
	}
	if existing != nil {
		item.CreatedAt = existing.CreatedAt
		if item.Subject.TaskID == nil {
			item.Subject.TaskID = existing.Subject.TaskID
		}
		comparable := *existing
		comparable.ItemVersion = item.ItemVersion
		comparable.Timing = item.Timing
		comparable.ConversationID = item.ConversationID
		comparable.Recommendation = item.Recommendation
		comparable.DecisionSurface = item.DecisionSurface
		if !reflect.DeepEqual(comparable, item) {
			return fmt.Errorf("review configuration item %q diverges from failure %q: %w",
				item.ID, failure.InvocationID, domain.ErrReviewConfigRecoveryBindingMismatch)
		}
		return nil
	}
	return w.attention.PutItem(ctx, item)
}

func (w *productionPublicationWorkflow) putReviewAttention(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	reason string,
	itemType domain.AttentionType,
) error {
	reason, err := w.withExternalReviewFindings(ctx, task, reason)
	if err != nil {
		return err
	}
	actions := []domain.Action{domain.ActionDiscuss, domain.ActionStop}
	if record.Outcome == domain.ReviewFindings && !task.externalReviewFirstRound(record) {
		actions = append([]domain.Action{domain.ActionAdjudicateFindings}, actions...)
	}
	return w.putReviewAttentionWithActionsAndID(
		ctx, task, record, reason, itemType,
		productionReviewItemID(task.RunID, record.Round),
		actions, nil,
	)
}

func (w *productionPublicationWorkflow) putReviewAttentionWithID(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	reason string,
	itemType domain.AttentionType,
	itemID domain.ItemID,
) error {
	reason, err := w.withExternalReviewFindings(ctx, task, reason)
	if err != nil {
		return err
	}
	return w.putReviewAttentionWithActionsAndID(
		ctx, task, record, reason, itemType, itemID,
		[]domain.Action{domain.ActionDiscuss, domain.ActionStop},
		nil,
	)
}

func (w *productionPublicationWorkflow) putReviewAttentionWithActionsAndID(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	reason string,
	itemType domain.AttentionType,
	itemID domain.ItemID,
	disputeActions []domain.Action,
	agentClaims []domain.AgentClaim,
) error {
	return w.putReviewAttentionWithListedFindings(ctx, task, record, reason, itemType,
		itemID, disputeActions, agentClaims, nil)
}

func (w *productionPublicationWorkflow) putReviewAttentionWithListedFindings(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord,
	reason string, itemType domain.AttentionType, itemID domain.ItemID,
	disputeActions []domain.Action, agentClaims []domain.AgentClaim,
	listedFindings []domain.FindingID,
) error {
	runID := task.RunID
	subject := domain.Subject{
		Type: domain.SubjectRun, ID: domain.SubjectID(task.RunID), RunID: &runID,
	}
	names, err := displayNames(ctx, w.store, task.ProjectID, subject)
	if err != nil {
		return err
	}
	actions := []domain.Action{domain.ActionFinishNow}
	if itemType == domain.AttentionReviewDispute {
		actions = disputeActions
	}
	var cost *domain.CostSoFar
	if itemType == domain.AttentionReviewDiminishing {
		cost, err = billableCostSoFar(ctx, w.store, task.RunID)
		if err != nil {
			return err
		}
	}
	var reviewBinding *domain.ReviewDisputeBinding
	if itemType == domain.AttentionReviewDispute && slices.Contains(disputeActions, domain.ActionAdjudicateFindings) {
		reviewBinding, err = w.routedReviewDisputeBinding(ctx, task, record, listedFindings)
		if err != nil {
			return err
		}
	}
	if strings.HasPrefix(string(itemID), domain.PublicationContinuationItemPrefix) {
		reviewBinding = &domain.ReviewDisputeBinding{RunID: record.RunID, Round: record.Round, FindingIDs: slices.Clone(record.FindingIDs), CompletionEvidence: record.CompletionEvidence}
	}
	var existing *domain.AttentionItem
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAttentionItem(ctx, itemID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		existing = &got
		return nil
	}); err != nil {
		return err
	}
	if existing != nil {
		validType := existing.Type == domain.AttentionReviewDiminishing ||
			existing.Type == domain.AttentionReviewDispute
		validSubject := existing.Subject.Type == domain.SubjectRun &&
			existing.Subject.ID == domain.SubjectID(task.RunID) &&
			existing.Subject.RunID != nil && *existing.Subject.RunID == task.RunID
		if !validType || existing.ProjectID != task.ProjectID || !validSubject ||
			existing.PRHeadSHA != task.HeadSHA {
			return fmt.Errorf("review attention item %q disagrees with run %q: %w",
				itemID, task.RunID, domain.ErrParentKeyMismatch)
		}
		if existing.Type != domain.AttentionReviewDispute {
			return nil
		}
		if existing.Status == domain.StatusOpen && reviewBinding == nil &&
			slices.Contains(disputeActions, domain.ActionAdjudicateFindings) {
			reviewBinding, err = w.routedReviewDisputeBinding(ctx, task, record, listedFindings)
			if err != nil {
				return err
			}
		}
		if agentClaims == nil {
			if existing.Status == domain.StatusOpen &&
				(!slices.Equal(existing.RequestedDecision, disputeActions) ||
					(reviewBinding != nil && !domain.ReviewDisputeBindingMatches(existing.ReviewDispute, reviewBinding))) {
				repaired := *existing
				repaired.RequestedDecision = disputeActions
				if reviewBinding != nil {
					repaired.ReviewDispute = reviewBinding
				}
				repaired.ItemVersion++
				return w.attention.PutItem(ctx, repaired)
			}
			return nil
		}
		createdAt := w.attentionCreatedAt()
		if existing.CreatedAt != nil {
			createdAt = *existing.CreatedAt
		}
		desired, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: itemID, ProjectID: task.ProjectID,
			Subject: subject,
			Type:    itemType, Priority: domain.PriorityNormal, Reason: reason,
			RequestedDecision: actions, AgentClaims: agentClaims,
			ReviewDispute: reviewBinding,
			PRHeadSHA:     task.HeadSHA, ItemVersion: existing.ItemVersion + 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
			CreatedAt: &createdAt, DisplayNames: names,
		}, w.operatorRecipes)
		if err != nil {
			return err
		}
		claimsMatch := reflect.DeepEqual(existing.AgentClaims, desired.AgentClaims)
		digestsMatch := slices.Equal(existing.ArtifactDigests, desired.ArtifactDigests)
		presentationMatches := slices.Equal(existing.RequestedDecision, desired.RequestedDecision) &&
			existing.Reason == desired.Reason && claimsMatch && digestsMatch && domain.ReviewDisputeBindingMatches(existing.ReviewDispute, desired.ReviewDispute)
		if !presentationMatches && existing.Status != domain.StatusOpen {
			return fmt.Errorf("review attention item %q presentation disagrees with run %q: %w",
				itemID, task.RunID, domain.ErrParentKeyMismatch)
		}
		executableDisputeActions := disputeActions
		if existing.Status == domain.StatusOpen && !presentationMatches {
			repaired := *existing
			repaired.RequestedDecision = executableDisputeActions
			repaired.Reason = desired.Reason
			repaired.AgentClaims = desired.AgentClaims
			repaired.ReviewDispute = desired.ReviewDispute
			repaired.ArtifactDigests = desired.ArtifactDigests
			repaired.ItemVersion++
			return w.attention.PutItem(ctx, repaired)
		}
		return nil
	}
	createdAt := w.attentionCreatedAt()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: itemID, ProjectID: task.ProjectID,
		Subject: subject,
		Type:    itemType, Priority: domain.PriorityNormal, Reason: reason,
		RequestedDecision: actions, AgentClaims: agentClaims, ReviewDispute: reviewBinding,
		PRHeadSHA: task.HeadSHA, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		CreatedAt: &createdAt, BillableCostSoFar: cost, DisplayNames: names,
	}, w.operatorRecipes)
	if err != nil {
		return err
	}
	return w.attention.PutItem(ctx, item)
}

func (w *productionPublicationWorkflow) completeReviewEscalationTask(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
) (productionTaskOutcome, error) {
	accepted, err := w.recordCompletedTerminalAtBoundary(
		ctx, binding.run, task, signet.PublicationReevaluationReviewEscalated)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.finishTask(ctx, task); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{
		completed: true, accepted: accepted, blocked: true,
	}, nil
}

func (w *productionPublicationWorkflow) storedReviewAdmission(
	ctx context.Context, role domain.RoleName, runID domain.RunID, id domain.InvocationID,
) (admission domain.ReviewAdmission, found bool, err error) {
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetReviewAdmission(ctx, id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.ReviewAdmission{}, false, nil
	}
	if err != nil {
		return domain.ReviewAdmission{}, false, err
	}
	if admission.RunID != runID || admission.Role != role {
		return domain.ReviewAdmission{}, false, fmt.Errorf(
			"review admission %q is bound to run %q as %s: %w",
			id, admission.RunID, admission.Role, domain.ErrParentKeyMismatch)
	}
	return admission, true, nil
}

func (w *productionPublicationWorkflow) ensureReviewAdmission(
	ctx context.Context, role domain.RoleName, runID domain.RunID, id domain.InvocationID,
) (domain.ReviewAdmission, error) {
	stored, found, err := w.storedReviewAdmission(ctx, role, runID, id)
	if err != nil {
		return stored, err
	}
	if found {
		return stored, w.refuseRecordedWardReview(ctx, stored)
	}
	if w.reviewAdmitter == nil {
		return domain.ReviewAdmission{}, errors.New("review admission is not configured")
	}
	class, err := w.reviewClass(ctx, runID)
	if err != nil {
		return domain.ReviewAdmission{}, err
	}
	proof, err := w.cordonedReviewProof(ctx, class)
	if err != nil {
		return domain.ReviewAdmission{}, err
	}
	admission, err := w.reviewAdmitter(ctx, role, runID, id, class, w.now().UTC())
	if errors.Is(err, ErrQuotaWindowExhausted) || cordonedReviewCoverageRefusal(err) {
		return domain.ReviewAdmission{}, err
	}
	if err != nil {
		return domain.ReviewAdmission{}, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureConfiguration, Err: err,
		}
	}
	if admission, err = domain.NewReviewAdmission(admission); err != nil {
		return domain.ReviewAdmission{}, err
	}
	if admission.InvocationID != id || admission.RunID != runID || admission.Role != role ||
		admission.Class() != class {
		return domain.ReviewAdmission{}, fmt.Errorf(
			"review admission for %q under %s resolved %q of run %q as %s under %s: %w",
			id, class, admission.InvocationID, admission.RunID, admission.Role, admission.Class(),
			domain.ErrParentKeyMismatch)
	}
	var waited bool
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, runID); err != nil {
			return err
		}
		if err := tx.RequireNewWorkOpen(ctx); err != nil {
			return err
		}
		if err := tx.RequireReviewUsagePoolCapacity(ctx, admission); err != nil {
			return err
		}
		if err := tx.RequireCordonedReviewPlace(ctx, admission, proof); err != nil {
			return err
		}
		bound, err := launchBoundAt(ctx, &tx.ReadTx, w.launchBound)
		if err != nil {
			return err
		}
		if reservation, reserve, err := reviewReservation(bound, runID, id); err != nil {
			return err
		} else if reserve && !admission.Cordoned() {
			if err := tx.RequireMachineCapacity(ctx, bound.BudgetMiB, reservation, w.now().UTC()); err != nil {
				return err
			}
		}
		if err := tx.PutReviewAdmission(ctx, admission); err != nil {
			return err
		}
		hold, present, err := tx.GetRunHold(ctx, runID)
		if err != nil {
			return err
		}
		waited = present && reviewHoldWait(hold.Reason)
		for _, cause := range reviewHoldCauses {
			if err := tx.ClearRunHoldCause(ctx, runID, cause); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return domain.ReviewAdmission{}, err
	}
	if waited {
		w.holdPace.forget("hold:" + string(runID))
	}
	return admission, nil
}

func reviewCapacityWait(reason domain.RunHoldReason) bool {
	return reason == domain.HoldUsagePoolExhausted || reason == domain.HoldMachineCapacity ||
		reason == domain.HoldQuotaWindowExhausted || reason == domain.HoldUpdateDrain ||
		reason == domain.HoldBlockingSystemHealth
}

func reviewCapacityRefusal(err error) bool {
	return errors.Is(err, domain.ErrUsagePoolExhausted) || errors.Is(err, domain.ErrMachineCapacity) ||
		errors.Is(err, ErrQuotaWindowExhausted) || store.NewWorkClosed(err)
}

func (w *productionPublicationWorkflow) holdReviewForCapacity(
	ctx context.Context, runID domain.RunID, id domain.InvocationID, cause error,
) error {
	reason, ok := dispatchHoldReason(cause)
	if !ok || !reviewHoldWait(reason) {
		return fmt.Errorf("review %q capacity hold: %w", id, cause)
	}
	detail := holdDetailFor(cause)
	now := w.now().UTC()
	if err := recordLaunchOrder(ctx, w.store, w.attention, runID, id, cause, now); err != nil {
		return err
	}
	key := "hold:" + string(runID)
	if !w.holdPace.due(key, holdPaceState(reason, detail), now) {
		return nil
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordRunHold(ctx, tx, runID, id, reason, detail, now)
	}); err != nil {
		w.holdPace.forget(key)
		return err
	}
	return nil
}

func (w *productionPublicationWorkflow) recordReviewRequest(ctx context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	var prior domain.ReviewRequestRecord
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := requireTaskExecutionOpen(ctx, tx, req.RunID); err != nil {
			return err
		}
		var err error
		prior, err = tx.GetReviewRequest(ctx, id)
		return err
	})
	if err == nil {
		if prior.RunID != req.RunID || prior.Round != req.Round || prior.BaseSHA != req.BaseSHA || prior.HeadSHA != req.HeadSHA {
			return domain.ErrParentKeyMismatch
		}
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		row, err := tx.GetCodexReviewRequest(ctx, string(id))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		binding := domain.ReviewRequestRecord{InvocationID: id, RunID: req.RunID, Round: req.Round, BaseSHA: req.BaseSHA, HeadSHA: req.HeadSHA}
		original, err := reviewjournal.DecodeRetainedCodexReviewRequestFacts(binding, row.Body, row.BodyDigest)
		if err != nil {
			return err
		}
		req.RequestedAt = original.RequestedAt
		return nil
	})
	if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, req.RunID); err != nil {
			return err
		}
		return tx.PutReviewRequest(ctx, domain.ReviewRequestRecord{
			InvocationID: id, RunID: req.RunID, Round: req.Round, BaseSHA: req.BaseSHA, HeadSHA: req.HeadSHA, RequestedAt: req.RequestedAt,
		})
	})
}

type LiveReviewTranscriptReader interface {
	ReadLiveReviewTranscript(ctx context.Context, id domain.InvocationID, offset int64, maxBytes int) ([]byte, error)
}

type ReviewLiveTranscripts interface {
	Track(domain.InvocationID, LiveReviewTranscriptReader)
	End(domain.InvocationID)
}

func (w *productionPublicationWorkflow) trackReviewTranscript(id domain.InvocationID, status exec.Status) bool {
	reader, reads := w.reviewSource.(LiveReviewTranscriptReader)
	if status != exec.StatusRunning || !reads || w.reviewLive == nil {
		w.endReviewTranscript(id)
		return false
	}
	w.reviewLive.Track(id, reader)
	return true
}

func (w *productionPublicationWorkflow) endReviewTranscript(id domain.InvocationID) {
	if w.reviewLive != nil {
		w.reviewLive.End(id)
	}
}

func (w *productionPublicationWorkflow) observeReviewInvocation(ctx context.Context, runID domain.RunID, id domain.InvocationID, status exec.Status) error {
	observed, ok := observedStatus(status)
	if !ok {
		return nil
	}
	live := w.trackReviewTranscript(id, status)
	state := string(observed)
	if live {
		state += "+live"
	}
	now := w.now().UTC()
	key := "review:" + string(id)
	if !w.holdPace.due(key, state, now) {
		return nil
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordInvocationObservation(ctx, domain.InvocationObservation{
			InvocationID: id, RunID: runID, Status: observed, Live: live, ObservedAt: now,
		})
	}); err != nil {
		w.holdPace.forget(key)
		return err
	}
	return nil
}
