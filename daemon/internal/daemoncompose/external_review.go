package daemoncompose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	externalReviewApprovedState  = "APPROVED"
	externalReviewDismissedState = "DISMISSED"
)

type appBotIdentitySource interface {
	Resolve(ctx context.Context, repo string) (publish.AppBotIdentity, error)
}

func (r ActiveResourceReconciler) conversationBotUserID(
	ctx context.Context, repo string, obs publish.PullReviewObservation,
) (int64, error) {
	if len(obs.ConversationComments) == 0 || r.appBotIdentity == nil {
		return 0, nil
	}
	identity, err := r.appBotIdentity.Resolve(ctx, repo)
	if err != nil {
		return 0, fmt.Errorf("resolve App bot identity: %w", err)
	}
	if identity.BotUserID <= 0 {
		return 0, errors.New("resolve App bot identity: no bot account")
	}
	return identity.BotUserID, nil
}

func buildExternalFindings(
	obs publish.PullReviewObservation, binding domain.ReadyItemPRBinding, conversationHead string, botUserID int64,
) (findings []domain.Finding, skipped []error) {
	seen := map[domain.FindingID]bool{}
	add := func(what string, id int64, in domain.ExternalFindingInput) bool {
		in.RunID = binding.RunID
		in.Forge = domain.ExternalReviewForgeGitHub
		in.Severity = domain.FindingSeverity(nativeReviewBadge(in.RawText))
		in.Message = in.RawText
		finding, err := domain.NewExternalFinding(in)
		if err != nil {
			skipped = append(skipped, fmt.Errorf("skip %s %d on %s#%d: %w",
				what, id, binding.Repo, binding.PRNumber, err))
			return false
		}
		if seen[finding.ID] {
			return true
		}
		seen[finding.ID] = true
		findings = append(findings, finding)
		return true
	}
	commentedReviews := map[int64]bool{}
	comments := slices.Clone(obs.Comments)
	slices.SortFunc(comments, func(a, b publish.PullReviewComment) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	for _, c := range comments {
		if strings.TrimSpace(c.Body) == "" {
			continue
		}
		root := c.ID
		if c.InReplyToID != 0 {
			root = c.InReplyToID
		}
		startLine := c.OriginalStartLine
		if startLine > c.OriginalLine {
			startLine = 0
		}
		if add("review comment", c.ID, domain.ExternalFindingInput{
			ReviewerAccountID: c.AuthorID, ReviewerLogin: c.AuthorLogin,
			ThreadID: publish.ExternalReviewCommentThreadID(root), HeadSHA: c.OriginalCommitID,
			Location: reviewCommentLocation(c.Path, startLine, c.OriginalLine),
			RawText:  c.Body, CreatedAt: c.CreatedAt.UTC(),
		}) {
			commentedReviews[c.ReviewID] = true
		}
	}
	reviews := slices.Clone(obs.Reviews)
	slices.SortFunc(reviews, func(a, b publish.PullReview) int {
		return cmp.Or(a.SubmittedAt.Compare(b.SubmittedAt), cmp.Compare(a.ID, b.ID))
	})
	for _, rv := range reviews {
		if commentedReviews[rv.ID] || rv.State == externalReviewApprovedState || rv.State == externalReviewDismissedState ||
			strings.TrimSpace(rv.Body) == "" {
			continue
		}
		add("review", rv.ID, domain.ExternalFindingInput{
			ReviewerAccountID: rv.AuthorID, ReviewerLogin: rv.AuthorLogin,
			ThreadID: publish.ExternalReviewThreadID(rv.ID), HeadSHA: rv.CommitID,
			RawText: rv.Body, CreatedAt: rv.SubmittedAt.UTC(),
		})
	}
	if botUserID <= 0 {
		return findings, skipped
	}
	conversation := slices.Clone(obs.ConversationComments)
	slices.SortFunc(conversation, func(a, b publish.PullConversationComment) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	for _, c := range conversation {
		if c.AuthorID == botUserID || strings.TrimSpace(c.Body) == "" {
			continue
		}
		add("conversation comment", c.ID, domain.ExternalFindingInput{
			ReviewerAccountID: c.AuthorID, ReviewerLogin: c.AuthorLogin,
			ThreadID: publish.ExternalReviewConversationThreadID(c.ID), HeadSHA: conversationHead,
			RawText: c.Body, CreatedAt: c.CreatedAt.UTC(),
		})
	}
	return findings, skipped
}

func (r ActiveResourceReconciler) commitExternalFindings(
	ctx context.Context, observation activeResourceObservation,
) error {
	var fresh []domain.Finding
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		final, err := storedConversationThreads(ctx, tx, observation.binding.RunID)
		if err != nil {
			return err
		}
		for _, finding := range observation.externalFindings {
			if final[finding.External.ThreadID] {
				continue
			}
			_, err := tx.GetFinding(ctx, finding.ID)
			switch {
			case errors.Is(err, store.ErrNotFound):
				fresh = append(fresh, finding)
			case err != nil:
				return err
			}
		}
		return nil
	}); err != nil || len(fresh) == 0 {
		return err
	}
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		binding, err := tx.GetReadyItemPRBinding(ctx, observation.itemID)
		if err != nil {
			return err
		}
		if binding != observation.binding {
			return fmt.Errorf("ready resource binding changed during reconciliation: %w", store.ErrImmutableConflict)
		}
		for _, finding := range fresh {
			if err := tx.PutExternalFinding(ctx, finding); err != nil {
				return err
			}
		}
		return nil
	})
}

func storedConversationThreads(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (map[string]bool, error) {
	stored, err := tx.ListExternalFindings(ctx, runID)
	if err != nil {
		return nil, err
	}
	final := map[string]bool{}
	for _, finding := range stored {
		if publish.IsExternalReviewConversationThread(finding.External.ThreadID) {
			final[finding.External.ThreadID] = true
		}
	}
	return final, nil
}
