package publish

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type storePublicationDecision struct {
	store *store.Store
}

func (d *storePublicationDecision) revalidateOutcomeRepair(
	ctx context.Context, c Candidate, audit domain.WorkflowAudit,
) error {
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		return requireTaskPublicationOpen(ctx, tx, c.RunID)
	}); err != nil {
		return err
	}
	if c.DispositionHistory == nil {
		return nil
	}
	return d.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := validateCurrentScopeDecision(ctx, tx, c); err != nil {
			return err
		}
		profile, err := tx.LatestTrustProfile(ctx, c.Repo)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no current trust profile for %s: %w", c.Repo, ErrTrustProfileDrift)
		}
		if err != nil {
			return fmt.Errorf("read current trust profile: %w", err)
		}
		if err := validateTrustCandidate(c, profile, audit,
			func(digest domain.Digest) (domain.AutomationTrustProfile, bool, error) {
				superseded, err := tx.GetTrustProfile(ctx, digest)
				switch {
				case errors.Is(err, store.ErrNotFound):
					return domain.AutomationTrustProfile{}, false, nil
				case err != nil:
					return domain.AutomationTrustProfile{}, false, err
				case superseded.Repo != c.Repo:
					return domain.AutomationTrustProfile{}, false, nil
				}
				return superseded, true, nil
			},
			func(runID domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
				transition, found, err := tx.LatestReviewConfigurationRecoveryTransition(ctx, runID)
				if errors.Is(err, domain.ErrReviewConfigRecoveryIneffective) {
					return domain.ReviewConfigurationRecoveryTransition{}, false, nil
				}
				if err != nil {
					return domain.ReviewConfigurationRecoveryTransition{}, false, err
				}
				return transition, found, nil
			},
			func(digest domain.Digest) (domain.WorkflowAuditEvidence, bool, error) {
				return reviewedEvidenceInTx(ctx, tx, c.Repo, digest)
			}); err != nil {
			return err
		}
		if c.AuthorizationID == nil {
			return fmt.Errorf("candidate carries no authorization binding: %w", ErrUnauthorizedPublication)
		}
		auth, err := tx.GetCandidateAuthorization(ctx, *c.AuthorizationID)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no authorization recorded under %s: %w", *c.AuthorizationID, ErrUnauthorizedPublication)
		}
		if err != nil {
			return fmt.Errorf("read candidate authorization: %w", err)
		}
		if err := validateAuthorizationCandidate(c, auth); err != nil {
			return err
		}
		if err := validateCurrentDispositionHistory(ctx, tx, d.store, c, profile, auth); err != nil {
			return err
		}
		return validatePersistedReadinessProofs(ctx, tx, *c.DispositionHistory)
	})
}

