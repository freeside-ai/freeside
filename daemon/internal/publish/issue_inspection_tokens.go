package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
)

type IssueInspectionTokenSource struct {
	minter         *Minter
	authority      InstallationAuthoritySource
	registrationID int64
	repositoryID   int64
}

func NewIssueInspectionTokenSource(
	minter *Minter,
	authority InstallationAuthoritySource,
	registrationID, repositoryID int64,
) *IssueInspectionTokenSource {
	return &IssueInspectionTokenSource{
		minter: minter, authority: authority,
		registrationID: registrationID, repositoryID: repositoryID,
	}
}

func (*IssueInspectionTokenSource) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.IssueInspectionTokenSource") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (s *IssueInspectionTokenSource) Token(
	ctx context.Context,
	repo string,
) (InstallationToken, error) {
	if s == nil {
		return InstallationToken{}, errors.New("issue inspection token: nil or invalid dependency")
	}
	binding, parsed, err := resolveDurableBinding(
		ctx, "issue inspection token", s.minter, s.authority, s.registrationID, s.repositoryID, repo,
	)
	if err != nil {
		return InstallationToken{}, err
	}
	return s.minter.mintResolved(
		ctx, binding, parsed, s.repositoryID,
		IssueInspectionPermissions, issueInspectionPermissionScopes,
	)
}
