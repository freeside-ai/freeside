package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

var errMilestoneUnresolved = errors.New("milestone title does not resolve to one milestone")

type filedIssue struct {
	Number      int
	AuthorID    int64
	AuthorType  string
	CreatedAt   time.Time
	PullRequest bool
}

type filedIssueWire struct {
	RepositoryURL string `json:"repository_url"`
	URL           string `json:"url"`
	Number        *int   `json:"number"`
	User          *struct {
		ID   *int64 `json:"id"`
		Type string `json:"type"`
	} `json:"user"`
	CreatedAt   *time.Time `json:"created_at"`
	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

func (w filedIssueWire) issue(baseURL string, repo repoRef) (filedIssue, error) {
	if w.Number == nil || *w.Number <= 0 {
		return filedIssue{}, errors.New("issue carries no positive number")
	}
	if w.User == nil || w.User.ID == nil || *w.User.ID <= 0 || w.User.Type == "" {
		return filedIssue{}, errors.New("issue carries no author identity")
	}
	if w.CreatedAt == nil || w.CreatedAt.IsZero() {
		return filedIssue{}, errors.New("issue carries no creation time")
	}
	repositoryURL := baseURL + "/repos/" + repo.path()
	if w.RepositoryURL != repositoryURL || w.URL != fmt.Sprintf("%s/issues/%d", repositoryURL, *w.Number) {
		return filedIssue{}, errors.New("issue does not prove target repository membership")
	}
	return filedIssue{
		Number: *w.Number, AuthorID: *w.User.ID, AuthorType: w.User.Type,
		CreatedAt: w.CreatedAt.UTC(), PullRequest: w.PullRequest != nil,
	}, nil
}

type issueCreateResult struct {
	Status int
	Header http.Header
	Issue  *filedIssue
}

func (f *forge) newCreateIssueRequest(
	ctx context.Context, repo repoRef, title, body string, labels []string, milestone *int,
) (*http.Request, error) {
	payload := struct {
		Title     string   `json:"title"`
		Body      string   `json:"body"`
		Labels    []string `json:"labels,omitempty"`
		Milestone *int     `json:"milestone,omitempty"`
	}{Title: title, Body: body, Labels: labels, Milestone: milestone}
	req, err := f.newRequest(ctx, http.MethodPost, repo, "/repos/"+repo.path()+"/issues", "", payload)
	if err != nil {
		return nil, fmt.Errorf("create issue: %w", err)
	}
	return req, nil
}

func (f *forge) sendCreateIssue(req *http.Request, repo repoRef) (issueCreateResult, error) {
	resp, err := f.client.Do(req)
	if err != nil {
		return issueCreateResult{}, fmt.Errorf("create issue: %w", err)
	}
	defer drainAndClose(resp.Body)
	result := issueCreateResult{Status: resp.StatusCode, Header: resp.Header}
	if resp.StatusCode != http.StatusCreated {
		return result, nil
	}
	var decoded filedIssueWire
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return result, nil
	}
	issue, err := decoded.issue(f.baseURL, repo)
	if err != nil {
		return result, nil
	}
	result.Issue = &issue
	return result, nil
}

func (f *forge) listIssuesCreatedBy(
	ctx context.Context, repo repoRef, repositoryID int64, login string, since time.Time,
) ([]filedIssue, error) {
	query := url.Values{
		"state":    {"all"},
		"creator":  {login},
		"since":    {since.UTC().Format(time.RFC3339)},
		"per_page": {"100"},
	}
	path := fmt.Sprintf("/repositories/%d/issues?%s", repositoryID, query.Encode())
	apiRoot, err := url.Parse(f.baseURL)
	if err != nil {
		return nil, errors.New("list issues: invalid API root")
	}
	namedPath := apiRoot.EscapedPath() + "/repos/" + repo.path() + "/issues"
	wire, _, _, _, err := fetchConditionalListScoped[filedIssueWire](ctx, f, repo, path, "", true, namedPath)
	if err != nil {
		return nil, fmt.Errorf("list issues: %w", err)
	}
	issues := make([]filedIssue, 0, len(wire))
	for _, element := range wire {
		issue, err := element.issue(f.baseURL, repo)
		if err != nil {
			return nil, fmt.Errorf("list issues: %w", err)
		}
		issues = append(issues, issue)
	}
	return issues, nil
}

func (f *forge) getMilestoneNumber(ctx context.Context, repo repoRef, title string) (int, error) {
	path := "/repos/" + repo.path() + "/milestones?state=all&per_page=100"
	milestones, _, _, _, err := fetchConditionalList[struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
	}](ctx, f, repo, path, "")
	if err != nil {
		return 0, fmt.Errorf("list milestones: %w", err)
	}
	number, matches := 0, 0
	for _, milestone := range milestones {
		if milestone.Title == title {
			number = milestone.Number
			matches++
		}
	}
	if matches != 1 || number <= 0 {
		return 0, fmt.Errorf("list milestones: %w", errMilestoneUnresolved)
	}
	return number, nil
}
