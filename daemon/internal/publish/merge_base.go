package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

func (r *Reconciler) MergeBase(ctx context.Context, repo, baseRef, headSHA string) (string, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return "", fmt.Errorf("merge base: %w", err)
	}
	if baseRef == "" || !validCommitSHA(headSHA) {
		return "", fmt.Errorf("merge base: invalid comparison %q...%q", baseRef, headSHA)
	}
	return r.forge.mergeBase(ctx, ref, baseRef, headSHA)
}

func (f *forge) mergeBase(ctx context.Context, repo repoRef, baseRef, headSHA string) (string, error) {
	path := "/repos/" + repo.path() + "/compare/" + url.PathEscape(baseRef) + "..." + headSHA + "?per_page=1"
	resp, err := f.do(ctx, http.MethodGet, repo, path, "", nil)
	if err != nil {
		return "", fmt.Errorf("merge base: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("merge base: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded struct {
		MergeBaseCommit struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return "", fmt.Errorf("merge base: decode response: %w", err)
	}
	if !validCommitSHA(decoded.MergeBaseCommit.SHA) {
		return "", errors.New("merge base: response names no commit")
	}
	return decoded.MergeBaseCommit.SHA, nil
}
