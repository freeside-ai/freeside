package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type listRead[E any] struct {
	Items       []E
	ETag        string
	NotModified bool
}

type PullReview struct {
	ID          int64
	AuthorID    int64
	AuthorLogin string
	State       string
	Body        string
	CommitID    string
	SubmittedAt time.Time
}

type PullReviewComment struct {
	ID                int64
	ReviewID          int64
	InReplyToID       int64
	AuthorID          int64
	AuthorLogin       string
	Path              string
	StartLine         int
	Line              int
	Body              string
	CommitID          string
	OriginalCommitID  string
	OriginalStartLine int
	OriginalLine      int
	CreatedAt         time.Time
}

type PullDescriptionReaction struct {
	ID          int64
	AuthorLogin string
	Content     string
	CreatedAt   time.Time
}

type PullConversationComment struct {
	ID          int64
	AuthorID    int64
	AuthorLogin string
	Body        string
	CreatedAt   time.Time
}

type reviewResponse struct {
	ID   int64 `json:"id"`
	User struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"user"`
	State       string `json:"state"`
	Body        string `json:"body"`
	CommitID    string `json:"commit_id"`
	SubmittedAt string `json:"submitted_at"`
}

type reviewCommentResponse struct {
	ID   int64 `json:"id"`
	User struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"user"`
	ReviewID          int64  `json:"pull_request_review_id"`
	InReplyToID       int64  `json:"in_reply_to_id"`
	Path              string `json:"path"`
	StartLine         *int   `json:"start_line"`
	Line              *int   `json:"line"`
	OriginalStartLine *int   `json:"original_start_line"`
	OriginalLine      *int   `json:"original_line"`
	Body              string `json:"body"`
	CommitID          string `json:"commit_id"`
	OriginalCommitID  string `json:"original_commit_id"`
	CreatedAt         string `json:"created_at"`
}

func lineOrZero(line *int) int {
	if line == nil {
		return 0
	}
	return *line
}

type reactionResponse struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
}

func (f *forge) getPullReviews(ctx context.Context, repo repoRef, number int, etag string) (listRead[PullReview], error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", repo.path(), number)
	raw, resultETag, notModified, multiPage, err := fetchConditionalList[reviewResponse](ctx, f, repo, path, etag)
	if err != nil {
		return listRead[PullReview]{}, fmt.Errorf("get pull reviews: %w", err)
	}
	if notModified {
		return listRead[PullReview]{NotModified: true, ETag: etag}, nil
	}
	reviews := make([]PullReview, 0, len(raw))
	for _, rv := range raw {
		if rv.SubmittedAt == "" {
			continue
		}
		submitted, err := time.Parse(time.RFC3339, rv.SubmittedAt)
		if err != nil {
			return listRead[PullReview]{}, fmt.Errorf("get pull reviews: parse submitted_at: %w", err)
		}
		reviews = append(reviews, PullReview{
			ID: rv.ID, AuthorID: rv.User.ID, AuthorLogin: rv.User.Login, State: rv.State,
			Body: rv.Body, CommitID: rv.CommitID, SubmittedAt: submitted.UTC(),
		})
	}
	if multiPage {
		resultETag = ""
	}
	return listRead[PullReview]{Items: reviews, ETag: resultETag}, nil
}

func (f *forge) getPullReviewComments(ctx context.Context, repo repoRef, number int, etag string) (listRead[PullReviewComment], error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100", repo.path(), number)
	raw, resultETag, notModified, multiPage, err := fetchConditionalList[reviewCommentResponse](ctx, f, repo, path, etag)
	if err != nil {
		return listRead[PullReviewComment]{}, fmt.Errorf("get pull review comments: %w", err)
	}
	if notModified {
		return listRead[PullReviewComment]{NotModified: true, ETag: etag}, nil
	}
	comments := make([]PullReviewComment, 0, len(raw))
	for _, c := range raw {
		created, err := time.Parse(time.RFC3339, c.CreatedAt)
		if err != nil {
			return listRead[PullReviewComment]{}, fmt.Errorf("get pull review comments: parse created_at: %w", err)
		}
		comments = append(comments, PullReviewComment{
			ID: c.ID, ReviewID: c.ReviewID, InReplyToID: c.InReplyToID,
			AuthorID: c.User.ID, AuthorLogin: c.User.Login,
			Path: c.Path, StartLine: lineOrZero(c.StartLine), Line: lineOrZero(c.Line), Body: c.Body,
			CommitID: c.CommitID, OriginalCommitID: c.OriginalCommitID,
			OriginalStartLine: lineOrZero(c.OriginalStartLine), OriginalLine: lineOrZero(c.OriginalLine),
			CreatedAt: created.UTC(),
		})
	}
	if multiPage {
		resultETag = ""
	}
	return listRead[PullReviewComment]{Items: comments, ETag: resultETag}, nil
}