func (d *storePublicationDecision) prepare(
	ctx context.Context,
	c Candidate,
	identity Identity,
	audit domain.WorkflowAudit,
	key string,
	payload []byte,
	claim *Reservation,
	producingInvocationID *domain.InvocationID,
) ([]byte, bool, error) {
	var (
		prior       []byte
		recorded    bool
		decisionErr error
	)
	err := d.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := requireTaskPublicationOpen(ctx, &tx.ReadTx, c.RunID); err != nil {
			return err
		}
		if err := validateSuccessorCandidate(ctx, &tx.ReadTx, c, producingInvocationID); err != nil {
			return err
		}
		if err := validateCurrentScopeDecision(ctx, &tx.ReadTx, c); err != nil {
			return err
		}
		if err := validatePublicationScopeHistory(ctx, &tx.ReadTx, c, identity); err != nil {
			return err
		}
		if _, err := tx.RecordWorkflowAudit(ctx, audit); err != nil {
			return fmt.Errorf("record fresh workflow audit: %w", err)
		}
		profile, err := tx.LatestTrustProfile(ctx, c.Repo)
		if errors.Is(err, store.ErrNotFound) {
			decisionErr = fmt.Errorf("no current trust profile for %s: %w", c.Repo, ErrTrustProfileDrift)
			return nil
		}
		if err != nil {
			return fmt.Errorf("read current trust profile: %w", err)
		}
		if err := validateTrustCandidate(c, profile, audit,
			func(digest domain.Digest) (domain.AutomationTrustProfile, bool, error) {
				superseded, err := tx.GetTrustProfile(ctx, digest)
				switch {
				case errors.Is(err, store.ErrNotFound):
					return domain.AutomationTrustProfile{}, false, nil
				case err != nil:
					return domain.AutomationTrustProfile{}, false, err
				case superseded.Repo != c.Repo:
					return domain.AutomationTrustProfile{}, false, nil
				}
				return superseded, true, nil
			},
			func(runID domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
				transition, found, err := tx.LatestReviewConfigurationRecoveryTransition(ctx, runID)
				if errors.Is(err, domain.ErrReviewConfigRecoveryIneffective) {
					return domain.ReviewConfigurationRecoveryTransition{}, false, nil
				}
				if err != nil {
					return domain.ReviewConfigurationRecoveryTransition{}, false, err
				}
				return transition, found, nil
			},
			func(digest domain.Digest) (domain.WorkflowAuditEvidence, bool, error) {
				return reviewedEvidenceInTx(ctx, &tx.ReadTx, c.Repo, digest)
			}); err != nil {
			decisionErr = err
			return nil
		}
		if c.AuthorizationID == nil {
			decisionErr = fmt.Errorf("candidate carries no authorization binding: %w", ErrUnauthorizedPublication)
			return nil
		}
		auth, err := tx.GetCandidateAuthorization(ctx, *c.AuthorizationID)
		if errors.Is(err, store.ErrNotFound) {
			decisionErr = fmt.Errorf("no authorization recorded under %s: %w", *c.AuthorizationID, ErrUnauthorizedPublication)
			return nil
		}
		if err != nil {
			return fmt.Errorf("read candidate authorization: %w", err)
		}
		if err := validateAuthorizationCandidate(c, auth); err != nil {
			decisionErr = err
			return nil
		}
		if existing, err := tx.GetOutbox(ctx, key); err == nil {
			if existing.Kind == IntentKindPublication {
				if _, err := DecodeStoredIntent(existing); err != nil {
					return fmt.Errorf("decode existing publication intent: %w", err)
				}
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("read existing publication intent: %w", err)
		}
		if err := validateCurrentDispositionHistory(
			ctx, &tx.ReadTx, d.store, c, profile, auth,
		); err != nil {
			decisionErr = fmt.Errorf("validate disposition history at publication decision: %w", err)
			return nil
		}
		if c.DispositionHistory != nil {
			if err := validatePersistedReadinessProofs(ctx, &tx.ReadTx, *c.DispositionHistory); err != nil {
				decisionErr = fmt.Errorf("validate persisted readiness derivation: %w", err)
				return nil
			}
		}
		if producingInvocationID != nil {
			reservationState, err := validateExecutionCandidate(
				ctx, tx, c, claim, *producingInvocationID,
				profile.RepositoryID, auth.BaseSHA,
			)
			if err != nil {
				decisionErr = err
				return nil
			}
			if reservationState == invocationReserved {
				current, err := tx.CurrentPublicationSuccessor(ctx, c.RunID)
				if err != nil {
					return fmt.Errorf("read current publication successor: %w", err)
				}
				if c.Successor == nil && current != nil && current.MakesFirstPublication() &&
					current.PublicationID() != c.InvocationID {
					decisionErr = fmt.Errorf("publication %s was replaced by %s: %w",
						c.InvocationID, current.PublicationID(), ErrUnauthorizedPublication)
					return nil
				}
				if err := validateHandoffCheck(ctx, &tx.ReadTx, c, auth); err != nil {
					decisionErr = err
					return nil
				}
			}
		}
		stored, inserted, err := commitReservedIntent(ctx, tx, key, IntentKindPublication, payload, claim)
		if err != nil {
			if isPublicationRefusal(err) {
				decisionErr = err
				return nil
			}
			return fmt.Errorf("record intent: %w", err)
		}
		prior, recorded = stored, inserted
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if decisionErr != nil {
		return nil, false, decisionErr
	}
	return prior, recorded, nil
}
