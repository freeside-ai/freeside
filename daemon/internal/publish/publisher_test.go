package publish_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

// fixedTokenSource hands out one static token; publisher tests do not
// exercise minting.
type fixedTokenSource struct{ token publish.InstallationToken }

func (s fixedTokenSource) Token(context.Context, string) (publish.InstallationToken, error) {
	return s.token, nil
}

func testTokenSource() publish.TokenSource {
	return fixedTokenSource{token: publish.InstallationToken{
		Token:     publish.Secret(fixtureTokenValue),
		ExpiresAt: fixtureTime.Add(time.Hour),
		Repo:      "evidence-repo",
	}}
}

// fakePR is one pull request held by the fake forge. HeadRepo empty
// means the PR's head lives in the repository itself; a fork PR sets
// it to the fork's full name.
type fakePR struct {
	Number   int
	State    string
	Title    string
	Body     string
	HeadRef  string
	HeadSHA  string
	HeadRepo string
	BaseRef  string // empty means "main"
	// BaseRepoID is the base repository's numeric identity; zero emits a
	// response whose base repo carries id 0.
	BaseRepoID int64
	MergedAt   string // empty means unmerged
	// MergeCommitSHA is emitted whenever set, merged or not: GitHub
	// populates it with a test-merge commit on unmerged PRs, which is
	// exactly what the reconciler must suppress.
	MergeCommitSHA string
	// Draft is emitted as the response's draft bit; the zero value false is
	// the Part C wanted state, so most fixtures leave it unset.
	Draft bool
	// NodeID is emitted as the PR's GraphQL global id; setPRDraft binds it, so
	// a fixture that drives the draft mutation must set it.
	NodeID string
	// Labels are emitted as the response's label objects, by name.
	Labels []string
}

// fakeIssueEvent is one row of an issue's REST event list; CommitID nil is a
// closure with no direct commit attribution.
type fakeIssueEvent struct {
	Event    string
	CommitID *string
	NodeID   string
}

type fakeIssue struct {
	State  string
	Title  string
	Body   *string
	Events []fakeIssueEvent
	Labels []string
	// ResponseStatus and ResponseBody let returned-object tests serve a
	// malformed response without changing the other fake issue fields.
	ResponseStatus int
	ResponseBody   string
	// IsPR marks the number as secretly a pull request: the issues API
	// serves both, flagged by a pull_request object.
	IsPR bool
}

type fakeGraphQLResponse struct {
	Status int
	Body   string
}

// fakeGitHub is a stateful in-memory GitHub for the endpoints the
// publisher and reconciler drive: branch refs and pull requests, with
// a request log for no-write and ordering assertions.
type fakeGitHub struct {
	t *testing.T

	mu       sync.Mutex
	refs     map[string]string // branch -> sha
	prs      []fakePR
	prRevs   map[int]int // PR number -> revision, drives PR ETags
	nextPR   int
	requests []string // "METHOD path" plus " if-none-match" when conditional

	issues    map[int]fakeIssue
	issueRevs map[int]int // issue number -> revision, drives issue ETags
	// graphqlIssueResponses overrides the default null-closer response by
	// issue number. Raw bodies let returned-object tests exercise malformed
	// and adversarial GraphQL shapes.
	graphqlIssueResponses map[int]fakeGraphQLResponse
	// labelIssueRevs drives the labeled open-issue list ETag per label; bump
	// to invalidate one label's cached list.
	labelIssueRevs map[string]int
	// issueEventsPageSize, when non-zero, paginates the issue event list
	// with rel="next" Link headers (default: one page).
	issueEventsPageSize int
	// labelIssuesPageSize, when non-zero, paginates the labeled open-issue list
	// with rel="next" Link headers (default: one page).
	labelIssuesPageSize int
	// reviewActivityPageSize, when non-zero, paginates a pull request's
	// reviews, inline review comments, and conversation comments with
	// rel="next" Link headers (default: one page).
	reviewActivityPageSize int

	// Native review activity per PR number, each list ETag'd by its revision
	// counter (bump to invalidate). reviews are submitted reviews, comments
	// the inline review comments, reactions the PR-description reactions.
	reviews           map[int][]fakeReview
	reviewRevs        map[int]int
	reviewComments    map[int][]fakeReviewComment
	reviewCommentRevs map[int]int
	reactions         map[int][]fakeReaction
	reactionRevs      map[int]int
	// conversation is the pull request's main-conversation comments (the
	// issues comments surface), ETag'd by conversationRevs.
	conversation     map[int][]fakeConversationComment
	conversationRevs map[int]int
	// conversationRefusal, when set for a PR number, answers its
	// conversation read with that status before any ETag check.
	conversationRefusal map[int]fakeRefusal
	// reactionsRefusal, when set for a PR number, answers its reactions read
	// with that status and headers before any ETag check (#2717).
	reactionsRefusal map[int]fakeRefusal

	// createHeadRepo, when set, is the head repository the fake reports
	// for PRs created through it (simulating a head resolved to a fork).
	createHeadRepo string
	// Server-misbehavior overrides for returned-object tests:
	// mangleRefName makes ref reads name a different ref;
	// mangleRefCreate makes the ref-create response echo a wrong SHA;
	// mangleStoredTitle stores created/patched titles altered;
	// pullListBody, when non-empty, is written raw as the list response.
	mangleRefName     bool
	mangleRefCreate   bool
	mangleStoredTitle bool
	pullListBody      string

	// onRequest, when set, runs under the lock before each request is
	// handled (for ordering assertions and mid-flow interleavings).
	onRequest func(method, path string)

	// filing is the follow-up filing state: issue create, the creator
	// listing, and milestones (follow_up_filer_test.go).
	filing fakeFiling

	// repositoryID is the canonical numeric identity served for GET /repos/{repo}
	// (label intake's §5.18 rebinding check). Defaults to testRepoID; a test sets
	// it to a different value to simulate a rebound name.
	repositoryID int64
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	return &fakeGitHub{
		t: t, refs: map[string]string{}, prRevs: map[int]int{}, nextPR: 101,
		issues: map[int]fakeIssue{}, issueRevs: map[int]int{}, labelIssueRevs: map[string]int{},
		graphqlIssueResponses: map[int]fakeGraphQLResponse{},
		reviews:               map[int][]fakeReview{}, reviewRevs: map[int]int{},
		reviewComments: map[int][]fakeReviewComment{}, reviewCommentRevs: map[int]int{},
		reactions: map[int][]fakeReaction{}, reactionRevs: map[int]int{},
		conversation: map[int][]fakeConversationComment{}, conversationRevs: map[int]int{},
		conversationRefusal: map[int]fakeRefusal{},
		reactionsRefusal:    map[int]fakeRefusal{},
		repositoryID:        testRepoID,
	}
}

// fakeRefusal is a non-success response the fake serves in place of a list.
type fakeRefusal struct {
	Status int
	Header map[string]string
}

type fakeReview struct {
	ID int64
	// AccountID is the author's account ID; 0 serves a user with no id, the
	// shape every fixture had before the field was read.
	AccountID   int64
	Login       string
	State       string
	Body        string
	CommitID    string
	SubmittedAt string // RFC3339; "" is a pending review
}

