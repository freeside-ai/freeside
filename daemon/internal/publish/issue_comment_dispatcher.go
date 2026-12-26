package publish

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	issueCommentAmbiguousCode  = "issue_comment_ambiguous"
	issueCommentRefusedCode    = "issue_comment_refused"
	issueCommentCappedCode     = "issue_comment_capped"
	issueCommentStalledCode    = "issue_comment_stalled"
	issueCommentUnreadableCode = "issue_comment_unreadable"
	issueCommentPostedCode     = "issue_comment_posted"
)

const issueCommentItemPrefix = "issue-comment/"

type IssueCommentDispatcher struct {
	store    *store.Store
	forge    *forge
	identity FollowUpFilingIdentitySource
	auditor  WorkflowAuditor
	now      func() time.Time
	wake     chan struct{}

	projects keyedrun.Group[domain.ProjectID]
	failures *proposalFailures
	notices  *proposalNotices
}

func NewIssueCommentDispatcher(
	s *store.Store, tokens TokenSource, client *http.Client, baseURL string,
	identity FollowUpFilingIdentitySource, auditor WorkflowAuditor, now func() time.Time,
) (*IssueCommentDispatcher, error) {
	if s == nil || tokens == nil || client == nil || strings.TrimSpace(baseURL) == "" ||
		identity == nil || auditor == nil || now == nil {
		return nil, errors.New("issue comment dispatcher: nil or empty dependency")
	}
	return &IssueCommentDispatcher{
		store: s, forge: newForge(tokens, client, strings.TrimRight(baseURL, "/")),
		identity: identity, auditor: auditor, now: now, wake: make(chan struct{}, 1),
		failures: newProposalFailures(),
		notices: newProposalNotices(issueCommentItemPrefix,
			[]string{issueCommentStalledCode, issueCommentUnreadableCode},
			"Resolved when the condition holding the issue comment cleared.", now),
	}, nil
}

