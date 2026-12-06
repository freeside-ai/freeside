package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *WriteTx) PutExternalFinding(ctx context.Context, finding domain.Finding) error {
	if finding.External == nil {
		return fmt.Errorf("put external finding %q: no external provenance: %w",
			finding.ID, domain.ErrExternalFindingInconsistent)
	}
	if err := tx.ensureFindingNotRoutedLinked(ctx, finding.ID); err != nil {
		return fmt.Errorf("put external finding %q routed link: %w", finding.ID, err)
	}
	if err := tx.ensureFindingNotShadowLinked(ctx, finding.ID); err != nil {
		return fmt.Errorf("put external finding %q shadow link: %w", finding.ID, err)
	}
	return tx.putFinding(ctx, finding)
}

func (tx *ReadTx) GetAdmittedExternalFinding(ctx context.Context, id domain.FindingID) (domain.Finding, error) {
	finding, err := tx.GetFinding(ctx, id)
	if err != nil {
		return domain.Finding{}, err
	}
	if finding.External == nil {
		return domain.Finding{}, fmt.Errorf("get admitted external finding %q: no external provenance: %w",
			id, domain.ErrExternalFindingInconsistent)
	}
	itemID, err := tx.PublishedProductionReadyItemID(ctx, finding.RunID)
	if err != nil {
		return domain.Finding{}, fmt.Errorf("get admitted external finding %q: %w", id, err)
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if err != nil || binding.RunID != finding.RunID {
		return domain.Finding{}, fmt.Errorf("get admitted external finding %q: %w",
			id, errors.Join(err, domain.ErrParentKeyMismatch))
	}
	profile, err := tx.LatestTrustProfile(ctx, binding.Repo)
	if errors.Is(err, ErrNotFound) {
		err = errors.Join(err, domain.ErrExternalReviewNotAdmitted)
	}
	if err != nil {
		return domain.Finding{}, fmt.Errorf("get admitted external finding %q: %w", id, err)
	}
	if err := externalFindingAdmittedBy(finding, profile, binding); err != nil {
		return domain.Finding{}, fmt.Errorf("get admitted external finding %q: %w", id, err)
	}
	return finding, nil
}

func externalFindingAdmittedBy(
	finding domain.Finding, profile domain.AutomationTrustProfile, binding domain.ReadyItemPRBinding,
) error {
	p := finding.External
	if p == nil {
		return domain.ErrExternalFindingInconsistent
	}
	if profile.Repo != binding.Repo || profile.RepositoryID != binding.RepositoryID {
		return fmt.Errorf("trust profile %s is not for repository %s (%d): %w",
			profile.ProfileDigest, binding.Repo, binding.RepositoryID, domain.ErrExternalReviewNotAdmitted)
	}
	authority, ok := profile.ExternalReviewAuthorityFor(p.Forge, p.ReviewerAccountID, p.ReviewerLogin)
	if !ok || authority != domain.ExternalReviewDriveRound {
		return fmt.Errorf("reviewer %s:%d %q under trust profile %s: %w",
			p.Forge, p.ReviewerAccountID, p.ReviewerLogin, profile.ProfileDigest, domain.ErrExternalReviewNotAdmitted)
	}
	return nil
}

func (tx *ReadTx) ListExternalFindings(ctx context.Context, runID domain.RunID) ([]domain.Finding, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT id, body FROM findings WHERE run_id = ? ORDER BY id`, runID)
	if err != nil {
		return nil, fmt.Errorf("list external findings %q: %w", runID, err)
	}
	var out []domain.Finding
	for rows.Next() {
		var (
			id   string
			body []byte
		)
		if err := rows.Scan(&id, &body); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list external findings %q: %w", runID, err)
		}
		finding, err := decode[domain.Finding](body)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list external findings %q row %q: %w", runID, id, err)
		}
		if finding.ID != domain.FindingID(id) || finding.RunID != runID {
			_ = rows.Close()
			return nil, fmt.Errorf("list external findings %q row %q: %w", runID, id, errRowInconsistent)
		}
		if finding.External != nil {
			out = append(out, finding)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list external findings %q: %w", runID, err)
	}
	slices.SortStableFunc(out, func(a, b domain.Finding) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	return out, nil
}

func (tx *ReadTx) ExternalReviewCycleFindings(
	ctx context.Context, runID domain.RunID, publication domain.InvocationID,
) ([]domain.Finding, error) {
	successor, err := tx.GetPublicationSuccessor(ctx, runID, publication)
	if err != nil {
		return nil, fmt.Errorf("external review cycle findings %q: %w", publication, err)
	}
	admission, err := tx.externalReviewCycleAdmission(ctx, successor)
	if err != nil {
		return nil, fmt.Errorf("external review cycle findings %q: %w", publication, err)
	}
	all, err := tx.ListExternalFindings(ctx, runID)
	if err != nil {
		return nil, err
	}
	var (
		out   []domain.Finding
		named bool
	)
	for _, finding := range all {
		if admission.admits(finding) != nil {
			continue
		}
		named = named || finding.ID == successor.ExternalFindingID
		out = append(out, finding)
	}
	if !named {
		return nil, fmt.Errorf("external review cycle findings %q: triggering finding %q is not among them: %w",
			publication, successor.ExternalFindingID, domain.ErrParentKeyMismatch)
	}
	return out, nil
}

type externalReviewCycleAdmission struct {
	authority domain.PublicationSuccessor
	ready     domain.ReadyItemPRBinding
	profile   domain.AutomationTrustProfile
}

func (tx *ReadTx) externalReviewCycleAdmission(
	ctx context.Context, authority domain.PublicationSuccessor,
) (externalReviewCycleAdmission, error) {
	none := externalReviewCycleAdmission{}
	if !authority.AnswersExternalFindings() || authority.Reentry == nil {
		return none, fmt.Errorf("not an external review cycle: %w", domain.ErrParentKeyMismatch)
	}
	ready, err := tx.publishedReadyAtOrBefore(ctx, authority.RunID, authority.PredecessorItemID)
	if err != nil || ready.RunID != authority.RunID {
		return none, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	profile, err := tx.GetTrustProfile(ctx, authority.AdmittingProfileDigest)
	if err != nil {
		return none, errors.Join(err, domain.ErrExternalReviewNotAdmitted)
	}
	return externalReviewCycleAdmission{authority: authority, ready: ready, profile: profile}, nil
}

func (a externalReviewCycleAdmission) admits(finding domain.Finding) error {
	if finding.External == nil {
		return domain.ErrExternalFindingInconsistent
	}
	if finding.RunID != a.authority.RunID || finding.External.HeadSHA != a.authority.Reentry.HeadSHA {
		return domain.ErrParentKeyMismatch
	}
	return externalFindingAdmittedBy(finding, a.profile, a.ready)
}

func externalReviewAuthorityForRound(
	chain []domain.PublicationSuccessor, round int,
) (domain.PublicationSuccessor, bool, error) {
	var (
		authority domain.PublicationSuccessor
		found     bool
	)
	for _, successor := range chain {
		if !successor.AnswersExternalFindings() || successor.ReviewRound != round {
			continue
		}
		if found {
			return domain.PublicationSuccessor{}, false, domain.ErrParentKeyMismatch
		}
		authority, found = successor, true
	}
	return authority, found, nil
}

func (tx *ReadTx) externalReviewCycleForRound(
	ctx context.Context, record domain.ReviewRecord,
) (domain.PublicationSuccessor, bool, error) {
	none := domain.PublicationSuccessor{}
	var chain []domain.PublicationSuccessor
	if publicationReadActive(ctx) {
		sealed, err := tx.dispatchedPublicationSuccessors(ctx, record.RunID)
		if err != nil {
			return none, false, err
		}
		if chain, err = linkPublicationSuccessors(record.RunID, sealed); err != nil {
			return none, false, err
		}
	} else {
		var err error
		if chain, err = tx.PublicationSuccessorChain(ctx, record.RunID); err != nil {
			return none, false, err
		}
	}
	sealedAuthority, found, err := externalReviewAuthorityForRound(chain, record.Round)
	if err != nil || !found {
		return none, false, err
	}
	authority, err := tx.GetPublicationSuccessor(ctx, record.RunID, sealedAuthority.PublicationID())
	if err != nil || !reflect.DeepEqual(authority, sealedAuthority) {
		return none, false, errors.Join(err, domain.ErrParentKeyMismatch)
	}
	if authority.Reentry == nil || record.BaseSHA != authority.Reentry.BaseSHA ||
		record.HeadSHA != authority.Reentry.HeadSHA {
		return none, false, domain.ErrParentKeyMismatch
	}
	return authority, true, nil
}
