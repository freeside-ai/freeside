package publish_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type claimPulls struct {
	repositoryID      int
	state             string
	closing, mentions string
	closingNext       string
	mentionsNext      string
	errors            string
}

func (p claimPulls) write(w io.Writer) {
	page := func(next string) string {
		return fmt.Sprintf(`{"hasNextPage":%t,"endCursor":%q}`, next != "", next)
	}
	errorsField := ""
	if p.errors != "" {
		errorsField = `"errors":` + p.errors + `,`
	}
	_, _ = fmt.Fprintf(w, `{%s"data":{"repository":{"databaseId":%d,"issue":{"number":7,"state":%q,`+
		`"closedByPullRequestsReferences":{"pageInfo":%s,"nodes":[%s]},`+
		`"timelineItems":{"pageInfo":%s,"nodes":[%s]}}}}}`,
		errorsField, p.repositoryID, p.state, page(p.closingNext), p.closing, page(p.mentionsNext), p.mentions)
}

func claimPullNode(number int, state string, repositoryID int, author, body string) string {
	return fmt.Sprintf(`{"__typename":"PullRequest","number":%d,"state":%q,"body":%q,"authorAssociation":"MEMBER",`+
		`"author":%s,"repository":{"databaseId":%d}}`, number, state, body, author, repositoryID)
}

func claimCommentElement(id int, issue int, user, body string) string {
	return fmt.Sprintf(`{"issue_url":"$ROOT/repos/owner/name/issues/%d","id":%d,"user":%s,"author_association":"OWNER","body":%q}`,
		issue, id, user, body)
}

type claimForge struct {
	pulls    func(closing, mentions string) claimPulls
	comments func(w http.ResponseWriter, root, page string)
}

func (f claimForge) read(t *testing.T) (publish.IssueClaimEvidence, error) {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /graphql":
			var request struct {
				Variables struct {
					Owner, Name       string
					Number            int
					Closing, Mentions *string
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode query: %v", err)
			}
			v := request.Variables
			if v.Owner != "owner" || v.Name != "name" || v.Number != 7 {
				t.Errorf("query variables = %+v", v)
			}
			cursor := func(c *string) string {
				if c == nil {
					return ""
				}
				return *c
			}
			f.pulls(cursor(v.Closing), cursor(v.Mentions)).write(w)
		case "GET /repos/owner/name/issues/7/comments":
			f.comments(w, server.URL, r.URL.Query().Get("page"))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	t.Cleanup(server.Close)
	reader := publish.NewIssueClaimReader(&listingTokens{token: "issue-read-token"}, server.Client(), server.URL)
	return reader.ReadIssueClaims(t.Context(), "owner/name", 42, 7)
}

func writeComments(body string) func(http.ResponseWriter, string, string) {
	return func(w http.ResponseWriter, root, _ string) {
		_, _ = io.WriteString(w, strings.ReplaceAll(body, "$ROOT", root))
	}
}

const (
	claimUser = `{"__typename":"User","login":"member","databaseId":5}`
	claimBot  = `{"__typename":"Bot","login":"freeside","databaseId":900}`
)

func TestReadIssueClaimsReadsEveryPageOfOpenPullsAndComments(t *testing.T) {
	t.Parallel()
	source := func(node string) string { return `{"source":` + node + `}` }
	evidence, err := claimForge{
		pulls: func(closing, mentions string) claimPulls {
			page := claimPulls{repositoryID: 42, state: "OPEN"}
			switch {
			case closing == "" && mentions == "":
				page.closing, page.closingNext = claimPullNode(11, "OPEN", 42, claimUser, ""), "c1"
				page.mentions = source(claimPullNode(12, "OPEN", 42, claimBot, "Closes #7")) + `,` +
					source(`{"__typename":"Issue"}`) + `,` +
					source(claimPullNode(13, "MERGED", 42, claimUser, "Closes #7")) + `,` +
					source(claimPullNode(14, "OPEN", 43, claimUser, "Closes owner/name#7"))
			case closing == "c1" && mentions == "":
				page.closing = claimPullNode(15, "OPEN", 42, `null`, "") + `,` + claimPullNode(16, "OPEN", 43, claimUser, "")
				page.mentions = source(claimPullNode(12, "OPEN", 42, claimBot, "Closes #7"))
			default:
				t.Errorf("query cursors = %q, %q", closing, mentions)
			}
			return page
		},
		comments: func(w http.ResponseWriter, root, page string) {
			if page == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/owner/name/issues/7/comments?per_page=100&page=2>; rel="next"`, root))
				writeComments(`[`+claimCommentElement(1, 7, `{"id":5,"login":"member","type":"User"}`, "first")+`]`)(w, root, page)
				return
			}
			otherCase := strings.Replace(claimCommentElement(2, 7, `{"id":900,"login":"freeside[bot]","type":"Bot"}`, "second"),
				"owner/name", "Owner/Name", 1)
			writeComments(`[`+otherCase+`,`+
				claimCommentElement(3, 7, `null`, "ghost")+`]`)(w, root, page)
		},
	}.read(t)
	if err != nil {
		t.Fatal(err)
	}
	user := publish.EvidenceAuthor{ID: 5, Login: "member", Association: "MEMBER"}
	want := publish.IssueClaimEvidence{
		Open: true,
		Comments: []publish.IssueClaimComment{
			{ID: 1, Author: publish.EvidenceAuthor{ID: 5, Login: "member", Association: "OWNER"}, Body: "first"},
			{ID: 2, Author: publish.EvidenceAuthor{ID: 900, Login: "freeside[bot]", Bot: true, Association: "OWNER"}, Body: "second"},
			{ID: 3, Author: publish.EvidenceAuthor{Association: "OWNER"}, Body: "ghost"},
		},
		ClosingPulls: []publish.IssueClosingPull{
			{Number: 11, Author: user},
			{Number: 15, Author: publish.EvidenceAuthor{Association: "MEMBER"}},
		},
		MentioningPulls: []publish.IssueMentioningPull{{
			IssueClosingPull: publish.IssueClosingPull{
				Number: 12, Author: publish.EvidenceAuthor{ID: 900, Login: "freeside", Bot: true, Association: "MEMBER"},
			},
			Body: "Closes #7",
		}},
	}
	if !reflect.DeepEqual(evidence, want) {
		t.Fatalf("evidence = %+v, want %+v", evidence, want)
	}
}

func TestReadIssueClaimsRefusesPartialEvidence(t *testing.T) {
	t.Parallel()
	open := claimPulls{repositoryID: 42, state: "OPEN"}
	pulls := func(change func(*claimPulls)) func(string, string) claimPulls {
		page := open
		change(&page)
		return func(string, string) claimPulls { return page }
	}
	unchanged := pulls(func(*claimPulls) {})
	noComments := writeComments(`[]`)
	for name, forge := range map[string]claimForge{
		"GraphQL error beside data": {pulls: pulls(func(p *claimPulls) { p.errors = `[{"message":"partial"}]` }), comments: noComments},
		"another repository":        {pulls: pulls(func(p *claimPulls) { p.repositoryID = 43 }), comments: noComments},
		"unknown issue state":       {pulls: pulls(func(p *claimPulls) { p.state = "" }), comments: noComments},
		"unreadable pull request":   {pulls: pulls(func(p *claimPulls) { p.closing = `null` }), comments: noComments},
		"cursor that stands still":  {pulls: pulls(func(p *claimPulls) { p.mentionsNext = "same" }), comments: noComments},
		"pull requests past the bound": {
			pulls: func(_, mentions string) claimPulls {
				page := open
				page.mentionsNext = mentions + "x"
				return page
			},
			comments: noComments,
		},
		"comments past the bound": {pulls: unchanged, comments: func(w http.ResponseWriter, root, page string) {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/owner/name/issues/7/comments?page=%sx>; rel="next"`, root, page))
			noComments(w, root, page)
		}},
		"comments not served": {pulls: unchanged, comments: func(w http.ResponseWriter, _, _ string) {
			w.WriteHeader(http.StatusBadGateway)
		}},
		"comment on another issue": {
			pulls:    unchanged,
			comments: writeComments(`[` + claimCommentElement(1, 8, `null`, "") + `]`),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if evidence, err := forge.read(t); err == nil {
				t.Fatalf("evidence = %+v, want an error", evidence)
			}
		})
	}
}