func (d *IssueCommentDispatcher) Wake() {
	if d == nil {
		return
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *IssueCommentDispatcher) Run(ctx context.Context, interval time.Duration, report func(error)) error {
	if interval <= 0 {
		return errors.New("issue comment dispatcher: sweep interval is not positive")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var passes sync.WaitGroup
	defer passes.Wait()
	for {
		passes.Go(func() {
			if err := d.Pass(ctx); err != nil && ctx.Err() == nil && report != nil {
				report(err)
			}
		})
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-d.wake:
		}
	}
}

func (d *IssueCommentDispatcher) Pass(ctx context.Context) error {
	comments, unreadable, err := d.discover(ctx)
	if err != nil {
		return fmt.Errorf("issue comment: %w", err)
	}
	present := map[domain.ProposalInstanceID]bool{}
	items := make([]issueCommentItem, 0, len(unreadable)+len(comments))
	for _, ref := range unreadable {
		present[ref.instanceID] = true
		items = append(items, issueCommentItem{projectID: ref.projectID, unreadable: &ref})
	}
	for _, comment := range comments {
		present[comment.instanceID] = true
		items = append(items, issueCommentItem{projectID: comment.projectID, comment: &comment})
	}
	d.notices.startPass(present)
	parts := keyedrun.Partition(items, func(item issueCommentItem) domain.ProjectID { return item.projectID })
	err = keyedrun.Run(&d.projects, parts, func(items []issueCommentItem) error {
		return d.driveProject(ctx, items)
	})
	if ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	return errors.Join(err, d.notices.resolveCleared(ctx, d.store))
}

type issueCommentItem struct {
	projectID  domain.ProjectID
	unreadable *unreadableComment
	comment    *approvedComment
}

func (d *IssueCommentDispatcher) driveProject(ctx context.Context, items []issueCommentItem) error {
	var errs []error
	for _, item := range items {
		if ref := item.unreadable; ref != nil {
			d.notices.begin(ref.instanceID)
			errs = append(errs, d.reportUnreadable(ctx, ref.filingRef, ref.err))
			d.notices.finish(ref.instanceID)
			continue
		}
		comment := *item.comment
		if ctx.Err() != nil {
			return errors.Join(errs...)
		}
		d.notices.begin(comment.instanceID)
		err := d.drive(ctx, comment)
		if err == nil {
			d.failures.passed(comment.instanceID)
		} else {
			errs = append(errs, fmt.Errorf("issue comment %q: %w", comment.instanceID, err))
			if ctx.Err() == nil && !errors.Is(err, errIssueCommentUnreadable) {
				errs = append(errs, d.noteStall(ctx, comment.filingRef))
			}
		}
		d.notices.finish(comment.instanceID)
	}
	return errors.Join(errs...)
}

var errIssueCommentUnreadable = errors.New("issue comment does not read")

func (d *IssueCommentDispatcher) noteStall(ctx context.Context, ref filingRef) error {
	d.notices.hold(ref.instanceID, issueCommentStalledCode)
	since, failing := d.failures.failing(ref.instanceID, d.now())
	if !failing {
		return nil
	}
	if d.now().Before(since.Add(followUpFilingStallNoticeAfter)) {
		return nil
	}
	return d.store.Write(ctx, func(tx *store.WriteTx) error {
		return d.notices.put(ctx, tx, ref, issueCommentStalledCode, fmt.Sprintf(
			"Issue comment for proposal instance %s has failed on every attempt for %d minutes and is not posted. It is retried automatically, and later comments on the same issue wait behind it. The daemon log carries the error.",
			ref.instanceID, int(followUpFilingStallNoticeAfter.Minutes())))
	})
}

type approvedComment struct {
	filingRef
	createdAt time.Time
}

type unreadableComment struct {
	filingRef
	err error
}

func (d *IssueCommentDispatcher) discover(ctx context.Context) ([]approvedComment, []unreadableComment, error) {
	var comments []approvedComment
	var unreadable []unreadableComment
	err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		commands, err := tx.ListCommandsForActions(ctx, domain.ActionApprove)
		if err != nil {
			return err
		}
		seen := map[domain.ItemID]bool{}
		for _, command := range commands {
			if seen[command.ItemID] {
				continue
			}
			seen[command.ItemID] = true
			item, err := tx.GetAttentionItemRecord(ctx, command.ItemID)
			if err != nil {
				return err
			}
			if item.Type != domain.AttentionEffectProposal || item.Status != domain.StatusResolved {
				continue
			}
			ref := filingRef{
				instanceID: domain.ProposalInstanceID(strings.TrimSuffix(string(item.ID), "/effect")),
				projectID:  item.ProjectID, subject: item.Subject,
			}
			merge, err := tx.ProspectiveMergeForItem(ctx, item.ID)
			if err != nil {
				unreadable = append(unreadable, unreadableComment{ref, err})
				continue
			}
			if merge != nil {
				continue
			}
			instance, proposal, err := tx.ProposalForItem(ctx, item.ID)
			if err != nil {
				unreadable = append(unreadable, unreadableComment{ref, err})
				continue
			}
			if proposal.Kind != domain.EffectIssueComment || proposal.CommentProposal == nil {
				continue
			}
			ref.instanceID = instance.ID
			comments = append(comments, approvedComment{filingRef: ref, createdAt: instance.CreatedAt})
		}
		policyApproved, err := tx.ListPolicyApprovedIssueComments(ctx)
		if err != nil {
			return err
		}
		for _, approved := range policyApproved {
			ref := filingRef{
				instanceID: approved.InstanceID, projectID: approved.ProjectID,
				subject: domain.Subject{
					Type: domain.SubjectProposalBatch, ID: domain.SubjectID(approved.ProposalBatchID),
				},
			}
			if approved.Err != nil {
				unreadable = append(unreadable, unreadableComment{ref, approved.Err})
				continue
			}
			comments = append(comments, approvedComment{filingRef: ref, createdAt: approved.CreatedAt})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(comments, func(a, b approvedComment) int {
		return cmp.Or(a.createdAt.Compare(b.createdAt), cmp.Compare(a.instanceID, b.instanceID))
	})
	return comments, unreadable, nil
}

type commentView struct {
	approved store.ApprovedIssueComment
	caps     followUpFilingCaps
	capsErr  error
	intent   *domain.IssueCommentIntent
}

func (d *IssueCommentDispatcher) view(ctx context.Context, id domain.ProposalInstanceID) (commentView, error) {
	var view commentView
	err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		view.approved, err = tx.ApprovedIssueComment(ctx, id)
		if err != nil {
			return err
		}
		_, policy, err := tx.ResolveProposalSubject(ctx, view.approved.Handle)
		if err != nil {
			return err
		}
		view.caps, view.capsErr = parseFollowUpFilingCaps(policy)
		intent, err := tx.GetIssueCommentIntent(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			view.intent = &intent
		}
		return nil
	})
	return view, err
}

