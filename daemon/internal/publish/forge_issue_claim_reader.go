package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type EvidenceAuthor struct {
	ID          int64
	Login       string
	Bot         bool
	Association string
}

type IssueClaimComment struct {
	ID     int64
	Author EvidenceAuthor
	Body   string
}

type IssueClosingPull struct {
	Number int
	Author EvidenceAuthor
}

type IssueMentioningPull struct {
	IssueClosingPull
	Body string
}

type IssueClaimEvidence struct {
	Open            bool
	Comments        []IssueClaimComment
	ClosingPulls    []IssueClosingPull
	MentioningPulls []IssueMentioningPull
}

type IssueClaimReader struct {
	forge *forge
}

func NewIssueClaimReader(tokens TokenSource, client *http.Client, baseURL string) *IssueClaimReader {
	return &IssueClaimReader{forge: newForge(tokens, client, baseURL)}
}

func (r *IssueClaimReader) ReadIssueClaims(
	ctx context.Context, repo string, repositoryID int64, number int,
) (IssueClaimEvidence, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return IssueClaimEvidence{}, fmt.Errorf("read issue claims: %w", err)
	}
	if repositoryID <= 0 || number <= 0 {
		return IssueClaimEvidence{}, errors.New("read issue claims: repository id or issue number is not positive")
	}
	evidence, err := r.forge.issueClaimPulls(ctx, ref, repositoryID, number)
	if err != nil {
		return IssueClaimEvidence{}, fmt.Errorf("read issue claims: pull requests: %w", err)
	}
	if !evidence.Open {
		return IssueClaimEvidence{}, nil
	}
	evidence.Comments, err = r.forge.issueClaimComments(ctx, ref, number)
	if err != nil {
		return IssueClaimEvidence{}, fmt.Errorf("read issue claims: comments: %w", err)
	}
	return evidence, nil
}