type conversationCommentResponse struct {
	IssueURL string `json:"issue_url"`
	ID       int64  `json:"id"`
	User     struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"user"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

func (f *forge) getPullConversationComments(ctx context.Context, repo repoRef, number int, etag string) (listRead[PullConversationComment], error) {
	path := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo.path(), number)
	raw, resultETag, notModified, multiPage, err := fetchConditionalList[conversationCommentResponse](ctx, f, repo, path, etag)
	if err != nil {
		return listRead[PullConversationComment]{}, fmt.Errorf("get pull conversation comments: %w", err)
	}
	if notModified {
		return listRead[PullConversationComment]{NotModified: true, ETag: etag}, nil
	}
	issueURL := fmt.Sprintf("%s/repos/%s/issues/%d", f.baseURL, repo.path(), number)
	comments := make([]PullConversationComment, 0, len(raw))
	for _, c := range raw {
		if c.IssueURL != issueURL {
			return listRead[PullConversationComment]{}, errors.New("get pull conversation comments: comment belongs to another resource")
		}
		created, err := time.Parse(time.RFC3339, c.CreatedAt)
		if err != nil {
			return listRead[PullConversationComment]{}, fmt.Errorf("get pull conversation comments: parse created_at: %w", err)
		}
		comments = append(comments, PullConversationComment{
			ID: c.ID, AuthorID: c.User.ID, AuthorLogin: c.User.Login, Body: c.Body, CreatedAt: created.UTC(),
		})
	}
	if multiPage {
		resultETag = ""
	}
	return listRead[PullConversationComment]{Items: comments, ETag: resultETag}, nil
}

func (f *forge) getIssueReactions(ctx context.Context, repo repoRef, number int, etag string) (listRead[PullDescriptionReaction], error) {
	path := fmt.Sprintf("/repos/%s/issues/%d/reactions?per_page=100", repo.path(), number)
	raw, resultETag, notModified, _, err := fetchConditionalList[reactionResponse](ctx, f, repo, path, etag)
	if err != nil {
		return listRead[PullDescriptionReaction]{}, fmt.Errorf("get issue reactions: %w", err)
	}
	if notModified {
		return listRead[PullDescriptionReaction]{NotModified: true, ETag: etag}, nil
	}
	reactions := make([]PullDescriptionReaction, 0, len(raw))
	for _, rn := range raw {
		created, err := time.Parse(time.RFC3339, rn.CreatedAt)
		if err != nil {
			return listRead[PullDescriptionReaction]{}, fmt.Errorf("get issue reactions: parse created_at: %w", err)
		}
		reactions = append(reactions, PullDescriptionReaction{
			ID: rn.ID, AuthorLogin: rn.User.Login, Content: rn.Content, CreatedAt: created.UTC(),
		})
	}
	return listRead[PullDescriptionReaction]{Items: reactions, ETag: resultETag}, nil
}

func fetchConditionalList[E any](
	ctx context.Context, f *forge, repo repoRef, basePath, etag string,
) (items []E, resultETag string, notModified, multiPage bool, err error) {
	return fetchConditionalListScoped[E](ctx, f, repo, basePath, etag, false, "")
}

