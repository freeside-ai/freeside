package publish

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrLandingDecision = errors.New("the approved edits have no unique replay")

type LandingReplay struct {
	Fork, Tip, Predecessor, Head, Tree string
	Before, Changes                    []domain.LandingTreeChange
	Commits                            []LandingCommit
	RangeDiff                          []byte
}

type LandingCommit struct {
	Original, Head, Tree string
	Before, Changes      []domain.LandingTreeChange
	Conflicts            []string
}

type LandingRename struct{ Path, Before, After string }

func (r *netRunner) landingBytes(ctx context.Context, args ...string) ([]byte, error) {
	b := &truncatingBuffer{remaining: maxRangeDiffListingBytes}
	if err := r.runTo(ctx, b, args...); err != nil {
		return nil, err
	}
	if b.truncated {
		return nil, ErrGitTransport
	}
	return b.buffer.Bytes(), nil
}

func (r *netRunner) landingObject(ctx context.Context, args ...string) (string, error) {
	data, _, err := r.run(ctx, nil, args...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if !validCommitSHA(id) {
		return "", ErrGitTransport
	}
	return id, nil
}

func (r *netRunner) writeLandingObject(ctx context.Context, kind string, data []byte) (string, error) {
	file := filepath.Join(r.dir, "object")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return "", err
	}
	return r.landingObject(ctx, "hash-object", "-w", "-t", kind, "--", file)
}

func landingEntry(mode, object string) domain.LandingTreeEntry {
	if mode == "000000" {
		return domain.LandingTreeEntry{}
	}
	return domain.LandingTreeEntry{Mode: mode, Object: object}
}

func (r *netRunner) landingDelta(ctx context.Context, base, head string) ([]domain.LandingTreeChange, error) {
	changes, truncated, err := rawTreeDelta(ctx, r, base, head)
	if err != nil || truncated {
		return nil, errors.Join(err, ErrGitTransport)
	}
	var result []domain.LandingTreeChange
	for path, c := range changes {
		result = append(result, domain.LandingTreeChange{Path: path, Before: landingEntry(c.oldMode, c.oldBlob), After: landingEntry(c.newMode, c.newBlob)})
	}
	slices.SortFunc(result, func(a, b domain.LandingTreeChange) int { return strings.Compare(a.Path, b.Path) })
	return result, nil
}

func (r *netRunner) replayCommit(ctx context.Context, original, parent, tree string) (string, error) {
	raw, err := r.landingBytes(ctx, commitObjectArgs(original)...)
	if err != nil {
		return "", err
	}
	headers, msg, ok := strings.Cut(string(raw), "\n\n")
	lines := strings.Split(headers, "\n")
	if !ok || len(lines) < 4 || !strings.HasPrefix(lines[2], "author ") || !strings.HasPrefix(lines[3], "committer ") {
		return "", ErrGitTransport
	}
	_, stamp, ok := strings.Cut(lines[3], "> ")
	if !ok {
		return "", ErrGitTransport
	}
	content := fmt.Sprintf("tree %s\nparent %s\n%s\ncommitter %s <%s> %s\n\n%s", tree, parent, lines[2], prospectiveMergeAuthorName, prospectiveMergeAuthorEmail, stamp, msg)
	return r.writeLandingObject(ctx, "commit", []byte(content))
}