// fakeReviewPage returns the requested page of one review activity list and
// sets the rel="next" Link header when another page follows. A zero pageSize
// serves the whole list as one page.
func fakeReviewPage(
	w http.ResponseWriter, r *http.Request, rows []map[string]any, pageSize int,
) []map[string]any {
	if pageSize <= 0 {
		return rows
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	start := min((page-1)*pageSize, len(rows))
	end := min(start+pageSize, len(rows))
	if end < len(rows) {
		w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=%d>; rel="next"`,
			r.Host, r.URL.Path, page+1))
	}
	return rows[start:end]
}

type fakeReviewComment struct {
	ID        int64
	ReviewID  int64
	AccountID int64 // see fakeReview
	Login     string
	Path      string
	Line      *int
	Body      string
	CommitID  string
	CreatedAt string
	// The fields below are served only when set, so a fixture without them
	// is the response shape from before they were read.
	InReplyToID       int64
	OriginalCommitID  string
	OriginalStartLine *int
	OriginalLine      *int
}

// fakeUserJSON renders a review author, omitting an unset account ID.
func fakeUserJSON(accountID int64, login string) map[string]any {
	user := map[string]any{"login": login}
	if accountID != 0 {
		user["id"] = accountID
	}
	return user
}

// fakeConversationComment is one main-conversation comment. IssueURL, when
// set, overrides the issue the comment names, to serve one that belongs to
// another resource.
type fakeConversationComment struct {
	ID        int64
	AccountID int64
	Login     string
	Body      string
	CreatedAt string
	IssueURL  string
}

type fakeReaction struct {
	ID        int64
	Login     string
	Content   string
	CreatedAt string
}

func (g *fakeGitHub) server() *httptest.Server {
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(g.handle)))
	g.t.Cleanup(srv.Close)
	return srv
}

func (g *fakeGitHub) requestLog() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

func (g *fakeGitHub) writeRequests() []string {
	var writes []string
	for _, r := range g.requestLog() {
		if !strings.HasPrefix(r, http.MethodGet+" ") && r != http.MethodPost+" /graphql" {
			writes = append(writes, r)
		}
	}
	return writes
}

const testRepoPath = "/repos/freeside-ai/evidence-repo"

// testRepoID is the canonical numeric identity the fake reports for testRepo.
const testRepoID int64 = 84958515

func (g *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.onRequest != nil {
		g.onRequest(r.Method, r.URL.Path)
	}
	logged := r.Method + " " + r.URL.Path
	if r.Header.Get("If-None-Match") != "" {
		logged += " if-none-match"
	}
	g.requests = append(g.requests, logged)

	if got := r.Header.Get("Authorization"); got != "Bearer "+fixtureTokenValue {
		g.t.Errorf("Authorization = %q, want the installation token", got)
	}
	if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
		g.t.Errorf("X-GitHub-Api-Version = %q", got)
	}

	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/graphql":
		var request struct {
			Query     string `json:"query"`
			Variables struct {
				Owner  string `json:"owner"`
				Name   string `json:"name"`
				Number int    `json:"number"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			g.t.Errorf("decode GraphQL request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.Variables.Owner != "freeside-ai" || request.Variables.Name != "evidence-repo" || request.Variables.Number <= 0 {
			g.t.Errorf("GraphQL variables = %+v", request.Variables)
		}
		if !strings.Contains(request.Query, "timelineItems(last: 1, itemTypes: [CLOSED_EVENT])") ||
			!strings.Contains(request.Query, "nodes { __typename") || !strings.Contains(request.Query, "id closer") {
			g.t.Errorf("GraphQL query does not select the latest closed event")
		}
		response, overridden := g.graphqlIssueResponses[request.Variables.Number]
		if response.Status == 0 {
			response.Status = http.StatusOK
		}
		w.WriteHeader(response.Status)
		if response.Body != "" {
			_, _ = io.WriteString(w, response.Body)
			return
		}
		if overridden {
			return
		}
		issue := g.issues[request.Variables.Number]
		eventNodeID := ""
		for i, event := range issue.Events {
			if event.Event == "closed" {
				eventNodeID = fakeIssueEventNodeID(request.Variables.Number, i, event)
			}
		}
		if eventNodeID == "" {
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"issue":{"number":%d,"timelineItems":{"nodes":[]}}}}}`, request.Variables.Number)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"issue":{"number":%d,"timelineItems":{"nodes":[{"__typename":"ClosedEvent","id":%q,"closer":null}]}}}}}`, request.Variables.Number, eventNodeID)

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/git/ref/heads/"):
		branch := strings.TrimPrefix(path, testRepoPath+"/git/ref/heads/")
		sha, ok := g.refs[branch]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		etag := `"ref-` + sha + `"`
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		refName := "refs/heads/" + branch
		if g.mangleRefName {
			refName = "refs/heads/somewhere-else"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": refName, "object": map[string]string{"sha": sha}})

	case r.Method == http.MethodPost && path == testRepoPath+"/git/refs":
		var body struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		branch := strings.TrimPrefix(body.Ref, "refs/heads/")
		if _, exists := g.refs[branch]; exists {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		g.refs[branch] = body.SHA
		echoSHA := body.SHA
		if g.mangleRefCreate {
			echoSHA = testOtherSHA
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": body.Ref, "object": map[string]string{"sha": echoSHA}})

	case r.Method == http.MethodGet && path == testRepoPath+"/pulls":
		if g.pullListBody != "" {
			_, _ = io.WriteString(w, g.pullListBody)
			return
		}
		head := r.URL.Query().Get("head")
		out := []map[string]any{} // GitHub returns [], never null, for an empty page
		for _, pr := range g.prs {
			if head != "" && head != "freeside-ai:"+pr.HeadRef {
				continue
			}
			out = append(out, prJSON(pr))
		}
		_ = json.NewEncoder(w).Encode(out)

	case r.Method == http.MethodPost && path == testRepoPath+"/pulls":
		var body struct {
			Title string `json:"title"`
			Head  string `json:"head"`
			Base  string `json:"base"`
			Body  string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		title := body.Title
		if g.mangleStoredTitle {
			title += " (normalized)"
		}
		pr := fakePR{
			Number:   g.nextPR,
			State:    "open",
			Title:    title,
			Body:     body.Body,
			HeadRef:  body.Head,
			HeadSHA:  g.refs[body.Head],
			HeadRepo: g.createHeadRepo,
			BaseRef:  body.Base,
		}
		g.nextPR++
		g.prs = append(g.prs, pr)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(prJSON(pr))

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/pulls/") && strings.HasSuffix(path, "/reviews"):
		number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, testRepoPath+"/pulls/"), "/reviews"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		etag := fmt.Sprintf(`"reviews-%d-%d"`, number, g.reviewRevs[number])
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		out := []map[string]any{}
		for _, rv := range g.reviews[number] {
			out = append(out, map[string]any{
				"id": rv.ID, "user": fakeUserJSON(rv.AccountID, rv.Login),
				"state": rv.State, "body": rv.Body, "commit_id": rv.CommitID,
				"submitted_at": rv.SubmittedAt,
			})
		}
		_ = json.NewEncoder(w).Encode(fakeReviewPage(w, r, out, g.reviewActivityPageSize))

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/pulls/") && strings.HasSuffix(path, "/comments"):
		number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, testRepoPath+"/pulls/"), "/comments"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		etag := fmt.Sprintf(`"comments-%d-%d"`, number, g.reviewCommentRevs[number])
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		out := []map[string]any{}
		for _, c := range g.reviewComments[number] {
			row := map[string]any{
				"id": c.ID, "pull_request_review_id": c.ReviewID,
				"user": fakeUserJSON(c.AccountID, c.Login), "path": c.Path,
				"line": nil, "body": c.Body, "commit_id": c.CommitID, "created_at": c.CreatedAt,
			}
			if c.Line != nil {
				row["line"] = *c.Line
			}
			if c.InReplyToID != 0 {
				row["in_reply_to_id"] = c.InReplyToID
			}
			if c.OriginalCommitID != "" {
				row["original_commit_id"] = c.OriginalCommitID
			}
			if c.OriginalStartLine != nil {
				row["original_start_line"] = *c.OriginalStartLine
			}
			if c.OriginalLine != nil {
				row["original_line"] = *c.OriginalLine
			}
			out = append(out, row)
		}
		_ = json.NewEncoder(w).Encode(fakeReviewPage(w, r, out, g.reviewActivityPageSize))

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/issues/") && strings.HasSuffix(path, "/comments"):
		number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, testRepoPath+"/issues/"), "/comments"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if refusal, ok := g.conversationRefusal[number]; ok {
			w.WriteHeader(refusal.Status)
			return
		}
		etag := fmt.Sprintf(`"conversation-%d-%d"`, number, g.conversationRevs[number])
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		out := []map[string]any{}
		for _, c := range g.conversation[number] {
			issueURL := fmt.Sprintf("http://%s%s/issues/%d", r.Host, testRepoPath, number)
			if c.IssueURL != "" {
				issueURL = c.IssueURL
			}
			out = append(out, map[string]any{
				"id": c.ID, "issue_url": issueURL, "user": fakeUserJSON(c.AccountID, c.Login),
				"body": c.Body, "created_at": c.CreatedAt,
			})
		}
		_ = json.NewEncoder(w).Encode(fakeReviewPage(w, r, out, g.reviewActivityPageSize))

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/issues/") && strings.HasSuffix(path, "/reactions"):
		number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, testRepoPath+"/issues/"), "/reactions"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if refusal, ok := g.reactionsRefusal[number]; ok {
			for name, value := range refusal.Header {
				w.Header().Set(name, value)
			}
			w.WriteHeader(refusal.Status)
			return
		}
		etag := fmt.Sprintf(`"reactions-%d-%d"`, number, g.reactionRevs[number])
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		out := []map[string]any{}
		for _, rn := range g.reactions[number] {
			out = append(out, map[string]any{
				"id": rn.ID, "user": map[string]any{"login": rn.Login},
				"content": rn.Content, "created_at": rn.CreatedAt,
			})
		}
		_ = json.NewEncoder(w).Encode(out)

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/pulls/"):
		number, err := strconv.Atoi(strings.TrimPrefix(path, testRepoPath+"/pulls/"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		for _, pr := range g.prs {
			if pr.Number != number {
				continue
			}
			etag := fmt.Sprintf(`"pr-%d-%d"`, number, g.prRevs[number])
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			_ = json.NewEncoder(w).Encode(prJSON(pr))
			return
		}
		w.WriteHeader(http.StatusNotFound)

	case r.Method == http.MethodGet && path == testRepoPath:
		// GET /repos/{owner}/{repo}: label intake's §5.18 rebinding check reads
		// only the canonical numeric id; the issue comment dispatcher also
		// reads the default branch.
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%d,"default_branch":"main"}`, g.repositoryID)

	case r.Method == http.MethodPost && path == testRepoPath+"/issues":
		g.filing.create(g.t, w, r)

	case r.Method == http.MethodGet && path == testRepoPath+"/issues" && r.URL.Query().Has("creator"):
		g.filing.list(w, r)

	case r.Method == http.MethodGet && path == testRepoPath+"/milestones":
		g.filing.listMilestones(w)

	case r.Method == http.MethodGet && path == testRepoPath+"/issues":
		label := r.URL.Query().Get("labels")
		etag := fmt.Sprintf(`"label-issues-%s-%d"`, label, g.labelIssueRevs[label])
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			var err error
			if page, err = strconv.Atoi(p); err != nil || page < 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		// Only the first page carries the conditional validator: fetchConditionalList
		// sends If-None-Match on page 1 alone and stores that page's ETag.
		if page == 1 && r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		numbers := make([]int, 0, len(g.issues))
		for n := range g.issues {
			numbers = append(numbers, n)
		}
		sort.Ints(numbers)
		rows := []map[string]any{} // GitHub returns [], never null, for an empty page
		for _, n := range numbers {
			issue := g.issues[n]
			// The forge's ?labels=&state=open filter: only open issues carrying
			// the requested label appear in the list.
			if issue.State != "open" || !slices.Contains(issue.Labels, label) {
				continue
			}
			labels := make([]map[string]any, 0, len(issue.Labels))
			for _, l := range issue.Labels {
				labels = append(labels, map[string]any{"name": l})
			}
			row := map[string]any{"number": n, "state": issue.State, "labels": labels}
			if issue.IsPR {
				row["pull_request"] = map[string]any{"url": "http://" + r.Host + testRepoPath + "/pulls/" + strconv.Itoa(n)}
			}
			rows = append(rows, row)
		}
		pageSize := g.labelIssuesPageSize
		if pageSize <= 0 {
			pageSize = len(rows) + 1
		}
		start := (page - 1) * pageSize
		end := min(start+pageSize, len(rows))
		if end < len(rows) {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s/issues?labels=%s&state=open&per_page=100&page=%d>; rel="next"`,
				r.Host, testRepoPath, label, page+1))
		}
		w.Header().Set("ETag", etag)
		out := []map[string]any{}
		if start < len(rows) {
			out = rows[start:end]
		}
		_ = json.NewEncoder(w).Encode(out)

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/issues/") && strings.HasSuffix(path, "/events"):
		trimmed := strings.TrimSuffix(strings.TrimPrefix(path, testRepoPath+"/issues/"), "/events")
		number, err := strconv.Atoi(trimmed)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		issue, ok := g.issues[number]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		events := issue.Events
		pageSize := g.issueEventsPageSize
		if pageSize <= 0 {
			pageSize = len(events) + 1
		}
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			if page, err = strconv.Atoi(p); err != nil || page < 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		start := (page - 1) * pageSize
		end := min(start+pageSize, len(events))
		if end < len(events) {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s/issues/%d/events?per_page=100&page=%d>; rel="next"`,
				r.Host, testRepoPath, number, page+1))
		}
		out := []map[string]any{} // GitHub returns [], never null, for an empty page
		if start < len(events) {
			for i, ev := range events[start:end] {
				row := map[string]any{
					"event": ev.Event, "commit_id": nil,
					"node_id": fakeIssueEventNodeID(number, start+i, ev),
				}
				if ev.CommitID != nil {
					row["commit_id"] = *ev.CommitID
				}
				out = append(out, row)
			}
		}
		_ = json.NewEncoder(w).Encode(out)

	case r.Method == http.MethodGet && strings.HasPrefix(path, testRepoPath+"/issues/"):
		number, err := strconv.Atoi(strings.TrimPrefix(path, testRepoPath+"/issues/"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		issue, ok := g.issues[number]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if issue.ResponseStatus != 0 {
			w.WriteHeader(issue.ResponseStatus)
			return
		}
		if issue.ResponseBody != "" {
			_, _ = io.WriteString(w, issue.ResponseBody)
			return
		}
		etag := fmt.Sprintf(`"issue-%d-%d"`, number, g.issueRevs[number])
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		body := map[string]any{"number": number, "state": issue.State, "title": issue.Title, "body": issue.Body}
		if issue.IsPR {
			body["pull_request"] = map[string]any{"url": "http://" + r.Host + testRepoPath + "/pulls/" + strconv.Itoa(number)}
		}
		_ = json.NewEncoder(w).Encode(body)

	case r.Method == http.MethodPatch && strings.HasPrefix(path, testRepoPath+"/pulls/"):
		number, err := strconv.Atoi(strings.TrimPrefix(path, testRepoPath+"/pulls/"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for i := range g.prs {
			if g.prs[i].Number == number {
				g.prs[i].Title = body.Title
				if g.mangleStoredTitle {
					g.prs[i].Title += " (normalized)"
				}
				g.prs[i].Body = body.Body
				g.prRevs[number]++
				_ = json.NewEncoder(w).Encode(prJSON(g.prs[i]))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)

	default:
		g.t.Errorf("unexpected request: %s %s", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func fakeIssueEventNodeID(number, index int, event fakeIssueEvent) string {
	if event.NodeID != "" {
		return event.NodeID
	}
	return fmt.Sprintf("issue-event-%d-%d", number, index)
}

func prJSON(pr fakePR) map[string]any {
	headRepo := pr.HeadRepo
	if headRepo == "" {
		headRepo = "freeside-ai/evidence-repo"
	}
	baseRef := pr.BaseRef
	if baseRef == "" {
		baseRef = "main"
	}
	var mergedAt any
	if pr.MergedAt != "" {
		mergedAt = pr.MergedAt
	}
	labels := []map[string]any{}
	for i, name := range pr.Labels {
		labels = append(labels, map[string]any{"id": i + 1, "name": name, "color": "ededed"})
	}
	return map[string]any{
		"labels":           labels,
		"number":           pr.Number,
		"state":            pr.State,
		"title":            pr.Title,
		"body":             pr.Body,
		"draft":            pr.Draft,
		"node_id":          pr.NodeID,
		"merged_at":        mergedAt,
		"merge_commit_sha": pr.MergeCommitSHA,
		"head": map[string]any{
			"ref":  pr.HeadRef,
			"sha":  pr.HeadSHA,
			"repo": map[string]string{"full_name": headRepo},
		},
		"base": map[string]any{
			"ref":  baseRef,
			"repo": map[string]any{"id": pr.BaseRepoID, "full_name": "freeside-ai/evidence-repo"},
		},
	}
}

const (
	testHeadSHA  = "6dcb09b5b57875f334f61aebed695e2e4193db5e"
	testOtherSHA = "0000000000000000000000000000000000000000"
	testRecipe   = domain.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
)

var testArtifactD = domain.Digest(contentaddr.Sum(testReport(testHeadSHA)))

func testReport(head string) []byte {
	raw, err := json.MarshalIndent(verify.Report{
		HeadSHA: head, BaseSHA: testBaseSHA, RecipePath: ".freeside/verify.json",
		RecipeDigest: testRecipe, Outcome: verify.OutcomePassed,
		Steps: []verify.Step{{Argv: []string{"go", "test", "./..."}}},
	}, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(raw, '\n')
}

func testImportResult(head string) *importer.Result {
	return &importer.Result{CommitSHA: head}
}

func testImportDigest(t *testing.T, head string) domain.Digest {
	t.Helper()
	raw, err := json.Marshal(testImportResult(head))
	if err != nil {
		t.Fatal(err)
	}
	return domain.Digest(contentaddr.Sum(raw))
}

// testEvidenceTime is the fixed UTC creation time used by the package's
// evidence-metadata fixtures.
var testEvidenceTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// testRunMetadata is valid evidence metadata for a run-sourced artifact.
func testRunMetadata() domain.EvidenceMetadata {
	return domain.EvidenceMetadata{
		MediaType:    domain.EvidenceMediaApplicationJSON,
		SizeBytes:    1,
		CreatedAt:    testEvidenceTime,
		Source:       domain.EvidenceSourceRun,
		Availability: domain.EvidenceAvailable,
	}
}

func testApprovedRecipes() map[domain.Digest]bool {
	return map[domain.Digest]bool{testRecipe: true}
}

// testArtifact builds a valid publish-eligible evidence artifact via
// the trusted constructor.
func testArtifact(t *testing.T, headSHA string) domain.Artifact {
	t.Helper()
	recipe := testRecipe
	a, err := domain.NewArtifact(domain.ArtifactInput{
		ID:     "artifact-1",
		Type:   domain.ArtifactKindVerificationReport,
		Digest: domain.Digest(contentaddr.Sum(testReport(headSHA))),
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-producer",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            headSHA,
			VerificationRecipeDigest: &recipe,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: testRunMetadata(),
	}, testApprovedRecipes())
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}
	return a
}

func testCandidate(t *testing.T) publish.Candidate {
	t.Helper()
	return testCandidateAtHead(t, testHeadSHA)
}

// testCandidateAtHead is testCandidate published at a caller-chosen
// head, for tests whose head must be a commit that really exists in a
// git fixture.
func testCandidateAtHead(t *testing.T, headSHA string) publish.Candidate {
	t.Helper()
	recipe := testRecipe
	profileDigest := testTrustProfileDigest(t)
	authID := testCandidateAuthorizationAtHead(t, headSHA).ID
	return publish.Candidate{
		Repo:               testTrustRepo,
		BaseRef:            "main",
		HeadSHA:            headSHA,
		Title:              "Candidate: evidence-backed change",
		Body:               "Verified candidate publication.",
		Artifacts:          []domain.Artifact{testArtifact(t, headSHA)},
		VerificationReport: testReport(headSHA),
		ImportResult:       testImportResult(headSHA),
		RecipeDigest:       &recipe,
		InvocationID:       "inv-0001",
		AuthorizationID:    &authID,
		TrustProfileDigest: &profileDigest,
	}
}

func testDispositionHistory(
	t *testing.T, st *store.Store, candidate publish.Candidate,
) *publish.DispositionHistory {
	t.Helper()
	runID := candidate.RunID
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetRun(t.Context(), runID)
		return err
	}); errors.Is(err, store.ErrNotFound) {
		admitBareTestRun(t, st, candidate)
	} else if err != nil {
		t.Fatal(err)
	}
	var auth domain.CandidateAuthorization
	var profile domain.AutomationTrustProfile
	if candidate.AuthorizationID == nil {
		t.Fatal("test disposition candidate has no authorization")
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		auth, err = tx.GetCandidateAuthorization(t.Context(), *candidate.AuthorizationID)
		if err != nil {
			return err
		}
		profile, err = tx.LatestTrustProfile(t.Context(), candidate.Repo)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-" + domain.InvocationID(runID), RunID: runID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, runID, "review-"+domain.InvocationID(runID)),
		ConfigurationDigest: profile.Review.ConfigDigest,
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             auth.BaseSHA, HeadSHA: candidate.HeadSHA,
		CompletedAt: fixtureTime, CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome: domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutReviewRecord(t.Context(), record, nil)
	}); err != nil {
		t.Fatal(err)
	}
	resolutions := testProductionResolutions(t, st, runID)
	base := domain.BaseRevision{
		Repo: candidate.Repo, RepositoryID: profile.RepositoryID,
		BaseRef: candidate.BaseRef, BaseSHA: auth.BaseSHA,
	}
	verificationProof, err := domain.NewCheckProof(
		resolutions[0], candidate.HeadSHA, &base, *candidate.RecipeDigest,
	)
	if err != nil {
		t.Fatal(err)
	}
	reviewRecipeBody, err := json.Marshal(struct {
		Configuration domain.Digest `json:"configuration"`
		Instructions  domain.Digest `json:"instructions"`
	}{record.ConfigurationDigest, record.InstructionDigest})
	if err != nil {
		t.Fatal(err)
	}
	reviewRecipe := domain.Digest(contentaddr.Sum(reviewRecipeBody))
	reviewProof, err := domain.NewCheckProof(
		resolutions[1], candidate.HeadSHA, &base, reviewRecipe,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		for _, resolution := range resolutions {
			if err := tx.RecordRequirementResolution(t.Context(), resolution); err != nil {
				return err
			}
		}
		if err := tx.RecordCheckProof(t.Context(), verificationProof); err != nil {
			return err
		}
		tx.AuthorizeIndependentReviewRecipe(reviewRecipe)
		return tx.RecordCheckProof(t.Context(), reviewProof)
	}); err != nil {
		t.Fatal(err)
	}
	history, err := publish.LoadDispositionHistory(
		t.Context(), st, candidate, record.InstructionDigest,
	)
	if err != nil {
		t.Fatal(err)
	}
	return &history
}

// admitBareTestRun records a run with one attended-dev admission on the
// candidate's repository and base ref. A handoff tip seals only from an audit
// of the repository the run's admissions name.
func admitBareTestRun(t *testing.T, st *store.Store, candidate publish.Candidate) {
	t.Helper()
	runID := candidate.RunID
	stageID, attemptID := domain.StageID("implement-"+runID), domain.AttemptID("attempt-"+runID)
	invocationID := domain.InvocationID("inv-producing-" + runID)
	run := domain.Run{
		ID: runID, ProjectID: "project-disposition-history",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID: stageID, RunID: runID, Name: "implement",
			Attempts: []domain.Attempt{{ID: attemptID, StageID: stageID, Number: 1, InvocationID: invocationID}},
		}},
	}
	identity := domain.AuthIdentity{
		ID: domain.AuthIdentityID("auth-" + string(runID)), Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: invocationID, RunID: runID, StageID: stageID, AttemptID: attemptID,
		Backend: string(domain.BackendFreshVMReadOnlyVolumeHandoff),
		Capabilities: domain.NewCapabilitySnapshot(
			domain.CapDetachableWorkspace, domain.CapPostExitExport,
		),
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressProviderOnly,
		ImageRef:      domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
		SpecDigest:    run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
		Base: domain.BaseRevision{
			Repo: candidate.Repo, RepositoryID: fixtureRepositoryID,
			BaseRef: candidate.BaseRef, BaseSHA: testBaseSHA,
		},
		Workspace: "workspace-" + string(runID), AuthIdentityID: &identity.ID, AdmittedAt: fixtureTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(t.Context(), identity, fixtureTime); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), admission)
	}); err != nil {
		t.Fatalf("admit bare test run: %v", err)
	}
}

// testProductionResolutions are the run's production readiness
// requirements, resolved as the engine resolves them.
func testProductionResolutions(t *testing.T, st *store.Store, runID domain.RunID) []domain.RequirementResolution {
	t.Helper()
	var run domain.Run
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(t.Context(), runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	generation := st.VerificationFloorRegistryGeneration()
	setDigest, err := domain.ProductionRequirementSetDigest(generation)
	if err != nil {
		t.Fatal(err)
	}
	definitions := domain.ProductionRequirementDefinitions()
	resolutions := make([]domain.RequirementResolution, 0, len(definitions))
	for _, definition := range definitions {
		resolution, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{
			RequirementKey: definition.Key, CheckClass: definition.Class,
			Kind: definition.Kind, Applicable: definition.Applicable,
			BaseDependent: definition.BaseDependent, RequirementSetDigest: setDigest,
			FloorRegistryGeneration: generation, ResolvedPolicyDigest: run.PolicyDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		resolutions = append(resolutions, resolution)
	}
	return resolutions
}

// withTestHandoff gives an execution candidate its disposition history and
// seals its handoff at an unchanged tip: the base its authorization binds.
func withTestHandoff(t *testing.T, st *store.Store, candidate *publish.Candidate) {
	t.Helper()
	candidate.DispositionHistory = testDispositionHistory(t, st, *candidate)
	if candidate.AuthorizationID == nil {
		t.Fatal("test handoff candidate has no authorization")
	}
	check := domain.HandoffCheck{
		RunID: candidate.RunID, PublicationID: candidate.InvocationID, HeadSHA: candidate.HeadSHA,
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		auth, err := tx.GetCandidateAuthorization(t.Context(), *candidate.AuthorizationID)
		if err != nil {
			return err
		}
		check.EvidenceBaseSHA, check.TipSHA = auth.BaseSHA, auth.BaseSHA
		if check.WorkflowAuditID, err = recordRunHandoffAudit(t, tx, candidate.RunID, check.TipSHA); err != nil {
			return err
		}
		return tx.SealHandoffTip(t.Context(), check, fixtureTime)
	}); err != nil {
		t.Fatalf("seal test handoff: %v", err)
	}
	candidate.BaseSHA = check.TipSHA
	candidate.HandoffCheck = &check
}

// recordTestHandoffAudit records the audit a sealed handoff check names: a
// conformant audit of repo that resolved ref to tip. It returns the row id.
func recordTestHandoffAudit(t *testing.T, tx *store.InternalTx, repo, ref, tip string) (int64, error) {
	t.Helper()
	audit := workflowAuditForRepo(t, repo)
	audit.AuditedRef, audit.AuditedCommitSHA = ref, tip
	rec, err := tx.RecordWorkflowAudit(t.Context(), audit)
	return rec.ID, err
}

// recordRunHandoffAudit records the handoff audit of the repository and ref
// the run's admission names, as the engine audits the admission's target,
// so a candidate that names another repository still seals and is refused
// by the decision it is testing. It reads the admission records without the
// current-policy gate, as the seal does, so a test of an admission the
// decision refuses still seals.
func recordRunHandoffAudit(t *testing.T, tx *store.InternalTx, runID domain.RunID, tip string) (int64, error) {
	t.Helper()
	admissions, err := tx.ListRunExecutionAdmissionRecords(t.Context(), runID)
	if err != nil {
		return 0, err
	}
	if len(admissions) == 0 {
		return 0, fmt.Errorf("run %s has no admission to audit the target of", runID)
	}
	base := admissions[0].Base
	return recordTestHandoffAudit(t, tx, base.Repo, base.BaseRef, tip)
}

// newTestPublisher wires a publisher whose drift gate passes for
// testCandidate: a conformant in-memory trust source. Tests exercising the
// drift gate itself use newTestPublisherWithTrust.
func newTestPublisher(t *testing.T, gh *fakeGitHub, ledger publish.IntentLedger) *publish.Publisher {
	t.Helper()
	return newTestPublisherWithTrust(t, gh, ledger, conformantTrust(t))
}

func newTestPublisherWithTrust(t *testing.T, gh *fakeGitHub, ledger publish.IntentLedger, trust publish.TrustSource) *publish.Publisher {
	t.Helper()
	return newTestPublisherFull(t, gh, ledger, trust, conformantAuthz(t))
}

// newTestPublisherFull wires a publisher over explicit trust and
// authorization sources, for tests that drive either gate directly.
func newTestPublisherFull(t *testing.T, gh *fakeGitHub, ledger publish.IntentLedger, trust publish.TrustSource, authz publish.AuthorizationSource) *publish.Publisher {
	t.Helper()
	srv := gh.server()
	return publish.NewPublisher(testTokenSource(), srv.Client(), srv.URL, sourceWorkflowAuditor{source: trust}, ledger, trust, authz)
}

func TestSourceIssueText(t *testing.T) {
	t.Parallel()
	body := "The issue requirements"
	tests := []struct {
		name      string
		issue     *fakeIssue
		want      publish.IssueText
		wantError string
	}{
		{
			name:  "title and body",
			issue: &fakeIssue{State: "open", Title: "Fix the reader", Body: &body},
			want:  publish.IssueText{Title: "Fix the reader", Body: body},
		},
		{
			name:  "null body",
			issue: &fakeIssue{State: "open", Title: "Empty body"},
			want:  publish.IssueText{Title: "Empty body"},
		},
		{
			name:      "pull request number",
			issue:     &fakeIssue{State: "open", Title: "A PR", IsPR: true},
			wantError: "response names a pull request",
		},
		{
			name:      "different issue number",
			issue:     &fakeIssue{ResponseBody: `{"number":8,"state":"open","title":"Other","body":"Other"}`},
			wantError: "response names a different issue number",
		},
		{
			name:      "missing title",
			issue:     &fakeIssue{ResponseBody: `{"number":7,"state":"open","body":null}`},
			wantError: "response carries no title",
		},
		{
			name:      "null title",
			issue:     &fakeIssue{ResponseBody: `{"number":7,"state":"open","title":null,"body":null}`},
			wantError: "response carries no title",
		},
		{
			name:      "empty title",
			issue:     &fakeIssue{State: "open", Body: &body},
			wantError: "response carries no title",
		},
		{
			name:      "whitespace title",
			issue:     &fakeIssue{State: "open", Title: " \t\n", Body: &body},
			wantError: "response carries no title",
		},
		{
			name:      "missing issue",
			wantError: "404",
		},
		{
			name:      "unsolicited 304",
			issue:     &fakeIssue{ResponseStatus: http.StatusNotModified},
			wantError: "unsolicited not-modified response",
		},
		{
			name:      "invalid UTF-8 title",
			issue:     &fakeIssue{ResponseBody: "{\"number\":7,\"state\":\"open\",\"title\":\"\xff\",\"body\":\"ok\"}"},
			wantError: "not valid UTF-8",
		},
		{
			name:      "invalid UTF-8 body",
			issue:     &fakeIssue{ResponseBody: "{\"number\":7,\"state\":\"open\",\"title\":\"Title\",\"body\":\"\xff\"}"},
			wantError: "not valid UTF-8",
		},
		{
			name:      "response exceeds bound",
			issue:     &fakeIssue{ResponseBody: `{"number":7,"state":"open","body":"` + strings.Repeat("x", 16<<20) + `"}`},
			wantError: "exceeds the byte limit",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			if tt.issue != nil {
				gh.issues[7] = *tt.issue
			}
			p := newTestPublisher(t, gh, newMemoryLedger())
			got, err := p.SourceIssueText(context.Background(), publish.Candidate{Repo: "freeside-ai/evidence-repo"}, 7)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("SourceIssueText error = %v, want %q", err, tt.wantError)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("SourceIssueText = (%+v, %v), want (%+v, nil)", got, err, tt.want)
			}
		})
	}
}

// TestPublishCreatesBranchAndPR is the clean-path publication (issue
// #81 acceptance 2 and 4): intent recorded before any dispatch, branch
// created at the candidate head, PR created with the identity marker.
func TestPublishCreatesBranchAndPR(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	// Every GitHub request must observe the already-recorded intent:
	// the outbox write precedes dispatch.
	gh.onRequest = func(string, string) {
		if len(ledger.keys) == 0 {
			t.Error("GitHub request arrived before the intent was recorded")
		}
	}
	p := newTestPublisher(t, gh, ledger)

	res, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !res.BranchCreated || !res.PRCreated {
		t.Errorf("result = %+v, want branch and PR created", res)
	}
	if got := gh.refs[res.Branch]; got != testHeadSHA {
		t.Errorf("branch %s at %q, want the candidate head", res.Branch, got)
	}
	if len(gh.prs) != 1 {
		t.Fatalf("%d PRs, want 1", len(gh.prs))
	}
	pr := gh.prs[0]
	if pr.Number != res.PRNumber || pr.HeadRef != res.Branch {
		t.Errorf("PR = %+v, result = %+v", pr, res)
	}
	if parsed, ok := publish.ParseMarker(pr.Body); !ok || parsed != res.Identity.Digest() {
		t.Errorf("PR body marker = (%q, %t), want the identity", parsed, ok)
	}
	if !strings.HasPrefix(pr.Body, "Verified candidate publication.") {
		t.Errorf("PR body lost the prose: %q", pr.Body)
	}
	if key := ledger.keys[0]; key != "publish/inv-0001/publish.publication" {
		t.Errorf("intent key = %q", key)
	}
}

// TestPublishIgnoresStrayRootProbe: a local tool's GET / to the fake forge
// before a publish reaches neither the fake's checks nor its request log
// (#2465).
func TestPublishIgnoresStrayRootProbe(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	trust := conformantTrust(t)
	srv := gh.server()
	strayrequest.Probe(t, srv.URL)
	p := publish.NewPublisher(testTokenSource(), srv.Client(), srv.URL, sourceWorkflowAuditor{source: trust}, newMemoryLedger(), trust, conformantAuthz(t))

	res, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !res.BranchCreated || !res.PRCreated {
		t.Errorf("result = %+v, want branch and PR created", res)
	}
	if log := gh.requestLog(); slices.Contains(log, "GET /") {
		t.Errorf("request log = %v, want no stray GET /", log)
	}
}

func TestPublishAfterGateOrdersTransportBetweenIntentAndForge(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	p := newTestPublisher(t, gh, ledger)
	candidate := testCandidate(t)
	calls := 0

	result, err := p.PublishAfterGate(
		context.Background(),
		candidate,
		testApprovedRecipes(),
		func(_ context.Context, gated publish.GatedHead) error {
			calls++
			if len(ledger.keys) != 1 {
				t.Fatalf("durable intents at transport callback = %d, want 1", len(ledger.keys))
			}
			if requests := gh.requestLog(); len(requests) != 0 {
				t.Fatalf("forge contacted before transport callback: %v", requests)
			}
			// The capability arrives already bound to the gated candidate:
			// the callback derives nothing and can target nothing else.
			if gated.SourceHeadSHA() != candidate.HeadSHA || gated.Repo() != candidate.Repo {
				t.Fatalf("gated head = %s on %s, want %s on %s",
					gated.SourceHeadSHA(), gated.Repo(), candidate.HeadSHA, candidate.Repo)
			}
			gh.mu.Lock()
			gh.refs[gated.Identity().BranchName()] = candidate.HeadSHA
			gh.mu.Unlock()
			return nil
		},
	)
	if err != nil {
		t.Fatalf("PublishAfterGate: %v", err)
	}
	if calls != 1 || result.PRNumber == 0 || result.BranchCreated {
		t.Fatalf("callback calls = %d, result = %+v", calls, result)
	}
	for _, request := range gh.writeRequests() {
		if strings.Contains(request, "/git/refs") {
			t.Fatalf("publisher recreated transport branch: %v", gh.writeRequests())
		}
	}
}

// TestPublishRetryConverges: a full re-run of the same candidate finds
// the branch and PR and issues no writes at all (issue #81 acceptance
// 2: converge, not duplicate).
func TestPublishRetryConverges(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	p := newTestPublisher(t, gh, ledger)

	first, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes())
	if err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	writesBefore := len(gh.writeRequests())

	second, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes())
	if err != nil {
		t.Fatalf("retried Publish: %v", err)
	}
	if second.BranchCreated || second.PRCreated {
		t.Errorf("retry reports creations: %+v", second)
	}
	if second.PRNumber != first.PRNumber || second.Branch != first.Branch {
		t.Errorf("retry converged on %+v, first was %+v", second, first)
	}
	if got := len(gh.writeRequests()); got != writesBefore {
		t.Errorf("retry issued %d extra writes: %v", got-writesBefore, gh.writeRequests()[writesBefore:])
	}
	if len(ledger.keys) != 1 {
		t.Errorf("%d intent rows, want 1", len(ledger.keys))
	}
}

// TestPublishRetryAfterPartialCrash: the branch exists (a prior
// attempt died between ref create and PR create); the retry finds it,
// creates only the PR, and never re-creates the ref.
func TestPublishRetryAfterPartialCrash(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	p := newTestPublisher(t, gh, ledger)

	c := testCandidate(t)
	// Derive the branch the same way the publisher will.
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            c.Repo,
		BaseRef:         c.BaseRef,
		SourceHeadSHA:   c.HeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    c.RecipeDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	gh.refs[id.BranchName()] = testHeadSHA

	res, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if res.BranchCreated {
		t.Error("retry re-created an existing branch")
	}
	if !res.PRCreated {
		t.Error("retry did not create the missing PR")
	}
	for _, w := range gh.writeRequests() {
		if strings.HasPrefix(w, http.MethodPost+" ") && strings.HasSuffix(w, "/git/refs") {
			t.Errorf("retry issued a ref create: %v", gh.writeRequests())
		}
	}
}

// TestPublishRefusesMovedBranch: the deterministic branch exists at a
// different commit — unknown external state the publisher never
// overwrites (never force-pushes).
func TestPublishRefusesMovedBranch(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            c.Repo,
		BaseRef:         c.BaseRef,
		SourceHeadSHA:   c.HeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    c.RecipeDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	gh.refs[id.BranchName()] = testOtherSHA

	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Errorf("conflicting publication issued writes: %v", writes)
	}
}

// TestPublishRefusesForeignPR: a PR occupies the publication branch
// without the identity marker; it is not ours to converge.
func TestPublishRefusesForeignPR(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no marker":      "someone else's PR",
		"foreign marker": "<!-- freeside:publication-identity=sha256:" + strings.Repeat("d", 64) + " -->",
		"mangled marker": "<!-- freeside:publication-identity=sha256:zz -->",
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			p := newTestPublisher(t, gh, newMemoryLedger())

			c := testCandidate(t)
			id, err := publish.DeriveIdentity(publish.IdentityInput{
				Repo:            c.Repo,
				BaseRef:         c.BaseRef,
				SourceHeadSHA:   c.HeadSHA,
				ArtifactDigests: []domain.Digest{testArtifactD},
				RecipeDigest:    c.RecipeDigest,
			})
			if err != nil {
				t.Fatal(err)
			}
			gh.refs[id.BranchName()] = testHeadSHA
			gh.prs = append(gh.prs, fakePR{Number: 7, State: "open", Title: "foreign", Body: body, HeadRef: id.BranchName(), HeadSHA: testHeadSHA})

			_, err = p.Publish(context.Background(), c, testApprovedRecipes())
			var foreign *publish.ForeignPullRequestError
			if !errors.Is(err, publish.ErrForeignResource) || !errors.As(err, &foreign) {
				t.Fatalf("err = %v, want ErrForeignResource", err)
			}
			if foreign.Number != 7 || foreign.Branch != id.BranchName() {
				t.Fatalf("foreign pull request = #%d on %q, want #7 on %q", foreign.Number, foreign.Branch, id.BranchName())
			}
			if writes := gh.writeRequests(); len(writes) != 0 {
				t.Errorf("foreign occupation issued writes: %v", writes)
			}
		})
	}
}

// TestPublishRefusesClosedMarkedPR: a closed publication PR is a human
// decision; recreating or reopening it would override that decision.
func TestPublishRefusesClosedMarkedPR(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	first, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	for i := range gh.prs {
		if gh.prs[i].Number == first.PRNumber {
			gh.prs[i].State = "closed"
		}
	}

	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
}

// TestPublishConvergesDriftedPR: an open marked PR whose title or body
// drifted is patched back to the deterministic content; an undrifted
// one is left untouched.
func TestPublishConvergesDriftedPR(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	first, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	wantBody := gh.prs[0].Body

	// Drift the title; the marker stays.
	gh.prs[0].Title = "edited by hand"
	res, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatalf("converging Publish: %v", err)
	}
	if res.PRNumber != first.PRNumber || res.PRCreated {
		t.Errorf("converged result = %+v", res)
	}
	if gh.prs[0].Title != c.Title || gh.prs[0].Body != wantBody {
		t.Errorf("PR not converged: %+v", gh.prs[0])
	}

	patches := len(gh.writeRequests())
	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err != nil {
		t.Fatal(err)
	}
	if got := len(gh.writeRequests()); got != patches {
		t.Errorf("undrifted convergence issued writes: %v", gh.writeRequests()[patches:])
	}
}

// TestPublishConvergesOldLayoutSourceReference: an open PR published with an
// earlier source-reference layout is rewritten to the unheaded head-first
// section by one PR update and carries the section once. Two old layouts
// exist: before #1540 a "## Source issue" section followed the prose, and
// under #1540 a "## Source Issue" section headed the body (#1553).
func TestPublishConvergesOldLayoutSourceReference(t *testing.T) {
	t.Parallel()
	const openMarker = "<!-- freeside:source-reference -->"
	const closeMarker = "<!-- /freeside:source-reference -->"
	headed := func(section, heading string) string {
		return strings.Replace(section, openMarker+"\n\n", openMarker+"\n\n"+heading+"\n\n", 1)
	}
	layouts := []struct {
		name string
		old  func(c publish.Candidate, section, rest string) string
	}{
		{"pre-1540 section after the prose", func(c publish.Candidate, section, rest string) string {
			return strings.Replace(rest, c.Body, c.Body+"\n\n"+headed(section, "## Source issue"), 1)
		}},
		{"1540 headed section at the head", func(_ publish.Candidate, section, rest string) string {
			return headed(section, "## Source Issue") + "\n\n" + rest
		}},
	}
	for _, layout := range layouts {
		t.Run(layout.name, func(t *testing.T) {
			t.Parallel()
			gh := newFakeGitHub(t)
			p := newTestPublisher(t, gh, newMemoryLedger())

			c := testCandidate(t)
			c.SourceIssueURL = "https://github.com/other/repo/issues/5"
			if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err != nil {
				t.Fatal(err)
			}
			wantBody := gh.prs[0].Body
			end := strings.Index(wantBody, closeMarker) + len(closeMarker)
			if !strings.HasPrefix(wantBody, openMarker) || end < len(closeMarker) {
				t.Fatalf("published body does not open with the source-reference section:\n%s", wantBody)
			}
			section := wantBody[:end]
			rest := strings.TrimPrefix(wantBody[end:], "\n\n")
			oldLayout := layout.old(c, section, rest)
			if oldLayout == wantBody || !strings.Contains(strings.ToLower(oldLayout), "## source issue") {
				t.Fatalf("old layout fixture is not headed:\n%s", oldLayout)
			}
			gh.prs[0].Body = oldLayout

			writes := len(gh.writeRequests())
			if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err != nil {
				t.Fatalf("converging Publish: %v", err)
			}
			if got := gh.writeRequests()[writes:]; len(got) != 1 || !strings.HasPrefix(got[0], http.MethodPatch+" ") {
				t.Errorf("convergence writes = %v, want one PR update", got)
			}
			if gh.prs[0].Body != wantBody {
				t.Errorf("PR body not converged:\n%s", gh.prs[0].Body)
			}
			if n := strings.Count(gh.prs[0].Body, openMarker); n != 1 {
				t.Errorf("source-reference open marker appears %d times, want 1", n)
			}
			if strings.Contains(strings.ToLower(gh.prs[0].Body), "## source issue") {
				t.Errorf("converged body keeps a source-reference heading:\n%s", gh.prs[0].Body)
			}
		})
	}
}

// TestPublishRecordsIntentBeforeAnyDispatch: a failing ledger stops
// the publication before a single external request (issue #81
// acceptance 4).
func TestPublishRecordsIntentBeforeAnyDispatch(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	ledger.err = errors.New("ledger unavailable")
	p := newTestPublisher(t, gh, ledger)

	if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); err == nil {
		t.Fatal("Publish succeeded with a failing ledger")
	}
	if reqs := gh.requestLog(); len(reqs) != 0 {
		t.Errorf("dispatched %v before the intent was durable", reqs)
	}
}

// TestPublishRefusesReusedInvocation: an invocation ID whose recorded
// intent names a different identity fails closed — the retry must
// converge on the original intent, never publish new content under an
// old key.
func TestPublishRefusesReusedInvocation(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()

	// The reused-invocation candidate publishes different content, so it
	// carries its own authorizing record; both must be resolvable, or the
	// authorization gate would intercept before the intent-conflict check.
	otherIn := authorizingInputAtHead(t, testOtherSHA)
	otherArtifacts := []domain.Artifact{testArtifact(t, testOtherSHA)}
	otherEvidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(otherArtifacts)
	if err != nil {
		t.Fatal(err)
	}
	otherIn.EvidenceSnapshotDigest = otherEvidenceDigest
	otherAuth := newAuthorization(t, otherIn)
	otherID := otherAuth.ID
	p := newTestPublisherFull(t, gh, ledger, conformantTrust(t), authzWith(testCandidateAuthorization(t), otherAuth))

	c := testCandidate(t)
	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err != nil {
		t.Fatal(err)
	}

	changed := c
	changed.HeadSHA = testOtherSHA
	changed.Artifacts = otherArtifacts
	changed.VerificationReport = testReport(testOtherSHA)
	changed.ImportResult = testImportResult(testOtherSHA)
	changed.AuthorizationID = &otherID
	requests := len(gh.requestLog())
	if _, err := p.Publish(context.Background(), changed, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
	if got := len(gh.requestLog()); got != requests {
		t.Errorf("conflicting invocation reuse still dispatched %d requests", got-requests)
	}
}

// TestPublishGatesArtifacts: the trust gate re-runs the policy
// computation before any effect — a head-bound artifact for another
// head, an unapproved recipe, and a forged eligibility bit all fail
// closed with nothing recorded and nothing dispatched.
func TestPublishGatesArtifacts(t *testing.T) {
	t.Parallel()
	otherHead := testArtifact(t, testOtherSHA)

	forgedBit := testArtifact(t, testHeadSHA)
	forgedBit.PublishEligible = false // stale/forged bit; policy computes true

	cases := map[string]struct {
		mutate  func(*publish.Candidate)
		recipes map[domain.Digest]bool
		wantErr error
	}{
		"head mismatch": {
			mutate:  func(c *publish.Candidate) { c.Artifacts = []domain.Artifact{otherHead} },
			recipes: testApprovedRecipes(),
			wantErr: publish.ErrHeadMismatch,
		},
		"unapproved recipe": {
			mutate:  func(*publish.Candidate) {},
			recipes: map[domain.Digest]bool{},
			wantErr: nil, // domain error; any refusal with no effects passes
		},
		"forged eligibility bit": {
			mutate:  func(c *publish.Candidate) { c.Artifacts = []domain.Artifact{forgedBit} },
			recipes: testApprovedRecipes(),
			wantErr: nil,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			ledger := newMemoryLedger()
			p := newTestPublisher(t, gh, ledger)

			c := testCandidate(t)
			tc.mutate(&c)
			_, err := p.Publish(context.Background(), c, tc.recipes)
			if err == nil {
				t.Fatal("gated candidate published")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if len(ledger.keys) != 0 {
				t.Error("gated candidate recorded an intent")
			}
			if reqs := gh.requestLog(); len(reqs) != 0 {
				t.Errorf("gated candidate dispatched %v", reqs)
			}
		})
	}
}

// TestPublishRefusesTrustProfileDrift (#169, plan §5.5): the drift gate
// fails closed before any external effect when the candidate carries no
// trust binding, its bound profile is no longer current, there is no current
// profile or fresh audit to compare against, or the fresh audit exceeds the
// approved profile. The bound digest is a lookup key, never a verdict.
func TestPublishRefusesTrustProfileDrift(t *testing.T) {
	t.Parallel()
	// A profile whose content (and so digest) differs from the one
	// testCandidate binds to: a superseded revision (§5.5 drift recovery).
	superseded, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       testTrustRepo,
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:revised-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: testRecipe},
	})
	if err != nil {
		t.Fatalf("superseded profile: %v", err)
	}
	supersededAudit := testWorkflowAudit(t)
	onlyProfile := testTrustProfile(t)
	profile := testTrustProfile(t)
	driftAudit := testWorkflowAudit(t)
	driftAudit.OIDCAvailable = true

	cases := map[string]struct {
		trust  publish.TrustSource
		mutate func(*publish.Candidate)
	}{
		"nil binding": {
			trust:  conformantTrust(t),
			mutate: func(c *publish.Candidate) { c.TrustProfileDigest = nil },
		},
		"no current profile": {
			trust:  memoryTrustSource{},
			mutate: func(*publish.Candidate) {},
		},
		"superseded profile": {
			trust:  memoryTrustSource{profile: &superseded, audit: &supersededAudit},
			mutate: func(*publish.Candidate) {},
		},
		"no current audit": {
			trust:  memoryTrustSource{profile: &onlyProfile},
			mutate: func(*publish.Candidate) {},
		},
		"audit drift": {
			trust:  memoryTrustSource{profile: &profile, audit: &driftAudit},
			mutate: func(*publish.Candidate) {},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			ledger := newMemoryLedger()
			p := newTestPublisherWithTrust(t, gh, ledger, tc.trust)

			c := testCandidate(t)
			tc.mutate(&c)
			if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrTrustProfileDrift) {
				t.Fatalf("err = %v, want ErrTrustProfileDrift", err)
			}
			if len(ledger.keys) != 0 {
				t.Error("drifted candidate recorded an intent")
			}
			if reqs := gh.requestLog(); len(reqs) != 0 {
				t.Errorf("drifted candidate dispatched %v", reqs)
			}
		})
	}

	// The audit-drift case reports the specific axis, so a human decision
	// record can act on what changed.
	t.Run("drift names the axis", func(t *testing.T) {
		gh := newFakeGitHub(t)
		p := newTestPublisherWithTrust(t, gh, newMemoryLedger(), memoryTrustSource{profile: &profile, audit: &driftAudit})
		_, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes())
		var de *domain.TrustDriftError
		if !errors.As(err, &de) || de.Axis != "oidc" {
			t.Fatalf("err = %v, want *TrustDriftError on the oidc axis", err)
		}
	})

	// A trust-source read failure fails closed too, with no effect.
	t.Run("trust source error", func(t *testing.T) {
		gh := newFakeGitHub(t)
		ledger := newMemoryLedger()
		p := newTestPublisherWithTrust(t, gh, ledger, memoryTrustSource{err: errors.New("store unavailable")})
		if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); err == nil {
			t.Fatal("published despite a trust-source failure")
		}
		if len(ledger.keys) != 0 || len(gh.requestLog()) != 0 {
			t.Error("trust-source failure left an effect")
		}
	})
}

// catPtr returns a pointer to a control-plane category, for the
// control-plane finding fixtures below.
func catPtr(c domain.ControlPlaneCategory) *domain.ControlPlaneCategory { return &c }

// TestPublishRefusesUnauthorizedCandidate (#168, plan §5.6): the
// authorization gate fails closed before any external effect when the
// candidate carries no authorization binding, names no recorded record, or
// the recorded record does not authorize this candidate — a failed
// verification, any class of publish-blocking importer/verifier finding, or a
// record whose bound facts describe a different candidate. Nothing is recorded
// and nothing is dispatched.
func TestPublishRefusesUnauthorizedCandidate(t *testing.T) {
	t.Parallel()
	// mkCase builds a non-authorizing (or mis-binding) authorization from the
	// conformant input, points the candidate at it, and returns the source
	// holding it. authorizingInput matches the candidate's coordinates, so
	// only the mutated fact drives the refusal.
	mkCase := func(mutate func(*domain.CandidateAuthorizationInput)) func(*testing.T, *publish.Candidate) publish.AuthorizationSource {
		return func(t *testing.T, c *publish.Candidate) publish.AuthorizationSource {
			in := authorizingInput(t)
			mutate(&in)
			auth := newAuthorization(t, in)
			id := auth.ID
			c.AuthorizationID = &id
			return authzWith(auth)
		}
	}
	withFinding := func(f domain.CandidateFinding) func(*domain.CandidateAuthorizationInput) {
		return func(in *domain.CandidateAuthorizationInput) { in.Findings = []domain.CandidateFinding{f} }
	}

	cases := map[string]struct {
		build func(*testing.T, *publish.Candidate) publish.AuthorizationSource
	}{
		"nil authorization id": {build: func(t *testing.T, c *publish.Candidate) publish.AuthorizationSource {
			c.AuthorizationID = nil
			return conformantAuthz(t)
		}},
		"authorization not recorded": {build: func(t *testing.T, _ *publish.Candidate) publish.AuthorizationSource {
			return authzWith() // candidate keeps its conformant id; the source is empty
		}},
		"failed verification": {build: mkCase(func(in *domain.CandidateAuthorizationInput) {
			in.VerificationOutcome = domain.VerificationFailed
		})},
		"blocking secret finding": {build: mkCase(withFinding(domain.CandidateFinding{
			Class: domain.FindingClassSecret, Origin: domain.FindingOriginImport,
			Kind: "secret", Path: "config/.env", Disposition: domain.DispositionBlocking,
		}))},
		"blocking repo-change-policy finding": {build: mkCase(withFinding(domain.CandidateFinding{
			Class: domain.FindingClassRepoChangePolicy, Origin: domain.FindingOriginImport,
			Kind: "size_violation", Path: "artifacts/big.bin", Disposition: domain.DispositionBlocking,
		}))},
		"blocking automation-control finding": {build: mkCase(withFinding(domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: catPtr(domain.ControlPlaneWorkflowConfiguration),
			Origin: domain.FindingOriginImport, Kind: "automation_control_path",
			Path: ".github/workflows/ci.yml", Disposition: domain.DispositionBlocking,
		}))},
		"blocking reviewer-instruction finding": {build: mkCase(withFinding(domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: catPtr(domain.ControlPlaneReviewerInstructions),
			Origin: domain.FindingOriginImport, Kind: "reviewer_instruction_path",
			Path: ".github/CODEOWNERS", Disposition: domain.DispositionBlocking,
		}))},
		"blocking verification-control finding": {build: mkCase(withFinding(domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: catPtr(domain.ControlPlaneVerificationRecipes),
			Origin: domain.FindingOriginVerification, Kind: "verification_control_path",
			Path: ".freeside/recipe.yml", Disposition: domain.DispositionBlocking,
		}))},
		"authorization for a different head": {build: mkCase(func(in *domain.CandidateAuthorizationInput) {
			in.HeadSHA = testOtherSHA // authorizes, but not this candidate's head
		})},
		"authorization for a different recipe": {build: mkCase(func(in *domain.CandidateAuthorizationInput) {
			in.VerificationRecipeDigest = domain.Digest("sha256:" + strings.Repeat("c", 64))
		})},
		"authorization for different evidence": {build: mkCase(func(in *domain.CandidateAuthorizationInput) {
			in.EvidenceSnapshotDigest = domain.Digest("sha256:" + strings.Repeat("d", 64))
		})},
		"authorization for a different trust profile": {build: mkCase(func(in *domain.CandidateAuthorizationInput) {
			in.TrustProfileDigest = domain.Digest("sha256:" + strings.Repeat("e", 64))
		})},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			ledger := newMemoryLedger()
			c := testCandidate(t)
			authz := tc.build(t, &c)
			p := newTestPublisherFull(t, gh, ledger, conformantTrust(t), authz)

			if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrUnauthorizedPublication) {
				t.Fatalf("err = %v, want ErrUnauthorizedPublication", err)
			}
			if len(ledger.keys) != 0 {
				t.Error("unauthorized candidate recorded an intent")
			}
			if reqs := gh.requestLog(); len(reqs) != 0 {
				t.Errorf("unauthorized candidate dispatched %v", reqs)
			}
		})
	}

	// A record whose derived trust bit was forged fails closed at the #52
	// re-gate (Validate recomputes it), surfacing the domain inconsistency
	// rather than silently trusting the forged value.
	t.Run("forged authorizes bit fails closed", func(t *testing.T) {
		gh := newFakeGitHub(t)
		ledger := newMemoryLedger()
		in := authorizingInput(t)
		in.VerificationOutcome = domain.VerificationFailed // truthfully non-authorizing
		auth := newAuthorization(t, in)
		auth.AuthorizesPublication = true // forge the trust bit post-construction
		c := testCandidate(t)
		id := auth.ID
		c.AuthorizationID = &id
		p := newTestPublisherFull(t, gh, ledger, conformantTrust(t), memoryAuthorizationSource{
			auths: map[domain.Digest]domain.CandidateAuthorization{id: auth},
		})
		if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, domain.ErrAuthorizationInconsistent) {
			t.Fatalf("err = %v, want ErrAuthorizationInconsistent", err)
		}
		if len(ledger.keys) != 0 || len(gh.requestLog()) != 0 {
			t.Error("forged authorization left an effect")
		}
	})

	// An authorization-source read failure fails closed too, with no effect.
	t.Run("authorization source error", func(t *testing.T) {
		gh := newFakeGitHub(t)
		ledger := newMemoryLedger()
		p := newTestPublisherFull(t, gh, ledger, conformantTrust(t),
			memoryAuthorizationSource{err: errors.New("store unavailable")})
		if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); err == nil {
			t.Fatal("published despite an authorization-source failure")
		}
		if len(ledger.keys) != 0 || len(gh.requestLog()) != 0 {
			t.Error("authorization-source failure left an effect")
		}
	})

	// A waivable finding carrying a valid non-agent waiver authorizes: the
	// human decision record makes an otherwise-blocking repo-change-policy
	// finding publishable (§5.12), and the candidate converges normally.
	t.Run("waived finding authorizes publication", func(t *testing.T) {
		gh := newFakeGitHub(t)
		ledger := newMemoryLedger()
		in := authorizingInput(t)
		in.Findings = []domain.CandidateFinding{{
			Class: domain.FindingClassRepoChangePolicy, Origin: domain.FindingOriginImport,
			Kind: "size_violation", Path: "artifacts/big.bin",
			Disposition: domain.DispositionWaived,
			Waiver: &domain.WaiverRecord{
				DecisionID: "decision-1", DecidedBy: domain.AuthorUser,
				DecidedAt:      time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Justification:  "accepted large fixture",
				DecisionDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
			},
		}}
		auth := newAuthorization(t, in)
		if !auth.AuthorizesPublication {
			t.Fatal("waived finding did not authorize publication")
		}
		c := testCandidate(t)
		id := auth.ID
		c.AuthorizationID = &id
		p := newTestPublisherFull(t, gh, ledger, conformantTrust(t), authzWith(auth))
		res, err := p.Publish(context.Background(), c, testApprovedRecipes())
		if err != nil {
			t.Fatalf("Publish with waived finding: %v", err)
		}
		if !res.BranchCreated || !res.PRCreated {
			t.Errorf("waived candidate did not converge: %+v", res)
		}
	})
}

// TestPublishRejectsMarkerShapedBody: prose that would parse as (or
// conflict with) an identity marker is refused before any effect —
// otherwise the publisher's own PR would later fail marker parsing
// and convergence would deadlock as ErrForeignResource.
func TestPublishRejectsMarkerShapedBody(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"quoted foreign marker": "Quoting the other PR:\n<!-- freeside:publication-identity=sha256:" + strings.Repeat("d", 64) + " -->",
		"malformed marker line": "<!-- freeside:publication-identity=sha256:zz -->",
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			ledger := newMemoryLedger()
			p := newTestPublisher(t, gh, ledger)

			c := testCandidate(t)
			c.Body = body
			if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err == nil {
				t.Fatal("marker-shaped body published")
			}
			if len(ledger.keys) != 0 {
				t.Error("marker-shaped body recorded an intent")
			}
			if reqs := gh.requestLog(); len(reqs) != 0 {
				t.Errorf("marker-shaped body dispatched %v", reqs)
			}
		})
	}
}

func TestVerifyOutcomeBindsUniqueLivePullRequestNumber(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())
	candidate := testCandidate(t)
	identity := testCandidateIdentity(t)
	gh.prs = append(gh.prs, fakePR{
		Number: 101, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(),
		HeadSHA: candidate.HeadSHA,
	})
	outcome := fixtureOutcome()
	outcome.Branch = identity.BranchName()
	if err := p.VerifyOutcome(
		context.Background(), candidate, identity, outcome,
	); err != nil {
		t.Fatalf("VerifyOutcome: %v", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("VerifyOutcome wrote to forge: %v", writes)
	}
	gh.prs[0].State = "closed"
	if err := p.VerifyOutcome(
		context.Background(), candidate, identity, outcome,
	); err != nil {
		t.Fatalf("VerifyOutcome after completion: %v", err)
	}
	gh.prs[0].State = "unknown"
	if err := p.VerifyOutcome(
		context.Background(), candidate, identity, outcome,
	); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("unknown PR state error = %v", err)
	}
	gh.prs[0].State = "closed"

	outcome.PRNumber = 202
	if err := p.VerifyOutcome(
		context.Background(), candidate, identity, outcome,
	); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("substituted PR number error = %v", err)
	}
	outcome.PRNumber = 101
	gh.prs = append(gh.prs, fakePR{
		Number: 102, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(),
		HeadSHA: candidate.HeadSHA,
	})
	if err := p.VerifyOutcome(
		context.Background(), candidate, identity, outcome,
	); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("duplicate identity PR error = %v", err)
	}

	// A merged pull request from another publication on the branch is
	// named, so the card can say which one pins it (#2339).
	gh.prs = []fakePR{{
		Number: 103, State: "closed", Title: "earlier pass",
		Body:    "<!-- freeside:publication-identity=sha256:" + strings.Repeat("d", 64) + " -->",
		HeadRef: identity.BranchName(), HeadSHA: candidate.HeadSHA,
	}}
	err := p.VerifyOutcome(context.Background(), candidate, identity, outcome)
	var foreign *publish.ForeignPullRequestError
	if !errors.Is(err, publish.ErrForeignResource) || !errors.As(err, &foreign) {
		t.Fatalf("foreign PR error = %v", err)
	}
	if foreign.Number != 103 || foreign.Branch != identity.BranchName() {
		t.Fatalf("foreign pull request = #%d on %q, want #103 on %q", foreign.Number, foreign.Branch, identity.BranchName())
	}
}

// oneReviewedVerification reports whether body carries exactly one
// Verification section, the review's outcome inside it, and no disposition
// history: since #3022 the review reaches the body only through Verification.
func oneReviewedVerification(body string) bool {
	open := strings.Index(body, "<!-- freeside:verification -->")
	end := strings.Index(body, "<!-- /freeside:verification -->")
	return strings.Count(body, "<!-- freeside:verification -->") == 1 &&
		strings.Count(body, "<!-- /freeside:verification -->") == 1 && open < end &&
		strings.Contains(body[open:end], "- Passed: independent review") &&
		!strings.Contains(body, "freeside:disposition-history")
}

func TestConvergeOutcomeRepairsExactVerificationWithoutCreating(t *testing.T) {
	t.Parallel()
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	candidate := testCandidate(t)
	candidate.RunID = "run-converge-history"
	withTestHandoff(t, st, &candidate)
	seedRepairIntent(t, st, candidate)
	identity := testCandidateIdentity(t)
	outcome := fixtureOutcome()
	outcome.Branch = identity.BranchName()
	gh := newFakeGitHub(t)
	gh.prs = append(gh.prs, fakePR{
		Number: outcome.PRNumber, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(), HeadSHA: candidate.HeadSHA,
	})
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: testWorkflowAudit(t)})
	substituted := outcome
	substituted.PRNumber++
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), identity, substituted); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("substituted outcome number error = %v", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("substituted outcome mutated PR before refusal: %v", writes)
	}
	if err := p.ConvergeOutcome(t.Context(), candidate, nil, identity, outcome); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("revoked recipe repair error = %v, want unapproved recipe", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("revoked recipe mutated PR before refusal: %v", writes)
	}
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), identity, outcome); err != nil {
		t.Fatalf("ConvergeOutcome: %v", err)
	}
	if got := gh.prs[0].Body; !oneReviewedVerification(got) {
		t.Fatalf("recovered PR body does not contain one exact Verification section with the review:\n%s", got)
	}
	writes := gh.writeRequests()
	if len(writes) != 1 || !strings.HasPrefix(writes[0], http.MethodPatch+" ") {
		t.Fatalf("recovery writes = %v, want one PATCH", writes)
	}
	gh.prs[0].State = "closed"
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), identity, outcome); err != nil {
		t.Fatalf("ConvergeOutcome exact closed PR: %v", err)
	}
	gh.prs[0].Body = identity.Marker()
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), identity, outcome); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("closed PR missing Verification error = %v", err)
	}
	if after := len(gh.writeRequests()); after != len(writes) {
		t.Fatalf("closed recovery mutated PR: writes %d -> %d", len(writes), after)
	}

	gh.prs = nil
	before := len(gh.writeRequests())
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), identity, outcome); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("missing outcome PR error = %v", err)
	}
	if after := len(gh.writeRequests()); after != before {
		t.Fatalf("missing outcome created a replacement: writes %d -> %d", before, after)
	}
}

func TestConvergeOutcomeRefusesTrustDriftBeforeRepair(t *testing.T) {
	t.Parallel()
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	candidate := testCandidate(t)
	candidate.RunID = "run-converge-trust-drift"
	withTestHandoff(t, st, &candidate)
	seedRepairIntent(t, st, candidate)
	identity := testCandidateIdentity(t)
	outcome := fixtureOutcome()
	outcome.Branch = identity.BranchName()
	gh := newFakeGitHub(t)
	gh.prs = append(gh.prs, fakePR{
		Number: outcome.PRNumber, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(), HeadSHA: candidate.HeadSHA,
	})
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: testWorkflowAudit(t)})
	revised, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: testTrustRepo, RepositoryID: 123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:revised-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: testRecipe,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	trustChanged := false
	gh.onRequest = func(method, path string) {
		if trustChanged || method != http.MethodGet || !strings.HasSuffix(path, "/pulls") {
			return
		}
		trustChanged = true
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RecordTrustProfile(t.Context(), revised, fixtureTime.Add(time.Hour))
		}); err != nil {
			t.Error(err)
		}
	}
	if err := p.ConvergeOutcome(
		t.Context(), candidate, testApprovedRecipes(), identity, outcome,
	); !errors.Is(err, publish.ErrTrustProfileDrift) {
		t.Fatalf("trust-drift repair error = %v, want trust-profile drift", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("trust-drift repair reached forge: %v", writes)
	}
	if !trustChanged {
		t.Fatal("test did not change trust during forge observation")
	}
}

func TestConvergeOutcomeRefusesAuthorizationLossBeforeRepair(t *testing.T) {
	t.Parallel()
	candidate := testCandidate(t)
	identity := testCandidateIdentity(t)
	outcome := fixtureOutcome()
	outcome.Branch = identity.BranchName()
	gh := newFakeGitHub(t)
	gh.prs = append(gh.prs, fakePR{
		Number: outcome.PRNumber, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(), HeadSHA: candidate.HeadSHA,
	})
	p := newTestPublisherFull(
		t, gh, newMemoryLedger(), conformantTrust(t), authzWith(),
	)
	if err := p.ConvergeOutcome(
		t.Context(), candidate, testApprovedRecipes(), identity, outcome,
	); !errors.Is(err, publish.ErrUnauthorizedPublication) {
		t.Fatalf("authorization-loss repair error = %v, want unauthorized publication", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("authorization-loss repair reached forge: %v", writes)
	}
}

func TestConvergeOutcomeRevalidatesDispositionHistoryBeforeRepair(t *testing.T) {
	t.Parallel()
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	candidate := testCandidate(t)
	candidate.RunID = "run-converge-late-review"
	withTestHandoff(t, st, &candidate)
	seedRepairIntent(t, st, candidate)
	identity := testCandidateIdentity(t)
	outcome := fixtureOutcome()
	outcome.Branch = identity.BranchName()
	gh := newFakeGitHub(t)
	gh.prs = append(gh.prs, fakePR{
		Number: outcome.PRNumber, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(), HeadSHA: candidate.HeadSHA,
	})
	lateFailureRecorded := false
	gh.onRequest = func(method, path string) {
		if lateFailureRecorded || method != http.MethodGet || !strings.HasSuffix(path, "/pulls") {
			return
		}
		lateFailureRecorded = true
		failure := domain.ReviewFailure{
			InvocationID: "review-failure-during-repair", RunID: candidate.RunID, Round: 2,
			BaseSHA: testOtherSHA, HeadSHA: candidate.HeadSHA,
			Class: domain.ReviewFailureContradiction, Reason: "late authoritative failure",
			ObservedAt: fixtureTime.Add(time.Minute),
		}
		if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.PutReviewFailure(t.Context(), failure)
		}); err != nil {
			t.Error(err)
		}
	}
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: testWorkflowAudit(t)})
	if err := p.ConvergeOutcome(
		t.Context(), candidate, testApprovedRecipes(), identity, outcome,
	); err == nil || !strings.Contains(err.Error(), "latest review failure supersedes clean review") {
		t.Fatalf("late-history repair error = %v", err)
	}
	if !lateFailureRecorded {
		t.Fatal("test did not change disposition history during forge observation")
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("late-history repair reached forge mutation: %v", writes)
	}
}

func TestConvergeOutcomeRevalidatesPersistedReadinessProofsBeforeRepair(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	st := newExecutionBoundStoreAt(t, path, executionChainOptions{})
	seedDecisionRecords(t, st)
	candidate := testCandidate(t)
	candidate.RunID = "run-converge-missing-proof"
	withTestHandoff(t, st, &candidate)
	seedRepairIntent(t, st, candidate)
	identity := testCandidateIdentity(t)
	outcome := fixtureOutcome()
	outcome.Branch = identity.BranchName()
	gh := newFakeGitHub(t)
	gh.prs = append(gh.prs, fakePR{
		Number: outcome.PRNumber, State: "open", Title: candidate.Title,
		Body: identity.Marker(), HeadRef: identity.BranchName(), HeadSHA: candidate.HeadSHA,
	})
	proofDeleted := false
	gh.onRequest = func(method, requestPath string) {
		if proofDeleted || method != http.MethodGet || !strings.HasSuffix(requestPath, "/pulls") {
			return
		}
		proofDeleted = true
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Error(err)
			return
		}
		result, deleteErr := raw.ExecContext(
			t.Context(),
			"DELETE FROM check_proofs WHERE rowid = (SELECT MIN(rowid) FROM check_proofs)",
		)
		closeErr := raw.Close()
		if deleteErr != nil || closeErr != nil {
			t.Error(errors.Join(deleteErr, closeErr))
			return
		}
		if deleted, err := result.RowsAffected(); err != nil || deleted != 1 {
			t.Errorf("readiness proof rows deleted = %d, %v, want 1", deleted, err)
		}
	}
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: testWorkflowAudit(t)})
	if err := p.ConvergeOutcome(
		t.Context(), candidate, testApprovedRecipes(), identity, outcome,
	); err == nil || !strings.Contains(err.Error(), "check proof") {
		t.Fatalf("missing-proof repair error = %v", err)
	}
	if !proofDeleted {
		t.Fatal("test did not delete a readiness proof during forge observation")
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("missing-proof repair reached forge mutation: %v", writes)
	}
}

// TestPublishIgnoresForkPRWithCopiedMarker: markers are public, so a
// fork PR whose fork branch copies our branch name and marker can
// appear in a broader-than-asked list response; it does not occupy
// this repository's head ref and must be skipped, not adopted.
func TestPublishIgnoresForkPRWithCopiedMarker(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            c.Repo,
		BaseRef:         c.BaseRef,
		SourceHeadSHA:   c.HeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    c.RecipeDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	gh.prs = append(gh.prs, fakePR{
		Number:   7,
		State:    "open",
		Title:    "attacker",
		Body:     id.Marker(),
		HeadRef:  id.BranchName(),
		HeadSHA:  testOtherSHA,
		HeadRepo: "attacker/evidence-repo",
	})

	res, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !res.PRCreated || res.PRNumber == 7 {
		t.Errorf("publisher adopted the fork PR: %+v", res)
	}
	if gh.prs[0].Title != "attacker" {
		t.Error("publisher patched the fork PR")
	}
}

// TestPublishRefusesMarkedPRAtWrongHead: a marked PR whose head SHA is
// not the candidate head means the branch moved between checks;
// converging would publish under the wrong commit.
func TestPublishRefusesMarkedPRAtWrongHead(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            c.Repo,
		BaseRef:         c.BaseRef,
		SourceHeadSHA:   c.HeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    c.RecipeDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	gh.refs[id.BranchName()] = testHeadSHA
	gh.prs = append(gh.prs, fakePR{Number: 8, State: "open", Title: c.Title, Body: id.Marker(), HeadRef: id.BranchName(), HeadSHA: testOtherSHA})

	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
}

// TestPublishRefusesCreatedPRAtWrongHead: the branch moves between the
// ref check and PR creation, so GitHub opens the PR from the moved
// tip; the returned head must be verified before reporting success, or
// the publication would claim a commit its evidence was not produced
// for.
func TestPublishRefusesCreatedPRAtWrongHead(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	gh.onRequest = func(method, path string) {
		// Simulate a concurrent writer moving every branch right before
		// the PR is opened.
		if method == http.MethodPost && strings.HasSuffix(path, "/pulls") {
			for branch := range gh.refs {
				gh.refs[branch] = testOtherSHA
			}
		}
	}

	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
}

// TestPublishRefusesCreatedPRFromForkHead: a created PR whose returned
// head resolves to a fork repository (same branch name, even the same
// SHA) is not a publication of this repository's branch and must fail
// closed rather than report success.
func TestPublishRefusesCreatedPRFromForkHead(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	gh.createHeadRepo = "attacker/evidence-repo"
	p := newTestPublisher(t, gh, newMemoryLedger())

	if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
}

// TestPublishRefusesRetargetedPR: a human retargeting the publication
// PR to another base changes coordinates the identity binds; the
// publisher must refuse rather than report success or patch a PR that
// now merges the candidate into the wrong branch.
func TestPublishRefusesRetargetedPR(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	first, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	for i := range gh.prs {
		if gh.prs[i].Number == first.PRNumber {
			gh.prs[i].BaseRef = "release"
		}
	}

	writes := len(gh.writeRequests())
	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
	if got := len(gh.writeRequests()); got != writes {
		t.Errorf("retargeted PR was written to: %v", gh.writeRequests()[writes:])
	}
}

// TestPublishRefusesPRMovedDuringPatch: the PR is retargeted between
// the list read and the drift PATCH; the patched response reveals the
// move, and the publisher must refuse rather than return success for
// coordinates the identity does not name.
func TestPublishRefusesPRMovedDuringPatch(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	first, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	gh.prs[0].Title = "drifted"
	gh.onRequest = func(method, path string) {
		if method == http.MethodPatch && strings.Contains(path, "/pulls/") {
			for i := range gh.prs {
				if gh.prs[i].Number == first.PRNumber {
					gh.prs[i].BaseRef = "release"
				}
			}
		}
	}

	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
}

// TestPublishRefusesPRClosedDuringPatch: the PR is closed between the
// list read and the drift PATCH; GitHub still accepts the edit and
// returns the closed PR, but a closed publication PR is a human
// decision, so the patched response's state must refuse success.
func TestPublishRefusesPRClosedDuringPatch(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	p := newTestPublisher(t, gh, newMemoryLedger())

	c := testCandidate(t)
	first, err := p.Publish(context.Background(), c, testApprovedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	gh.prs[0].Title = "drifted"
	gh.onRequest = func(method, path string) {
		if method == http.MethodPatch && strings.Contains(path, "/pulls/") {
			for i := range gh.prs {
				if gh.prs[i].Number == first.PRNumber {
					gh.prs[i].State = "closed"
				}
			}
		}
	}

	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("err = %v, want ErrPublicationConflict", err)
	}
}

// TestPublishRejectsRecipeMismatch: the identity records the recipe
// the candidate was verified under, so an artifact gated under a
// different (even approved) recipe, or a candidate without a recipe,
// is refused before any effect.
func TestPublishRejectsRecipeMismatch(t *testing.T) {
	t.Parallel()
	otherRecipe := domain.Digest("sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd")
	recipes := testApprovedRecipes()
	recipes[otherRecipe] = true

	a, err := domain.NewArtifact(domain.ArtifactInput{
		ID:     "artifact-2",
		Type:   domain.ArtifactKindVerificationReport,
		Digest: testArtifactD,
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-producer",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            testHeadSHA,
			VerificationRecipeDigest: &otherRecipe,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: testRunMetadata(),
	}, recipes)
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]func(*publish.Candidate){
		"artifact under another recipe": func(c *publish.Candidate) { c.Artifacts = []domain.Artifact{a} },
		"candidate without a recipe":    func(c *publish.Candidate) { c.RecipeDigest = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			ledger := newMemoryLedger()
			p := newTestPublisher(t, gh, ledger)

			c := testCandidate(t)
			mutate(&c)
			if _, err := p.Publish(context.Background(), c, recipes); !errors.Is(err, publish.ErrPublicationConflict) {
				t.Fatalf("err = %v, want ErrPublicationConflict", err)
			}
			if len(ledger.keys) != 0 || len(gh.requestLog()) != 0 {
				t.Error("recipe mismatch produced effects")
			}
		})
	}
}

// TestPublishRefusesMangledStoredContent: the store must hold exactly
// the content that was sent, on both write paths — otherwise the
// publisher reports converged while the PR stays drifted and every
// later publication silently re-patches.
func TestPublishRefusesMangledStoredContent(t *testing.T) {
	t.Parallel()
	t.Run("create path", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.mangleStoredTitle = true
		p := newTestPublisher(t, gh, newMemoryLedger())
		if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
			t.Fatalf("err = %v, want ErrPublicationConflict", err)
		}
	})
	t.Run("patch path", func(t *testing.T) {
		gh := newFakeGitHub(t)
		p := newTestPublisher(t, gh, newMemoryLedger())
		c := testCandidate(t)
		if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err != nil {
			t.Fatal(err)
		}
		gh.prs[0].Title = "drifted"
		gh.mangleStoredTitle = true
		if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrPublicationConflict) {
			t.Fatalf("err = %v, want ErrPublicationConflict", err)
		}
	})
}

// TestPublishRefusesWrongRefCreateEcho: a ref-create response that does
// not echo the requested ref and commit is not proof the branch exists
// where the candidate needs it.
func TestPublishRefusesWrongRefCreateEcho(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	gh.mangleRefCreate = true
	p := newTestPublisher(t, gh, newMemoryLedger())
	if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); err == nil {
		t.Fatal("mangled ref-create echo accepted, want error")
	}
}

// TestPublishRejectsMalformedPullList: a list response the package
// cannot fully interpret must not drive publication — JSON null is not
// an authoritative empty list, trailing data is rejected, and a
// decision-driving row without a positive number fails the read
// instead of becoming a "successful" PR #0.
func TestPublishRejectsMalformedPullList(t *testing.T) {
	t.Parallel()
	c := func(t *testing.T) publish.Candidate { t.Helper(); return testCandidate(t) }
	id := func(t *testing.T) publish.Identity {
		t.Helper()
		cand := c(t)
		derived, err := publish.DeriveIdentity(publish.IdentityInput{
			Repo:            cand.Repo,
			BaseRef:         cand.BaseRef,
			SourceHeadSHA:   cand.HeadSHA,
			ArtifactDigests: []domain.Digest{testArtifactD},
			RecipeDigest:    cand.RecipeDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		return derived
	}

	zeroNumberRow := func(t *testing.T) string {
		t.Helper()
		derived := id(t)
		return fmt.Sprintf(`[{"number":0,"state":"open","title":"t","body":%q,`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":"freeside-ai/evidence-repo"}},`+
			`"base":{"ref":"main","repo":{"full_name":"freeside-ai/evidence-repo"}}}]`,
			derived.Marker(), derived.BranchName(), testHeadSHA)
	}

	cases := map[string]func(*testing.T) string{
		"null list":     func(*testing.T) string { return `null` },
		"trailing data": func(*testing.T) string { return `[]garbage` },
		"zero number":   zeroNumberRow,
	}
	for name, bodyFn := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.pullListBody = bodyFn(t)
			p := newTestPublisher(t, gh, newMemoryLedger())
			if _, err := p.Publish(context.Background(), c(t), testApprovedRecipes()); err == nil {
				t.Fatal("malformed pull list accepted, want error")
			}
			if len(gh.prs) != 0 {
				t.Errorf("malformed pull list drove a PR create: %+v", gh.prs)
			}
		})
	}
}