func (d *IssueCommentDispatcher) drive(ctx context.Context, comment approvedComment) error {
	err := d.driveWorkflow(ctx, comment)
	if errors.Is(err, store.ErrTaskWorkflowClosed) {
		return nil
	}
	return err
}

func (d *IssueCommentDispatcher) driveWorkflow(ctx context.Context, comment approvedComment) error {
	view, err := d.view(ctx, comment.instanceID)
	if errors.Is(err, domain.ErrIssueCommentNotApproved) {
		return nil
	}
	if err != nil {
		return d.reportUnreadable(ctx, comment.filingRef, err)
	}
	fenceErr := d.store.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireRunWorkflowOpen(ctx, view.approved.RunID)
	})
	closed := errors.Is(fenceErr, store.ErrTaskWorkflowClosed)
	if fenceErr != nil && !closed {
		return fenceErr
	}
	if closed {
		if view.intent == nil {
			return nil
		}
		retired, err := d.retireClosed(ctx, comment.instanceID)
		if err != nil || retired {
			return err
		}
	}
	if view.intent == nil {
		var intent domain.IssueCommentIntent
		err := d.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			intent, err = tx.OpenIssueCommentIntent(ctx, comment.instanceID, d.now())
			return err
		})
		switch {
		case errors.Is(err, domain.ErrIssueCommentIssueBusy):
			return nil
		case err != nil:
			return err
		}
		view.intent = &intent
	}
	intent := *view.intent
	if intent.Terminal != nil {
		return nil
	}
	if len(intent.Attempts) == 0 {
		return d.dispatch(ctx, comment, view)
	}
	last := intent.Attempts[len(intent.Attempts)-1]
	class, at := domain.FollowUpFilingResponseUnproven, last.DispatchStartedAt
	if last.Response != nil {
		class, at = last.Response.Class, last.Response.RecordedAt
	}
	switch class {
	case domain.FollowUpFilingResponseSuccess, domain.FollowUpFilingResponseUnproven:
		return d.settle(ctx, comment, view, at)
	case domain.FollowUpFilingResponseDefiniteRejection:
		return d.refuse(ctx, comment, domain.FollowUpFilingRefusalDefiniteRejection, issueCommentRefusedCode,
			"GitHub rejected the comment request", nil)
	case domain.FollowUpFilingResponseTransientRejection:
		if len(intent.Attempts) >= followUpFilingAttemptBound {
			return d.refuse(ctx, comment, domain.FollowUpFilingRefusalRetryBoundSpent, issueCommentRefusedCode,
				commentRetryBoundSpentReason, nil)
		}
		if d.now().Before(at.Add(followUpFilingRetryBackoff)) {
			return nil
		}
		return d.dispatch(ctx, comment, view)
	}
	return fmt.Errorf("attempt response class %q is not registered", class)
}

var commentRetryBoundSpentReason = fmt.Sprintf(
	"GitHub rate-limited the comment request %d times", followUpFilingAttemptBound)