func (r *netRunner) repairTree(ctx context.Context, fork, tip, original string, resolve func([]LandingRename, []LandingRename) ([]string, bool)) (string, error) {
	upstream, err := r.landingDelta(ctx, fork, tip)
	if err != nil {
		return "", err
	}
	edits, err := r.landingDelta(ctx, fork, original)
	if err != nil {
		return "", err
	}
	if resolve == nil || len(upstream) > 32 || len(edits) > 32 {
		return "", ErrLandingDecision
	}
	read := func(delta []domain.LandingTreeChange) ([]LandingRename, error) {
		var pairs []LandingRename
		for _, d := range delta {
			if d.Before.Mode != "100644" || d.After.Mode != "100644" {
				return nil, ErrLandingDecision
			}
			old, err := r.landingBytes(ctx, "cat-file", "blob", d.Before.Object)
			if err != nil {
				return nil, err
			}
			next, err := r.landingBytes(ctx, "cat-file", "blob", d.After.Object)
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, LandingRename{d.Path, string(old), string(next)})
		}
		return pairs, nil
	}
	landed, err := read(upstream)
	if err != nil {
		return "", err
	}
	if _, _, err := r.run(ctx, nil, "read-tree", tip); err != nil {
		return "", err
	}
	var overlaps []domain.LandingTreeChange
	for _, edit := range edits {
		if slices.ContainsFunc(upstream, func(v domain.LandingTreeChange) bool { return v.Path == edit.Path }) {
			overlaps = append(overlaps, edit)
			continue
		}
		if edit.After.Mode != "100644" && edit.After.Mode != "100755" {
			return "", ErrLandingDecision
		}
		if _, _, err := r.run(ctx, nil, "update-index", "--add", "--cacheinfo", edit.After.Mode+","+edit.After.Object+","+edit.Path); err != nil {
			return "", err
		}
	}
	approved, err := read(overlaps)
	if err != nil {
		return "", err
	}
	fixed, ok := resolve(landed, approved)
	if !ok || len(fixed) != len(overlaps) || len(fixed) == 0 {
		return "", ErrLandingDecision
	}
	for i, d := range overlaps {
		if !slices.ContainsFunc(upstream, func(v domain.LandingTreeChange) bool { return v.Path == d.Path && v.Before == d.Before }) {
			return "", ErrLandingDecision
		}
		id, err := r.writeLandingObject(ctx, "blob", []byte(fixed[i]))
		if err != nil {
			return "", err
		}
		if _, _, err := r.run(ctx, nil, "update-index", "--add", "--cacheinfo", "100644,"+id+","+d.Path); err != nil {
			return "", err
		}
	}
	return r.landingObject(ctx, "write-tree")
}

func (t *Transport) ReplayLanding(ctx context.Context, co Checkout, head string, resolve func([]LandingRename, []LandingRename) ([]string, bool)) (result LandingReplay, err error) {
	if !validCommitSHA(head) {
		return result, ErrGitTransport
	}
	dir, err := os.MkdirTemp("", "freeside-replay-")
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	r, err := newNetRunner(t.gitPath, dir, t.credentialDir, t.scheme)
	if err != nil {
		return result, err
	}
	if err = t.regateCheckout(ctx, r, co); err != nil {
		return result, err
	}
	tip := co.baseSHA
	for ref, want := range map[string]string{transportPullHeadRef: head, transportBaseRef: tip} {
		got, err := r.landingObject(ctx, "rev-parse", "--verify", ref)
		if err != nil || got != want {
			return result, errors.Join(err, ErrPublicationConflict)
		}
	}
	forks, cut, err := listCommits(ctx, r, mergeBasesArgs(tip, head))
	if err != nil || cut || len(forks) != 1 || forks[0] == head {
		return result, errors.Join(err, ErrGitTransport)
	}
	fork := forks[0]
	result = LandingReplay{Fork: fork, Tip: tip, Predecessor: head, Head: tip}
	result.Before, err = r.landingDelta(ctx, fork, head)
	if err != nil {
		return result, err
	}
	merges, cut, err := listCommits(ctx, r, seriesMergesArgs(fork, head))
	if err != nil || cut || len(merges) != 0 {
		return result, errors.Join(err, ErrGitTransport)
	}
	series, cut, err := listCommits(ctx, r, seriesArgs(fork, head))
	if err != nil || cut || len(series) == 0 || len(series) > 100 {
		return result, errors.Join(err, ErrGitTransport)
	}
	previous := fork
	for _, commit := range series {
		before, err := r.landingDelta(ctx, previous, commit)
		if err != nil {
			return result, err
		}
		result.Commits = append(result.Commits, LandingCommit{Original: commit, Before: before})
		previous = commit
	}
	repaired := false
	for i, commit := range series {
		c := &result.Commits[i]
		c.Head = commit
		if fork == tip {
			c.Tree, err = revParseTree(ctx, r, commit)
		} else {
			c.Tree, err = mergedTree(ctx, r, tip, commit)
			var conflict *MergeConflictError
			if errors.As(err, &conflict) && !conflict.Truncated && len(conflict.Paths) > 0 {
				c.Conflicts = conflict.Paths
				repaired = true
				c.Tree, err = r.repairTree(ctx, fork, tip, commit, resolve)
			}
			if err == nil {
				c.Head, err = r.replayCommit(ctx, commit, result.Head, c.Tree)
			}
		}
		if err != nil {
			return result, err
		}
		c.Changes, err = r.landingDelta(ctx, result.Head, c.Head)
		if err != nil {
			return result, err
		}
		result.Head, result.Tree = c.Head, c.Tree
	}
	result.RangeDiff, err = r.landingBytes(ctx, rangeDiffArgs(fork, head, tip, result.Head)...)
	if err != nil {
		return result, err
	}
	if repaired {
		for _, c := range result.Commits {
			if len(c.Conflicts) == 0 && !slices.Equal(c.Before, c.Changes) {
				return result, ErrLandingDecision
			}
		}
	} else if tip != fork {
		proof, err := t.ProveRebase(ctx, co, fork, head, result.Head)
		if err != nil || !proof.Proven {
			return result, errors.Join(err, ErrGitTransport)
		}
	}
	merge, err := t.ProspectiveMergeOnto(ctx, co, tip, result.Head)
	if err != nil {
		return result, err
	}
	tree, err := revParseTree(ctx, r, merge)
	if err != nil || tree != result.Tree {
		return result, errors.Join(err, ErrGitTransport)
	}
	result.Changes, err = r.landingDelta(ctx, tip, merge)
	return result, err
}