// TestPublishValidation covers fail-fast candidate checks.
func TestPublishValidation(t *testing.T) {
	t.Parallel()
	p := newTestPublisher(t, newFakeGitHub(t), newMemoryLedger())
	cases := map[string]func(*publish.Candidate){
		"bad repo":      func(c *publish.Candidate) { c.Repo = "no-owner" },
		"empty title":   func(c *publish.Candidate) { c.Title = "" },
		"no artifacts":  func(c *publish.Candidate) { c.Artifacts = nil },
		"empty base":    func(c *publish.Candidate) { c.BaseRef = "" },
		"empty head":    func(c *publish.Candidate) { c.HeadSHA = "" },
		"no invocation": func(c *publish.Candidate) { c.InvocationID = "" },
	}
	for name, mutate := range cases {
		c := testCandidate(t)
		mutate(&c)
		if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); err == nil {
			t.Errorf("%s accepted, want error", name)
		}
	}
}

// newReservingPublisher wires a publisher over the store-backed ledger, the
// only ledger that can see the reservation namespace. Trust and authorization
// stay in memory: a single store adapter does not compose the decision
// transaction, which keeps these tests on the ledger path the reservation
// gates.
func newReservingPublisher(t *testing.T, gh *fakeGitHub, s *store.Store) *publish.Publisher {
	t.Helper()
	ledger, err := publish.NewStoreLedger(s)
	if err != nil {
		t.Fatalf("NewStoreLedger: %v", err)
	}
	return newTestPublisher(t, gh, ledger)
}