func (d *IssueCommentDispatcher) retireClosed(ctx context.Context, id domain.ProposalInstanceID) (bool, error) {
	var retired bool
	err := d.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RequireProposalWorkflowOpen(ctx, id); !errors.Is(err, store.ErrTaskWorkflowClosed) {
			return err
		}
		intent, err := tx.GetIssueCommentIntent(ctx, id)
		if err != nil {
			return err
		}
		if intent.Terminal != nil {
			retired = true
			return nil
		}
		reason := domain.FollowUpFilingRefusalPreconditionFailed
		if len(intent.Attempts) != 0 {
			last := intent.Attempts[len(intent.Attempts)-1]
			if last.Response == nil {
				return nil
			}
			switch last.Response.Class {
			case domain.FollowUpFilingResponseDefiniteRejection:
				reason = domain.FollowUpFilingRefusalDefiniteRejection
			case domain.FollowUpFilingResponseTransientRejection:
			case domain.FollowUpFilingResponseSuccess, domain.FollowUpFilingResponseUnproven:
				return nil
			}
		}
		_, err = tx.RefuseIssueComment(ctx, id, reason, d.now())
		retired = err == nil
		return err
	})
	return retired, err
}

type commentTarget struct {
	repo          repoRef
	repositoryID  int64
	defaultBranch string
	bot           AppBotIdentity
}

func (d *IssueCommentDispatcher) resolveTarget(ctx context.Context, view commentView) (commentTarget, error) {
	repo, err := parseRepo(view.approved.Repo)
	if err != nil {
		return commentTarget{}, &filingPreconditionError{"the project names no owner/name repository"}
	}
	definite := func(err error) error {
		if refusedForMissingCoverage(err) {
			return err
		}
		var api *APIError
		switch {
		case errors.Is(err, ErrGrantMismatch),
			errors.As(err, &api) && api.Status == http.StatusUnprocessableEntity &&
				strings.HasSuffix(api.RequestPath, "/access_tokens"):
			return &filingPreconditionError{
				"the GitHub App installation does not grant the issues: write permission commenting needs",
			}
		case errors.As(err, &api) && (api.Status == http.StatusNotFound || api.Status == http.StatusGone):
			return &filingPreconditionError{"the target repository is gone or no longer visible to the GitHub App"}
		}
		return err
	}
	target := commentTarget{repo: repo}
	target.repositoryID, target.defaultBranch, err = d.forge.getRepositoryDefaultBranch(ctx, repo)
	if err != nil {
		return commentTarget{}, definite(err)
	}
	if target.repositoryID != view.approved.RepositoryID {
		return commentTarget{}, &filingPreconditionError{"the repository name now resolves to a different repository"}
	}
	target.bot, err = d.identity.Resolve(ctx, repo.path())
	if err != nil {
		return commentTarget{}, definite(err)
	}
	if target.bot.BotUserID <= 0 || target.bot.AppSlug == "" {
		return commentTarget{}, errors.New("resolve App bot identity: incomplete identity")
	}
	return target, nil
}

func commentIdentityFault(set *domain.IssueCommentPreDispatchSet, bot AppBotIdentity) string {
	if set.BotUserID != bot.BotUserID {
		return fmt.Sprintf(
			"the GitHub App that listed the issue's comments before dispatch (bot user ID %d) is not the one registered for it now (bot user ID %d)",
			set.BotUserID, bot.BotUserID)
	}
	return ""
}

func admitsComment(comment replyComment, bot AppBotIdentity, intent domain.IssueCommentIntent) bool {
	return comment.AuthorID == bot.BotUserID &&
		!comment.CreatedAt.Before(intent.OpenedAt.Add(-followUpFilingClockSkew)) &&
		(intent.PreDispatch == nil || !slices.Contains(intent.PreDispatch.CommentIDs, comment.ID))
}

