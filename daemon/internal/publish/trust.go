package publish

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type CurrentTrust struct {
	Profile *domain.AutomationTrustProfile
	Audit   *domain.WorkflowAudit
}

type TrustSource interface {
	CurrentTrust(ctx context.Context, repo string) (CurrentTrust, error)
}

type TrustProfileSource interface {
	TrustProfile(ctx context.Context, repo string, digest domain.Digest) (domain.AutomationTrustProfile, bool, error)
}

type ReviewedAuditEvidenceSource interface {
	ReviewedWorkflowAuditEvidence(ctx context.Context, repo string, digest domain.Digest) (domain.WorkflowAuditEvidence, bool, error)
}

type ReviewAdoptionSource interface {
	ReviewConfigurationAdoption(ctx context.Context, runID domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error)
}

type StoreTrustSource struct {
	store *store.Store
}

func NewStoreTrustSource(s *store.Store) (*StoreTrustSource, error) {
	if s == nil {
		return nil, errors.New("trust source: nil store")
	}
	return &StoreTrustSource{store: s}, nil
}

func (t *StoreTrustSource) TrustProfile(
	ctx context.Context, repo string, digest domain.Digest,
) (domain.AutomationTrustProfile, bool, error) {
	var profile domain.AutomationTrustProfile
	err := t.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.GetTrustProfile(ctx, digest)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		return domain.AutomationTrustProfile{}, false, nil
	case err != nil:
		return domain.AutomationTrustProfile{}, false, fmt.Errorf("trust profile %s: %w", digest, err)
	case profile.Repo != repo:
		return domain.AutomationTrustProfile{}, false, nil
	}
	return profile, true, nil
}

func (t *StoreTrustSource) ReviewedWorkflowAuditEvidence(
	ctx context.Context, repo string, digest domain.Digest,
) (domain.WorkflowAuditEvidence, bool, error) {
	var (
		evidence domain.WorkflowAuditEvidence
		found    bool
	)
	err := t.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		evidence, found, err = reviewedEvidenceInTx(ctx, tx, repo, digest)
		return err
	})
	return evidence, found, err
}

func reviewedEvidenceInTx(
	ctx context.Context, tx *store.ReadTx, repo string, digest domain.Digest,
) (domain.WorkflowAuditEvidence, bool, error) {
	evidence, err := tx.WorkflowAuditEvidence(ctx, repo, digest)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return domain.WorkflowAuditEvidence{}, false, nil
	case err != nil:
		return domain.WorkflowAuditEvidence{}, false, fmt.Errorf("reviewed workflow audit evidence %s: %w", digest, err)
	}
	return evidence, true, nil
}

func (t *StoreTrustSource) ReviewConfigurationAdoption(
	ctx context.Context, runID domain.RunID,
) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
	var (
		transition domain.ReviewConfigurationRecoveryTransition
		found      bool
	)
	err := t.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		transition, found, err = tx.LatestReviewConfigurationRecoveryTransition(ctx, runID)
		if errors.Is(err, domain.ErrReviewConfigRecoveryIneffective) {
			found = false
			return nil
		}
		return err
	})
	if err != nil || !found {
		return domain.ReviewConfigurationRecoveryTransition{}, false, err
	}
	return transition, true, nil
}

func (t *StoreTrustSource) CurrentTrust(ctx context.Context, repo string) (CurrentTrust, error) {
	var ct CurrentTrust
	err := t.store.Read(ctx, func(tx *store.ReadTx) error {
		profile, err := tx.LatestTrustProfile(ctx, repo)
		switch {
		case err == nil:
			ct.Profile = &profile
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		audits, err := tx.ListWorkflowAudits(ctx, repo)
		if err != nil {
			return err
		}
		if n := len(audits); n > 0 {
			a := audits[n-1].Audit
			ct.Audit = &a
		}
		return nil
	})
	if err != nil {
		return CurrentTrust{}, fmt.Errorf("current trust for %s: %w", repo, err)
	}
	return ct, nil
}