// TestPublishSettlesReservedInvocation: the run that reserved the invocation
// publishes normally. Its intent replaces the reservation on the same row, so
// the key it committed to was never free for anybody else to take.
func TestPublishSettlesReservedInvocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gh := newFakeGitHub(t)
	s := newTestStore(t)
	candidate := testCandidate(t)
	candidate.RunID = "run-0001"
	claim, err := publish.NewReservation(candidate.InvocationID, candidate.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return publish.ClaimInvocation(ctx, tx, claim)
	}); err != nil {
		t.Fatalf("ClaimInvocation: %v", err)
	}

	result, err := newReservingPublisher(t, gh, s).Publish(ctx, candidate, testApprovedRecipes())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !result.PRCreated || result.PRNumber == 0 {
		t.Fatalf("reserved publication did not create its PR: %+v", result)
	}

	key, err := claim.Key()
	if err != nil {
		t.Fatal(err)
	}
	var entry store.QueueEntry
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(ctx, key)
		return err
	}); err != nil {
		t.Fatalf("read settled intent: %v", err)
	}
	if entry.Kind != publish.IntentKindPublication {
		t.Fatalf("row at %s = kind %q, want the settled publication intent", key, entry.Kind)
	}
	intent, err := publish.DecodeIntent(entry.Payload)
	if err != nil {
		t.Fatalf("decode settled intent: %v", err)
	}
	if intent.InvocationID != candidate.InvocationID || intent.SourceHeadSHA != candidate.HeadSHA {
		t.Fatalf("settled intent = %+v, want the published candidate", intent)
	}
}