func (d *IssueCommentDispatcher) dispatch(ctx context.Context, comment approvedComment, view commentView) error {
	intent := *view.intent
	refusePrecondition := func(code, reason string) error {
		return d.refuse(ctx, comment, domain.FollowUpFilingRefusalPreconditionFailed, code, reason, nil)
	}
	if view.capsErr != nil {
		return refusePrecondition(issueCommentRefusedCode, "its policy carries a malformed cap ("+view.capsErr.Error()+")")
	}
	var capped string
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		capped, err = runCapReason(ctx, tx, view.approved.Handle, comment.instanceID, view.caps.MaxPerRun)
		return err
	}); err != nil {
		return err
	}
	if capped != "" {
		return refusePrecondition(issueCommentCappedCode, capped)
	}
	target, err := d.resolveTarget(ctx, view)
	var precondition *filingPreconditionError
	if errors.As(err, &precondition) {
		return refusePrecondition(issueCommentRefusedCode, precondition.reason)
	}
	if err != nil {
		return err
	}
	number := view.approved.IssueNumber
	if intent.PreDispatch == nil {
		existing, err := d.forge.listConversationComments(ctx, target.repo, number)
		if err != nil {
			return err
		}
		var ids []int64
		for _, c := range existing {
			if c.AuthorID == target.bot.BotUserID {
				ids = append(ids, c.ID)
			}
		}
		if err := d.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			intent, err = tx.RecordIssueCommentPreDispatch(
				ctx, comment.instanceID, ids, target.bot.BotUserID, d.now())
			return err
		}); err != nil {
			return err
		}
	}
	if refusal, err := d.recheckWorkflows(ctx, view, target); err != nil || refusal != "" {
		if refusal != "" {
			return refusePrecondition(issueCommentRefusedCode, refusal)
		}
		return err
	}
	request, err := d.forge.newReviewReplyRequest(ctx, target.repo, number, 0, view.approved.Body.Text)
	if err != nil {
		return err
	}
	target.bot, err = d.identity.Resolve(ctx, target.repo.path())
	if err != nil {
		return err
	}
	if fault := commentIdentityFault(intent.PreDispatch, target.bot); fault != "" {
		return refusePrecondition(issueCommentRefusedCode, fault)
	}
	if err := d.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if capped, err = runCapReason(ctx, &tx.ReadTx, view.approved.Handle, comment.instanceID,
			view.caps.MaxPerRun); err != nil || capped != "" {
			return err
		}
		intent, err = tx.StartIssueCommentAttempt(ctx, comment.instanceID, d.now())
		return err
	}); err != nil {
		return err
	}
	if capped != "" {
		return refusePrecondition(issueCommentCappedCode, capped)
	}
	result, sendErr := d.forge.sendReviewReply(request, target.repo, number, 0)
	class := classifyForgeCreate(result.Status, result.Header, result.Comment != nil, sendErr)
	if class == domain.FollowUpFilingResponseSuccess && !admitsComment(*result.Comment, target.bot, intent) {
		class = domain.FollowUpFilingResponseUnproven
	}
	switch class {
	case domain.FollowUpFilingResponseSuccess:
		return d.recordPosted(ctx, comment, view, result.Comment.ID, func(tx *store.InternalTx) error {
			_, err := tx.LedgerIssueCommentSuccess(ctx, comment.instanceID, result.Comment.ID, d.now())
			return err
		})
	case domain.FollowUpFilingResponseDefiniteRejection:
		return d.refuse(ctx, comment, domain.FollowUpFilingRefusalDefiniteRejection, issueCommentRefusedCode,
			fmt.Sprintf("GitHub rejected the comment request (HTTP %d)", result.Status), &class)
	case domain.FollowUpFilingResponseTransientRejection:
		if len(intent.Attempts) >= followUpFilingAttemptBound {
			return d.refuse(ctx, comment, domain.FollowUpFilingRefusalRetryBoundSpent, issueCommentRefusedCode,
				commentRetryBoundSpentReason, &class)
		}
		return d.recordResponse(ctx, comment.instanceID, class)
	case domain.FollowUpFilingResponseUnproven:
		return d.recordResponse(ctx, comment.instanceID, class)
	}
	return fmt.Errorf("attempt response class %q is not registered", class)
}

