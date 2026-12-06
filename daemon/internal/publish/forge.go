package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type forge struct {
	tokens  TokenSource
	client  *http.Client
	baseURL string
}

func newForge(ts TokenSource, client *http.Client, baseURL string) *forge {
	return &forge{tokens: ts, client: noRedirect(client), baseURL: baseURL}
}

type repoRef struct {
	owner string
	name  string
}

func parseRepo(s string) (repoRef, error) {
	owner, name, ok := strings.Cut(s, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return repoRef{}, fmt.Errorf("repository %q is not owner/name", s)
	}
	return repoRef{owner: owner, name: name}, nil
}

func (r repoRef) path() string { return r.owner + "/" + r.name }

func (f *forge) do(ctx context.Context, method string, repo repoRef, path, etag string, body any) (*http.Response, error) {
	req, err := f.newRequest(ctx, method, repo, path, etag, body)
	if err != nil {
		return nil, err
	}
	return f.client.Do(req)
}

func (f *forge) newRequest(ctx context.Context, method string, repo repoRef, path, etag string, body any) (*http.Request, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request: %w", err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, f.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	tok, err := f.tokens.Token(ctx, repo.path())
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token.Reveal())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	return req, nil
}

type refState struct {
	Exists      bool
	SHA         string
	ETag        string
	NotModified bool
}

func (f *forge) getRef(ctx context.Context, repo repoRef, branch, etag string) (refState, error) {
	path := "/repos/" + repo.path() + "/git/ref/heads/" + url.PathEscape(branch)
	resp, err := f.do(ctx, http.MethodGet, repo, path, etag, nil)
	if err != nil {
		return refState{}, fmt.Errorf("get ref: %w", err)
	}
	defer drainAndClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
		var decoded struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		if err := decodeResponse(resp.Body, &decoded); err != nil {
			return refState{}, fmt.Errorf("get ref: decode response: %w", err)
		}
		if decoded.Ref != "refs/heads/"+branch {
			return refState{}, errors.New("get ref: response names a different ref")
		}
		if decoded.Object.SHA == "" {
			return refState{}, errors.New("get ref: response carries no object sha")
		}
		return refState{Exists: true, SHA: decoded.Object.SHA, ETag: resp.Header.Get("ETag")}, nil
	case http.StatusNotModified:
		return refState{NotModified: true, ETag: etag}, nil
	case http.StatusNotFound:
		return refState{}, nil
	}
	return refState{}, fmt.Errorf("get ref: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
}

