package publish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func deleteArgs(url, ref, tip string) []string {
	return []string{
		"push", "--atomic", "--porcelain", "--no-follow-tags",
		"--force-with-lease=" + ref + ":" + tip,
		url, ":" + ref,
	}
}

func (t *Transport) DeleteBranch(ctx context.Context, repo string, repositoryID int64, token InstallationToken, effect domain.AutomationEffect, guard func(func() error) error) (err error) {
	rights, rightsErr := AutomationPermissions(domain.RemoveBranch)
	if guard == nil || rightsErr != nil || effect.Action != domain.RemoveBranch || effect.Validate() != nil || token.Permissions != rights ||
		token.Repo != repo || repositoryID <= 0 || token.RepositoryID != repositoryID || token.Token.Reveal() == "" {
		return domain.ErrAutomationDenied
	}
	branch, ok := strings.CutPrefix(*effect.Branch, "refs/heads/")
	if !ok || !validBranchName(branch) {
		return domain.ErrAutomationDenied
	}
	ref, err := parseTransportRepo(repo)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "freeside-delete-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	r, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return err
	}
	if _, _, err = r.run(ctx, nil, "init", "--bare", "--object-format=sha1", filepath.Join(scratch, ".git")); err != nil {
		return err
	}
	if err = r.pinRepo(ctx, scratch); err != nil {
		return err
	}
	if err = r.assertPristineConfig(ctx); err != nil {
		return err
	}
	url := t.repoURL(ref)
	_, _, err = r.runGuarded(ctx, &token, func(start func() error) error {
		return guard(func() error {
			if !time.Now().Before(token.ExpiresAt) {
				return domain.ErrAutomationDenied
			}
			return start()
		})
	}, deleteArgs(url, *effect.Branch, effect.Head)...)
	refused, ok := errors.AsType[*TransportGitError](err)
	if !ok || refused.Refusal != RefusalStaleLease {
		return err
	}
	remote, readErr := lsRemoteHead(ctx, r, token, url, *effect.Branch)
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	if remote == "" {
		return nil
	}
	return errors.Join(err, ErrPublicationConflict)
}
