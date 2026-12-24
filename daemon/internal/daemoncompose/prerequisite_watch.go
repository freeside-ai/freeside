package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type prerequisiteWatchSource func(context.Context) ([]engine.PrerequisiteWatch, error)

type repositoryIDObserver func(ctx context.Context, repo string) (int64, error)

type prerequisiteRepository struct {
	repo string
	id   int64
}

type prerequisiteFact struct {
	state         domain.IssueStateFact
	observedSince time.Time
}

func (r *ActiveResourceReconciler) observePrerequisites(
	ctx context.Context, repository prerequisiteRepository, watches []engine.PrerequisiteWatch,
) error {
	var (
		facts    []prerequisiteFact
		failures []error
	)
	for _, watch := range watches {
		fact, err := r.observePrerequisite(ctx, watch)
		if err != nil {
			failures = append(failures, fmt.Errorf("issue #%d: %w", watch.IssueNumber, err))
			continue
		}
		facts = append(facts, prerequisiteFact{state: fact, observedSince: watch.ObservedSince})
	}
	if len(facts) == 0 {
		return errors.Join(failures...)
	}
	observedID, err := r.observeRepositoryID(ctx, repository.repo)
	if err != nil {
		return errors.Join(append(failures, fmt.Errorf("verify repository identity: %w", err))...)
	}
	if observedID != repository.id {
		return errors.Join(append(failures, fmt.Errorf("repository id is %d, want %d: %w",
			observedID, repository.id, domain.ErrRepositoryIdentityMismatch))...)
	}
	if err := r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, fact := range facts {
			if _, err := tx.RefreshIssueStateFact(ctx, fact.state, fact.observedSince); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		failures = append(failures, fmt.Errorf("record issue states: %w", err))
	}
	return errors.Join(failures...)
}

func (r *ActiveResourceReconciler) observePrerequisite(
	ctx context.Context, watch engine.PrerequisiteWatch,
) (domain.IssueStateFact, error) {
	observed, err := r.issue(ctx, watch.Repo, watch.IssueNumber)
	if err != nil {
		return domain.IssueStateFact{}, fmt.Errorf("read state: %w", err)
	}
	if observed.Number != watch.IssueNumber {
		return domain.IssueStateFact{}, fmt.Errorf("read state: response names issue #%d: %w",
			observed.Number, domain.ErrParentKeyMismatch)
	}
	fact := domain.IssueStateFact{
		Repo: watch.Repo, RepositoryID: watch.RepositoryID, IssueNumber: watch.IssueNumber,
		State: domain.IssueState(observed.State), ClosedByCommitSHA: observed.ClosedByCommitSHA,
		ObservedAt: r.Now().UTC(),
	}
	return fact, fact.Validate()
}