func fetchConditionalListScoped[E any](
	ctx context.Context, f *forge, repo repoRef, basePath, etag string, exactCollection bool, alternateCollectionPath string,
) (items []E, resultETag string, notModified, multiPage bool, err error) {
	const maxPages = 10
	var collection *url.URL
	if exactCollection {
		collection, err = url.Parse(f.baseURL + basePath)
		if err != nil {
			return nil, "", false, false, errors.New("invalid list collection URL")
		}
	}
	path := basePath
	first := true
	for pageNum := 0; ; pageNum++ {
		if pageNum == maxPages {
			return nil, "", false, false, fmt.Errorf("list history exceeds the %d-page read bound", maxPages)
		}
		reqETag := ""
		if first {
			reqETag = etag
		}
		resp, err := f.do(ctx, http.MethodGet, repo, path, reqETag, nil)
		if err != nil {
			return nil, "", false, false, err
		}
		if first && resp.StatusCode == http.StatusNotModified {
			drainAndClose(resp.Body)
			return nil, etag, true, false, nil
		}
		if resp.StatusCode != http.StatusOK {
			refused := resp.StatusCode == http.StatusForbidden && !forbiddenByRateLimit(resp.Header)
			drainAndClose(resp.Body)
			return nil, "", false, false, &APIError{Status: resp.StatusCode, RequestPath: path, refused: refused}
		}
		var batch []E
		decodeErr := decodeResponse(resp.Body, &batch)
		next := nextPageLink(resp.Header.Get("Link"))
		pageETag := resp.Header.Get("ETag")
		drainAndClose(resp.Body)
		if decodeErr != nil {
			return nil, "", false, false, fmt.Errorf("decode response: %w", decodeErr)
		}
		if exactCollection {
			next, err = exactNextPageLink(resp.Header.Values("Link"))
			if err != nil {
				return nil, "", false, false, err
			}
		}
		if batch == nil {
			return nil, "", false, false, errors.New("response is not a list")
		}
		if first {
			resultETag = pageETag
			first = false
		}
		items = append(items, batch...)
		if next == "" {
			return items, resultETag, false, pageNum > 0, nil
		}
		if !strings.HasPrefix(next, f.baseURL+"/") {
			return nil, "", false, false, errors.New("next page is outside the API root")
		}
		if exactCollection {
			target, parseErr := url.Parse(next)
			if parseErr != nil || target.Scheme != collection.Scheme || target.Host != collection.Host ||
				target.User != nil || target.Fragment != "" || (target.EscapedPath() != collection.EscapedPath() && target.EscapedPath() != alternateCollectionPath) ||
				!nextCollectionPage(collection, target, pageNum+2) {
				return nil, "", false, false, errors.New("next page is outside the list collection")
			}
			path = strings.SplitN(basePath, "?", 2)[0] + "?" + target.RawQuery
			continue
		}
		path = strings.TrimPrefix(next, f.baseURL)
	}
}

func exactNextPageLink(headers []string) (string, error) {
	next := ""
	for _, header := range headers {
		for _, entry := range strings.Split(header, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" || !strings.HasPrefix(entry, "<") {
				return "", errors.New("malformed next page link")
			}
			end := strings.IndexByte(entry, '>')
			if end < 0 {
				return "", errors.New("malformed next page link")
			}
			target, params := entry[1:end], strings.TrimSpace(entry[end+1:])
			if target == "" || !strings.HasPrefix(params, ";") {
				return "", errors.New("malformed next page link")
			}
			parsedTarget, targetErr := url.Parse(target)
			if targetErr != nil {
				return "", errors.New("malformed next page link")
			}
			if _, queryErr := url.ParseQuery(parsedTarget.RawQuery); queryErr != nil {
				return "", errors.New("malformed next page link")
			}
			params = strings.TrimSpace(strings.TrimPrefix(params, ";"))
			if !strings.HasPrefix(params, `rel="`) {
				return "", errors.New("malformed next page link")
			}
			params = strings.TrimPrefix(params, `rel="`)
			quote := strings.IndexByte(params, '"')
			if quote < 0 {
				return "", errors.New("malformed next page link")
			}
			relation, trailing := params[:quote], strings.TrimSpace(params[quote+1:])
			if relation != "next" && relation != "prev" && relation != "first" && relation != "last" {
				return "", errors.New("malformed next page link")
			}
			if trailing != "" {
				return "", errors.New("malformed next page link")
			}
			if relation == "next" {
				if next != "" {
					return "", errors.New("malformed next page link")
				}
				next = target
			}
		}
	}
	return next, nil
}

func nextCollectionPage(collection, target *url.URL, wantPage int) bool {
	collectionQuery, collectionErr := url.ParseQuery(collection.RawQuery)
	targetQuery, targetErr := url.ParseQuery(target.RawQuery)
	if collectionErr != nil || targetErr != nil {
		return false
	}
	pages := targetQuery["page"]
	if len(pages) != 1 || pages[0] != strconv.Itoa(wantPage) {
		return false
	}
	delete(targetQuery, "page")
	return targetQuery.Encode() == collectionQuery.Encode()
}
