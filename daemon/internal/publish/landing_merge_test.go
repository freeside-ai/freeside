package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type landingMergeForge struct {
	t                     *testing.T
	classic, rules, repo  string
	pull, commit          string
	classicStatus, answer int
	reply                 string
	merges                atomic.Int32
	body                  string
	drop                  bool
}

func (f *landingMergeForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /repos/owner/repo":
		_, _ = io.WriteString(w, f.repo)
	case "GET /repos/owner/repo/branches/main/protection/required_status_checks":
		w.WriteHeader(f.classicStatus)
		_, _ = io.WriteString(w, f.classic)
	case "GET /repos/owner/repo/rules/branches/main":
		_, _ = io.WriteString(w, f.rules)
	case "GET /repos/owner/repo/pulls/9":
		_, _ = io.WriteString(w, f.pull)
	case "GET /repos/owner/repo/git/commits/" + automationCommit:
		_, _ = io.WriteString(w, f.commit)
	case "PUT /repos/owner/repo/pulls/9/merge":
		f.merges.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			f.t.Error(err)
		}
		f.body = string(raw)
		if f.drop {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(f.answer)
		_, _ = io.WriteString(w, f.reply)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}
}

func newLandingMergeForge(t *testing.T) (*landingMergeForge, *LandingMerger, *httptest.Server) {
	t.Helper()
	f := &landingMergeForge{t: t, classicStatus: http.StatusNotFound, classic: `{"message":"Branch not protected"}`, rules: `[]`, repo: automationRepository, answer: http.StatusOK, reply: `{"merged":true}`}
	server := httptest.NewServer(strayrequest.Ignore(f))
	t.Cleanup(server.Close)
	return f, NewLandingMerger(draftTestTokenSource{}, draftTestTokenSource{}, server.Client(), server.URL), server
}

func landingMergeWatch() (AutomationWatch, InstallationToken) {
	scope := domain.AutomationScope{Project: "project", RepositoryID: 42, Role: domain.LandApprovedPRs}
	return AutomationWatch{Repo: "owner/repo", OwnerID: 7, Scope: scope},
		InstallationToken{Token: "merge-fixture-token", Repo: "owner/repo", RepositoryID: 42, Permissions: Permissions{Metadata: "read", Contents: "write"}}
}