// TestPublishRefusesReservedInvocationBeforeAnyForgeEffect: a publisher that
// does not hold the reservation is refused before it touches GitHub, so the
// reserving task still finds the world exactly as it left it.
func TestPublishRefusesReservedInvocationBeforeAnyForgeEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	owner, err := publish.NewReservation("inv-0001", "run-0001")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		runID domain.RunID
	}{
		{"presents no claim", ""},
		{"presents another run's claim", "run-other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			s := newTestStore(t)
			if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return publish.ClaimInvocation(ctx, tx, owner)
			}); err != nil {
				t.Fatalf("ClaimInvocation: %v", err)
			}
			candidate := testCandidate(t)
			candidate.RunID = tc.runID

			_, err := newReservingPublisher(t, gh, s).Publish(ctx, candidate, testApprovedRecipes())
			if !errors.Is(err, publish.ErrInvocationReserved) {
				t.Fatalf("Publish error = %v, want ErrInvocationReserved", err)
			}
			if writes := gh.writeRequests(); len(writes) != 0 {
				t.Fatalf("refused publication issued forge writes: %v", writes)
			}
			key, err := owner.Key()
			if err != nil {
				t.Fatal(err)
			}
			var entry store.QueueEntry
			if err := s.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				entry, err = tx.GetOutbox(ctx, key)
				return err
			}); err != nil {
				t.Fatalf("read reservation: %v", err)
			}
			if entry.Kind != publish.IntentKindReservation {
				t.Fatalf("row at %s = kind %q, want the reservation intact", key, entry.Kind)
			}
		})
	}
}

