package engine

import (
	"context"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func managedSourceIssue(ctx context.Context, tx *store.ReadTx, projectID domain.ProjectID, text []byte) (*domain.IssueSubjectRef, error) {
	ownerRepo, number, ok := parseSourceIssueURL(TaskSourceIssue(text))
	if !ok {
		return nil, nil
	}
	scope, err := researchScope(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if scope.RepositoryID <= 0 || !strings.EqualFold(ownerRepo, scope.Repo) {
		return nil, nil
	}
	return &domain.IssueSubjectRef{Repo: scope.Repo, RepositoryID: scope.RepositoryID, IssueNumber: number}, nil
}