func TestLandingMergeRulesReadBothProtectionSources(t *testing.T) {
	t.Parallel()
	const required = `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"required","integration_id":15368}]}}]`
	for name, c := range map[string]struct {
		status         int
		classic, rules string
		want           LandingRules
		fails          bool
	}{
		"ruleset":              {rules: required, want: LandingRules{Strict: true, Checks: []LandingRequiredCheck{{Name: "required", App: 15368}}}},
		"queue":                {rules: `[{"type":"merge_queue"}]`, want: LandingRules{Queue: true}},
		"no rules":             {rules: `[]`},
		"classic":              {status: 200, classic: `{"strict":true,"contexts":["required","legacy"],"checks":[{"context":"required","app_id":15368}]}`, rules: `[]`, want: LandingRules{Strict: true, Checks: []LandingRequiredCheck{{Name: "required", App: 15368}, {Name: "legacy"}}}},
		"any app":              {status: 200, classic: `{"strict":false,"contexts":[],"checks":[{"context":"required","app_id":-1}]}`, rules: `[]`, want: LandingRules{Checks: []LandingRequiredCheck{{Name: "required"}}}},
		"unreadable classic":   {status: 403, classic: `{}`, rules: required, fails: true},
		"rules missing":        {rules: `null`, fails: true},
		"strict missing":       {rules: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"required"}]}}]`, fails: true},
		"unnamed check":        {rules: strings.Replace(required, `"required",`, `" ",`, 1), fails: true},
		"untyped rule":         {rules: `[{}]`, fails: true},
		"more than one page":   {rules: "[" + strings.TrimSuffix(strings.Repeat(`{"type":"deletion"},`, checkRulesPageSize), ",") + "]", fails: true},
		"unreadable rule list": {rules: `{"message":"oops"}`, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, m, _ := newLandingMergeForge(t)
			f.rules = c.rules
			if c.status != 0 {
				f.classicStatus, f.classic = c.status, c.classic
			}
			w, _ := landingMergeWatch()
			got, err := m.Rules(t.Context(), w, "main")
			if (err != nil) != c.fails || !c.fails && !reflect.DeepEqual(got, c.want) {
				t.Fatalf("rules = %+v, %v", got, err)
			}
		})
	}
}

func TestLandingMergeSettingsRequireATitledMergeCommit(t *testing.T) {
	t.Parallel()
	const good = `{"id":42,"full_name":"owner/repo","owner":{"id":7},"allow_merge_commit":true,"merge_commit_title":"PR_TITLE","merge_commit_message":"BLANK"}`
	for name, c := range map[string]struct{ repo, hold string }{
		"allowed":        {repo: good},
		"merge disabled": {repo: strings.Replace(good, `commit":true`, `commit":false`, 1), hold: "Allow merge commits"},
		"other title":    {repo: strings.Replace(good, "PR_TITLE", "MERGE_MESSAGE", 1), hold: "default merge commit message"},
		"body from PR":   {repo: strings.Replace(good, "BLANK", "PR_BODY", 1), hold: "default merge commit message"},
		"hidden":         {repo: automationRepository, hold: "readable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, m, _ := newLandingMergeForge(t)
			f.repo = c.repo
			w, token := landingMergeWatch()
			err := m.Settings(t.Context(), w, token)
			var hold LandingMergeHold
			if c.hold == "" && err != nil || c.hold != "" && (!errors.As(err, &hold) || !strings.Contains(string(hold), c.hold)) {
				t.Fatal(err)
			}
		})
	}
	f, m, _ := newLandingMergeForge(t)
	f.repo = strings.Replace(good, `"id":7`, `"id":8`, 1)
	w, token := landingMergeWatch()
	if err := m.Settings(t.Context(), w, token); err == nil {
		t.Fatal("a repository with another owner passed")
	}
}

func TestLandingMergeSendsOneBoundRequest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status int
		reply  string
		drop   bool
		want   error
	}{
		"accepted":        {status: 200, reply: `{"merged":true}`},
		"not merged":      {status: 200, reply: `{"merged":false}`, want: errLandingMergeUnknown},
		"garbled":         {status: 200, reply: `<html>`, want: errLandingMergeUnknown},
		"not mergeable":   {status: 405, want: ErrLandingMergeRefused},
		"head moved":      {status: 409, want: ErrLandingMergeRefused},
		"server error":    {status: 502, want: errLandingMergeUnknown},
		"reply lost":      {drop: true, want: errLandingMergeUnknown},
		"unlisted status": {status: 202, reply: `{"merged":true}`, want: errLandingMergeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, m, _ := newLandingMergeForge(t)
			f.answer, f.reply, f.drop = c.status, c.reply, c.drop
			w, token := landingMergeWatch()
			err := m.Merge(t.Context(), w, token, 9, automationHead, "Land it (#9)")
			if !errors.Is(err, c.want) || c.want == nil && err != nil {
				t.Fatal(err)
			}
			if errors.Is(err, ErrLandingMergeNotSent) || f.merges.Load() != 1 {
				t.Fatal("requests", f.merges.Load(), err)
			}
			if want := fmt.Sprintf(`{"sha":"%s","merge_method":"merge","commit_title":"Land it (#9)","commit_message":""}`, automationHead); strings.TrimSpace(f.body) != want {
				t.Fatal(f.body)
			}
		})
	}
	f, m, server := newLandingMergeForge(t)
	w, token := landingMergeWatch()
	wide := token
	wide.Permissions.PullRequests = "write"
	for _, err := range []error{m.Merge(t.Context(), w, wide, 9, automationHead, "Land it (#9)"), m.Merge(t.Context(), w, token, 9, "main", "Land it (#9)")} {
		if !errors.Is(err, ErrLandingMergeNotSent) {
			t.Fatal(err)
		}
	}
	var dials atomic.Int32
	unreachable := NewLandingMerger(draftTestTokenSource{}, draftTestTokenSource{}, &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("the forge is unreachable")
		},
	}}, server.URL)
	if err := unreachable.Merge(t.Context(), w, token, 9, automationHead, "Land it (#9)"); !errors.Is(err, ErrLandingMergeNotSent) || dials.Load() != 1 || f.merges.Load() != 0 {
		t.Fatal("an unreachable forge was not reported as unsent", err)
	}
}

func TestLandingMergePullReportsWhatGitHubMerged(t *testing.T) {
	t.Parallel()
	same := strings.Replace(automationOpen, `"ref":"main","repo":{"id":43,"full_name":"other/repo","owner":{"id":8}}`, `"ref":"change","repo":`+automationRepository, 1)
	merged := strings.NewReplacer(`"state":"open"`, `"state":"closed"`, `"merged":false`, `"merged":true,"merged_by":{"id":4},"merge_commit_sha":"`+automationCommit+`","merged_at":"2026-12-27T19:00:00Z","closed_at":"2026-12-27T19:00:00Z"`).Replace(same)
	tree, tip := strings.Repeat("c", 40), strings.Repeat("9", 40)
	commit := fmt.Sprintf(`{"sha":"%s","tree":{"sha":"%s"},"parents":[{"sha":"%s"},{"sha":"%s"}]}`, automationCommit, tree, tip, automationHead)
	for name, c := range map[string]struct {
		pull, commit string
		fails        bool
	}{
		"open":          {pull: same},
		"merged":        {pull: merged, commit: commit},
		"fork":          {pull: automationOpen, fails: true},
		"other commit":  {pull: merged, commit: strings.Replace(commit, automationCommit, tip, 1), fails: true},
		"no parents":    {pull: merged, commit: strings.Replace(commit, fmt.Sprintf(`{"sha":"%s"},{"sha":"%s"}`, tip, automationHead), "", 1), fails: true},
		"merged unsaid": {pull: strings.Replace(same, `"merged":false,`, "", 1), fails: true},
		"another PR":    {pull: strings.Replace(same, `"number":9`, `"number":8`, 1), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, m, _ := newLandingMergeForge(t)
			f.pull, f.commit = c.pull, c.commit
			w, _ := landingMergeWatch()
			got, err := m.Pull(t.Context(), w, 9)
			if (err != nil) != c.fails {
				t.Fatal(got, err)
			}
			switch name {
			case "open":
				if !got.Open || got.Merged || got.Commit != "" {
					t.Fatal(got)
				}
			case "merged":
				if got.Open || !got.Merged || got.MergedBy != 4 || got.Commit != automationCommit || got.Tree != tree || !reflect.DeepEqual(got.Parents, []string{tip, automationHead}) {
					t.Fatal(got)
				}
			}
		})
	}
}
