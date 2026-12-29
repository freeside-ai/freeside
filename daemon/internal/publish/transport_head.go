package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

const maxCommitListingBytes = 1 << 20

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
	Proven         bool
	TreeSHA        string
	LandingBaseSHA string
	LandingTreeSHA string
	Detail         string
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
	landingBase, detail, err := provenLandingBase(ctx, r, reviewedBase, newHead)
	if err != nil {
		return RebaseProof{}, err
	}
	if detail != "" {
		return refuse(detail)
	}
	if landingBase == reviewedHead {
		return refuse("the target branch already holds the reviewed head " + reviewedHead + ", so the head only adds to it")
	}
	verdict := RebaseProof{TreeSHA: tree}
	expectedTree := tree
	if landingBase != reviewedBase {
		landing, err := t.ProspectiveMergeOnto(ctx, co, landingBase, reviewedHead)
		if errors.As(err, &conflict) {
			return refuse("the reviewed head does not merge cleanly into the landing base " + landingBase)
		}
		if err != nil {
			return RebaseProof{}, err
		}
		expectedTree, err = revParseTree(ctx, r, landing)
		if err != nil {
			return RebaseProof{}, err
		}
		verdict.LandingBaseSHA, verdict.LandingTreeSHA = landingBase, expectedTree
	}
	detail, err = rebasedSeriesMismatch(ctx, r, rebaseSeries{
		reviewedBase: reviewedBase, reviewedHead: reviewedHead, landingBase: landingBase, newHead: newHead,
	})
	if err != nil {
		return RebaseProof{}, err
	}
	if detail == "" {
		headTree, err := revParseTree(ctx, r, newHead)
		if err != nil {
			return RebaseProof{}, err
		}
		if headTree != expectedTree {
			detail = "the head's tree " + headTree + " is not the reviewed merge tree " + expectedTree
		}
	}
	verdict.Proven, verdict.Detail = detail == "", truncateDetail(detail)
	return verdict, nil
}

func provenLandingBase(
	ctx context.Context, r *netRunner, reviewedBase, newHead string,
) (landingBase, refusal string, err error) {
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", transportBaseRef+"^{commit}")
	if err != nil {
		return "", "", err
	}
	targetTip := strings.TrimSpace(string(out))
	if !validCommitSHA(targetTip) {
		return "", "", fmt.Errorf("fetched base branch resolved to an invalid object name: %w", ErrGitTransport)
	}
	targetLine, truncated, err := listCommits(ctx, r, firstParentsArgs(reviewedBase, targetTip))
	if err != nil {
		return "", "", err
	}
	if truncated {
		return "", "the target branch's first-parent listing exceeded its bound", nil
	}
	if len(targetLine) > 0 {
		oldest, _, err := listCommits(ctx, r, firstParentArgs(targetLine[len(targetLine)-1]))
		if err != nil {
			return "", "", err
		}
		if len(oldest) != 2 || oldest[1] != reviewedBase {
			return "", "the reviewed base is not on the target branch's first-parent line", nil
		}
	}
	headLine, truncated, err := listCommits(ctx, r, firstParentsArgs(reviewedBase, newHead))
	if err != nil {
		return "", "", err
	}
	if truncated {
		return "", "the head's first-parent listing exceeded its bound", nil
	}
	onTargetLine := make(map[string]bool, len(targetLine))
	for _, commit := range targetLine {
		onTargetLine[commit] = true
	}
	if onTargetLine[newHead] {
		return reviewedBase, "", nil
	}
	boundary := slices.IndexFunc(headLine, func(commit string) bool { return onTargetLine[commit] })
	if boundary < 0 {
		return reviewedBase, "", nil
	}
	return headLine[boundary], "", nil
}

type rebaseSeries struct {
	reviewedBase, reviewedHead, landingBase, newHead string
}