func (r *IssueClaimReader) CanWrite(ctx context.Context, repo string, author EvidenceAuthor) (bool, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return false, fmt.Errorf("read author permission: %w", err)
	}
	path := fmt.Sprintf("/repos/%s/collaborators/%s/permission", ref.path(), url.PathEscape(author.Login))
	resp, err := r.forge.do(ctx, http.MethodGet, ref, path, "", nil)
	if err != nil {
		return false, fmt.Errorf("read author permission: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("read author permission: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var decoded struct {
		Permission string `json:"permission"`
		User       *struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return false, fmt.Errorf("read author permission: decode response: %w", err)
	}
	if decoded.User == nil || decoded.User.ID != author.ID {
		return false, errors.New("read author permission: answer names another account")
	}
	switch decoded.Permission {
	case "admin", "write":
		return true, nil
	case "read", "none":
		return false, nil
	}
	return false, errors.New("read author permission: unknown permission")
}

type issueClaimCommentWire struct {
	IssueURL string `json:"issue_url"`
	ID       int64  `json:"id"`
	User     *struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	AuthorAssociation string `json:"author_association"`
	Body              string `json:"body"`
}

func (f *forge) issueClaimComments(ctx context.Context, ref repoRef, number int) ([]IssueClaimComment, error) {
	path := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", ref.path(), number)
	raw, _, _, _, err := fetchConditionalList[issueClaimCommentWire](ctx, f, ref, path, "")
	if err != nil {
		return nil, err
	}
	issueURL := fmt.Sprintf("%s/repos/%s/issues/%d", f.baseURL, ref.path(), number)
	comments := make([]IssueClaimComment, 0, len(raw))
	for _, c := range raw {
		if !strings.EqualFold(c.IssueURL, issueURL) {
			return nil, errors.New("comment belongs to another resource")
		}
		if c.ID <= 0 || c.AuthorAssociation == "" {
			return nil, errors.New("comment carries no id or author association")
		}
		comment := IssueClaimComment{
			ID: c.ID, Body: c.Body, Author: EvidenceAuthor{Association: c.AuthorAssociation},
		}
		if c.User != nil {
			comment.Author.ID, comment.Author.Login, comment.Author.Bot = c.User.ID, c.User.Login, c.User.Type == "Bot"
		}
		comments = append(comments, comment)
	}
	return comments, nil
}

type claimPullWire struct {
	TypeName          string `json:"__typename"`
	Number            int    `json:"number"`
	State             string `json:"state"`
	Body              string `json:"body"`
	AuthorAssociation string `json:"authorAssociation"`
	Author            *struct {
		TypeName   string `json:"__typename"`
		Login      string `json:"login"`
		DatabaseID int64  `json:"databaseId"`
	} `json:"author"`
	Repository *struct {
		DatabaseID int64 `json:"databaseId"`
	} `json:"repository"`
}

type claimPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

const issueClaimPullsQuery = `query($owner: String!, $name: String!, $number: Int!, $closing: String, $mentions: String) {
  repository(owner: $owner, name: $name) {
    databaseId
    issue(number: $number) {
      number
      state
      closedByPullRequestsReferences(first: 100, after: $closing, includeClosedPrs: false) {
        pageInfo { hasNextPage endCursor }
        nodes { ...claimPull }
      }
      timelineItems(first: 100, after: $mentions, itemTypes: [CROSS_REFERENCED_EVENT]) {
        pageInfo { hasNextPage endCursor }
        nodes { ... on CrossReferencedEvent { source { __typename ...claimPull } } }
      }
    }
  }
}
fragment claimPull on PullRequest {
  __typename
  number
  state
  body
  authorAssociation
  author { __typename login ... on Bot { databaseId } ... on User { databaseId } }
  repository { databaseId }
}`

func (f *forge) issueClaimPulls(
	ctx context.Context, ref repoRef, repositoryID int64, number int,
) (IssueClaimEvidence, error) {
	const maxPages = 10
	var (
		evidence          IssueClaimEvidence
		closing, mentions claimPageInfo
	)
	for page := 0; ; page++ {
		if page == maxPages {
			return IssueClaimEvidence{}, fmt.Errorf("list history exceeds the %d-page read bound", maxPages)
		}
		issue, err := f.issueClaimPullPage(ctx, ref, repositoryID, number, closing.EndCursor, mentions.EndCursor)
		if err != nil {
			return IssueClaimEvidence{}, err
		}
		if issue.State != "OPEN" {
			return IssueClaimEvidence{}, nil
		}
		evidence.Open = true
		if page == 0 || closing.HasNextPage {
			for _, pull := range issue.ClosingPulls.Nodes {
				claim, ok, err := pull.openIn(repositoryID)
				if err != nil {
					return IssueClaimEvidence{}, err
				}
				if ok {
					evidence.ClosingPulls = append(evidence.ClosingPulls, claim)
				}
			}
			if closing, err = closing.advance(issue.ClosingPulls.PageInfo); err != nil {
				return IssueClaimEvidence{}, err
			}
		}
		if page == 0 || mentions.HasNextPage {
			for _, event := range issue.Timeline.Nodes {
				if event.Source == nil || event.Source.TypeName != "PullRequest" {
					continue
				}
				claim, ok, err := event.Source.openIn(repositoryID)
				if err != nil {
					return IssueClaimEvidence{}, err
				}
				if ok {
					evidence.MentioningPulls = append(evidence.MentioningPulls,
						IssueMentioningPull{IssueClosingPull: claim, Body: event.Source.Body})
				}
			}
			if mentions, err = mentions.advance(issue.Timeline.PageInfo); err != nil {
				return IssueClaimEvidence{}, err
			}
		}
		if !closing.HasNextPage && !mentions.HasNextPage {
			return evidence, nil
		}
	}
}

func (p claimPageInfo) advance(next claimPageInfo) (claimPageInfo, error) {
	if next.HasNextPage && (next.EndCursor == "" || next.EndCursor == p.EndCursor) {
		return claimPageInfo{}, errors.New("page cursor does not advance")
	}
	if next.EndCursor == "" {
		next.EndCursor = p.EndCursor
	}
	return next, nil
}

func (p *claimPullWire) openIn(repositoryID int64) (IssueClosingPull, bool, error) {
	if p == nil || p.Repository == nil || p.Number <= 0 || p.State == "" || p.AuthorAssociation == "" {
		return IssueClosingPull{}, false, errors.New("pull request carries no number, state, author association, or repository")
	}
	if p.State != "OPEN" || p.Repository.DatabaseID != repositoryID {
		return IssueClosingPull{}, false, nil
	}
	pull := IssueClosingPull{Number: p.Number, Author: EvidenceAuthor{Association: p.AuthorAssociation}}
	if p.Author != nil {
		pull.Author.ID, pull.Author.Login, pull.Author.Bot = p.Author.DatabaseID, p.Author.Login, p.Author.TypeName == "Bot"
	}
	return pull, true, nil
}

type claimIssueWire struct {
	Number       int    `json:"number"`
	State        string `json:"state"`
	ClosingPulls *struct {
		PageInfo claimPageInfo    `json:"pageInfo"`
		Nodes    []*claimPullWire `json:"nodes"`
	} `json:"closedByPullRequestsReferences"`
	Timeline *struct {
		PageInfo claimPageInfo `json:"pageInfo"`
		Nodes    []struct {
			Source *claimPullWire `json:"source"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

func (f *forge) issueClaimPullPage(
	ctx context.Context, ref repoRef, repositoryID int64, number int, closingCursor, mentionsCursor string,
) (*claimIssueWire, error) {
	const path = "/graphql"
	optional := func(cursor string) *string {
		if cursor == "" {
			return nil
		}
		return &cursor
	}
	body := struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}{issueClaimPullsQuery, map[string]any{
		"owner": ref.owner, "name": ref.name, "number": number,
		"closing": optional(closingCursor), "mentions": optional(mentionsCursor),
	}}
	resp, err := f.do(ctx, http.MethodPost, ref, path, "", body)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, RequestPath: path}
	}
	var decoded struct {
		Data struct {
			Repository *struct {
				DatabaseID int64           `json:"databaseId"`
				Issue      *claimIssueWire `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct{} `json:"errors"`
	}
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return nil, fmt.Errorf("decode query response: %w", err)
	}
	if len(decoded.Errors) != 0 {
		return nil, errors.New("query answered errors")
	}
	repository := decoded.Data.Repository
	if repository == nil || repository.Issue == nil {
		return nil, errors.New("query found no such issue")
	}
	if repository.DatabaseID != repositoryID {
		return nil, fmt.Errorf("query answered for repository id %d, want %d", repository.DatabaseID, repositoryID)
	}
	issue := repository.Issue
	if issue.Number != number || (issue.State != "OPEN" && issue.State != "CLOSED") ||
		issue.ClosingPulls == nil || issue.Timeline == nil {
		return nil, errors.New("query response is incomplete")
	}
	return issue, nil
}
