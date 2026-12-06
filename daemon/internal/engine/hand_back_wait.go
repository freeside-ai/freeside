package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type HandBackWait struct {
	Repo       string
	PRNumber   int
	HeadSHA    string
	Commenters []string
	Answered   bool
}

func HandBackCommentGap(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, head string,
) (*HandBackWait, error) {
	if head == "" {
		return nil, nil
	}
	published, err := tx.PublishedProductionReadyItemID(ctx, runID)
	if err != nil {
		return nil, err
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, published)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pull, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if pull.State != domain.PullRequestOpen || pull.Merged || pull.HeadSHA != head || pull.BaseRef != binding.BaseRef {
		return nil, nil
	}
	if err := tx.RequireIncompletePublication(ctx, runID); err != nil {
		if errors.Is(err, store.ErrPublicationCompleted) {
			return nil, nil
		}
		return nil, err
	}
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil {
		return nil, err
	}
	taskKey := productionPublicationTaskKey(runID)
	answered := make(map[domain.FindingID]bool)
	var adoptedItems []domain.ItemID
	for _, sealed := range chain {
		taskKey = sealed.TaskKey()
		if sealed.ExternalFindingID != "" {
			answered[sealed.ExternalFindingID] = true
		}
		if sealed.HandsBack() && sealed.Reentry != nil && sealed.Reentry.HeadSHA == head {
			adoptedItems = []domain.ItemID{sealed.ReadyItemID()}
		} else if len(adoptedItems) > 0 {
			adoptedItems = append(adoptedItems, sealed.ReadyItemID())
		}
	}
	dispositions, err := tx.ListExternalFindingDispositions(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, disposition := range dispositions {
		answered[disposition.FindingID] = true
	}
	findings, err := tx.ListExternalFindings(ctx, runID)
	if err != nil {
		return nil, err
	}
	var (
		commenters  []string
		anyAnswered bool
	)
	for _, finding := range findings {
		if finding.External == nil || finding.External.HeadSHA != head || !finding.External.OnConversationThread() {
			continue
		}
		if answered[finding.ID] {
			anyAnswered = true
			continue
		}
		_, err := tx.GetAdmittedExternalFinding(ctx, finding.ID)
		if errors.Is(err, domain.ErrExternalReviewNotAdmitted) {
			commenters = append(commenters, finding.External.ReviewerLogin)
			continue
		}
		if err != nil {
			return nil, err
		}
		return nil, nil
	}
	owner, err := tx.GetOutbox(ctx, taskKey)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && !owner.Dispatched() {
		return nil, nil
	}
	if len(adoptedItems) > 0 {
		madeReady := false
		for _, id := range adoptedItems {
			item, err := tx.GetAttentionItem(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if item.Type == domain.AttentionReadyForFinalReview {
				madeReady = true
				break
			}
		}
		if !madeReady {
			return nil, nil
		}
	}
	ready, earned, err := tx.HandBackReadyBinding(ctx, runID)
	if err != nil {
		return nil, err
	}
	if earned && ready.HeadSHA == head {
		_, err := tx.GetOutbox(ctx, publish.HandBackLabelRemovalKey(ready.ItemID))
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(commenters)
	return &HandBackWait{
		Repo: binding.Repo, PRNumber: binding.PRNumber, HeadSHA: head,
		Commenters: slices.Compact(commenters), Answered: anyAnswered,
	}, nil
}