func (t *Transport) PushLanding(ctx context.Context, co Checkout, token InstallationToken, effect domain.AutomationEffect, guard func(func() error) error) (err error) {
	if guard == nil || !time.Now().Before(token.ExpiresAt) || effect.Validate() != nil || effect.Update == nil || token.RepositoryID != co.repositoryID || token.Repo != co.repo || token.RepositoryID <= 0 || token.Token.Reveal() == "" {
		return domain.ErrAutomationDenied
	}
	rights, err := AutomationPermissions(domain.UpdatePRRef)
	if err != nil || token.Permissions != rights {
		return domain.ErrAutomationDenied
	}
	branch, ok := strings.CutPrefix(effect.Update.Ref, "refs/heads/")
	if !ok || !validBranchName(branch) || branch == co.baseRef {
		return domain.ErrAutomationDenied
	}
	ref, err := parseTransportRepo(co.repo)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "freeside-push-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	r, err := newNetRunner(t.gitPath, dir, t.credentialDir, t.scheme)
	if err != nil {
		return err
	}
	if err = t.regateCheckout(ctx, r, co); err != nil {
		return err
	}
	if _, _, err = r.run(ctx, nil, "merge-base", "--is-ancestor", co.baseSHA, effect.Update.NewHead); err != nil {
		return err
	}
	url := t.repoURL(ref)
	for name, want := range map[string]string{effect.Update.Ref: effect.Head, "refs/heads/" + co.baseRef: co.baseSHA} {
		remote, err := lsRemoteHead(ctx, r, token, url, name)
		if err != nil || remote != want {
			return errors.Join(err, ErrPublicationConflict)
		}
	}
	args := pushArgs(url, effect.Update.NewHead, branch)
	args[4] += effect.Head
	if err := r.assertPristineConfig(ctx); err != nil {
		return err
	}
	_, _, err = r.runGuarded(ctx, &token, func(start func() error) error {
		return guard(func() error {
			if !time.Now().Before(token.ExpiresAt) {
				return domain.ErrAutomationDenied
			}
			return start()
		})
	}, args...)
	return err
}
