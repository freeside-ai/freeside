package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrRemoteMissingHead = errors.New("remote branch does not hold the requested head commit")

var ErrReviewedHeadUnavailable = errors.New("reviewed head could not be fetched")

var ErrMergeConflict = errors.New("prospective merge has conflicts")

const transportHeadRef = "refs/freeside/head"

const (
	transportPullHeadRef     = "refs/freeside/pull-head"
	transportReviewedHeadRef = "refs/freeside/reviewed-head"
)

const checkoutAttributesPath = ".git/info/attributes"

const (
	prospectiveMergeAuthorName  = "freeside-daemon"
	prospectiveMergeAuthorEmail = "daemon@freeside.invalid"
	prospectiveMergeDate        = "@0 +0000"
	prospectiveMergeMessage     = "Prospective merge for readiness re-entry (never pushed)"
)

const maxMergeConflictListingBytes = 1 << 20

const maxRangeDiffListingBytes = 1 << 20

type HeadFetch struct {
	TipSHA           string
	DescendsFromBase bool
}

type MergeConflictError struct {
	BaseSHA   string
	HeadSHA   string
	Paths     []string
	Truncated bool
}

func (e *MergeConflictError) Error() string {
	return fmt.Sprintf(
		"merging head %s into base %s conflicts in %d paths: %s",
		e.HeadSHA, e.BaseSHA, len(e.Paths), ErrMergeConflict,
	)
}

func (e *MergeConflictError) Is(target error) bool { return target == ErrMergeConflict }

type truncatingBuffer struct {
	buffer    bytes.Buffer
	remaining int
	truncated bool
}

func (b *truncatingBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.remaining)
	b.buffer.Write(p[:keep])
	b.remaining -= keep
	if keep < len(p) {
		b.truncated = true
	}
	return len(p), nil
}

func (t *Transport) FetchHead(ctx context.Context, co Checkout, branch, headSHA string) (HeadFetch, error) {
	if err := ValidateBranchName(branch); err != nil {
		return HeadFetch{}, fmt.Errorf("head branch %q: %w", branch, err)
	}
	if !validCommitSHA(headSHA) {
		return HeadFetch{}, fmt.Errorf("head %q is not a full commit SHA", headSHA)
	}
	r, tok, url, cleanup, err := t.authedCheckoutRunner(ctx, co)
	if err != nil {
		return HeadFetch{}, err
	}
	defer cleanup()
	if _, _, err := r.runAuthed(ctx, tok, fetchHeadArgs(url, branch)...); err != nil {
		tip, lsErr := lsRemoteHead(ctx, r, tok, url, "refs/heads/"+branch)
		if lsErr == nil && tip == "" {
			return HeadFetch{}, fmt.Errorf("remote %s has no branch %s: %w: %w", co.repo, branch, ErrRemoteMissingHead, err)
		}
		return HeadFetch{}, err
	}
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", transportHeadRef+"^{commit}")
	if err != nil {
		return HeadFetch{}, err
	}
	tip := strings.TrimSpace(string(out))
	if !validCommitSHA(tip) {
		return HeadFetch{}, fmt.Errorf("fetched branch %s resolved to an invalid object name: %w", branch, ErrGitTransport)
	}
	present, err := commitPresent(ctx, r, headSHA)
	if err != nil {
		return HeadFetch{}, err
	}
	if !present {
		return HeadFetch{}, fmt.Errorf("head %s is not on remote branch %s: %w", headSHA, branch, ErrRemoteMissingHead)
	}
	onBranch, err := isAncestor(ctx, r, headSHA, tip)
	if err != nil {
		return HeadFetch{}, err
	}
	if !onBranch {
		return HeadFetch{}, fmt.Errorf("head %s is not reachable from remote branch %s: %w", headSHA, branch, ErrRemoteMissingHead)
	}
	descends, err := isAncestor(ctx, r, co.baseSHA, headSHA)
	if err != nil {
		return HeadFetch{}, err
	}
	return HeadFetch{TipSHA: tip, DescendsFromBase: descends}, nil
}

