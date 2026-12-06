package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	MaxOpenIssueTitleBytes   = 256
	MaxOpenIssueExcerptBytes = 1024
	MaxOpenIssueListing      = 100
)

type OpenIssue struct {
	Number      int
	Title       string
	BodyExcerpt string
}

type OpenIssueListing struct {
	Issues    []OpenIssue
	Truncated bool
}

type OpenIssueLister struct {
	forge *forge
}

func NewOpenIssueLister(tokens TokenSource, client *http.Client, baseURL string) *OpenIssueLister {
	return &OpenIssueLister{forge: newForge(tokens, client, baseURL)}
}

type openIssueWire struct {
	RepositoryURL string  `json:"repository_url"`
	URL           string  `json:"url"`
	Number        *int    `json:"number"`
	Title         *string `json:"title"`
	Body          *string `json:"body"`
	PullRequest   *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

func (l *OpenIssueLister) ListOpenIssues(
	ctx context.Context, repo string, repositoryID int64, exclude, limit int,
) (OpenIssueListing, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return OpenIssueListing{}, fmt.Errorf("list open issues: %w", err)
	}
	if repositoryID <= 0 {
		return OpenIssueListing{}, errors.New("list open issues: repository id is not positive")
	}
	if limit < 1 || limit > MaxOpenIssueListing {
		return OpenIssueListing{}, fmt.Errorf("list open issues: limit %d is outside 1..%d", limit, MaxOpenIssueListing)
	}
	query := url.Values{
		"state":     {"open"},
		"sort":      {"updated"},
		"direction": {"desc"},
		"per_page":  {strconv.Itoa(limit)},
	}
	path := fmt.Sprintf("/repositories/%d/issues?%s", repositoryID, query.Encode())
	resp, err := l.forge.do(ctx, http.MethodGet, ref, path, "", nil)
	if err != nil {
		return OpenIssueListing{}, fmt.Errorf("list open issues: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return OpenIssueListing{}, fmt.Errorf("list open issues: %w",
			&APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var wire []openIssueWire
	err = strictjson.DecodeReaderAllowingUnknownFields(
		resp.Body, &wire, strictjson.RejectInvalidUTF8, strictjson.Limit(maxForgeResponseBytes))
	if err != nil {
		return OpenIssueListing{}, errors.New("list open issues: response does not decode")
	}
	if len(wire) > limit {
		return OpenIssueListing{}, errors.New("list open issues: response exceeds the requested page size")
	}
	repositoryURL := l.forge.baseURL + "/repos/" + ref.path()
	listing := OpenIssueListing{
		Issues:    make([]OpenIssue, 0, len(wire)),
		Truncated: nextPageLink(resp.Header.Get("Link")) != "",
	}
	seen := make(map[int]bool, len(wire))
	for _, element := range wire {
		if element.Number == nil || *element.Number <= 0 {
			return OpenIssueListing{}, errors.New("list open issues: element carries no positive number")
		}
		number := *element.Number
		if element.RepositoryURL != repositoryURL || element.URL != fmt.Sprintf("%s/issues/%d", repositoryURL, number) {
			return OpenIssueListing{}, errors.New("list open issues: element does not prove repository membership")
		}
		if seen[number] {
			return OpenIssueListing{}, errors.New("list open issues: response repeats an issue number")
		}
		seen[number] = true
		if element.PullRequest != nil || number == exclude {
			continue
		}
		if element.Title == nil {
			return OpenIssueListing{}, errors.New("list open issues: element carries no title")
		}
		var body string
		if element.Body != nil {
			body = *element.Body
		}
		listing.Issues = append(listing.Issues, OpenIssue{
			Number:      number,
			Title:       cutAtRune(strings.Map(controlToSpace, *element.Title), MaxOpenIssueTitleBytes),
			BodyExcerpt: cutAtRune(body, MaxOpenIssueExcerptBytes),
		})
	}
	return listing, nil
}

func controlToSpace(r rune) rune {
	if unicode.IsControl(r) {
		return ' '
	}
	return r
}

func cutAtRune(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
