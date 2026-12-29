package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type checkFailureReentryPlan struct {
	item      domain.AttentionItem
	binding   domain.ReadyItemPRBinding
	successor domain.PublicationSuccessor
}

func planCheckFailureReentry(
	ctx context.Context, tx *store.ReadTx, itemID domain.ItemID,
) (*checkFailureReentryPlan, error) {
	item, err := tx.GetAttentionItem(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	check := item.RequiredCheck
	if item.Type != domain.AttentionReadyForFinalReview || item.Status != domain.StatusOpen ||
		item.Subject.Type != domain.SubjectRun || item.Subject.RunID == nil || check == nil ||
		check.State != domain.RequiredCheckFailed || check.FailureClass == nil ||
		*check.FailureClass != domain.CheckFailureCode || check.HeadSHA != item.PRHeadSHA {
		return nil, nil
	}
	runID := *item.Subject.RunID
	binding, err := tx.GetReadyItemPRBinding(ctx, item.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if binding.HeadSHA != check.HeadSHA {
		return nil, nil
	}
	pull, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if pull.State != domain.PullRequestOpen || pull.Merged || pull.HeadSHA != binding.HeadSHA ||
		pull.BaseRef != binding.BaseRef {
		return nil, nil
	}
	if err := tx.RequireIncompletePublication(ctx, runID); err != nil {
		if errors.Is(err, store.ErrPublicationCompleted) {
			return nil, nil
		}
		return nil, err
	}
	if err := requireTaskExecutionOpen(ctx, tx, runID); err != nil {
		if workflowAdvancementFenced(err) {
			return nil, nil
		}
		return nil, err
	}
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil {
		return nil, err
	}
	current := domain.ProductionReadyItemID(runID)
	taskKey := productionPublicationTaskKey(runID)
	reworked := false
	for _, sealed := range chain {
		current, taskKey = sealed.ReadyItemID(), sealed.TaskKey()
		reworked = reworked || sealed.ReworksCheckFailure()
	}
	if current != item.ID {
		return nil, nil
	}
	owner, err := tx.GetOutbox(ctx, taskKey)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && !owner.Dispatched() {
		return nil, nil
	}
	if reworked {
		open, err := tx.ListOpenAttentionItemRecordsForRun(ctx, runID)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(open, store.ReworkCycleEnding) {
			return nil, nil
		}
	}
	latest, err := tx.LatestReviewRecord(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if latest.HeadSHA != binding.HeadSHA || latest.BaseSHA == "" {
		return nil, nil
	}
	failure, err := tx.LatestReviewFailure(ctx, runID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && failure.Round > latest.Round {
		return nil, nil
	}
	policy, err := tx.ReviewConvergencePolicy(ctx, runID)
	if err != nil {
		return nil, err
	}
	if latest.Round+2 > policy.HardRoundLimit {
		return nil, nil
	}
	foreign, err := tx.ReadyHeadIsForeign(ctx, item.ID)
	if err != nil || foreign {
		return nil, err
	}
	successor := domain.PublicationSuccessor{
		Version:                 domain.PublicationCheckFailureVersion,
		RunID:                   runID,
		PredecessorItemID:       item.ID,
		PriorReviewInvocationID: latest.InvocationID,
		ReviewRound:             latest.Round + 1,
		Origin:                  domain.PublicationSuccessorCheckFailure,
		Reentry: &domain.PublicationSuccessorReentry{
			BaseSHA: latest.BaseSHA, HeadSHA: binding.HeadSHA,
		},
	}
	return &checkFailureReentryPlan{item: item, binding: binding, successor: successor}, nil
}

func CheckFailureReentryDue(
	ctx context.Context, tx *store.ReadTx, itemID domain.ItemID, gate ProjectReadinessGate,
) (bool, error) {
	plan, err := planCheckFailureReentry(ctx, tx, itemID)
	if err != nil || plan == nil {
		return false, err
	}
	if err := requireProjectReady(ctx, gate, tx, plan.item.ProjectID); err != nil {
		return false, fmt.Errorf("check failure re-entry: %w", err)
	}
	return true, nil
}

func RequiredCheckFailureBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	failure, err := domain.DecodeRequiredCheckFailure(entry.Payload)
	if err != nil {
		return nil, err
	}
	return failure.ExcerptDigests(), nil
}

func StartCheckFailureReentry(
	ctx context.Context, tx *store.WriteTx, itemID domain.ItemID, failure domain.RequiredCheckFailure,
	gate ProjectReadinessGate,
) (bool, error) {
	plan, err := planCheckFailureReentry(ctx, &tx.ReadTx, itemID)
	if err != nil || plan == nil {
		return false, err
	}
	if failure.RunID != plan.successor.RunID || failure.HeadSHA != plan.binding.HeadSHA ||
		failure.Repo != plan.binding.Repo || failure.PRNumber != plan.binding.PRNumber ||
		!namesCardJobs(failure, plan.item.RequiredCheck.FailedJobs) {
		return false, fmt.Errorf("check failure record for %s does not match its ready item: %w",
			itemID, domain.ErrParentKeyMismatch)
	}
	if err := requireProjectReady(ctx, gate, &tx.ReadTx, plan.item.ProjectID); err != nil {
		return false, fmt.Errorf("check failure re-entry: %w", err)
	}
	digest, err := tx.RecordRequiredCheckFailure(ctx, failure)
	if err != nil {
		return false, fmt.Errorf("record required check failure: %w", err)
	}
	plan.successor.CheckFailureDigest = digest
	task := newReentryTask(plan.item.ProjectID, plan.successor)
	if err := task.validate(); err != nil {
		return false, fmt.Errorf("check failure task: %w", err)
	}
	item := plan.item
	item.ItemVersion++
	item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
		"Superseded when the pull request's required check failed on code and a re-entry cycle started to fix it.", nil)
	if err != nil {
		return false, fmt.Errorf("withdraw ready item for check failure: %w", err)
	}
	if err := tx.PutAttentionItem(ctx, item); err != nil {
		return false, fmt.Errorf("withdraw ready item for check failure: %w", err)
	}
	if err := tx.RecordPublicationSuccessor(ctx, plan.successor); err != nil {
		return false, fmt.Errorf("record check failure authority: %w", err)
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return false, err
	}
	entry, _, err := tx.EnqueueOutbox(ctx, plan.successor.TaskKey(), KindProductionPublicationRequested, payload)
	if err != nil {
		return false, err
	}
	if entry.Kind != KindProductionPublicationRequested || !bytes.Equal(entry.Payload, payload) {
		return false, fmt.Errorf("check failure task disagrees with stored row: %w", domain.ErrImmutableTransition)
	}
	return true, nil
}

func namesCardJobs(failure domain.RequiredCheckFailure, card []string) bool {
	if len(failure.Jobs) == 0 || len(failure.Jobs) > len(card) {
		return false
	}
	for i, job := range failure.Jobs {
		if job.Name != card[i] {
			return false
		}
	}
	return true
}

func (w *productionPublicationWorkflow) remediateReason(
	ctx context.Context, task productionPublicationTask, checksOnly bool, checkoutDir string,
) (productionTaskOutcome, error) {
	successor := *task.Successor
	invocationID := remediationInvocationID(task.RunID, successor.ReviewRound)
	var (
		decision *domain.LandingHandBack
		record   domain.RequiredCheckFailure
		review   domain.ReviewRecord
		initial  domain.AgentInvocation
		started  bool
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if successor.InternalHandBack() {
			d, err := tx.RepairReason(ctx, successor, true)
			if err != nil {
				return err
			}
			decision = &d
		} else if record, err = tx.GetRequiredCheckFailure(ctx, task.RunID, successor.CheckFailureDigest); err != nil {
			return err
		}
		if review, err = tx.LatestReviewRecord(ctx, task.RunID); err != nil {
			return err
		}
		if initial, err = tx.GetAgentInvocation(ctx, productionInvocationID(task.RunID)); err != nil {
			return err
		}
		entry, err := tx.GetOutbox(ctx, string(invocationID))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		request, err := decodeRemediationRequest(entry)
		if err != nil || !successor.AdmitsReasonRemediation(domain.RemediationInvocationIntent(request)) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		started = true
		return nil
	}); err != nil {
		return productionTaskOutcome{}, err
	}
	if started || w.running.Interrupted() {
		return productionTaskOutcome{}, nil
	}
	stopReason := func(why string) string {
		if decision != nil {
			return fmt.Sprintf("Hand-back on %s needs a person (%s). %s", decision.Head, why, decision.Reason)
		}
		return checkFailureStopReason(record, why)
	}
	if decision != nil && decision.RequiresDecision {
		return w.stopReentryCycle(ctx, task, checksOnly, stopReason("owner decision required"), nil)
	}
	if decision != nil && review.Round > successor.ReviewRound && review.HeadSHA == successor.Reentry.HeadSHA && review.BaseSHA == successor.Reentry.BaseSHA {
		return w.stopReentryCycle(ctx, task, checksOnly, stopReason("a later review round cannot authorize the original repair"), nil)
	}
	if review.Round != successor.ReviewRound || review.Outcome != domain.ReviewClean ||
		review.HeadSHA != successor.Reentry.HeadSHA || review.BaseSHA != successor.Reentry.BaseSHA {
		return productionTaskOutcome{}, fmt.Errorf(
			"check failure cycle %s: latest review is round %d (%s) of %s at %s: %w",
			successor.PublicationID(), review.Round, review.Outcome, review.HeadSHA, review.BaseSHA,
			domain.ErrParentKeyMismatch)
	}
	limit, err := w.reviewHardRoundLimit(ctx, task.RunID)
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if review.Round+1 > limit {
		return w.stopReentryCycle(ctx, task, checksOnly, stopReason(fmt.Sprintf(
			"the resolved hard limit of %d review rounds leaves no round to review a fix", limit)), nil)
	}
	intent, err := w.prepareReasonRemediation(ctx, task, initial, review, record, decision, checkoutDir)
	if errors.Is(err, ErrRemediationInputUndeliverable) {
		return w.stopReentryCycle(ctx, task, checksOnly, stopReason(
			"the failure's account is too large to deliver to a remediator"), nil)
	}
	if err != nil {
		return productionTaskOutcome{}, err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return intent.persistReason(ctx, tx, task)
	}); err != nil {
		return productionTaskOutcome{}, err
	}
	return productionTaskOutcome{}, nil
}

