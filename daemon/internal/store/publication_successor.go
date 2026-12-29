package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func (tx *WriteTx) RecordPublicationSuccessor(ctx context.Context, successor domain.PublicationSuccessor) error {
	if err := tx.validatePublicationSuccessor(ctx, successor); err != nil {
		return err
	}
	body, err := json.Marshal(successor)
	if err != nil {
		return err
	}
	entry, created, err := tx.EnqueueOutbox(ctx, successor.Key(), domain.PublicationSuccessorKind, body)
	if err != nil {
		return err
	}
	if entry.Kind != domain.PublicationSuccessorKind || !bytes.Equal(entry.Payload, body) {
		return domain.ErrImmutableTransition
	}
	if created {
		if err := tx.sealRepairRoute(ctx, successor); err != nil {
			return err
		}
		if err := tx.RequireIncompletePublication(ctx, successor.RunID); err != nil {
			return err
		}
		latest, err := tx.LatestReviewRecord(ctx, successor.RunID)
		if err != nil || latest.InvocationID != successor.PriorReviewInvocationID ||
			latest.Round+1 != successor.ReviewRound {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		failure, err := tx.LatestReviewFailure(ctx, successor.RunID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && failure.Round >= successor.ReviewRound {
			return domain.ErrParentKeyMismatch
		}
		if err := tx.requireCurrentExternalReviewAdmission(ctx, successor); err != nil {
			return err
		}
		if err := tx.requireCurrentCheckFailure(ctx, successor); err != nil {
			return err
		}
		if reason, retires := closureRetirementReason(successor.EffectiveOrigin()); retires {
			if _, err := tx.RetireOpenClosureProposals(ctx, successor.RunID, reason, entry.CreatedAt); err != nil {
				return err
			}
		}
	}
	return tx.MarkOutboxDispatched(ctx, successor.Key())
}

func closureRetirementReason(origin domain.PublicationSuccessorOrigin) (string, bool) {
	switch origin {
	case domain.PublicationSuccessorFeedback:
		return "Superseded because the pull request was returned to the agent.", true
	case domain.PublicationSuccessorRemediation:
		return "Superseded because a remediation continuation replaced the publication.", true
	case domain.PublicationSuccessorReadinessInvalidation:
		return "Superseded because the pull request's head or base moved after it was ready.", true
	case domain.PublicationSuccessorExternalReview:
		return "", false
	case domain.PublicationSuccessorHandBack, domain.PublicationSuccessorInternalHandBack:
		return "Superseded because the pull request was handed back; Freeside reworks its current head on the target tip.", true
	case domain.PublicationSuccessorHandoffConflict:
		return "Superseded because the pull request's head conflicted with the target tip at handoff; a remediated head replaces it.", true
	case domain.PublicationSuccessorCheckFailure:
		return "Superseded because the pull request's required check failed; a remediated head replaces it.", true
	}
	return "Superseded because a successor cycle replaced the publication.", true
}

var ErrPublicationCompleted = fmt.Errorf("publication already completed: %w", domain.ErrImmutableTransition)

var ErrNoPublishedContinuationTarget = fmt.Errorf("no published continuation target: %w", domain.ErrImmutableTransition)

func (tx *ReadTx) RequireIncompletePublication(ctx context.Context, runID domain.RunID) error {
	var completed bool
	if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM work_unit_completions WHERE unit_id = ?)`, domain.WorkUnitIDForRun(runID)).Scan(&completed); err != nil {
		return err
	}
	if completed {
		return ErrPublicationCompleted
	}
	return nil
}

func clonePublicationSuccessor(s domain.PublicationSuccessor) domain.PublicationSuccessor {
	if s.Reentry != nil {
		reentry := *s.Reentry
		s.Reentry = &reentry
	}
	return s
}

func (tx *ReadTx) GetPublicationSuccessor(ctx context.Context, runID domain.RunID, publication domain.InvocationID) (domain.PublicationSuccessor, error) {
	key := "publication-successor/" + url.PathEscape(string(runID)) + "/" + string(publication)
	ctx, err := publicationReadContext(ctx, key)
	if err != nil {
		return domain.PublicationSuccessor{}, err
	}
	cacheKey := ""
	if tx.publicationSuccessorReads != nil {
		cacheKey = publicationReadPath(ctx)
		if cached, found := tx.publicationSuccessorReads[cacheKey]; found {
			if err := ctx.Err(); err != nil {
				return domain.PublicationSuccessor{}, err
			}
			return clonePublicationSuccessor(cached), nil
		}
	}
	successor, err := tx.sealedPublicationSuccessor(ctx, runID, publication)
	if err != nil {
		return successor, err
	}
	err = tx.validatePublicationSuccessor(ctx, successor)
	if err == nil && tx.publicationSuccessorReads != nil {
		tx.publicationSuccessorReads[cacheKey] = clonePublicationSuccessor(successor)
	}
	return successor, err
}

func (tx *ReadTx) sealedPublicationSuccessor(ctx context.Context, runID domain.RunID, publication domain.InvocationID) (domain.PublicationSuccessor, error) {
	entry, err := tx.GetOutbox(ctx, "publication-successor/"+url.PathEscape(string(runID))+"/"+string(publication))
	if err != nil {
		return domain.PublicationSuccessor{}, err
	}
	successor, err := domain.DecodePublicationSuccessor(entry.Payload)
	if err != nil || entry.Kind != domain.PublicationSuccessorKind || entry.IdempotencyKey != successor.Key() ||
		!entry.Dispatched() || successor.PublicationID() != publication || successor.RunID != runID {
		return successor, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	return successor, nil
}

func (tx *ReadTx) validatePublicationSuccessor(ctx context.Context, successor domain.PublicationSuccessor) error {
	if err := successor.Validate(); err != nil {
		return err
	}
	switch successor.EffectiveOrigin() {
	case domain.PublicationSuccessorReadinessInvalidation, domain.PublicationSuccessorExternalReview,
		domain.PublicationSuccessorHandBack, domain.PublicationSuccessorInternalHandBack:
		return tx.validateReentrySuccessor(ctx, successor)
	case domain.PublicationSuccessorHandoffConflict:
		return tx.validateHandoffConflictSuccessor(ctx, successor)
	case domain.PublicationSuccessorCheckFailure:
		_, err := tx.checkFailurePredecessorBinding(ctx, successor)
		return err
	case domain.PublicationSuccessorRemediation:
		if err := tx.requireUninvalidatedPredecessor(ctx, successor); err != nil {
			return err
		}
		return tx.validateContinuationSuccessor(ctx, successor)
	case domain.PublicationSuccessorFeedback:
	}
	if err := tx.requireUninvalidatedPredecessor(ctx, successor); err != nil {
		return err
	}
	returned, ready, found, err := tx.FeedbackPublicationParent(ctx, successor.FeedbackInvocationID)
	if err != nil || !found || returned.RunID != successor.RunID || returned.CommandID != successor.CommandID ||
		returned.ItemID != successor.PredecessorItemID {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	exported, err := tx.GetExecutionExportRecord(ctx, successor.FeedbackInvocationID)
	if err != nil || exported.ObservedBaseSHA != returned.BaseSHA {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	prior, err := tx.GetReviewRecord(ctx, successor.PriorReviewInvocationID)
	if err != nil || prior.RunID != successor.RunID || prior.HeadSHA != ready.HeadSHA ||
		prior.Round+1 != successor.ReviewRound {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	return nil
}

func (tx *ReadTx) requireCurrentExternalReviewAdmission(ctx context.Context, successor domain.PublicationSuccessor) error {
	if !successor.AnswersExternalFindings() {
		return nil
	}
	chain, err := tx.PublicationSuccessorChain(ctx, successor.RunID)
	if err != nil {
		return err
	}
	current := domain.ProductionReadyItemID(successor.RunID)
	handedBack := false
	for _, sealed := range chain {
		if sealed.ExternalFindingID == successor.ExternalFindingID {
			return domain.ErrParentKeyMismatch
		}
		handedBack = handedBack || sealed.HandsBack()
		current = sealed.ReadyItemID()
	}
	if current != successor.PredecessorItemID {
		return domain.ErrParentKeyMismatch
	}
	ready, err := tx.publishedReadyAtOrBefore(ctx, successor.RunID, successor.PredecessorItemID)
	if err != nil {
		return err
	}
	active, err := tx.LatestTrustProfile(ctx, ready.Repo)
	if err != nil || active.ProfileDigest != successor.AdmittingProfileDigest {
		return fmt.Errorf("seal external review re-entry under trust profile %s: %w",
			successor.AdmittingProfileDigest, errors.Join(err, domain.ErrExternalReviewNotAdmitted))
	}
	if successor.HandsBack() {
		return tx.requireCurrentHandBack(ctx, successor, ready, handedBack)
	}
	return nil
}

func (tx *ReadTx) requireCurrentHandBack(
	ctx context.Context, successor domain.PublicationSuccessor, ready domain.ReadyItemPRBinding, handedBack bool,
) error {
	latest, err := tx.LatestPullMergeFact(ctx, ready.RepositoryID, ready.PRNumber)
	if err != nil || !handBackPullFact(latest, ready, successor.Reentry.HeadSHA) {
		return fmt.Errorf("seal hand-back on head %s: %w", successor.Reentry.HeadSHA,
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if !handedBack {
		return nil
	}
	open, err := tx.ListOpenAttentionItemRecordsForRun(ctx, successor.RunID)
	if err != nil {
		return err
	}
	for _, item := range open {
		if ReworkCycleEnding(item) {
			return fmt.Errorf("seal hand-back while %s is open: %w", item.ID, domain.ErrParentKeyMismatch)
		}
	}
	return nil
}

func handBackPullFact(fact domain.PullMergeFact, ready domain.ReadyItemPRBinding, head string) bool {
	return fact.Repo == ready.Repo && fact.RepositoryID == ready.RepositoryID && fact.PRNumber == ready.PRNumber &&
		fact.State == domain.PullRequestOpen && !fact.Merged && fact.BaseRef == ready.BaseRef && fact.HeadSHA == head
}

func (tx *ReadTx) handBackPredecessorBinding(
	ctx context.Context, successor domain.PublicationSuccessor,
) (domain.ReadyItemPRBinding, error) {
	none := domain.ReadyItemPRBinding{}
	reentry := successor.Reentry
	prior, err := tx.GetReviewRecord(ctx, successor.PriorReviewInvocationID)
	if err != nil || prior.RunID != successor.RunID || prior.Round+1 != successor.ReviewRound {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if successor.PredecessorItemID != domain.ProductionReadyItemID(successor.RunID) {
		if _, err := tx.PublicationSuccessorForReadyItem(ctx, successor.RunID, successor.PredecessorItemID); err != nil {
			return none, errors.Join(err, domain.ErrParentKeyMismatch)
		}
	}
	item, err := tx.GetAttentionItemRecord(ctx, successor.PredecessorItemID)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return none, err
	case item.Type != domain.AttentionReadyForFinalReview || item.Status == domain.StatusOpen:
		return none, domain.ErrParentKeyMismatch
	}
	ready, err := tx.publishedReadyAtOrBefore(ctx, successor.RunID, successor.PredecessorItemID)
	if err != nil {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	facts, err := tx.ListPullMergeFacts(ctx, ready.RepositoryID, ready.PRNumber)
	if err != nil {
		return none, err
	}
	if !slices.ContainsFunc(facts, func(fact domain.PullMergeFact) bool {
		return handBackPullFact(fact, ready, reentry.HeadSHA)
	}) {
		return none, fmt.Errorf("hand-back head %s was never recorded open: %w", reentry.HeadSHA, domain.ErrParentKeyMismatch)
	}
	if successor.InternalHandBack() {
		_, err := tx.InternalHandBack(ctx, successor.HandBackConfirmation, ready, reentry.HeadSHA, false)
		return ready, err
	}
	finding, err := tx.GetFinding(ctx, successor.ExternalFindingID)
	if err != nil || finding.External == nil || finding.RunID != successor.RunID ||
		!finding.External.OnConversationThread() || finding.External.HeadSHA != reentry.HeadSHA {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	profile, err := tx.GetTrustProfile(ctx, successor.AdmittingProfileDigest)
	if err != nil {
		return none, errors.Join(err, domain.ErrExternalReviewNotAdmitted)
	}
	if err := externalFindingAdmittedBy(finding, profile, ready); err != nil {
		return none, err
	}
	return ready, nil
}

func (tx *ReadTx) validateHandoffConflictSuccessor(ctx context.Context, successor domain.PublicationSuccessor) error {
	reentry := successor.Reentry
	publication := domain.ProductionPublicationInvocationID(successor.RunID)
	if successor.PredecessorItemID != domain.ProductionReadyItemID(successor.RunID) {
		parent, err := tx.PublicationSuccessorForReadyItem(ctx, successor.RunID, successor.PredecessorItemID)
		if err != nil {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		if parent.CarriesForeignHead() {
			return fmt.Errorf("handoff conflict on the foreign head of %s: %w",
				parent.PublicationID(), domain.ErrParentKeyMismatch)
		}
		publication = handoffCheckPublication(parent, reentry.HeadSHA)
	}
	check, err := tx.GetHandoffCheck(ctx, successor.RunID, publication)
	if err != nil || check.TipSHA != reentry.BaseSHA || check.HeadSHA != reentry.HeadSHA ||
		!check.Moved() || check.Merge != nil {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if err := tx.checkHandoffTipAudit(ctx, check); err != nil {
		return fmt.Errorf("handoff conflict at tip %s: %w", check.TipSHA, err)
	}
	prior, err := tx.GetReviewRecord(ctx, successor.PriorReviewInvocationID)
	if err != nil || prior.RunID != successor.RunID || prior.Round+1 != successor.ReviewRound ||
		prior.HeadSHA != reentry.HeadSHA || prior.BaseSHA != check.EvidenceBaseSHA {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	var published bool
	if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ready_item_pr_bindings WHERE item_id = ?)`,
		successor.PredecessorItemID).Scan(&published); err != nil {
		return err
	}
	if published {
		return domain.ErrParentKeyMismatch
	}
	_, err = tx.publishedReadyAtOrBefore(ctx, successor.RunID, successor.PredecessorItemID)
	switch {
	case errors.Is(err, ErrNoPublishedContinuationTarget):
		if !successor.FirstPublication {
			return domain.ErrParentKeyMismatch
		}
	case err != nil:
		return err
	case successor.FirstPublication:
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func handoffCheckPublication(parent domain.PublicationSuccessor, head string) domain.InvocationID {
	if parent.HandsOffInPlace() && parent.Reentry.HeadSHA == head {
		return parent.InPlaceHandoffID()
	}
	return parent.PublicationID()
}

func (tx *ReadTx) validateReentrySuccessor(ctx context.Context, successor domain.PublicationSuccessor) error {
	_, err := tx.reentryPredecessorBinding(ctx, successor)
	return err
}

func (tx *ReadTx) reentryPredecessorBinding(ctx context.Context, successor domain.PublicationSuccessor) (domain.ReadyItemPRBinding, error) {
	none := domain.ReadyItemPRBinding{}
	if err := successor.Validate(); err != nil {
		return none, err
	}
	reentry := successor.Reentry
	if reentry == nil {
		return none, domain.ErrParentKeyMismatch
	}
	if successor.HandsBack() {
		return tx.handBackPredecessorBinding(ctx, successor)
	}
	if successor.ReworksCheckFailure() {
		return none, fmt.Errorf("in-place binding under check_failure %s: %w",
			successor.PublicationID(), domain.ErrParentKeyMismatch)
	}
	item, err := tx.GetAttentionItemRecord(ctx, successor.PredecessorItemID)
	if err != nil {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	external := successor.EffectiveOrigin() == domain.PublicationSuccessorExternalReview
	var fact domain.ReadinessInvalidation
	if external {
		if item.Type != domain.AttentionReadyForFinalReview || item.Status != domain.StatusSuperseded ||
			item.ReadinessInvalidation != nil {
			return none, domain.ErrParentKeyMismatch
		}
	} else {
		if item.ReadinessInvalidation == nil || item.ReadinessInvalidation.Reason != reentry.Reason {
			return none, domain.ErrParentKeyMismatch
		}
		fact = *item.ReadinessInvalidation
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, item.ID)
	if err != nil || ready.RunID != successor.RunID {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	prior, err := tx.GetReviewRecord(ctx, successor.PriorReviewInvocationID)
	if err != nil || prior.RunID != successor.RunID || prior.HeadSHA != ready.HeadSHA ||
		prior.Round+1 != successor.ReviewRound {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if external {
		if err := tx.requireAdmittedExternalFinding(ctx, successor, ready); err != nil {
			return none, err
		}
		foreign, err := tx.publishedHeadIsForeign(ctx, ready)
		if err != nil || foreign {
			return none, errors.Join(err, domain.ErrParentKeyMismatch)
		}
		if prior.BaseSHA == "" || reentry.BaseSHA != prior.BaseSHA || reentry.HeadSHA != ready.HeadSHA {
			return none, domain.ErrParentKeyMismatch
		}
		return ready, nil
	}
	wantBase, wantHead := "", ""
	switch reentry.Reason {
	case domain.ReadinessInvalidationBaseAdvanced:
		wantBase, wantHead = fact.Observed, ready.HeadSHA
	case domain.ReadinessInvalidationHeadChanged:
		if fact.Bound != ready.HeadSHA {
			return none, domain.ErrParentKeyMismatch
		}
		wantBase, wantHead = prior.BaseSHA, fact.Observed
	case domain.ReadinessInvalidationRetargeted, domain.ReadinessInvalidationIdentityChanged:
		return none, domain.ErrParentKeyMismatch
	}
	if wantBase == "" || wantHead == "" || reentry.BaseSHA != wantBase || reentry.HeadSHA != wantHead {
		return none, domain.ErrParentKeyMismatch
	}
	return ready, nil
}

func (tx *ReadTx) checkFailurePredecessorBinding(
	ctx context.Context, successor domain.PublicationSuccessor,
) (domain.ReadyItemPRBinding, error) {
	none := domain.ReadyItemPRBinding{}
	if !successor.ReworksCheckFailure() {
		return none, domain.ErrParentKeyMismatch
	}
	reentry := successor.Reentry
	if successor.PredecessorItemID != domain.ProductionReadyItemID(successor.RunID) {
		if _, err := tx.PublicationSuccessorForReadyItem(ctx, successor.RunID, successor.PredecessorItemID); err != nil {
			return none, errors.Join(err, domain.ErrParentKeyMismatch)
		}
	}
	item, err := tx.GetAttentionItemRecord(ctx, successor.PredecessorItemID)
	if err != nil || item.Type != domain.AttentionReadyForFinalReview || item.Status == domain.StatusOpen ||
		item.ReadinessInvalidation != nil || !codeFailureOn(item.RequiredCheck, reentry.HeadSHA) {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, item.ID)
	if err != nil || ready.RunID != successor.RunID || ready.HeadSHA != reentry.HeadSHA {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	foreign, err := tx.publishedHeadIsForeign(ctx, ready)
	if err != nil || foreign {
		return none, fmt.Errorf("check failure on a foreign head %s: %w", reentry.HeadSHA,
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	facts, err := tx.ListPullMergeFacts(ctx, ready.RepositoryID, ready.PRNumber)
	if err != nil {
		return none, err
	}
	if !slices.ContainsFunc(facts, func(fact domain.PullMergeFact) bool {
		return handBackPullFact(fact, ready, reentry.HeadSHA)
	}) {
		return none, fmt.Errorf("check failure head %s was never recorded open: %w", reentry.HeadSHA, domain.ErrParentKeyMismatch)
	}
	prior, err := tx.GetReviewRecord(ctx, successor.PriorReviewInvocationID)
	if err != nil || prior.RunID != successor.RunID || prior.Round+1 != successor.ReviewRound ||
		prior.HeadSHA != reentry.HeadSHA || prior.BaseSHA != reentry.BaseSHA {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	failure, err := tx.GetRequiredCheckFailure(ctx, successor.RunID, successor.CheckFailureDigest)
	if err != nil || failure.HeadSHA != reentry.HeadSHA || failure.Repo != ready.Repo ||
		failure.PRNumber != ready.PRNumber {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	return ready, nil
}

func codeFailureOn(check *domain.RequiredCheck, head string) bool {
	return check != nil && check.State == domain.RequiredCheckFailed && check.FailureClass != nil &&
		*check.FailureClass == domain.CheckFailureCode && check.HeadSHA == head
}

func (tx *ReadTx) requireCurrentCheckFailure(ctx context.Context, successor domain.PublicationSuccessor) error {
	if !successor.ReworksCheckFailure() {
		return nil
	}
	chain, err := tx.PublicationSuccessorChain(ctx, successor.RunID)
	if err != nil {
		return err
	}
	current := domain.ProductionReadyItemID(successor.RunID)
	reworked := false
	for _, sealed := range chain {
		if sealed.CheckFailureDigest == successor.CheckFailureDigest {
			return fmt.Errorf("check failure %s already started a cycle: %w",
				successor.CheckFailureDigest, domain.ErrParentKeyMismatch)
		}
		reworked = reworked || sealed.ReworksCheckFailure()
		current = sealed.ReadyItemID()
	}
	if current != successor.PredecessorItemID {
		return domain.ErrParentKeyMismatch
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, successor.PredecessorItemID)
	if err != nil {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	latest, err := tx.LatestPullMergeFact(ctx, ready.RepositoryID, ready.PRNumber)
	if err != nil || !handBackPullFact(latest, ready, successor.Reentry.HeadSHA) {
		return fmt.Errorf("seal check failure on head %s: %w", successor.Reentry.HeadSHA,
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if !reworked {
		return nil
	}
	open, err := tx.ListOpenAttentionItemRecordsForRun(ctx, successor.RunID)
	if err != nil {
		return err
	}
	for _, item := range open {
		if ReworkCycleEnding(item) {
			return fmt.Errorf("seal check failure while %s is open: %w", item.ID, domain.ErrParentKeyMismatch)
		}
	}
	return nil
}

func ReworkCycleEnding(item domain.AttentionItem) bool {
	return item.Type == domain.AttentionPublishBlocked || item.Type == domain.AttentionReviewDispute ||
		item.Type == domain.AttentionReviewDiminishing
}

func (tx *ReadTx) requireAdmittedExternalFinding(
	ctx context.Context, successor domain.PublicationSuccessor, ready domain.ReadyItemPRBinding,
) error {
	finding, err := tx.GetFinding(ctx, successor.ExternalFindingID)
	if err != nil || finding.External == nil || finding.RunID != successor.RunID ||
		finding.External.HeadSHA != ready.HeadSHA {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	profile, err := tx.GetTrustProfile(ctx, successor.AdmittingProfileDigest)
	if err != nil {
		return errors.Join(err, domain.ErrExternalReviewNotAdmitted)
	}
	return externalFindingAdmittedBy(finding, profile, ready)
}

func (tx *ReadTx) publishedHeadIsForeign(ctx context.Context, ready domain.ReadyItemPRBinding) (bool, error) {
	publication := ready.PublicationInvocationID
	for {
		inPlace, err := tx.reenteredInPlace(ctx, domain.ReadyItemPRBinding{PublicationInvocationID: publication})
		if err != nil || !inPlace {
			return false, err
		}
		authority, err := tx.sealedPublicationSuccessor(ctx, ready.RunID, publication)
		if err != nil || authority.Reentry == nil {
			return false, errors.Join(err, domain.ErrParentKeyMismatch)
		}
		if authority.AnswersExternalFindings() {
			return false, nil
		}
		if authority.Reentry.Reason != domain.ReadinessInvalidationBaseAdvanced {
			return true, nil
		}
		var parent string
		if err := tx.tx.QueryRowContext(ctx, `SELECT publication_invocation_id FROM ready_item_pr_bindings
			WHERE item_id = ? AND run_id = ?`, authority.PredecessorItemID, ready.RunID).Scan(&parent); err != nil {
			return false, errors.Join(notFoundOr(err), domain.ErrParentKeyMismatch)
		}
		publication = domain.InvocationID(parent)
	}
}

func (tx *ReadTx) ReadyHeadIsForeign(ctx context.Context, itemID domain.ItemID) (bool, error) {
	ready, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if err != nil {
		return false, err
	}
	return tx.publishedHeadIsForeign(ctx, ready)
}

func (tx *ReadTx) requireUninvalidatedPredecessor(ctx context.Context, successor domain.PublicationSuccessor) error {
	item, err := tx.GetAttentionItemRecord(ctx, successor.PredecessorItemID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.ReadinessInvalidation != nil {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *ReadTx) dispatchedPublicationSuccessors(ctx context.Context, runID domain.RunID) ([]domain.PublicationSuccessor, error) {
	prefix := "publication-successor/" + url.PathEscape(string(runID)) + "/"
	entries, err := tx.listOutboxQuery(ctx, `SELECT id, idempotency_key, kind, payload,
		payload_version, payload_digest, status, created_at FROM outbox
		WHERE kind = ? AND status = ? AND substr(idempotency_key, 1, length(?)) = ? ORDER BY id`,
		domain.PublicationSuccessorKind, outboxStatusDispatched,
		domain.PublicationSuccessorKind, outboxStatusDispatched, prefix, prefix)
	if err != nil {
		return nil, err
	}
	sealed := make([]domain.PublicationSuccessor, 0, len(entries))
	for _, entry := range entries {
		successor, err := domain.DecodePublicationSuccessor(entry.Payload)
		if err != nil {
			return nil, err
		}
		if successor.RunID != runID {
			return nil, domain.ErrParentKeyMismatch
		}
		sealed = append(sealed, successor)
	}
	return sealed, nil
}

func linkPublicationSuccessors(
	runID domain.RunID, sealed []domain.PublicationSuccessor,
) ([]domain.PublicationSuccessor, error) {
	byParent := make(map[domain.ItemID]domain.PublicationSuccessor, len(sealed))
	for _, successor := range sealed {
		if _, exists := byParent[successor.PredecessorItemID]; exists {
			return nil, domain.ErrParentKeyMismatch
		}
		byParent[successor.PredecessorItemID] = successor
	}
	var chain []domain.PublicationSuccessor
	parent := domain.ProductionReadyItemID(runID)
	for len(byParent) > 0 {
		next, found := byParent[parent]
		if !found {
			return nil, domain.ErrParentKeyMismatch
		}
		delete(byParent, parent)
		chain = append(chain, next)
		parent = next.ReadyItemID()
	}
	return chain, nil
}

func (tx *ReadTx) PublicationSuccessorChain(ctx context.Context, runID domain.RunID) ([]domain.PublicationSuccessor, error) {
	sealed, err := tx.dispatchedPublicationSuccessors(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, successor := range sealed {
		verified, err := tx.GetPublicationSuccessor(ctx, runID, successor.PublicationID())
		if err != nil || !reflect.DeepEqual(verified, successor) {
			return nil, errors.Join(err, domain.ErrParentKeyMismatch)
		}
	}
	return linkPublicationSuccessors(runID, sealed)
}

func (tx *ReadTx) CurrentPublicationSuccessor(ctx context.Context, runID domain.RunID) (*domain.PublicationSuccessor, error) {
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil || len(chain) == 0 {
		return nil, err
	}
	return &chain[len(chain)-1], nil
}

func (tx *ReadTx) CurrentProductionReadyItemID(ctx context.Context, runID domain.RunID) (domain.ItemID, error) {
	successor, err := tx.CurrentPublicationSuccessor(ctx, runID)
	if err != nil {
		return "", err
	}
	if successor != nil {
		return successor.ReadyItemID(), nil
	}
	return domain.ProductionReadyItemID(runID), nil
}

func (tx *ReadTx) CurrentPublicationInvocationID(ctx context.Context, runID domain.RunID) (domain.InvocationID, error) {
	successor, err := tx.CurrentPublicationSuccessor(ctx, runID)
	if err != nil {
		return "", err
	}
	if successor != nil {
		return successor.PublicationID(), nil
	}
	return domain.ProductionPublicationInvocationID(runID), nil
}

func (tx *ReadTx) PublishedProductionReadyItemID(ctx context.Context, runID domain.RunID) (domain.ItemID, error) {
	successor, err := tx.CurrentPublicationSuccessor(ctx, runID)
	if err != nil {
		return "", err
	}
	if successor == nil {
		return domain.ProductionReadyItemID(runID), nil
	}
	ready, err := tx.publishedReadyAtOrBefore(ctx, runID, successor.ReadyItemID())
	if err != nil {
		return "", err
	}
	return ready.ItemID, nil
}

const reentryPublicationPrefix = "publish-reentry-"

func (tx *ReadTx) PublicationSuccessorForReadyItem(ctx context.Context, runID domain.RunID, itemID domain.ItemID) (domain.PublicationSuccessor, error) {
	var publication domain.InvocationID
	if command, ok := strings.CutPrefix(string(itemID), "production-ready-feedback-"); ok {
		publication = domain.InvocationID("publish-feedback-" + command)
	} else if command, ok := strings.CutPrefix(string(itemID), "production-ready-continuation-"); ok {
		publication = domain.InvocationID("publish-continuation-" + command)
	} else if key, ok := strings.CutPrefix(string(itemID), "production-ready-reentry-"); ok {
		publication = domain.InvocationID(reentryPublicationPrefix + key)
	} else {
		return domain.PublicationSuccessor{}, domain.ErrParentKeyMismatch
	}
	s, err := tx.GetPublicationSuccessor(ctx, runID, publication)
	if err != nil || s.ReadyItemID() != itemID {
		return s, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	return s, nil
}

func (tx *ReadTx) publishedReadyAtOrBefore(ctx context.Context, runID domain.RunID, itemID domain.ItemID) (domain.ReadyItemPRBinding, error) {
	seen := make(map[domain.ItemID]bool)
	for {
		if seen[itemID] {
			return domain.ReadyItemPRBinding{}, domain.ErrParentKeyMismatch
		}
		seen[itemID] = true
		var published bool
		if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ready_item_pr_bindings WHERE item_id = ?)`, itemID).Scan(&published); err != nil {
			return domain.ReadyItemPRBinding{}, err
		}
		if published {
			ready, err := tx.GetReadyItemPRBinding(ctx, itemID)
			if err != nil || ready.RunID != runID {
				return ready, errors.Join(err, domain.ErrParentKeyMismatch)
			}
			return ready, nil
		}
		if itemID == domain.ProductionReadyItemID(runID) {
			return domain.ReadyItemPRBinding{}, ErrNoPublishedContinuationTarget
		}
		parent, err := tx.PublicationSuccessorForReadyItem(ctx, runID, itemID)
		if err != nil {
			return domain.ReadyItemPRBinding{}, err
		}
		itemID = parent.PredecessorItemID
	}
}

func (tx *ReadTx) PublishedPublicationInvocationID(ctx context.Context, runID domain.RunID) (domain.InvocationID, error) {
	itemID, err := tx.PublishedProductionReadyItemID(ctx, runID)
	if err != nil {
		return "", err
	}
	if itemID == domain.ProductionReadyItemID(runID) {
		return domain.ProductionPublicationInvocationID(runID), nil
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, itemID)
	return ready.PublicationInvocationID, err
}

func (tx *ReadTx) PublicationSuccessorForBlockedItem(ctx context.Context, runID domain.RunID, itemID domain.ItemID) (*domain.PublicationSuccessor, error) {
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, successor := range chain {
		if successor.BlockedItemID() == itemID {
			return &successor, nil
		}
	}
	return nil, nil
}

func (tx *ReadTx) EffectiveWorkUnitPRBinding(ctx context.Context, unitID domain.WorkUnitID) (domain.WorkUnitPRBinding, error) {
	binding, _, err := tx.effectiveWorkUnitPRBinding(ctx, unitID)
	return binding, err
}

func (tx *ReadTx) effectiveWorkUnitPRBinding(
	ctx context.Context, unitID domain.WorkUnitID,
) (domain.WorkUnitPRBinding, string, error) {
	binding, err := tx.GetWorkUnitPRBinding(ctx, unitID)
	if err != nil {
		return binding, "", err
	}
	declaration, err := tx.GetWorkUnitDeclaration(ctx, unitID)
	if err != nil {
		return binding, "", err
	}
	successor, err := tx.CurrentPublicationSuccessor(ctx, declaration.RunID)
	if err != nil {
		return binding, "", err
	}
	if successor != nil {
		itemID, err := tx.PublishedProductionReadyItemID(ctx, declaration.RunID)
		if err != nil {
			return binding, "", err
		}
		ready, err := tx.GetReadyItemPRBinding(ctx, itemID)
		if err != nil {
			return binding, "", err
		}
		if binding.Repo != ready.Repo || binding.RepositoryID != ready.RepositoryID ||
			binding.PRNumber != ready.PRNumber || binding.BaseRef != ready.BaseRef {
			return binding, "", domain.ErrParentKeyMismatch
		}
		binding.HeadSHA = ready.HeadSHA
	}
	published := binding.HeadSHA
	proven, err := tx.provenWorkUnitHead(ctx, declaration.RunID, binding)
	if err != nil {
		return binding, "", err
	}
	if proven != "" {
		binding.HeadSHA = proven
	}
	return binding, published, nil
}

func (tx *ReadTx) provenWorkUnitHead(
	ctx context.Context, runID domain.RunID, published domain.WorkUnitPRBinding,
) (string, error) {
	proofs, err := tx.ListWorkUnitRebaseProofs(ctx, published.UnitID)
	if err != nil || len(proofs) == 0 {
		return "", err
	}
	review, err := tx.LatestReviewRecord(ctx, runID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if review.Outcome != domain.ReviewClean {
		return "", nil
	}
	proven := ""
	for _, proof := range proofs {
		if proof.Proven && proof.RepositoryID == published.RepositoryID &&
			proof.PRNumber == published.PRNumber &&
			proof.ReviewedHeadSHA == published.HeadSHA &&
			proof.ReviewedHeadSHA == review.HeadSHA && proof.ReviewedBaseSHA == review.BaseSHA {
			proven = proof.ProvenHeadSHA
		}
	}
	return proven, nil
}

func (tx *ReadTx) WorkUnitBindingCovers(
	ctx context.Context, effective domain.WorkUnitPRBinding, readyHeadSHA string,
) (bool, error) {
	if effective.HeadSHA == readyHeadSHA {
		return true, nil
	}
	derived, published, err := tx.effectiveWorkUnitPRBinding(ctx, effective.UnitID)
	if err != nil {
		return false, err
	}
	return derived.HeadSHA == effective.HeadSHA && published == readyHeadSHA, nil
}

func (tx *ReadTx) AuthenticateSuccessorProducer(ctx context.Context, successor domain.PublicationSuccessor, producer domain.InvocationID) error {
	if err := tx.validatePublicationSuccessor(ctx, successor); err != nil {
		return err
	}
	if producer == "" {
		return domain.ErrParentKeyMismatch
	}
	if producer == successor.FeedbackInvocationID {
		return tx.validatePublicationSuccessor(ctx, successor)
	}
	entry, err := tx.GetOutbox(ctx, string(producer))
	if err != nil {
		return err
	}
	var request domain.RemediationInvocationIntent
	if err := strictjson.Decode(entry.Payload, &request, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return err
	}
	canonical, err := json.Marshal(request)
	if err != nil || !bytes.Equal(canonical, entry.Payload) || entry.Kind != "remediation_invocation_requested" ||
		!entry.Dispatched() || request.Version != "freeside.remediation-request/v1" ||
		request.InvocationID != producer || request.RunID != successor.RunID ||
		!successor.AllowsRemediation(request) ||
		string(producer) != fmt.Sprintf("inv-remediate-%d-%s", request.Round, request.RunID) {
		return domain.ErrParentKeyMismatch
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, producer)
	if err != nil || admission.RunID != successor.RunID || admission.StageID != request.StageID {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	invocation, err := tx.GetAgentInvocation(ctx, producer)
	if err != nil || len(invocation.InputIDs) != 2 || invocation.InputIDs[1] != request.InputArtifactID {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	inputDigest, err := invocation.ComputeInputDigest()
	if err != nil || inputDigest != admission.InputDigest {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	input, err := tx.GetArtifact(ctx, request.InputArtifactID)
	if err != nil || input.Digest != request.InputArtifactDigest || input.Provenance.ProducerClass != domain.ProducerDaemon ||
		input.Provenance.ProducerInvocationID != request.ReviewInvocationID || input.Provenance.SourceHeadSHA != request.HeadSHA {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	review, err := tx.GetReviewRecord(ctx, request.ReviewInvocationID)
	if err != nil || review.RunID != successor.RunID || review.Round != request.Round ||
		review.HeadSHA != request.HeadSHA {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if successor.AdmitsHandoffConflictRemediation(request) {
		return nil
	}
	if review.BaseSHA != request.BaseSHA {
		return domain.ErrParentKeyMismatch
	}
	if successor.AdmitsReasonRemediation(request) {
		if review.Outcome != domain.ReviewClean {
			return domain.ErrParentKeyMismatch
		}
		return nil
	}
	adjudication, err := tx.GetFindingAdjudication(ctx, request.AdjudicationDigest)
	if err != nil || adjudication.RunID != successor.RunID || adjudication.Round != request.Round || len(request.FindingIDs) == 0 {
		return errors.Join(err, domain.ErrParentKeyMismatch)
	}
	var cycle *externalReviewCycleAdmission
	if successor.AnswersExternalFindings() &&
		successor.Reentry != nil && request.Round == successor.ReviewRound {
		admission, err := tx.externalReviewCycleAdmission(ctx, successor)
		if err != nil {
			return err
		}
		cycle = &admission
	}
	reviewed := 0
	for _, id := range request.FindingIDs {
		if slices.Contains(review.FindingIDs, id) {
			reviewed++
			continue
		}
		if cycle == nil {
			return domain.ErrParentKeyMismatch
		}
		finding, err := tx.GetFinding(ctx, id)
		if err != nil || cycle.admits(finding) != nil ||
			!slices.ContainsFunc(adjudication.Entries, func(entry domain.FindingAdjudicationEntry) bool {
				return entry.FindingID == id && entry.Route == domain.RouteRemediate
			}) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
	}
	if review.Outcome != domain.ReviewFindings &&
		(review.Outcome != domain.ReviewClean || cycle == nil || reviewed != 0) {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *ReadTx) HandBackReadyBinding(
	ctx context.Context, runID domain.RunID,
) (domain.ReadyItemPRBinding, bool, error) {
	ready, authority, err := tx.HandBackReady(ctx, runID)
	return ready, authority.HandsBack(), err
}

func (tx *ReadTx) HandBackReady(ctx context.Context, runID domain.RunID) (domain.ReadyItemPRBinding, domain.PublicationSuccessor, error) {
	none := domain.ReadyItemPRBinding{}
	var zero domain.PublicationSuccessor
	itemID, err := tx.CurrentProductionReadyItemID(ctx, runID)
	if err != nil || itemID == domain.ProductionReadyItemID(runID) {
		return none, zero, err
	}
	item, err := tx.GetAttentionItemRecord(ctx, itemID)
	if errors.Is(err, ErrNotFound) {
		return none, zero, nil
	}
	if err != nil || item.Status != domain.StatusOpen || item.Type != domain.AttentionReadyForFinalReview {
		return none, zero, err
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if err != nil {
		return none, zero, err
	}
	authority, err := tx.PublicationSuccessorForReadyItem(ctx, runID, itemID)
	if err != nil {
		return none, zero, err
	}
	origin, err := tx.handBackOrigin(ctx, authority)
	return ready, origin, err
}

func (tx *ReadTx) handBackOrigin(ctx context.Context, s domain.PublicationSuccessor) (domain.PublicationSuccessor, error) {
	if s.HandsBack() {
		return s, nil
	}
	return tx.handBackBefore(ctx, s.RunID, s.PredecessorItemID)
}

func (tx *ReadTx) handBackBefore(
	ctx context.Context, runID domain.RunID, itemID domain.ItemID,
) (domain.PublicationSuccessor, error) {
	for itemID != domain.ProductionReadyItemID(runID) {
		var published bool
		if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ready_item_pr_bindings WHERE item_id = ?)`,
			itemID).Scan(&published); err != nil {
			return domain.PublicationSuccessor{}, err
		}
		if published {
			return domain.PublicationSuccessor{}, nil
		}
		parent, err := tx.PublicationSuccessorForReadyItem(ctx, runID, itemID)
		if err != nil {
			return domain.PublicationSuccessor{}, err
		}
		if parent.HandsBack() {
			return parent, nil
		}
		itemID = parent.PredecessorItemID
	}
	return domain.PublicationSuccessor{}, nil
}

func (tx *ReadTx) ReentryPredecessorBinding(
	ctx context.Context, successor domain.PublicationSuccessor,
) (domain.ReadyItemPRBinding, error) {
	if successor.HandsBack() {
		return tx.publishedReadyAtOrBefore(ctx, successor.RunID, successor.PredecessorItemID)
	}
	return tx.GetReadyItemPRBinding(ctx, successor.PredecessorItemID)
}

func (tx *ReadTx) PublicationSuccessorTarget(ctx context.Context, runID domain.RunID, publication domain.InvocationID) (publicationrecord.SuccessorTarget, error) {
	successor, err := tx.GetPublicationSuccessor(ctx, runID, publication)
	if err != nil {
		return publicationrecord.SuccessorTarget{}, err
	}
	ready, err := tx.publishedReadyAtOrBefore(ctx, runID, successor.PredecessorItemID)
	if err != nil {
		return publicationrecord.SuccessorTarget{}, err
	}
	entry, err := tx.GetInbox(ctx, publicationrecord.OutcomeKey(ready.PublicationIdentity))
	if err != nil {
		return publicationrecord.SuccessorTarget{}, err
	}
	outcome, err := publicationrecord.DecodeOutcome(entry.Payload)
	inPlace, inPlaceErr := tx.reenteredInPlace(ctx, ready)
	if inPlaceErr != nil {
		return publicationrecord.SuccessorTarget{}, inPlaceErr
	}
	if err != nil || entry.Kind != publicationrecord.IntentKindOutcome || outcome.Identity != ready.PublicationIdentity ||
		(!inPlace && outcome.HeadSHA != ready.HeadSHA) ||
		outcome.PRNumber != ready.PRNumber || outcome.Repo != ready.Repo || outcome.BaseRef != ready.BaseRef {
		return publicationrecord.SuccessorTarget{}, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	target := publicationrecord.SuccessorTarget{
		ItemID: ready.ItemID, Identity: ready.PublicationIdentity, HeadSHA: ready.HeadSHA,
		PRNumber: ready.PRNumber, Branch: outcome.Branch,
	}
	adopted, err := tx.handBackBefore(ctx, runID, successor.PredecessorItemID)
	if err != nil {
		return publicationrecord.SuccessorTarget{}, err
	}
	if adopted.HandsBack() {
		target.HeadSHA = adopted.Reentry.HeadSHA
	}
	if successor.Reentry != nil && !successor.RemediatesHandoffConflict() {
		target.HeadSHA = successor.Reentry.HeadSHA
	}
	return target, target.Validate(ready.BaseRef)
}

type publicationReadKey struct{}

type publicationReadLink struct {
	key    string
	parent *publicationReadLink
}

func publicationReadPath(ctx context.Context) string {
	var path strings.Builder
	for link, _ := ctx.Value(publicationReadKey{}).(*publicationReadLink); link != nil; link = link.parent {
		fmt.Fprintf(&path, "%d:%s", len(link.key), link.key)
	}
	return path.String()
}

func publicationReadActive(ctx context.Context) bool {
	link, _ := ctx.Value(publicationReadKey{}).(*publicationReadLink)
	return link != nil
}

func publicationReadContext(ctx context.Context, key string) (context.Context, error) {
	parent, _ := ctx.Value(publicationReadKey{}).(*publicationReadLink)
	for link := parent; link != nil; link = link.parent {
		if link.key == key {
			return ctx, domain.ErrParentKeyMismatch
		}
	}
	return context.WithValue(ctx, publicationReadKey{}, &publicationReadLink{key: key, parent: parent}), nil
}
