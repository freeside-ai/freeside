package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const forgeTestSecretTitle = "pull request title that must not reach an error"

func handlerForge(t *testing.T, handler http.HandlerFunc) (*forge, *httptest.Server, repoRef) {
	t.Helper()
	srv := httptest.NewServer(strayrequest.Ignore(handler))
	t.Cleanup(srv.Close)
	return newForge(draftTestTokenSource{}, srv.Client(), srv.URL), srv, repoRef{owner: "owner", name: "name"}
}

func cannedForge(t *testing.T, status int, body string) (*forge, repoRef) {
	t.Helper()
	f, _, repo := handlerForge(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	return f, repo
}

func forgeTestPRRow(number int, state, headRef, headSHA, headRepo string) string {
	return fmt.Sprintf(`{"number":%d,"state":%q,"title":%q,"body":"b","draft":false,"node_id":"PR_node",`+
		`"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},`+
		`"base":{"ref":"main","repo":{"id":1,"full_name":"owner/name"}}}`,
		number, state, forgeTestSecretTitle, headRef, headSHA, headRepo)
}

func TestGetRefRefusesAnObservationWithoutASHA(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK, `{"ref":"refs/heads/feat/x","object":{}}`)
	if _, err := f.getRef(context.Background(), repo, "feat/x", ""); err == nil {
		t.Fatal("getRef accepted a 200 that carries no object sha")
	}
}

func TestCreateRefRefusesAnEchoOfAnotherRefOrCommit(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"another ref":    `{"ref":"refs/heads/other","object":{"sha":"` + draftTestHeadSHA + `"}}`,
		"another commit": `{"ref":"refs/heads/feat/x","object":{"sha":"2222222222222222222222222222222222222222"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, repo := cannedForge(t, http.StatusCreated, body)
			if err := f.createRef(context.Background(), repo, "feat/x", draftTestHeadSHA); err == nil {
				t.Fatal("createRef accepted a response that does not echo the requested ref and commit")
			}
		})
	}
}

func TestListPRsByHeadKeepsOnlyThisRepositorysBranch(t *testing.T) {
	t.Parallel()
	body := "[" + strings.Join([]string{
		forgeTestPRRow(5, "open", "feat/other", draftTestHeadSHA, "owner/name"),
		forgeTestPRRow(6, "open", "feat/x", draftTestHeadSHA, "attacker/name"),
		forgeTestPRRow(7, "open", "feat/x", draftTestHeadSHA, "owner/name"),
	}, ",") + "]"
	f, repo := cannedForge(t, http.StatusOK, body)
	prs, err := f.listPRsByHead(context.Background(), repo, "feat/x")
	if err != nil {
		t.Fatalf("listPRsByHead: %v", err)
	}
	if len(prs) != 1 || prs[0].Number != 7 {
		t.Fatalf("listPRsByHead = %+v, want only PR 7", prs)
	}
}

func TestListPRsByHeadFailsOnAMalformedRowWithoutItsText(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]string{
		"zero number": forgeTestPRRow(0, "open", "feat/x", draftTestHeadSHA, "owner/name"),
		"no state":    forgeTestPRRow(7, "", "feat/x", draftTestHeadSHA, "owner/name"),
		"no head sha": forgeTestPRRow(7, "open", "feat/x", "", "owner/name"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, repo := cannedForge(t, http.StatusOK, "["+row+"]")
			_, err := f.listPRsByHead(context.Background(), repo, "feat/x")
			if err == nil {
				t.Fatal("listPRsByHead accepted a malformed row")
			}
			if strings.Contains(err.Error(), forgeTestSecretTitle) {
				t.Fatalf("error carries the returned title: %v", err)
			}
		})
	}
}

func TestGetPRRefusesAnotherPullAndReportsAMissingOneAsAnAPIError(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK, forgeTestPRRow(8, "open", "feat/x", draftTestHeadSHA, "owner/name"))
	if _, err := f.getPR(context.Background(), repo, 7, ""); err == nil {
		t.Fatal("getPR accepted an observation of another pull number")
	}
	missing, repo := cannedForge(t, http.StatusNotFound, `{"message":"Not Found"}`)
	_, err := missing.getPR(context.Background(), repo, 7, "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("getPR on a missing pull = %v, want a 404 APIError", err)
	}
}

func TestUpdatePRRefusesAPatchResponseItCannotVerify(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"another pull": forgeTestPRRow(8, "open", "feat/x", draftTestHeadSHA, "owner/name"),
		"no draft":     strings.Replace(forgeTestPRRow(7, "open", "feat/x", draftTestHeadSHA, "owner/name"), `"draft":false,`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, repo := cannedForge(t, http.StatusOK, body)
			if _, err := f.updatePR(context.Background(), repo, 7, "Title", "Body"); err == nil {
				t.Fatal("updatePR accepted a patch response it cannot verify")
			}
		})
	}
}

func TestSetPRDraftReadsOnlyTheRequestedMutationsResult(t *testing.T) {
	t.Parallel()
	const otherMutation = `{"data":{"convertPullRequestToDraft":{"pullRequest":` +
		`{"number":7,"isDraft":false,"repository":{"nameWithOwner":"owner/name"}}}}}`
	f, repo := cannedForge(t, http.StatusOK, otherMutation)
	if err := f.setPRDraft(context.Background(), repo, 7, "PR_node", false); err == nil {
		t.Fatal("setPRDraft accepted the result of a mutation it did not request")
	}
}

func TestGetIssueRefusesAnotherIssuesObservation(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK, `{"number":8,"state":"open","title":"t","body":"b"}`)
	if _, err := f.getIssue(context.Background(), repo, 7, ""); err == nil {
		t.Fatal("getIssue accepted an observation of another issue number")
	}
}

func TestIssueClosingCommitStopsAtTheTenPageBound(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	var srv *httptest.Server
	f, srv, repo := handlerForge(t, func(w http.ResponseWriter, _ *http.Request) {
		page := requests.Add(1) + 1
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/owner/name/issues/7/events?page=%d>; rel="next"`, srv.URL, page))
		_, _ = io.WriteString(w, `[]`)
	})
	if _, _, err := f.issueClosingCommit(context.Background(), repo, 7); err == nil {
		t.Fatal("issueClosingCommit answered from a partial read of an unbounded history")
	}
	if got := requests.Load(); got != 10 {
		t.Fatalf("event pages read = %d, want the 10-page bound", got)
	}
}