func (d *IssueCommentDispatcher) recheckWorkflows(
	ctx context.Context, view commentView, target commentTarget,
) (string, error) {
	var profile domain.AutomationTrustProfile
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.LatestTrustProfile(ctx, view.approved.Repo)
		return err
	}); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "the repository's latest trust profile does not read", nil
	}
	if err := profile.Validate(); err != nil {
		return "the repository's latest trust profile does not validate", nil
	}
	if profile.RepositoryID != view.approved.RepositoryID {
		return "the repository's latest trust profile names another repository", nil
	}
	err := RecheckIssueCommentWorkflows(ctx, d.auditor, profile, target.defaultBranch)
	if errors.Is(err, domain.ErrIssueCommentWorkflowsNotApproved) {
		return fmt.Sprintf(
			"the issue_comment workflows on %s are no longer the set the repository's trust profile accepted",
			target.defaultBranch), nil
	}
	return "", err
}

func (d *IssueCommentDispatcher) recordResponse(
	ctx context.Context, id domain.ProposalInstanceID, class domain.FollowUpFilingResponseClass,
) error {
	return d.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordIssueCommentResponse(ctx, id, class, d.now())
		return err
	})
}

func (d *IssueCommentDispatcher) settle(ctx context.Context, comment approvedComment, view commentView, since time.Time) error {
	intent := *view.intent
	if intent.PreDispatch == nil {
		return d.recordAmbiguous(ctx, comment, view, "its ledger entry records no pre-dispatch set")
	}
	var issueAmbiguous bool
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		issueAmbiguous, err = tx.IssueCommentIssueAmbiguous(ctx, intent.RepositoryID, intent.IssueNumber)
		return err
	}); err != nil {
		return err
	}
	if issueAmbiguous {
		return d.recordAmbiguous(ctx, comment, view,
			"an earlier comment on the issue is ambiguous, so no comment there can be confirmed as this one")
	}
	if view.capsErr != nil {
		return view.capsErr
	}
	if d.now().Before(since.Add(view.caps.SettleInterval)) {
		return nil
	}
	target, err := d.resolveTarget(ctx, view)
	var candidates []int64
	if err == nil {
		if fault := commentIdentityFault(intent.PreDispatch, target.bot); fault != "" {
			d.failures.listingSettled(comment.instanceID)
			return d.recordAmbiguous(ctx, comment, view, fault)
		}
		candidates, err = d.candidates(ctx, intent, target)
	}
	if err != nil {
		if refusedForMissingCoverage(err) ||
			d.failures.listingFailed(comment.instanceID) < followUpFilingListingBound {
			return err
		}
		d.failures.listingSettled(comment.instanceID)
		return d.recordAmbiguous(ctx, comment, view, fmt.Sprintf(
			"the listing of the issue's comments could not complete in %d tries", followUpFilingListingBound))
	}
	d.failures.listingSettled(comment.instanceID)
	if len(candidates) != 1 {
		return d.recordAmbiguous(ctx, comment, view, fmt.Sprintf(
			"%d comments could be the one this proposal posted", len(candidates)))
	}
	err = d.recordPosted(ctx, comment, view, candidates[0], func(tx *store.InternalTx) error {
		_, err := tx.AdoptIssueCommentCandidate(ctx, comment.instanceID, candidates[0], d.now())
		return err
	})
	if errors.Is(err, domain.ErrIssueCommentAdoptionRefused) || errors.Is(err, domain.ErrIssueCommentLedgered) {
		return d.recordAmbiguous(ctx, comment, view, "the ledger refused the only comment that could be this one")
	}
	return err
}

