package engine

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const followUpFilingDuplicateSearchUnavailable = "duplicate_search_unavailable"

type duplicateSearchFinding struct {
	Message   string                  `json:"message,omitempty"`
	Location  *domain.FindingLocation `json:"location,omitempty"`
	External  *quotedExternalFinding  `json:"external_finding,omitempty"`
	Rationale string                  `json:"rationale"`
}

type unsearchedFollowUpFiling struct {
	entry   followUpFilingEntry
	finding string
}

type duplicateSearchWork struct {
	target     domain.FollowUpFilingTarget
	boundIssue int
	unsearched []unsearchedFollowUpFiling
}

func (w *productionPublicationWorkflow) searchFollowUpDuplicates(
	ctx context.Context,
	projectID domain.ProjectID,
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
	kind domain.FollowUpSourceKind,
) error {
	entries := followUpFilingEntries(artifact, routes, kind)
	if len(entries) == 0 {
		return nil
	}
	var work duplicateSearchWork
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		work, err = readDuplicateSearchWork(ctx, tx, artifact, entries)
		return err
	}); err != nil || len(work.unsearched) == 0 {
		return err
	}
	unavailable := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return w.store.Write(ctx, func(tx *store.WriteTx) error {
			return w.recordFollowUpFilingRefused(ctx, tx, projectID, artifact.RunID,
				followUpFilingDuplicateSearchUnavailable)
		})
	}
	if w.openIssues == nil {
		return unavailable()
	}
	listing, err := w.openIssues.ListOpenIssues(ctx, work.target.Repo, work.target.RepositoryID,
		work.boundIssue, domain.MaxDuplicateSearchCandidates)
	if err != nil {
		return unavailable()
	}
	recorded := make([]domain.DuplicateSearchCandidate, 0, len(listing.Issues))
	shown := make([]inference.DuplicateSearchCandidate, 0, len(listing.Issues))
	for index, issue := range listing.Issues {
		handle := domain.DuplicateSearchHandle(index + 1)
		recorded = append(recorded, domain.DuplicateSearchCandidate{Handle: handle, Number: issue.Number, Title: issue.Title})
		shown = append(shown, inference.DuplicateSearchCandidate{Handle: handle, Title: issue.Title, BodyExcerpt: issue.BodyExcerpt})
	}
	if len(shown) > 0 && (w.inference == nil || !w.inference.SupportsSite(inference.DuplicateSearchSiteID)) {
		return unavailable()
	}
	for _, pending := range work.unsearched {
		input := domain.DuplicateSearchInput{
			RunID: artifact.RunID, AdjudicationDigest: artifact.Digest,
			FindingID: pending.entry.entry.FindingID, Kind: kind,
			Repository: domain.FollowUpFilingRepository{
				Repo: work.target.Repo, RepositoryID: work.target.RepositoryID,
			},
			CandidateLimit: domain.MaxDuplicateSearchCandidates, Truncated: listing.Truncated,
			Candidates: recorded,
		}
		if len(shown) > 0 {
			if err := w.claimProviderDispatch(ctx, artifact.RunID); err != nil {
				return err
			}
			answer, err := w.inference.SearchDuplicates(ctx, string(projectID), string(artifact.RunID),
				inference.DuplicateSearchInput{RunID: artifact.RunID, Finding: pending.finding, Candidates: shown})
			if err != nil {
				return unavailable()
			}
			input.DuplicateOf, input.Confidence, input.Reason = answer.DuplicateOf, answer.Confidence, answer.Reason
		}
		input.CreatedAt = w.attentionCreatedAt()
		search, err := domain.NewDuplicateSearch(input)
		if err != nil {
			return err
		}
		if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.PutDuplicateSearch(ctx, search)
		}); err != nil {
			return err
		}
	}
	return nil
}

func readDuplicateSearchWork(
	ctx context.Context,
	tx *store.ReadTx,
	artifact domain.FindingAdjudication,
	entries []followUpFilingEntry,
) (duplicateSearchWork, error) {
	plan, err := planFollowUpFilings(ctx, tx, artifact, entries)
	if _, refused := followUpFilingRefusalClass(err); refused {
		return duplicateSearchWork{}, nil
	}
	if err != nil || len(plan.pending) == 0 {
		return duplicateSearchWork{}, err
	}
	_, err = tx.GetAttentionItem(ctx, followUpFilingRefusedItemID(artifact.RunID))
	if err == nil {
		return duplicateSearchWork{}, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return duplicateSearchWork{}, err
	}
	work := duplicateSearchWork{target: plan.target, boundIssue: plan.boundIssue}
	for _, candidate := range plan.pending {
		_, err := tx.GetDuplicateSearch(ctx, artifact.Digest, candidate.entry.FindingID)
		if err == nil {
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return duplicateSearchWork{}, err
		}
		finding, err := tx.GetFinding(ctx, candidate.entry.FindingID)
		if err != nil {
			return duplicateSearchWork{}, err
		}
		text, err := duplicateSearchFindingText(finding, candidate.entry)
		if err != nil {
			return duplicateSearchWork{}, err
		}
		work.unsearched = append(work.unsearched, unsearchedFollowUpFiling{entry: candidate, finding: text})
	}
	return work, nil
}

func duplicateSearchFindingText(finding domain.Finding, entry domain.FindingAdjudicationEntry) (string, error) {
	view := duplicateSearchFinding{Rationale: entry.Rationale}
	if finding.External != nil {
		quoted, err := quoteExternalFinding(finding)
		if err != nil {
			return "", err
		}
		view.External = &quoted
	} else {
		view.Message, view.Location = finding.Message, finding.Location
	}
	body, err := json.Marshal(view)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type duplicateFollowUpEntry struct {
	followUpFilingEntry
	search domain.DuplicateSearch
}

func splitSearchedFollowUps(
	ctx context.Context,
	tx *store.ReadTx,
	artifact domain.FindingAdjudication,
	pending []followUpFilingEntry,
) (fresh []followUpFilingEntry, duplicates []duplicateFollowUpEntry, err error) {
	for _, candidate := range pending {
		search, err := tx.GetDuplicateSearch(ctx, artifact.Digest, candidate.entry.FindingID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if search.IsNew() {
			fresh = append(fresh, candidate)
		} else {
			duplicates = append(duplicates, duplicateFollowUpEntry{candidate, search})
		}
	}
	return fresh, duplicates, nil
}