func (w *productionPublicationWorkflow) prepareReasonRemediation(
	ctx context.Context,
	task productionPublicationTask,
	initial domain.AgentInvocation,
	review domain.ReviewRecord,
	record domain.RequiredCheckFailure,
	decision *domain.LandingHandBack,
	checkoutDir string,
) (*preparedRemediationIntent, error) {
	successor := *task.Successor
	if len(initial.InputIDs) != 1 {
		return nil, domain.ErrParentKeyMismatch
	}
	base, head := successor.Reentry.BaseSHA, successor.Reentry.HeadSHA
	patch, err := remediationCandidatePatch(ctx, w.workDir, checkoutDir, base, head)
	if err != nil {
		return nil, err
	}
	input := remediationInput{
		Version: remediationInputVersion, RunID: task.RunID, Round: review.Round,
		BaseSHA: base, HeadSHA: head,
		Instruction:          checkFailureInstruction,
		CandidatePatchBase64: patch,
		Findings:             []domain.Finding{},
		HandBack:             decision,
	}
	source := "check failure"
	if decision != nil {
		input.Instruction = internalHandBackInstruction
		source = "internal hand-back"
	} else {
		account, err := checkFailureAccount(w.artifacts, successor.CheckFailureDigest, record)
		if err != nil {
			return nil, err
		}
		input.CheckFailure = &account
	}
	intent, err := w.prepareUnadjudicatedRemediation(task, initial, review, input, successor, source)
	if err != nil {
		return nil, err
	}
	if !successor.AdmitsReasonRemediation(domain.RemediationInvocationIntent(intent.request)) {
		return nil, fmt.Errorf("check failure remediation request outside its authority: %w",
			domain.ErrParentKeyMismatch)
	}
	return intent, nil
}

func (intent *preparedRemediationIntent) persistReason(
	ctx context.Context, tx *store.WriteTx, task productionPublicationTask,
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
	current, err := decodeProductionPublicationTask(taskEntry)
	if err != nil {
		return err
	}
	task.scopeDecision = nil
	if taskEntry.Dispatched() || !reflect.DeepEqual(current, task) {
		return domain.ErrImmutableTransition
	}
	if task.Successor.InternalHandBack() {
		if _, err = tx.RepairReason(ctx, *task.Successor, true); err != nil {
			return err
		}
	}
	return intent.commitFirstRound(ctx, tx)
}

func checkFailureStopReason(record domain.RequiredCheckFailure, why string) string {
	names := make([]string, 0, len(record.Jobs))
	for _, job := range record.Jobs {
		names = append(names, strconv.Quote(job.Name))
	}
	return fmt.Sprintf(
		"Freeside did not start a fix for the required check that failed on pull request head %s (failed jobs: %s) because %s. Read the check's logs and fix the head by hand.",
		record.HeadSHA, strings.Join(names, ", "), why)
}