func (d *IssueCommentDispatcher) candidates(
	ctx context.Context, intent domain.IssueCommentIntent, target commentTarget,
) ([]int64, error) {
	listed, err := d.forge.listConversationComments(ctx, target.repo, intent.IssueNumber)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(listed, func(a, b replyComment) int { return cmp.Compare(a.ID, b.ID) })
	listed = slices.CompactFunc(listed, func(a, b replyComment) bool { return a.ID == b.ID })
	var ids []int64
	err = d.store.Read(ctx, func(tx *store.ReadTx) error {
		for _, c := range listed {
			if !admitsComment(c, target.bot, intent) {
				continue
			}
			posted, err := tx.PostedIssueComment(ctx, intent.RepositoryID, c.ID)
			if err != nil {
				return err
			}
			if posted == nil {
				ids = append(ids, c.ID)
			}
		}
		return nil
	})
	return ids, err
}

func (d *IssueCommentDispatcher) recordPosted(
	ctx context.Context, comment approvedComment, view commentView, commentID int64,
	ledger func(tx *store.InternalTx) error,
) error {
	if !view.approved.ByPolicy {
		return d.store.WriteInternal(ctx, ledger)
	}
	return d.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := ledger(&tx.InternalTx); err != nil {
			return err
		}
		return d.notices.observe(ctx, tx, comment.filingRef, issueCommentPostedCode, fmt.Sprintf(
			"Freeside posted a comment on %s#%d without asking, because gates.issue_comment is off for its run: https://github.com/%s/issues/%d#issuecomment-%d (proposal instance %s).",
			view.approved.Repo, view.approved.IssueNumber,
			view.approved.Repo, view.approved.IssueNumber, commentID, comment.instanceID))
	})
}

func (d *IssueCommentDispatcher) refuse(
	ctx context.Context, comment approvedComment, reason domain.FollowUpFilingRefusalReason,
	code, why string, response *domain.FollowUpFilingResponseClass,
) error {
	return d.store.Write(ctx, func(tx *store.WriteTx) error {
		if response != nil {
			if _, err := tx.RecordIssueCommentResponse(ctx, comment.instanceID, *response, d.now()); err != nil {
				return err
			}
		}
		if _, err := tx.RefuseIssueComment(ctx, comment.instanceID, reason, d.now()); err != nil {
			return err
		}
		return d.notices.put(ctx, tx, comment.filingRef, code, fmt.Sprintf(
			"Issue comment for proposal instance %s was not posted: %s. No comment was posted, and this proposal will not be retried.",
			comment.instanceID, why))
	})
}

func (d *IssueCommentDispatcher) recordAmbiguous(ctx context.Context, comment approvedComment, view commentView, why string) error {
	return d.store.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.RecordIssueCommentAmbiguous(ctx, comment.instanceID, d.now()); err != nil {
			return err
		}
		return d.notices.put(ctx, tx, comment.filingRef, issueCommentAmbiguousCode, fmt.Sprintf(
			"Issue comment for proposal instance %s on %s#%d is ambiguous: %s. The comment request may have committed, so no comment is recorded for this proposal and it will not be retried. Later comments on this issue record a comment only from a confirmed create response.",
			comment.instanceID, view.approved.Repo, view.approved.IssueNumber, why))
	})
}

func (d *IssueCommentDispatcher) reportUnreadable(ctx context.Context, ref filingRef, cause error) error {
	failed := fmt.Errorf("%w: %q: %w", errIssueCommentUnreadable, ref.instanceID, cause)
	if ref.projectID == "" {
		return failed
	}
	d.notices.hold(ref.instanceID, issueCommentUnreadableCode)
	err := d.store.Write(ctx, func(tx *store.WriteTx) error {
		return d.notices.put(ctx, tx, ref, issueCommentUnreadableCode, fmt.Sprintf(
			"Issue comment for proposal instance %s is stopped: its stored proposal, approval, or ledger rows no longer pass validation, so nothing more is sent to GitHub for it. If a comment request had already been sent, its outcome is not recorded and the comment may exist; check the issue before posting it by hand. If it had begun posting, later comments on the same issue wait until its rows are repaired.",
			ref.instanceID))
	})
	return errors.Join(failed, err)
}