func (t *Transport) authedCheckoutRunner(
	ctx context.Context, co Checkout,
) (r *netRunner, tok InstallationToken, url string, cleanup func(), err error) {
	ref, err := parseTransportRepo(co.repo)
	if err != nil {
		return nil, InstallationToken{}, "", nil, err
	}
	scratch, err := os.MkdirTemp("", "freeside-transport-")
	if err != nil {
		return nil, InstallationToken{}, "", nil, fmt.Errorf("create transport scratch: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(scratch) }
	fail := func(err error) (*netRunner, InstallationToken, string, func(), error) {
		cleanup()
		return nil, InstallationToken{}, "", nil, err
	}
	r, err = newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return fail(err)
	}
	if err := t.regateCheckout(ctx, r, co); err != nil {
		return fail(err)
	}
	tok, err = t.tokens.Token(ctx, co.repo)
	if err != nil {
		return fail(err)
	}
	if tok.RepositoryID <= 0 {
		return fail(fmt.Errorf("trusted binding for %s carries no canonical repository id: %w", co.repo, ErrGitTransport))
	}
	if co.repositoryID != tok.RepositoryID {
		return fail(fmt.Errorf(
			"checkout is bound to repository id %d, trusted binding for %q is %d: %w",
			co.repositoryID, co.repo, tok.RepositoryID, ErrGitTransport,
		))
	}
	return r, tok, t.repoURL(ref), cleanup, nil
}

func (t *Transport) FetchPullHead(ctx context.Context, co Checkout, prNumber int, headSHA, reviewedHeadSHA string) error {
	if prNumber <= 0 {
		return fmt.Errorf("pull request number %d is not positive", prNumber)
	}
	for _, sha := range []string{headSHA, reviewedHeadSHA} {
		if !validCommitSHA(sha) {
			return fmt.Errorf("head %q is not a full commit SHA", sha)
		}
	}
	r, tok, url, cleanup, err := t.authedCheckoutRunner(ctx, co)
	if err != nil {
		return err
	}
	defer cleanup()
	pullRef := "refs/pull/" + strconv.Itoa(prNumber) + "/head"
	if _, _, err := r.runAuthed(ctx, tok, fetchPullHeadArgs(url, prNumber)...); err != nil {
		tip, lsErr := lsRemoteHead(ctx, r, tok, url, pullRef)
		if lsErr == nil && tip == "" {
			return fmt.Errorf("remote %s has no %s: %w: %w", co.repo, pullRef, ErrRemoteMissingHead, err)
		}
		return err
	}
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", transportPullHeadRef+"^{commit}")
	if err != nil {
		return err
	}
	tip := strings.TrimSpace(string(out))
	if !validCommitSHA(tip) {
		return fmt.Errorf("fetched %s resolved to an invalid object name: %w", pullRef, ErrGitTransport)
	}
	present, err := commitPresent(ctx, r, headSHA)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("head %s is not on remote %s: %w", headSHA, pullRef, ErrRemoteMissingHead)
	}
	onPull, err := isAncestor(ctx, r, headSHA, tip)
	if err != nil {
		return err
	}
	if !onPull {
		return fmt.Errorf("head %s is not reachable from remote %s: %w", headSHA, pullRef, ErrRemoteMissingHead)
	}
	if _, _, err := r.runAuthed(ctx, tok, fetchReviewedHeadArgs(url, reviewedHeadSHA)...); err != nil {
		return fmt.Errorf("fetch reviewed head %s: %w: %w", reviewedHeadSHA, ErrReviewedHeadUnavailable, err)
	}
	present, err = commitPresent(ctx, r, reviewedHeadSHA)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("reviewed head %s is not a commit after its fetch: %w", reviewedHeadSHA, ErrReviewedHeadUnavailable)
	}
	return nil
}

type RebaseProof struct {
	Proven  bool
	TreeSHA string
	Detail  string
}