func rebasedSeriesMismatch(ctx context.Context, r *netRunner, s rebaseSeries) (string, error) {
	forks, truncated, err := listCommits(ctx, r, mergeBasesArgs(s.reviewedBase, s.reviewedHead))
	if err != nil {
		return "", err
	}
	if truncated || len(forks) != 1 {
		return "the reviewed head has no single fork point from the reviewed base", nil
	}
	fork := forks[0]
	for _, guard := range []struct{ from, to, detail string }{
		{s.landingBase, s.newHead, "the head adds a merge commit over its base"},
		{fork, s.reviewedHead, "the reviewed commits include a merge commit"},
	} {
		merges, _, err := listCommits(ctx, r, seriesMergesArgs(guard.from, guard.to))
		if err != nil {
			return "", err
		}
		if len(merges) != 0 {
			return guard.detail, nil
		}
	}
	listing := &truncatingBuffer{remaining: maxRangeDiffListingBytes}
	if err := r.runTo(ctx, listing, rangeDiffArgs(fork, s.reviewedHead, s.landingBase, s.newHead)...); err != nil {
		return "", err
	}
	if listing.truncated {
		return "the range-diff listing exceeded its bound", nil
	}
	if detail := rangeDiffMismatch(listing.buffer.Bytes()); detail != "" {
		return detail, nil
	}
	reviewed, truncated, err := listCommits(ctx, r, seriesArgs(fork, s.reviewedHead))
	if err != nil {
		return "", err
	}
	rebased, truncatedNew, err := listCommits(ctx, r, seriesArgs(s.landingBase, s.newHead))
	if err != nil {
		return "", err
	}
	if truncated || truncatedNew {
		return "a commit series listing exceeded its bound", nil
	}
	if len(reviewed) != len(rebased) {
		return fmt.Sprintf("the head carries %d commits over its base, not the %d reviewed",
			len(rebased), len(reviewed)), nil
	}
	for i := range reviewed {
		detail, err := commitMessageMismatch(ctx, r, reviewed[i], rebased[i])
		if err != nil || detail != "" {
			return detail, err
		}
		detail, err = rebasedBlobMismatch(ctx, r, reviewed[i], rebased[i])
		if err != nil || detail != "" {
			return detail, err
		}
	}
	for i := range len(reviewed) - 1 {
		detail, err := rebasedPrefixMismatch(ctx, r, s.landingBase, reviewed[i], rebased[i])
		if err != nil || detail != "" {
			return detail, err
		}
	}
	return "", nil
}

func commitMessageMismatch(ctx context.Context, r *netRunner, reviewed, rebased string) (string, error) {
	messages := make([][]byte, 0, 2)
	for _, commit := range []string{reviewed, rebased} {
		object := &truncatingBuffer{remaining: maxRangeDiffListingBytes}
		if err := r.runTo(ctx, object, commitObjectArgs(commit)...); err != nil {
			return "", err
		}
		if object.truncated {
			return "a commit's message exceeded its bound", nil
		}
		_, message, found := bytes.Cut(object.buffer.Bytes(), []byte("\n\n"))
		if !found {
			return "", fmt.Errorf("commit %s has no header boundary: %w", commit, ErrGitTransport)
		}
		messages = append(messages, message)
	}
	if !bytes.Equal(messages[0], messages[1]) {
		return fmt.Sprintf("rebased commit %s does not carry the exact message of reviewed commit %s",
			rebased, reviewed), nil
	}
	return "", nil
}

func rebasedPrefixMismatch(
	ctx context.Context, r *netRunner, landingBase, reviewed, rebased string,
) (string, error) {
	want, err := mergedTree(ctx, r, landingBase, reviewed)
	var conflict *MergeConflictError
	if errors.As(err, &conflict) {
		return fmt.Sprintf("reviewed commit %s does not merge cleanly into base %s", reviewed, landingBase), nil
	}
	if err != nil {
		return "", err
	}
	got, err := revParseTree(ctx, r, rebased)
	if err != nil {
		return "", err
	}
	if got != want {
		return fmt.Sprintf("rebased commit %s has tree %s, not the tree %s that reviewed commit %s makes on its base",
			rebased, got, want, reviewed), nil
	}
	return "", nil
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
	oldBlob, newBlob, oldMode, newMode string
}

func (c rawChange) sameModeChange(other rawChange) bool {
	if c.oldMode == other.oldMode {
		return c.newMode == other.newMode
	}
	return c.newMode == c.oldMode && other.newMode == other.oldMode
}