func (f *forge) createRef(ctx context.Context, repo repoRef, branch, sha string) error {
	path := "/repos/" + repo.path() + "/git/refs"
	resp, err := f.do(ctx, http.MethodPost, repo, path, "", map[string]string{
		"ref": "refs/heads/" + branch,
		"sha": sha,
	})
	if err != nil {
		return fmt.Errorf("create ref: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("create ref: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return fmt.Errorf("create ref: decode response: %w", err)
	}
	if decoded.Ref != "refs/heads/"+branch || decoded.Object.SHA != sha {
		return errors.New("create ref: response does not echo the requested ref and commit")
	}
	return nil
}

type prState struct {
	Number         int
	State          string
	Title          string
	Body           string
	HeadRef        string
	HeadSHA        string
	HeadRepo       string
	BaseRef        string
	BaseRepo       string
	BaseRepoID     int64
	Merged         bool
	MergeCommitSHA string
	Draft          bool
	NodeID         string
	Labels         []string
}

type prResponse struct {
	Number         int     `json:"number"`
	State          string  `json:"state"`
	Title          string  `json:"title"`
	Body           string  `json:"body"`
	Draft          *bool   `json:"draft"`
	NodeID         string  `json:"node_id"`
	MergedAt       *string `json:"merged_at"`
	MergeCommitSHA string  `json:"merge_commit_sha"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (r prResponse) state() prState {
	merged := r.MergedAt != nil
	mergeCommit := ""
	if merged {
		mergeCommit = r.MergeCommitSHA
	}
	var labels []string
	for _, label := range r.Labels {
		labels = append(labels, label.Name)
	}
	return prState{
		Number:         r.Number,
		State:          r.State,
		Title:          r.Title,
		Body:           r.Body,
		HeadRef:        r.Head.Ref,
		HeadSHA:        r.Head.SHA,
		HeadRepo:       r.Head.Repo.FullName,
		BaseRef:        r.Base.Ref,
		BaseRepo:       r.Base.Repo.FullName,
		BaseRepoID:     r.Base.Repo.ID,
		Merged:         merged,
		MergeCommitSHA: mergeCommit,
		Draft:          *r.Draft,
		NodeID:         r.NodeID,
		Labels:         labels,
	}
}

func (f *forge) listPRsByHead(ctx context.Context, repo repoRef, branch string) ([]prState, error) {
	path := "/repos/" + repo.path() + "/pulls?head=" + url.QueryEscape(repo.owner+":"+branch) + "&state=all&per_page=100"
	resp, err := f.do(ctx, http.MethodGet, repo, path, "", nil)
	if err != nil {
		return nil, fmt.Errorf("list pulls: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list pulls: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded []prResponse
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return nil, fmt.Errorf("list pulls: decode response: %w", err)
	}
	if decoded == nil {
		return nil, errors.New("list pulls: response is not a list")
	}
	states := make([]prState, 0, len(decoded))
	for _, pr := range decoded {
		if pr.Head.Ref != branch || pr.Head.Repo.FullName != repo.path() {
			continue
		}
		if pr.Number <= 0 || pr.State == "" || pr.Head.SHA == "" || pr.Draft == nil {
			return nil, errors.New("list pulls: response row is malformed")
		}
		states = append(states, pr.state())
	}
	return states, nil
}

type repoIDResponse struct {
	ID int64 `json:"id"`
}

func (f *forge) getRepositoryID(ctx context.Context, repo repoRef) (int64, error) {
	path := "/repos/" + repo.path()
	resp, err := f.do(ctx, http.MethodGet, repo, path, "", nil)
	if err != nil {
		return 0, fmt.Errorf("get repository id: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("get repository id: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded repoIDResponse
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return 0, fmt.Errorf("get repository id: decode response: %w", err)
	}
	if decoded.ID <= 0 {
		return 0, errors.New("get repository id: response carries no positive repository id")
	}
	return decoded.ID, nil
}

type repoDefaultBranchResponse struct {
	ID            int64  `json:"id"`
	DefaultBranch string `json:"default_branch"`
}

func (f *forge) getRepositoryDefaultBranch(ctx context.Context, repo repoRef) (int64, string, error) {
	path := "/repos/" + repo.path()
	resp, err := f.do(ctx, http.MethodGet, repo, path, "", nil)
	if err != nil {
		return 0, "", fmt.Errorf("get repository default branch: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("get repository default branch: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded repoDefaultBranchResponse
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return 0, "", fmt.Errorf("get repository default branch: decode response: %w", err)
	}
	if decoded.ID <= 0 || strings.TrimSpace(decoded.DefaultBranch) == "" {
		return 0, "", errors.New("get repository default branch: response carries no repository id or default branch")
	}
	return decoded.ID, decoded.DefaultBranch, nil
}

type repoVisibilityResponse struct {
	Visibility string `json:"visibility"`
	Private    *bool  `json:"private"`
}

func (f *forge) getRepositoryVisibility(ctx context.Context, repo repoRef) (repoVisibilityResponse, error) {
	path := "/repos/" + repo.path()
	resp, err := f.do(ctx, http.MethodGet, repo, path, "", nil)
	if err != nil {
		return repoVisibilityResponse{}, fmt.Errorf("get repository visibility: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return repoVisibilityResponse{}, fmt.Errorf("get repository visibility: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded repoVisibilityResponse
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return repoVisibilityResponse{}, fmt.Errorf("get repository visibility: decode response: %w", err)
	}
	return decoded, nil
}

type prRead struct {
	PR          prState
	ETag        string
	NotModified bool
}

func (f *forge) getPR(ctx context.Context, repo repoRef, number int, etag string) (prRead, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo.path(), number)
	resp, err := f.do(ctx, http.MethodGet, repo, path, etag, nil)
	if err != nil {
		return prRead{}, fmt.Errorf("get pull: %w", err)
	}
	defer drainAndClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
		var decoded prResponse
		if err := decodeResponse(resp.Body, &decoded); err != nil {
			return prRead{}, fmt.Errorf("get pull: decode response: %w", err)
		}
		if decoded.Number != number {
			return prRead{}, errors.New("get pull: response names a different pull number")
		}
		if decoded.Draft == nil {
			return prRead{}, errors.New("get pull: response carries no draft state")
		}
		return prRead{PR: decoded.state(), ETag: resp.Header.Get("ETag")}, nil
	case http.StatusNotModified:
		return prRead{NotModified: true, ETag: etag}, nil
	}
	return prRead{}, fmt.Errorf("get pull: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
}

func (f *forge) createPR(ctx context.Context, repo repoRef, branch, base, title, body string, draft bool) (prState, error) {
	path := "/repos/" + repo.path() + "/pulls"
	resp, err := f.do(ctx, http.MethodPost, repo, path, "", map[string]any{
		"title": title,
		"head":  branch,
		"base":  base,
		"body":  body,
		"draft": draft,
	})
	if err != nil {
		return prState{}, fmt.Errorf("create pull: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		return prState{}, fmt.Errorf("create pull: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded prResponse
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return prState{}, fmt.Errorf("create pull: decode response: %w", err)
	}
	if decoded.Number <= 0 {
		return prState{}, errors.New("create pull: response carries no pull number")
	}
	if decoded.Draft == nil {
		return prState{}, errors.New("create pull: response carries no draft state")
	}
	return decoded.state(), nil
}

func (f *forge) updatePR(ctx context.Context, repo repoRef, number int, title, body string) (prState, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo.path(), number)
	resp, err := f.do(ctx, http.MethodPatch, repo, path, "", map[string]string{
		"title": title,
		"body":  body,
	})
	if err != nil {
		return prState{}, fmt.Errorf("update pull: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return prState{}, fmt.Errorf("update pull: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded prResponse
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return prState{}, fmt.Errorf("update pull: decode response: %w", err)
	}
	if decoded.Number != number {
		return prState{}, errors.New("update pull: response names a different pull number")
	}
	if decoded.Draft == nil {
		return prState{}, errors.New("update pull: response carries no draft state")
	}
	return decoded.state(), nil
}

func (f *forge) setPRDraft(ctx context.Context, repo repoRef, number int, nodeID string, draft bool) error {
	if nodeID == "" {
		return errors.New("set pull draft: pull request carries no node id")
	}
	const path = "/graphql"
	mutation := `mutation($id: ID!) {
  markPullRequestReadyForReview(input: {pullRequestId: $id}) {
    pullRequest { number isDraft repository { nameWithOwner } }
  }
}`
	if draft {
		mutation = `mutation($id: ID!) {
  convertPullRequestToDraft(input: {pullRequestId: $id}) {
    pullRequest { number isDraft repository { nameWithOwner } }
  }
}`
	}
	body := struct {
		Query     string `json:"query"`
		Variables struct {
			ID string `json:"id"`
		} `json:"variables"`
	}{Query: mutation}
	body.Variables.ID = nodeID

	resp, err := f.do(ctx, http.MethodPost, repo, path, "", body)
	if err != nil {
		return fmt.Errorf("set pull draft: request: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("set pull draft: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}

	type pullResult struct {
		Number     int   `json:"number"`
		IsDraft    *bool `json:"isDraft"`
		Repository *struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
	}
	var decoded struct {
		Errors []struct{} `json:"errors"`
		Data   struct {
			MarkReady *struct {
				PullRequest *pullResult `json:"pullRequest"`
			} `json:"markPullRequestReadyForReview"`
			ConvertToDraft *struct {
				PullRequest *pullResult `json:"pullRequest"`
			} `json:"convertPullRequestToDraft"`
		} `json:"data"`
	}
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return fmt.Errorf("set pull draft: decode response: %w", err)
	}
	if len(decoded.Errors) != 0 {
		return errors.New("set pull draft: GraphQL response carries errors")
	}
	var result *pullResult
	if draft {
		if decoded.Data.ConvertToDraft != nil {
			result = decoded.Data.ConvertToDraft.PullRequest
		}
	} else {
		if decoded.Data.MarkReady != nil {
			result = decoded.Data.MarkReady.PullRequest
		}
	}
	if result == nil {
		return errors.New("set pull draft: response carries no pull request for the requested mutation")
	}
	if result.Number != number {
		return errors.New("set pull draft: response names a different pull number")
	}
	if result.Repository == nil {
		return errors.New("set pull draft: response carries no repository")
	}
	if result.Repository.NameWithOwner != repo.path() {
		return errors.New("set pull draft: response names a different repository")
	}
	if result.IsDraft == nil {
		return errors.New("set pull draft: response carries no draft state")
	}
	if *result.IsDraft != draft {
		return fmt.Errorf("set pull draft: pull request draft state did not converge to %t: %w", draft, ErrPublicationConflict)
	}
	return nil
}

const maxForgeResponseBytes = 16 << 20

func decodeResponse(r io.Reader, v any) error {
	err := strictjson.DecodeReaderAllowingUnknownFields(
		r, v, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxForgeResponseBytes),
	)
	if errors.Is(err, strictjson.ErrLimitExceeded) {
		return errors.New("response exceeds the 16777216-byte bound")
	}
	if errors.Is(err, strictjson.ErrTrailingData) {
		return errors.New("trailing data after the response document")
	}
	return err
}