func TestIssueClosingCommitRefusesANullEventList(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK, `null`)
	if _, _, err := f.issueClosingCommit(context.Background(), repo, 7); err == nil {
		t.Fatal("issueClosingCommit read JSON null as an empty event list")
	}
}

func TestIssueClosingCommitRefusesANextPageThatOnlySharesTheRootsName(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	var srv *httptest.Server
	_, srv, repo := handlerForge(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api-evil") {
			followed.Add(1)
		} else {
			w.Header().Set("Link", `<`+srv.URL+`/api-evil/repos/owner/name/issues/7/events?page=2>; rel="next"`)
		}
		_, _ = io.WriteString(w, `[]`)
	})
	f := newForge(draftTestTokenSource{}, srv.Client(), srv.URL+"/api")
	if _, _, err := f.issueClosingCommit(context.Background(), repo, 7); err == nil {
		t.Fatal("issueClosingCommit accepted a next page outside the API root")
	}
	if got := followed.Load(); got != 0 {
		t.Fatalf("issueClosingCommit followed %d next pages outside the API root", got)
	}
}

func TestGetLabelIssuesMatchesTheLabelCaseInsensitivelyAndKeepsUnlabeledEntries(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK,
		`[{"number":7,"state":"open","labels":[{"name":"Freeside"}]},{"number":8,"state":"open","labels":[]}]`)
	read, err := f.getLabelIssues(context.Background(), repo, "freeside", "")
	if err != nil {
		t.Fatalf("getLabelIssues: %v", err)
	}
	want := []LabelIssue{{Number: 7, State: "open", HasLabel: true}, {Number: 8, State: "open", HasLabel: false}}
	if !slices.Equal(read.Items, want) {
		t.Fatalf("getLabelIssues = %+v, want %+v", read.Items, want)
	}
}