func rebasedBlobMismatch(ctx context.Context, r *netRunner, reviewed, rebased string) (string, error) {
	was, truncated, err := rawTreeChanges(ctx, r, reviewed)
	if err != nil {
		return "", err
	}
	now, truncatedNow, err := rawTreeChanges(ctx, r, rebased)
	if err != nil {
		return "", err
	}
	if truncated || truncatedNow {
		return "a commit's change listing exceeded its bound", nil
	}
	if len(was) != len(now) {
		return fmt.Sprintf("rebased commit %s changes %d paths, reviewed commit %s %d",
			rebased, len(now), reviewed, len(was)), nil
	}
	for path, before := range was {
		after, ok := now[path]
		if !ok {
			return fmt.Sprintf("rebased commit %s does not change %s", rebased, strconv.QuoteToASCII(path)), nil
		}
		if !before.sameModeChange(after) || (before.oldBlob == after.oldBlob && before.newBlob != after.newBlob) {
			return fmt.Sprintf("rebased commit %s changes %s to other content than reviewed commit %s",
				rebased, strconv.QuoteToASCII(path), reviewed), nil
		}
	}
	return "", nil
}

func listCommits(ctx context.Context, r *netRunner, args []string) (commits []string, truncated bool, err error) {
	listing := &truncatingBuffer{remaining: maxCommitListingBytes}
	if err := r.runTo(ctx, listing, args...); err != nil {
		return nil, false, err
	}
	if listing.truncated {
		return nil, true, nil
	}
	commits = strings.Fields(listing.buffer.String())
	for _, commit := range commits {
		if !validCommitSHA(commit) {
			return nil, false, fmt.Errorf("git %s returned an invalid commit name: %w", args[0], ErrGitTransport)
		}
	}
	return commits, false, nil
}

func rawTreeChanges(ctx context.Context, r *netRunner, commit string) (map[string]rawChange, bool, error) {
	return rawTreeDelta(ctx, r, commit)
}

func rawTreeDelta(ctx context.Context, r *netRunner, commit string, other ...string) (map[string]rawChange, bool, error) {
	listing := &truncatingBuffer{remaining: maxRangeDiffListingBytes}
	if err := r.runTo(ctx, listing, append(rawTreeDiffArgs(commit), other...)...); err != nil {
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
		changes[fields[i+1]] = rawChange{oldBlob: meta[2], newBlob: meta[3], oldMode: meta[0], newMode: meta[1]}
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
	tree, err := mergedTree(ctx, r, baseSHA, headSHA)
	if err != nil {
		return "", err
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

func mergedTree(ctx context.Context, r *netRunner, baseSHA, headSHA string) (string, error) {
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
	return tree, nil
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

func firstParentsArgs(excluded, tip string) []string {
	return []string{"rev-list", "--first-parent", excluded + ".." + tip}
}

func firstParentArgs(commit string) []string {
	return []string{"rev-list", "--first-parent", "--max-count=2", commit}
}

func mergeBasesArgs(reviewedBase, reviewedHead string) []string {
	return []string{"merge-base", "--all", reviewedBase, reviewedHead}
}

func seriesArgs(base, head string) []string {
	return []string{"rev-list", "--reverse", base + ".." + head}
}

func seriesMergesArgs(base, head string) []string {
	return []string{"rev-list", "--merges", "--max-count=1", base + ".." + head}
}

func commitObjectArgs(commit string) []string {
	return []string{"cat-file", "commit", commit}
}

func rawTreeDiffArgs(commit string) []string {
	return []string{"diff-tree", "-r", "-z", "--raw", "--no-abbrev", "--no-renames", "--no-commit-id", commit}
}

func rangeDiffArgs(forkPoint, reviewedHead, landingBase, newHead string) []string {
	return []string{
		"range-diff", "--no-color", "--no-notes",
		forkPoint + ".." + reviewedHead, landingBase + ".." + newHead,
	}
}

func mergeTreeArgs(baseSHA, headSHA string) []string {
	return []string{"merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", baseSHA, headSHA}
}