// TestPublishRefusesReservationClaimWithoutAStoreLedger: only a store-backed
// ledger can see the reservation namespace, so a candidate presenting a claim
// through any other ledger fails closed rather than publishing past a
// reservation nothing checked.
func TestPublishRefusesReservationClaimWithoutAStoreLedger(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	candidate := testCandidate(t)
	candidate.RunID = "run-0001"

	_, err := newTestPublisher(t, gh, newMemoryLedger()).
		Publish(context.Background(), candidate, testApprovedRecipes())
	if !errors.Is(err, publish.ErrInvocationReserved) {
		t.Fatalf("Publish error = %v, want ErrInvocationReserved", err)
	}
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("refused publication issued forge writes: %v", writes)
	}
}

func seedRepairIntent(t *testing.T, st *store.Store, candidate publish.Candidate) {
	t.Helper()
	rendered, err := publish.RenderDispositionHistory(*candidate.DispositionHistory)
	if err != nil {
		t.Fatal(err)
	}
	intent := publish.Intent{
		FormatVersion: publish.IntentFormatCurrent,
		Identity:      testCandidateIdentity(t).Digest(), InvocationID: candidate.InvocationID,
		Branch: testCandidateIdentity(t).BranchName(),
		Repo:   candidate.Repo, BaseRef: candidate.BaseRef, SourceHeadSHA: candidate.HeadSHA,
		AuthorizationID: *candidate.AuthorizationID, DispositionHistoryDigest: domain.Digest(contentaddr.Sum([]byte(rendered))),
	}
	payload, err := intent.Encode()
	if err != nil {
		t.Fatal(err)
	}
	key, err := publish.IntentKey(candidate.InvocationID, publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := publish.NewStoreLedger(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.Record(t.Context(), key, publish.IntentKindPublication, payload, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPublishRefusesAuthorizationForAnotherRepository(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	in := authorizingInput(t)
	in.Repo = "freeside-ai/other-repo"
	auth := newAuthorization(t, in)
	c := testCandidate(t)
	id := auth.ID
	c.AuthorizationID = &id
	p := newTestPublisherFull(t, gh, ledger, conformantTrust(t), memoryAuthorizationSource{
		auths: map[domain.Digest]domain.CandidateAuthorization{id: auth},
	})
	if _, err := p.Publish(context.Background(), c, testApprovedRecipes()); !errors.Is(err, publish.ErrUnauthorizedPublication) {
		t.Fatalf("err = %v, want ErrUnauthorizedPublication", err)
	}
	if len(ledger.keys) != 0 || len(gh.requestLog()) != 0 {
		t.Error("authorization for another repository left an effect")
	}
}

func TestPublishRefusesAnInvalidCurrentTrustProfile(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	ledger := newMemoryLedger()
	profile := testTrustProfile(t)
	profile.CommitPlan = "bogus"
	audit := testWorkflowAudit(t)
	p := newTestPublisherWithTrust(t, gh, ledger, memoryTrustSource{profile: &profile, audit: &audit})
	if _, err := p.Publish(context.Background(), testCandidate(t), testApprovedRecipes()); !errors.Is(err, domain.ErrInvalidCommitPlanMode) {
		t.Fatalf("err = %v, want ErrInvalidCommitPlanMode", err)
	}
	if len(ledger.keys) != 0 || len(gh.requestLog()) != 0 {
		t.Error("invalid current trust profile left an effect")
	}
}