func TestPullReviewListStopsAtTheTenPageBound(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	var srv *httptest.Server
	f, srv, repo := handlerForge(t, func(w http.ResponseWriter, _ *http.Request) {
		page := requests.Add(1) + 1
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/owner/name/pulls/7/reviews?page=%d>; rel="next"`, srv.URL, page))
		_, _ = io.WriteString(w, `[]`)
	})
	if _, err := f.getPullReviews(context.Background(), repo, 7, ""); err == nil {
		t.Fatal("getPullReviews answered from a partial read of an unbounded list")
	}
	if got := requests.Load(); got != 10 {
		t.Fatalf("review pages read = %d, want the 10-page bound", got)
	}
}

func TestPullReviewListRefusesANullPage(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK, `null`)
	if _, err := f.getPullReviews(context.Background(), repo, 7, ""); err == nil {
		t.Fatal("getPullReviews read JSON null as an empty list")
	}
}

func TestPullReviewListRefusesANextPageThatOnlySharesTheRootsName(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	var srv *httptest.Server
	_, srv, repo := handlerForge(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api-evil") {
			followed.Add(1)
		} else {
			w.Header().Set("Link", `<`+srv.URL+`/api-evil/repos/owner/name/pulls/7/reviews?page=2>; rel="next"`)
		}
		_, _ = io.WriteString(w, `[]`)
	})
	f := newForge(draftTestTokenSource{}, srv.Client(), srv.URL+"/api")
	if _, err := f.getPullReviews(context.Background(), repo, 7, ""); err == nil {
		t.Fatal("getPullReviews accepted a next page outside the API root")
	}
	if got := followed.Load(); got != 0 {
		t.Fatalf("getPullReviews followed %d next pages outside the API root", got)
	}
}

func TestFiledIssueListingFollowsANamedAliasThroughTheNumericCollection(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	_, srv, repo := handlerForge(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Query().Get("page") == "" {
			query := r.URL.Query()
			query.Set("page", "2")
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/api/v3/repos/owner/name/issues?%s>; rel="next"`, r.Host, query.Encode()))
		}
		_, _ = io.WriteString(w, `[]`)
	})
	f := newForge(draftTestTokenSource{}, srv.Client(), srv.URL+"/api/v3")
	if _, err := f.listIssuesCreatedBy(context.Background(), repo, 42, "app[bot]", time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("listIssuesCreatedBy: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/api/v3/repositories/42/issues", "/api/v3/repositories/42/issues"}
	if !slices.Equal(paths, want) {
		t.Fatalf("requested paths = %v, want both pages from the numeric collection", paths)
	}
}

func TestPullReviewCommentsDecodeTheirThreadAndRanges(t *testing.T) {
	t.Parallel()
	f, repo := cannedForge(t, http.StatusOK, `[`+
		`{"id":1,"user":{"id":41,"login":"reviewer"},"pull_request_review_id":9,"path":"a.go",`+
		`"start_line":3,"line":5,"original_start_line":13,"original_line":15,"body":"range",`+
		`"commit_id":"head","original_commit_id":"origin","created_at":"2026-01-02T05:04:05Z"},`+
		`{"id":2,"user":{"id":42,"login":"replier"},"pull_request_review_id":10,"in_reply_to_id":1,"path":"a.go",`+
		`"start_line":null,"line":null,"original_line":15,"body":"reply",`+
		`"commit_id":"head","original_commit_id":"origin","created_at":"2026-01-02T05:05:05Z"}]`)
	read, err := f.getPullReviewComments(context.Background(), repo, 7, "")
	if err != nil {
		t.Fatalf("getPullReviewComments: %v", err)
	}
	want := []PullReviewComment{
		{
			ID: 1, ReviewID: 9, AuthorID: 41, AuthorLogin: "reviewer", Path: "a.go",
			StartLine: 3, Line: 5, Body: "range", CommitID: "head", OriginalCommitID: "origin",
			OriginalStartLine: 13, OriginalLine: 15, CreatedAt: time.Date(2026, 1, 2, 5, 4, 5, 0, time.UTC),
		},
		{
			ID: 2, ReviewID: 10, InReplyToID: 1, AuthorID: 42, AuthorLogin: "replier", Path: "a.go",
			Body: "reply", CommitID: "head", OriginalCommitID: "origin",
			OriginalLine: 15, CreatedAt: time.Date(2026, 1, 2, 5, 5, 5, 0, time.UTC),
		},
	}
	if !slices.Equal(read.Items, want) {
		t.Fatalf("getPullReviewComments = %+v, want %+v", read.Items, want)
	}
}

func TestFiledIssueListingRefusesANextPageThatSkipsAPageOrChangesAFilter(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(url.Values){
		"skipped page":   func(q url.Values) { q.Set("page", "3") },
		"changed filter": func(q url.Values) { q.Set("page", "2"); q.Set("state", "open") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			_, srv, repo := handlerForge(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				query := r.URL.Query()
				change(query)
				w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, query.Encode()))
				_, _ = io.WriteString(w, `[]`)
			})
			f := newForge(draftTestTokenSource{}, srv.Client(), srv.URL+"/api/v3")
			if _, err := f.listIssuesCreatedBy(context.Background(), repo, 42, "app[bot]", time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)); err == nil {
				t.Fatal("listIssuesCreatedBy followed a next page that is not the next page of its collection")
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("list requests = %d, want the refused next page never requested", got)
			}
		})
	}
}
