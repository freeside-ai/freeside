package engine

import (
	"context"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type followUpFilingDrafts map[domain.FindingID]inference.FollowUpFilingDraft

func (w *productionPublicationWorkflow) prepareFollowUpFilings(
	ctx context.Context,
	projectID domain.ProjectID,
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
	kind domain.FollowUpSourceKind,
) (followUpFilingDrafts, error) {
	if err := w.searchFollowUpDuplicates(ctx, projectID, artifact, routes, kind); err != nil {
		return nil, err
	}
	return w.authorFollowUpFilings(ctx, projectID, artifact, routes, kind)
}

type unauthoredFollowUpFiling struct {
	findingID domain.FindingID
	input     inference.FollowUpFilingAuthorInput
}

func (w *productionPublicationWorkflow) authorFollowUpFilings(
	ctx context.Context,
	projectID domain.ProjectID,
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
	kind domain.FollowUpSourceKind,
) (followUpFilingDrafts, error) {
	entries := followUpFilingEntries(artifact, routes, kind)
	if len(entries) == 0 || w.inference == nil || !w.inference.SupportsSite(inference.FollowUpFilingAuthorSiteID) {
		return nil, nil
	}
	var work []unauthoredFollowUpFiling
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		work, err = readFollowUpFilingAuthorWork(ctx, tx, artifact, entries)
		return err
	}); err != nil {
		return nil, err
	}
	drafts := make(followUpFilingDrafts, len(work))
	for _, pending := range work {
		if err := w.claimProviderDispatch(ctx, artifact.RunID); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			break
		}
		draft, err := w.inference.AuthorFollowUpFiling(ctx, string(projectID), string(artifact.RunID), pending.input)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			continue
		}
		drafts[pending.findingID] = draft
	}
	return drafts, nil
}

func readFollowUpFilingAuthorWork(
	ctx context.Context,
	tx *store.ReadTx,
	artifact domain.FindingAdjudication,
	entries []followUpFilingEntry,
) ([]unauthoredFollowUpFiling, error) {
	plan, err := planFollowUpFilings(ctx, tx, artifact, entries)
	if _, refused := followUpFilingRefusalClass(err); refused {
		return nil, nil
	}
	if err != nil || len(plan.pending) == 0 {
		return nil, err
	}
	searched, _, err := splitSearchedFollowUps(ctx, tx, artifact, plan.pending)
	if err != nil {
		return nil, err
	}
	work := make([]unauthoredFollowUpFiling, 0, len(searched))
	for _, candidate := range searched {
		finding, err := tx.GetFinding(ctx, candidate.entry.FindingID)
		if err != nil {
			return nil, err
		}
		text, err := duplicateSearchFindingText(finding, candidate.entry)
		if err != nil {
			return nil, err
		}
		work = append(work, unauthoredFollowUpFiling{
			findingID: candidate.entry.FindingID,
			input: inference.FollowUpFilingAuthorInput{
				RunID: artifact.RunID, Repository: plan.target.Repo,
				Finding: text, DeclaredPaths: plan.declaredPaths,
			},
		})
	}
	return work, nil
}