func TestReadIssueClaimsFindsNothingOnAClosedIssue(t *testing.T) {
	t.Parallel()
	evidence, err := claimForge{pulls: func(string, string) claimPulls {
		return claimPulls{repositoryID: 42, state: "CLOSED", closing: claimPullNode(11, "OPEN", 42, claimUser, "")}
	}}.read(t)
	if err != nil || !reflect.DeepEqual(evidence, publish.IssueClaimEvidence{}) {
		t.Fatalf("evidence = %+v, %v; want none", evidence, err)
	}
}

func TestIssueClaimAuthorCanWrite(t *testing.T) {
	t.Parallel()
	answer := func(permission string, id int) string {
		return fmt.Sprintf(`{"permission":%q,"user":{"id":%d}}`, permission, id)
	}
	for name, tc := range map[string]struct {
		status  int
		body    string
		want    bool
		wantErr bool
	}{
		"admin":              {status: http.StatusOK, body: answer("admin", 5), want: true},
		"write":              {status: http.StatusOK, body: answer("write", 5), want: true},
		"public reader":      {status: http.StatusOK, body: answer("read", 5)},
		"no such account":    {status: http.StatusNotFound, body: `{}`},
		"another account":    {status: http.StatusOK, body: answer("admin", 6), wantErr: true},
		"unknown permission": {status: http.StatusOK, body: answer("", 5), wantErr: true},
		"refused":            {status: http.StatusForbidden, body: `{}`, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/name/collaborators/member/permission" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})))
			t.Cleanup(server.Close)
			reader := publish.NewIssueClaimReader(&listingTokens{token: "issue-read-token"}, server.Client(), server.URL)
			got, err := reader.CanWrite(t.Context(), "owner/name", publish.EvidenceAuthor{ID: 5, Login: "member"})
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("can write = %t, %v; want %t, error %t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