func (t *Transport) ProveRebase(
	ctx context.Context, co Checkout, reviewedBase, reviewedHead, newHead string,
) (RebaseProof, error) {
	if !validCommitSHA(newHead) {
		return RebaseProof{}, fmt.Errorf("head %q is not a full commit SHA", newHead)
	}
	if newHead == reviewedHead {
		return RebaseProof{}, fmt.Errorf("head %s is the reviewed head; there is nothing to prove", newHead)
	}
	merge, err := t.ProspectiveMergeOnto(ctx, co, reviewedBase, reviewedHead)
	var conflict *MergeConflictError
	if errors.As(err, &conflict) {
		return RebaseProof{Detail: "the reviewed head no longer merges cleanly into the reviewed base"}, nil
	}
	if err != nil {
		return RebaseProof{}, err
	}
	scratch, err := os.MkdirTemp("", "freeside-transport-")
	if err != nil {
		return RebaseProof{}, fmt.Errorf("create transport scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort scratch cleanup
	r, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return RebaseProof{}, err
	}
	if err := t.regateCheckout(ctx, r, co); err != nil {
		return RebaseProof{}, err
	}
	tree, err := revParseTree(ctx, r, merge)
	if err != nil {
		return RebaseProof{}, err
	}
	refuse := func(detail string) (RebaseProof, error) {
		return RebaseProof{TreeSHA: tree, Detail: truncateDetail(detail)}, nil
	}
	present, err := commitPresent(ctx, r, newHead)
	if err != nil {
		return RebaseProof{}, err
	}
	if !present {
		return RebaseProof{}, fmt.Errorf("head %s is not a commit in the checkout: %w", newHead, ErrGitTransport)
	}
	descends, err := isAncestor(ctx, r, reviewedBase, newHead)
	if err != nil {
		return RebaseProof{}, err
	}
	if !descends {
		return refuse("the head does not descend from the reviewed base")
	}
	out, _, err := r.run(ctx, nil, "merge-base", reviewedBase, reviewedHead)
	if err != nil {
		return RebaseProof{}, err
	}
	forkPoint := strings.TrimSpace(string(out))
	if !validCommitSHA(forkPoint) {
		return RebaseProof{}, fmt.Errorf("merge-base returned an invalid commit name: %w", ErrGitTransport)
	}
	listing := &truncatingBuffer{remaining: maxRangeDiffListingBytes}
	if err := r.runTo(ctx, listing, rangeDiffArgs(forkPoint, reviewedHead, reviewedBase, newHead)...); err != nil {
		return RebaseProof{}, err
	}
	if listing.truncated {
		return refuse("the range-diff listing exceeded its bound")
	}
	if detail := rangeDiffMismatch(listing.buffer.Bytes()); detail != "" {
		return refuse(detail)
	}
	merges, _, err := r.run(ctx, nil, rebasedMergesArgs(reviewedBase, newHead)...)
	if err != nil {
		return RebaseProof{}, err
	}
	if len(bytes.TrimSpace(merges)) != 0 {
		return refuse("the head adds a merge commit over the reviewed base")
	}
	detail, err := rebasedBlobMismatch(ctx, r, forkPoint, reviewedHead, reviewedBase, newHead)
	if err != nil {
		return RebaseProof{}, err
	}
	if detail != "" {
		return refuse(detail)
	}
	headTree, err := revParseTree(ctx, r, newHead)
	if err != nil {
		return RebaseProof{}, err
	}
	if headTree != tree {
		return refuse("the head's tree " + headTree + " is not the reviewed merge tree " + tree)
	}
	return RebaseProof{Proven: true, TreeSHA: tree}, nil
}

func rangeDiffMismatch(listing []byte) string {
	paired := 0
	for _, line := range strings.Split(string(listing), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[2] != "=" {
			return "range-diff does not pair the reviewed commits as identical: " + strconv.QuoteToASCII(line)
		}
		if fields[0] != fields[3] {
			return "range-diff pairs the reviewed commits out of order: " + strconv.QuoteToASCII(line)
		}
		paired++
	}
	if paired == 0 {
		return "range-diff found no commits to pair"
	}
	return ""
}

type rawChange struct {
	oldBlob, newBlob, newMode string
}

func rebasedBlobMismatch(
	ctx context.Context, r *netRunner, forkPoint, reviewedHead, reviewedBase, newHead string,
) (string, error) {
	reviewed, err := revListCommits(ctx, r, "--no-merges", forkPoint+".."+reviewedHead)
	if err != nil {
		return "", err
	}
	rebased, err := revListCommits(ctx, r, reviewedBase+".."+newHead)
	if err != nil {
		return "", err
	}
	if len(reviewed) != len(rebased) {
		return fmt.Sprintf("the head carries %d commits over the reviewed base, not the %d reviewed",
			len(rebased), len(reviewed)), nil
	}
	for i := range reviewed {
		was, truncated, err := rawTreeChanges(ctx, r, reviewed[i])
		if err != nil {
			return "", err
		}
		now, truncatedNow, err := rawTreeChanges(ctx, r, rebased[i])
		if err != nil {
			return "", err
		}
		if truncated || truncatedNow {
			return "a commit's change listing exceeded its bound", nil
		}
		if len(was) != len(now) {
			return fmt.Sprintf("rebased commit %s changes %d paths, reviewed commit %s %d",
				rebased[i], len(now), reviewed[i], len(was)), nil
		}
		for path, before := range was {
			after, ok := now[path]
			if !ok {
				return fmt.Sprintf("rebased commit %s does not change %s", rebased[i], strconv.QuoteToASCII(path)), nil
			}
			if before.oldBlob == after.oldBlob && (before.newBlob != after.newBlob || before.newMode != after.newMode) {
				return fmt.Sprintf("rebased commit %s changes %s to other content than reviewed commit %s",
					rebased[i], strconv.QuoteToASCII(path), reviewed[i]), nil
			}
		}
	}
	return "", nil
}

func revListCommits(ctx context.Context, r *netRunner, args ...string) ([]string, error) {
	out, _, err := r.run(ctx, nil, append([]string{"rev-list", "--reverse"}, args...)...)
	if err != nil {
		return nil, err
	}
	commits := strings.Fields(string(out))
	for _, commit := range commits {
		if !validCommitSHA(commit) {
			return nil, fmt.Errorf("rev-list returned an invalid commit name: %w", ErrGitTransport)
		}
	}
	return commits, nil
}

func rawTreeChanges(ctx context.Context, r *netRunner, commit string) (map[string]rawChange, bool, error) {
	listing := &truncatingBuffer{remaining: maxRangeDiffListingBytes}
	if err := r.runTo(ctx, listing, rawTreeDiffArgs(commit)...); err != nil {
		return nil, false, err
	}
	if listing.truncated {
		return nil, true, nil
	}
	fields := strings.Split(strings.TrimSuffix(listing.buffer.String(), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return map[string]rawChange{}, false, nil
	}
	if len(fields)%2 != 0 {
		return nil, false, fmt.Errorf("diff-tree of %s returned an unpaired entry: %w", commit, ErrGitTransport)
	}
	changes := make(map[string]rawChange, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || !strings.HasPrefix(fields[i], ":") {
			return nil, false, fmt.Errorf("diff-tree of %s returned a malformed entry: %w", commit, ErrGitTransport)
		}
		changes[fields[i+1]] = rawChange{oldBlob: meta[2], newBlob: meta[3], newMode: meta[1]}
	}
	return changes, false, nil
}

func truncateDetail(detail string) string {
	if len(detail) > domain.WorkUnitRebaseProofDetailLimit {
		return detail[:domain.WorkUnitRebaseProofDetailLimit]
	}
	return detail
}

func revParseTree(ctx context.Context, r *netRunner, commit string) (string, error) {
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return "", err
	}
	tree := strings.TrimSpace(string(out))
	if !validCommitSHA(tree) {
		return "", fmt.Errorf("rev-parse returned an invalid tree name: %w", ErrGitTransport)
	}
	return tree, nil
}

func (t *Transport) ProspectiveMerge(ctx context.Context, co Checkout, headSHA string) (string, error) {
	return t.prospectiveMerge(ctx, co, co.baseSHA, headSHA)
}

func (t *Transport) ProspectiveMergeOnto(ctx context.Context, co Checkout, baseSHA, headSHA string) (string, error) {
	if !validCommitSHA(baseSHA) {
		return "", fmt.Errorf("base %q is not a full commit SHA", baseSHA)
	}
	return t.prospectiveMerge(ctx, co, baseSHA, headSHA)
}

func (t *Transport) prospectiveMerge(ctx context.Context, co Checkout, baseSHA, headSHA string) (string, error) {
	if !validCommitSHA(headSHA) {
		return "", fmt.Errorf("head %q is not a full commit SHA", headSHA)
	}
	if headSHA == baseSHA {
		return "", fmt.Errorf("head %s is the merge base; there is nothing to merge", headSHA)
	}
	scratch, err := os.MkdirTemp("", "freeside-transport-")
	if err != nil {
		return "", fmt.Errorf("create transport scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort scratch cleanup
	r, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return "", err
	}
	if err := t.regateCheckout(ctx, r, co); err != nil {
		return "", err
	}
	switch _, err := os.Lstat(filepath.Join(co.dir, filepath.FromSlash(checkoutAttributesPath))); {
	case err == nil:
		return "", fmt.Errorf("checkout %s carries repository-local merge attributes: %w", co.dir, ErrGitTransport)
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("checkout %s merge attributes could not be ruled out: %w", co.dir, ErrGitTransport)
	}
	present, err := commitPresent(ctx, r, headSHA)
	if err != nil {
		return "", err
	}
	if !present {
		return "", fmt.Errorf("head %s is not a commit in the checkout: %w", headSHA, ErrGitTransport)
	}
	if baseSHA != co.baseSHA {
		present, err := commitPresent(ctx, r, baseSHA)
		if err != nil {
			return "", err
		}
		if !present {
			return "", fmt.Errorf("base %s is not a commit in the checkout: %w", baseSHA, ErrRemoteMissingBase)
		}
		if _, _, err := r.run(ctx, nil, "merge-base", "--is-ancestor", baseSHA, transportBaseRef); err != nil {
			var gitErr *TransportGitError
			if errors.As(err, &gitErr) && gitErr.ExitCode == 1 {
				return "", fmt.Errorf("base %s is not reachable from the fetched base branch: %w: %w",
					baseSHA, ErrRemoteMissingBase, err)
			}
			return "", err
		}
	}
	listing := &truncatingBuffer{remaining: maxMergeConflictListingBytes}
	mergeErr := r.runTo(ctx, listing, mergeTreeArgs(baseSHA, headSHA)...)
	tree, paths := parseMergeTreeListing(listing.buffer.Bytes(), listing.truncated)
	if mergeErr != nil {
		var gitErr *TransportGitError
		if !errors.As(mergeErr, &gitErr) || gitErr.ExitCode != 1 || !validCommitSHA(tree) {
			return "", mergeErr
		}
		return "", &MergeConflictError{
			BaseSHA: baseSHA, HeadSHA: headSHA, Paths: paths, Truncated: listing.truncated,
		}
	}
	if !validCommitSHA(tree) {
		return "", fmt.Errorf("merge-tree returned an invalid tree name: %w", ErrGitTransport)
	}
	r.env = append(r.env,
		"GIT_AUTHOR_NAME="+prospectiveMergeAuthorName,
		"GIT_AUTHOR_EMAIL="+prospectiveMergeAuthorEmail,
		"GIT_AUTHOR_DATE="+prospectiveMergeDate,
		"GIT_COMMITTER_NAME="+prospectiveMergeAuthorName,
		"GIT_COMMITTER_EMAIL="+prospectiveMergeAuthorEmail,
		"GIT_COMMITTER_DATE="+prospectiveMergeDate,
	)
	out, _, err := r.run(ctx, nil,
		"commit-tree", tree, "-p", baseSHA, "-p", headSHA, "-m", prospectiveMergeMessage,
	)
	if err != nil {
		return "", err
	}
	merge := strings.TrimSpace(string(out))
	if !validCommitSHA(merge) {
		return "", fmt.Errorf("commit-tree returned an invalid commit name: %w", ErrGitTransport)
	}
	return merge, nil
}

func parseMergeTreeListing(listing []byte, truncated bool) (tree string, paths []string) {
	fields := bytes.Split(listing, []byte{0})
	tree = string(fields[0])
	rest := fields[1:]
	if truncated && len(rest) > 0 {
		rest = rest[:len(rest)-1]
	}
	for _, path := range rest {
		if len(path) > 0 {
			paths = append(paths, string(path))
		}
	}
	return tree, paths
}

func (t *Transport) regateCheckout(ctx context.Context, r *netRunner, co Checkout) error {
	if co.owner != t {
		return errors.New("checkout was not materialized by this transport instance; run FetchBase on it")
	}
	if !validCommitSHA(co.baseSHA) {
		return fmt.Errorf("checkout base %q is not a full commit SHA", co.baseSHA)
	}
	if err := r.pinRepo(ctx, co.dir); err != nil {
		return err
	}
	bound, _, err := r.run(ctx, nil, "config", "--get", transportRepoKey)
	if err != nil {
		return fmt.Errorf("checkout %s carries no transport repo binding: %w", co.dir, err)
	}
	if got := strings.TrimSpace(string(bound)); got != co.repo {
		return fmt.Errorf("checkout is bound to repository %q, capability names %q: %w", got, co.repo, ErrGitTransport)
	}
	stampedID, err := readRepoIDBinding(co.dir)
	if err != nil {
		return err
	}
	if stampedID != co.repositoryID {
		return fmt.Errorf(
			"checkout is stamped with repository id %d, transport fetched it as %d: %w",
			stampedID, co.repositoryID, ErrGitTransport,
		)
	}
	head, _, err := r.run(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(head)); got != co.baseSHA {
		return fmt.Errorf("checkout HEAD %s is not the enforced base %s: %w", got, co.baseSHA, ErrGitTransport)
	}
	return r.assertPristineConfig(ctx)
}

func commitPresent(ctx context.Context, r *netRunner, sha string) (bool, error) {
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", "--quiet", sha+"^{commit}")
	if err == nil {
		return strings.TrimSpace(string(out)) == sha, nil
	}
	var gitErr *TransportGitError
	if errors.As(err, &gitErr) && gitErr.ExitCode == 1 {
		return false, nil
	}
	return false, err
}

func isAncestor(ctx context.Context, r *netRunner, ancestor, descendant string) (bool, error) {
	_, _, err := r.run(ctx, nil, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	var gitErr *TransportGitError
	if errors.As(err, &gitErr) && gitErr.ExitCode == 1 {
		return false, nil
	}
	return false, err
}

func fetchHeadArgs(url, branch string) []string {
	return []string{"fetch", "--no-tags", url, "+refs/heads/" + branch + ":" + transportHeadRef}
}

func fetchPullHeadArgs(url string, prNumber int) []string {
	return []string{
		"fetch", "--no-tags", url,
		"+refs/pull/" + strconv.Itoa(prNumber) + "/head:" + transportPullHeadRef,
	}
}

func fetchReviewedHeadArgs(url, reviewedHeadSHA string) []string {
	return []string{"fetch", "--no-tags", url, "+" + reviewedHeadSHA + ":" + transportReviewedHeadRef}
}

func rebasedMergesArgs(reviewedBase, newHead string) []string {
	return []string{"rev-list", "--merges", "--max-count=1", reviewedBase + ".." + newHead}
}

func rawTreeDiffArgs(commit string) []string {
	return []string{"diff-tree", "-r", "-z", "--raw", "--no-abbrev", "--no-renames", "--no-commit-id", commit}
}

func rangeDiffArgs(forkPoint, reviewedHead, reviewedBase, newHead string) []string {
	return []string{
		"range-diff", "--no-color", "--no-notes",
		forkPoint + ".." + reviewedHead, reviewedBase + ".." + newHead,
	}
}

func mergeTreeArgs(baseSHA, headSHA string) []string {
	return []string{"merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", baseSHA, headSHA}
}
