package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/repocleanup"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const cleanupHome = `{"id":42,"full_name":"owner/repo","default_branch":"main","owner":{"id":7}}`

func cleanupScan(t *testing.T, routes map[string]string) CleanupScan {
	t.Helper()
	var server *httptest.Server
	var mu sync.Mutex
	seen := map[string]int{}
	server = httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			name = "closing"
			if strings.Contains(string(body), "issueOrPullRequest") {
				name = "issue"
			}
		}
		body, ok := routes[name]
		if page := r.URL.Query().Get("page"); page != "" {
			body, ok = routes[name+"#"+page]
		}
		if name == "/repos/owner/repo" {
			body, ok = cleanupHome, true
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if body == "moved" {
			http.Redirect(w, r, "/repositories/42/branches/renamed", http.StatusMovedPermanently)
			return
		}
		mu.Lock()
		versions := strings.Split(body, "\nthen\n")
		body = versions[min(seen[r.URL.String()], len(versions)-1)]
		seen[r.URL.String()]++
		mu.Unlock()
		if next, rest, found := strings.Cut(body, "\n"); found && strings.HasPrefix(next, "next ") {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s>; rel="next"`, server.URL, strings.TrimPrefix(next, "next ")))
			body = rest
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(body, "$API", server.URL))
	})))
	t.Cleanup(server.Close)
	watch := AutomationWatch{Repo: "owner/repo", OwnerID: 7, Cutoff: 1, Scope: domain.AutomationScope{Project: "project", RepositoryID: 42, Role: domain.MergeCleanup}}
	scan, err := NewAutomationReader(draftTestTokenSource{}, server.Client(), server.URL).Cleanup(t.Context(), watch)
	if err != nil {
		t.Fatal(err)
	}
	return scan
}

func TestCleanupMergeEvidence(t *testing.T) {
	t.Parallel()
	pull := strings.Replace(automationMerged(), `"ref":"main","repo":{"id":43`, `"ref":"feat/a","repo":{"id":43`, 1)
	closing := `{"data":{"repository":{"databaseId":42,"pullRequest":{"id":"PR9","state":"MERGED","headRefOid":"` + automationHead + `","baseRefName":"main","mergeCommit":{"oid":"` + automationCommit + `"},
"closingIssuesReferences":{"totalCount":3,"pageInfo":{"hasNextPage":false},"nodes":[{"number":18,"repository":{"databaseId":42}},{"number":5,"repository":{"databaseId":99}},{"number":17,"repository":{"databaseId":42}}]}}}}}`
	fact := domain.PullMergeFact{Repo: "owner/repo", RepositoryID: 42, PRNumber: 9, State: domain.PullRequestClosed, Merged: true, MergeCommitSHA: automationCommit, BaseRef: "refs/heads/main", HeadSHA: automationHead, ObservedAt: time.Now()}
	read := func(pull, closing string) (domain.CleanupArtifact, error) {
		return cleanupScan(t, map[string]string{"/repos/owner/repo/pulls/9": pull, "closing": closing}).Merge(t.Context(), fact)
	}
	got, err := read(pull, closing)
	if err != nil || got.HeadRef != "refs/heads/feat/a" || got.HeadRepositoryID != 43 || !slices.Equal(got.ClosingIssues, []int{17, 18}) || got.Proof == "" {
		t.Fatal(got, err)
	}
	for _, change := range [][2]string{
		{`"hasNextPage":false`, `"hasNextPage":true`},
		{`"totalCount":3`, `"totalCount":4`},
		{`"state":"MERGED"`, `"state":"CLOSED"`},
		{`"id":"PR9"`, `"id":"PR8"`},
		{`"databaseId":42,"pullRequest"`, `"databaseId":43,"pullRequest"`},
		{`{"oid":"` + automationCommit, `{"oid":"` + automationHead},
		{`"number":18`, `"number":0`},
		{`{"data"`, `{"errors":[{"message":"partial"}],"data"`},
		{`"baseRefName":"main"`, `"baseRefName":"other"`},
	} {
		changed := strings.Replace(closing, change[0], change[1], 1)
		if changed == closing {
			t.Fatal(change)
		}
		if _, err := read(pull, changed); err == nil {
			t.Error("accepted", change[1])
		}
	}
	for _, change := range [][2]string{{automationCommit, automationHead}, {`"base":{"ref":"main"`, `"base":{"ref":"other"`}, {`"sha":"` + automationHead, `"sha":"` + automationCommit}} {
		if _, err := read(strings.Replace(pull, change[0], change[1], 1), closing); err == nil {
			t.Error("accepted another merge", change[1])
		}
	}
}

func TestCleanupIssueClosure(t *testing.T) {
	t.Parallel()
	reply := func(node string) string {
		return `{"data":{"repository":{"databaseId":42,"nameWithOwner":"owner/repo","defaultBranchRef":{"name":"main"},"issueOrPullRequest":` + node + `}}}`
	}
	mentions := ""
	issue := func(state, reason, events, children string) string {
		return reply(`{"__typename":"Issue","number":17,"state":"` + state + `","stateReason":` + reason + `,"body":"text","timelineItems":{"nodes":[` + events + `]},"mentions":{"nodes":[` + mentions + `]},"closedByPullRequestsReferences":` + children + `}`)
	}
	const none = `{"totalCount":0,"nodes":[]}`
	person := `{"actor":{"__typename":"User","login":"maintainer","databaseId":5},"closer":null}`
	routes := func(body string, permission string) map[string]string {
		return map[string]string{"issue": body, "/repos/owner/repo/collaborators/maintainer/permission": `{"permission":"` + permission + `","user":{"id":5,"login":"maintainer"}}`}
	}
	for _, c := range []struct {
		name, body, permission string
		want                   repocleanup.Closure
	}{
		{"open", issue("OPEN", "null", "", none), "read", repocleanup.StillOpen},
		{"not planned", issue("CLOSED", `"NOT_PLANNED"`, person, none), "admin", repocleanup.Dropped},
		{"duplicate", issue("CLOSED", `"DUPLICATE"`, person, none), "admin", repocleanup.Dropped},
		{"maintainer", issue("CLOSED", `"COMPLETED"`, person, none), "write", repocleanup.Completed},
		{"reader", issue("CLOSED", `"COMPLETED"`, person, none), "read", repocleanup.Unproven},
		{"replaced account", issue("CLOSED", `"COMPLETED"`, strings.Replace(person, `:5`, `:6`, 1), none), "write", repocleanup.Unproven},
		{"bot", issue("CLOSED", `"COMPLETED"`, `{"actor":{"__typename":"Bot","login":"maintainer"},"closer":null}`, none), "write", repocleanup.Unproven},
		{"merge", issue("CLOSED", `"COMPLETED"`, `{"actor":null,"closer":{"__typename":"PullRequest","merged":true,"repository":{"nameWithOwner":"owner/repo"}}}`, none), "read", repocleanup.Completed},
		{"foreign merge", issue("CLOSED", `"COMPLETED"`, `{"actor":null,"closer":{"__typename":"PullRequest","merged":true,"repository":{"nameWithOwner":"other/repo"}}}`, none), "read", repocleanup.Unproven},
		{"no event", issue("CLOSED", `"COMPLETED"`, "", none), "write", repocleanup.Unproven},
		{"merged pull", reply(`{"__typename":"PullRequest","number":17,"state":"MERGED","headRefName":"feat/x","baseRefName":"main","mergeCommit":{"oid":"` + automationCommit + `"}}`), "read", repocleanup.Completed},
	} {
		got, err := cleanupScan(t, routes(c.body, c.permission)).Issue(t.Context(), "owner/repo", 17)
		if err != nil || got.Closure != c.want || got.DefaultRef != "main" {
			t.Errorf("%s: %+v %v", c.name, got, err)
		}
	}
	child := `{"totalCount":1,"nodes":[{"state":"OPEN","baseRefName":"feat/a","repository":{"nameWithOwner":"owner/repo"}}]}`
	got, err := cleanupScan(t, routes(issue("OPEN", "null", "", child), "read")).Issue(t.Context(), "owner/repo", 17)
	if err != nil || !got.ChildrenKnown || !slices.Equal(got.ChildBases, []string{"feat/a"}) {
		t.Fatal(got, err)
	}
	got, err = cleanupScan(t, routes(issue("OPEN", "null", "", strings.Replace(child, `:1`, `:3`, 1)), "read")).Issue(t.Context(), "owner/repo", 17)
	if err != nil || got.ChildrenKnown {
		t.Fatal("truncated children look complete", got, err)
	}
	source := func(state, base, repo string, fork bool) string {
		return fmt.Sprintf(`{"source":{"__typename":"PullRequest","state":%q,"baseRefName":%q,"isCrossRepository":%t,"repository":{"nameWithOwner":%q}}}`, state, base, fork, repo)
	}
	mentions = strings.Join([]string{
		source("OPEN", "feat/b", "owner/repo", false), source("OPEN", "main", "owner/repo", false), source("MERGED", "feat/c", "owner/repo", false),
		source("OPEN", "feat/d", "owner/repo", true), source("OPEN", "feat/e", "other/repo", false), `{"source":{"__typename":"Issue"}}`,
	}, ",")
	mentioned := issue("OPEN", "null", "", none)
	got, err = cleanupScan(t, routes(mentioned, "read")).Issue(t.Context(), "owner/repo", 17)
	if err != nil || !got.ChildrenKnown || !slices.Equal(got.Mentions, []string{"feat/b"}) {
		t.Fatal("missed the child that GitHub doesn't link", got, err)
	}
	got, err = cleanupScan(t, routes(strings.Replace(mentioned, `"mentions":{`, `"mentions":{"pageInfo":{"hasPreviousPage":true},`, 1), "read")).Issue(t.Context(), "owner/repo", 17)
	if err != nil || got.ChildrenKnown {
		t.Fatal("truncated mentions look complete", got, err)
	}
	mentions = ""
	open := issue("OPEN", "null", "", none)
	for _, change := range [][2]string{{`"number":17`, `"number":18`}, {`"databaseId":42`, `"databaseId":43`}, {`"nameWithOwner":"owner/repo"`, `"nameWithOwner":"other/repo"`}, {`"state":"OPEN"`, `"state":""`}, {`"__typename":"Issue"`, `"__typename":"Discussion"`}, {`"totalCount":0`, `"totalCount":null`}, {`"mentions"`, `"other"`}, {`{"data"`, `{"errors":[{}],"data"`}} {
		if _, err := cleanupScan(t, routes(strings.Replace(open, change[0], change[1], 1), "write")).Issue(t.Context(), "owner/repo", 17); err == nil {
			t.Error("accepted", change[1])
		}
	}
}

func TestCleanupBranchProtection(t *testing.T) {
	t.Parallel()
	const at, rules = "/repos/owner/repo/branches/feat/a", "/repos/owner/repo/rules/branches/feat/a"
	branch := `{"name":"feat/a","protected":false,"commit":{"sha":"` + automationHead + `"}}`
	for _, c := range []struct {
		name, branch, rules string
		exists, protected   bool
	}{
		{"free", branch, `[{"type":"creation"}]`, true, false},
		{"classic", strings.Replace(branch, "false", "true", 1), `[]`, true, true},
		{"ruleset", branch, `[{"type":"creation"},{"type":"deletion"}]`, true, true},
		{"unnamed rule", branch, `[{}]`, true, true},
		{"more rules", branch, "next " + rules + "?per_page=100&page=2\n[]", true, true},
		{"absent", "", `[]`, false, false},
		{"renamed", "moved", `[]`, false, false},
	} {
		routes := map[string]string{at: c.branch, rules: c.rules}
		if c.branch == "" {
			delete(routes, at)
		}
		got, err := cleanupScan(t, routes).Branch(t.Context(), "refs/heads/feat/a")
		if err != nil || got.Exists != c.exists || got.Protected != c.protected {
			t.Errorf("%s: %+v %v", c.name, got, err)
		}
	}
	for _, routes := range []map[string]string{
		{at: strings.Replace(branch, "feat/a", "feat/b", 1), rules: "[]"},
		{at: strings.Replace(branch, `"protected":false,`, "", 1), rules: "[]"},
		{at: branch},
	} {
		if got, err := cleanupScan(t, routes).Branch(t.Context(), "refs/heads/feat/a"); err == nil {
			t.Error("accepted unproven branch", got)
		}
	}
}

type cleanupHomeToken struct{ repo string }

func (s cleanupHomeToken) Token(_ context.Context, repo string) (InstallationToken, error) {
	if repo != s.repo {
		return InstallationToken{}, domain.ErrAutomationDenied
	}
	return InstallationToken{Token: Secret("fixture-token")}, nil
}

func TestCleanupContainsUsesTheHomeToken(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"id":42,"full_name":"Owner/Repo","default_branch":"main","owner":{"id":7}}`
		if strings.Contains(r.URL.Path, "/compare/") {
			body = `{"merge_base_commit":{"sha":"` + automationCommit + `"}}`
		}
		_, _ = io.WriteString(w, body)
	})))
	defer server.Close()
	watch := AutomationWatch{Repo: "Owner/Repo", OwnerID: 7, Cutoff: 1, Scope: domain.AutomationScope{Project: "project", RepositoryID: 42, Role: domain.MergeCleanup}}
	scan, err := NewAutomationReader(cleanupHomeToken{"Owner/Repo"}, server.Client(), server.URL).Cleanup(t.Context(), watch)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"owner/repo", "other/lib"} {
		if got, err := scan.Contains(t.Context(), repo, "main", automationCommit); err != nil || !got {
			t.Error(repo, got, err)
		}
	}
	if got, err := scan.Contains(t.Context(), "owner/repo", "main", automationHead); err != nil || got {
		t.Error("accepted a commit outside the branch", got, err)
	}
}

func TestCleanupOpenTrackers(t *testing.T) {
	t.Parallel()
	const at = "/repos/owner/repo/issues"
	row := func(n int, more string) string {
		return fmt.Sprintf(`{"number":%d,"state":"open","body":"text %d","labels":[{"name":"tracker"}],"repository_url":"$API/repos/owner/repo"%s}`, n, n, more)
	}
	query := "?state=open&sort=created&direction=asc&per_page=100&labels=tracker"
	first := "next " + at + query + "&page=2\n[" + row(3, "") + "," + row(4, `,"pull_request":{}`) + "]"
	got, err := cleanupScan(t, map[string]string{at: first, at + "#2": "[" + row(8, "") + "]"}).OpenTrackers(t.Context(), "tracker")
	if err != nil || len(got) != 2 || got[0].Number != 3 || got[1].Number != 8 || got[1].Body != "text 8" || !got[0].Open {
		t.Fatal(got, err)
	}
	transferred := "[" + row(50, "") + "," + row(10, "") + "]"
	if got, err := cleanupScan(t, map[string]string{at: transferred}).OpenTrackers(t.Context(), "tracker"); err != nil || len(got) != 2 {
		t.Fatal("refused a transferred tracker", got, err)
	}
	for name, routes := range map[string]map[string]string{
		"missing page": {at: first},
		"repeated":     {at: first, at + "#2": "[" + row(3, "") + "]"},
		"shifted":      {at: first, at + "#2": "[" + row(8, "") + "]\nthen\n[" + row(5, "") + "," + row(8, "") + "]"},
		"other label":  {at: "[" + strings.Replace(row(3, ""), `"name":"tracker"`, `"name":"other"`, 1) + "]"},
		"closed":       {at: "[" + strings.Replace(row(3, ""), "open", "closed", 1) + "]"},
		"foreign":      {at: "[" + strings.Replace(row(3, ""), "owner/repo", "other/repo", 1) + "]"},
		"other query":  {at: "next " + at + "?state=all&page=2\n[" + row(3, "") + "]", at + "#2": "[" + row(8, "") + "]"},
		"not a list":   {at: "null"},
	} {
		if got, err := cleanupScan(t, routes).OpenTrackers(t.Context(), "tracker"); err == nil {
			t.Error(name, got)
		}
	}
}

func TestCleanupWritesNeedTheirExactToken(t *testing.T) {
	t.Parallel()
	var sent []string
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var change map[string]string
		if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
			t.Error(err)
		}
		sent = append(sent, fmt.Sprint(r.Method, " ", r.URL.Path, " ", change))
		_, _ = io.WriteString(w, `{}`)
	})))
	defer server.Close()
	c := NewCleanupWriter(server.Client(), server.URL, "owner/repo", 42)
	token := func(a domain.AutomationAction) InstallationToken {
		tok := stubToken()
		tok.Repo, tok.RepositoryID = "owner/repo", 42
		rights, err := AutomationPermissions(a)
		if err != nil {
			t.Fatal(err)
		}
		tok.Permissions = rights
		return tok
	}
	foreign := token(domain.RetargetPR)
	foreign.RepositoryID = 43
	if c.RetargetPull(t.Context(), token(domain.EditTracker), 9, "refs/heads/main") == nil || c.RetargetPull(t.Context(), foreign, 9, "refs/heads/main") == nil ||
		c.RetargetPull(t.Context(), token(domain.RetargetPR), 9, "main") == nil || c.EditTracker(t.Context(), token(domain.RetargetPR), 18, "text") == nil ||
		c.EditTracker(t.Context(), token(domain.EditTracker), 18, "") == nil || len(sent) != 0 {
		t.Fatal("sent an unauthorized change", sent)
	}
	if err := c.RetargetPull(t.Context(), token(domain.RetargetPR), 9, "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	if err := c.EditTracker(t.Context(), token(domain.EditTracker), 18, "text"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PATCH /repos/owner/repo/pulls/9 map[base:main]", "PATCH /repos/owner/repo/issues/18 map[body:text]"}; !slices.Equal(sent, want) {
		t.Fatal(sent)
	}
}
