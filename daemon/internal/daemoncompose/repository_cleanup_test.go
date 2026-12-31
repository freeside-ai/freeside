package daemoncompose

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type cleanupPull struct {
	head, headRef, base, merge string
	repo                       int64
	closed                     bool
	at                         time.Time
}

func (p *cleanupPull) mergedAt() time.Time {
	if p.at.IsZero() {
		return servedNow.Add(-time.Minute)
	}
	return p.at
}

type cleanupIssue struct {
	state, reason, body string
	tracker             bool
	child               int
	others              []string
	closer              string
}

type cleanupWorld struct {
	*delegationFixture
	mu        sync.Mutex
	remote    string
	head      string
	pulls     map[int]*cleanupPull
	issues    map[int]*cleanupIssue
	closing   []int
	common    string
	protected bool
	writes    []string
	onWrite   func(http.ResponseWriter, *http.Request, func()) bool
	onRead    func(*http.Request)
	remove    func(context.Context, string, int64, publish.InstallationToken, domain.AutomationEffect, func(func() error) error) error
	server    *httptest.Server
	judge     cleanupJudge
	skew      atomic.Int64
	refuse    atomic.Bool
}

func cleanupRules(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "repocleanup", "testdata", name)) //nolint:gosec // G304: test-owned fixture path under testdata
	requireDelegation(t, err)
	return string(raw)
}

func upstreamGuidance(t *testing.T) store.GuidanceFetch {
	t.Helper()
	root := filepath.Join("..", "cleanupprojection", "testdata", "upstream")
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // G304: test-owned fixture path under testdata
		requireDelegation(t, err)
		return raw
	}
	vectors := map[string]string{}
	requireDelegation(t, json.Unmarshal(read("vectors.json"), &vectors))
	files := map[string][]byte{}
	for name, body := range vectors {
		files[name] = []byte(body)
	}
	for _, name := range []string{"SKILL.md", "export/manifest.tsv", "export/guidance/tracker-projection.md", "export/guidance/tracker-reconciliation.md", "export/evaluators/tracker-units.awk", "export/evaluators/unit-dependencies.awk", "export/evaluators/tracker-refresh.awk"} {
		files[name] = read(name)
	}
	return func(_ context.Context, _ skillguidance.Policy, _, _ string) (skillguidance.Candidate, error) {
		c := guidancetest.Export(domain.MergeCleanup, "a", "")
		c.Files = files
		return c, nil
	}
}

func newCleanupWorld(t *testing.T, policy string) *cleanupWorld {
	t.Helper()
	transport, remote, _, merge, head := landingGit(t)
	w := prepareCleanupWorld(t, newPolicyDelegation(t, domain.MergeCleanup, policy))
	w.remote, w.head, w.remove = remote, head, transport.DeleteBranch
	w.pulls[19] = &cleanupPull{head: head, headRef: "change", base: "main", merge: merge, repo: 42, closed: true}
	w.server = httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(w.github)))
	t.Cleanup(w.server.Close)
	w.bind()
	w.publish()
	w.run("setup")
	requireDelegation(t, w.a.st.RefreshGuidance(t.Context(), w.decision.Designation.Scope, upstreamGuidance(t), store.GuidanceUpdate{}))
	w.run("resume")
	return w
}

func prepareCleanupWorld(t *testing.T, f *delegationFixture) *cleanupWorld {
	t.Helper()
	w := &cleanupWorld{delegationFixture: f, issues: map[int]*cleanupIssue{}, pulls: map[int]*cleanupPull{}}
	e := &w.consent.Enrollment
	e.Evaluator, e.Guidance.Integration = cp.Release, cp.Integration
	capabilities, err := e.CapabilityDigest()
	requireDelegation(t, err)
	e.Bounds.Capabilities = capabilities
	template := w.decision.Grants[0]
	w.decision.Grants, w.decision.Snapshot.Grants = nil, nil
	template.Bounds, template.Uses, template.Cost = e.Bounds, 20, 20
	for _, action := range []domain.AutomationAction{domain.RetargetPR, domain.EditTracker, domain.RemoveBranch} {
		g := template
		g.Action = action
		id, err := g.ID()
		requireDelegation(t, err)
		w.decision.Grants = append(w.decision.Grants, g)
		w.decision.Snapshot.Grants = append(w.decision.Snapshot.Grants, id)
	}
	w.decision.Snapshot.Evaluator, w.decision.Snapshot.Capabilities = cp.Release, capabilities
	e.Grants = w.decision.Snapshot.Grants
	w.decision.Probe.Permissions = map[string]string{"metadata": "read", "contents": "write", "issues": "write", "pull_requests": "write"}
	w.decision.Probe.ConditionalDelete = true
	w.decision.Expires = w.now.Add(25 * time.Second)
	authorize := func(d *automationDecision) {
		d.Expires = d.Expires.Add(time.Duration(w.skew.Load()))
		if w.refuse.Load() || d.Challenge.Payload == "" {
			return
		}
		_ = w.a.st.Read(context.Background(), func(tx *store.ReadTx) error {
			o, err := tx.AutomationOccurrences(context.Background(), d.Challenge.Scope)
			for _, o := range o {
				id, _ := domain.AutomationDigest(o)
				effects, _ := tx.AutomationEffects(context.Background(), id)
				for _, e := range effects {
					payload, _ := domain.AutomationDigest(e)
					if payload == d.Challenge.Payload && e.Host == nil {
						i := slices.IndexFunc(d.Grants, func(g domain.AutomationGrant) bool { return g.Action == e.Action })
						grant, _ := d.Grants[i].ID()
						d.Effect = &automationAuthorization{Payload: payload, Grant: grant, Cost: 1, PR: o.Event.PR, Head: e.Head, Base: o.Event.Merge.BaseRef}
					}
				}
			}
			return err
		})
	}
	w.authorize.Store(&authorize)
	return w
}

func (w *cleanupWorld) bind() {
	reader := publish.NewAutomationReader(handBackReadToken{}, w.server.Client(), w.server.URL)
	w.a.cleanup = func() *cleanupForge {
		return &cleanupForge{
			reader: func(domain.AutomationHolder) *publish.AutomationReader { return reader },
			writer: func(repo string, id int64) publish.CleanupWriter {
				return publish.NewCleanupWriter(w.server.Client(), w.server.URL, repo, id)
			},
			remove: w.remove,
		}
	}
	w.a.transports = []automationTransport{cleanupTransport{w.a}}
	w.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		token, err := w.mint(ctx, repo, h, action)
		token.ExpiresAt = time.Now().AddDate(100, 0, 0)
		return token, err
	}
}

func (w *cleanupWorld) restart() {
	w.restartCleanup()
	w.bind()
}

func (w *cleanupWorld) advance(d time.Duration) {
	w.now = w.now.Add(d)
	w.skew.Add(int64(d))
}

func (w *cleanupWorld) pass() (AutomationStatus, error) {
	w.t.Helper()
	w.advance(2 * time.Second)
	project := imageServed(readinessProject, selectorRepo, 42)
	r := &ActiveResourceReconciler{
		Store: w.a.st, Now: func() time.Time { return w.now }, automation: w.a, judgeCleanup: w.judge,
		automationProjects: func() []ServedProject { return []ServedProject{project} },
		discoverAutomation: func(context.Context, publish.AutomationWatch) ([]publish.AutomationPull, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			var merged []publish.AutomationPull
			for _, n := range slices.Sorted(maps.Keys(w.pulls)) {
				if p := w.pulls[n]; p.merge != "" {
					merged = append(merged, publish.AutomationPull{Number: n, MergedAt: new(p.mergedAt()), HeadRepositoryID: p.repo, HeadRef: "refs/heads/" + p.headRef, BaseRef: "refs/heads/" + p.base, HeadSHA: p.head, MergeCommit: p.merge})
				}
			}
			return merged, nil
		},
	}
	_, err := r.reconcileAutomation(w.t.Context(), project, w.decision.Designation.Scope)
	return w.run("inspect"), err
}

func (w *cleanupWorld) clean() AutomationStatus {
	w.t.Helper()
	v, err := w.pass()
	requireDelegation(w.t, err)
	return v
}

func (w *cleanupWorld) tip(branch string) string {
	return runTestGit(w.t, w.remote, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
}

func (w *cleanupWorld) sent() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes)
}

func cleanupRepo(id int64) string {
	name, owner := selectorRepo, 7
	if id != 42 {
		name, owner = "other/fork", 8
	}
	return fmt.Sprintf(`{"id":%d,"full_name":%q,"default_branch":"main","owner":{"id":%d}}`, id, name, owner)
}

func (w *cleanupWorld) pull(n int) string {
	p := w.pulls[n]
	state := `"state":"open","merged":false`
	if p.closed {
		state = `"state":"closed","merged":false,"closed_at":"2026-11-28T11:59:00Z"`
	}
	if p.merge != "" {
		at := p.mergedAt().Format(time.RFC3339)
		state = `"state":"closed","merged":true,"merged_at":"` + at + `","closed_at":"` + at + `","merge_commit_sha":"` + p.merge + `"`
	}
	return fmt.Sprintf(`{"number":%d,"node_id":"PR%d","draft":false,%s,"updated_at":"2026-11-28T11:59:30Z","labels":[],"head":{"sha":%q,"ref":%q,"repo":%s},"base":{"ref":%q,"repo":%s}}`, n, n, state, p.head, p.headRef, cleanupRepo(p.repo), p.base, cleanupRepo(42))
}

func (w *cleanupWorld) row(n int) string {
	i := w.issues[n]
	labels := `[]`
	if i.tracker {
		labels = `[{"name":"tracker"}]`
	}
	return fmt.Sprintf(`{"number":%d,"state":%q,"body":%s,"labels":%s,"repository_url":"%s/repos/%s"}`, n, i.state, quoted(i.body), labels, w.server.URL, selectorRepo)
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (w *cleanupWorld) github(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.onRead != nil && r.Method != http.MethodPatch {
		w.onRead(r)
	}
	const root = "/repos/" + selectorRepo
	kind, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, root+"/"), "/")
	n, _ := strconv.Atoi(rest)
	reply := ""
	switch {
	case r.Method == http.MethodPatch:
		w.patch(rw, r, kind, n)
		return
	case r.URL.Path == root:
		reply = cleanupRepo(42)
	case r.URL.Path == "/graphql":
		reply = w.graph(r)
	case kind == "pulls" && rest == "":
		var open []string
		for _, n := range slices.Sorted(maps.Keys(w.pulls)) {
			if !w.pulls[n].closed {
				open = append(open, w.pull(n))
			}
		}
		reply = "[" + strings.Join(open, ",") + "]"
	case kind == "pulls" && w.pulls[n] != nil:
		reply = w.pull(n)
	case kind == "issues" && rest == "":
		var open []string
		for _, n := range slices.Sorted(maps.Keys(w.issues)) {
			if i := w.issues[n]; i.tracker && i.state == "open" {
				open = append(open, w.row(n))
			}
		}
		reply = "[" + strings.Join(open, ",") + "]"
	case kind == "issues" && w.issues[n] != nil:
		reply = w.row(n)
	case kind == "branches":
		if tip := w.tip(rest); tip != "" {
			reply = fmt.Sprintf(`{"name":%q,"protected":%t,"commit":{"sha":%q}}`, rest, w.protected, tip)
		}
	case kind == "compare":
		reply = fmt.Sprintf(`{"merge_base_commit":{"sha":%q}}`, cmp.Or(w.common, w.head))
	case kind == "rules":
		reply = `[]`
	case kind == "collaborators":
		reply = `{"permission":"read","user":{"id":5,"login":"visitor"}}`
	}
	if reply == "" {
		http.NotFound(rw, r)
		return
	}
	_ = json.NewEncoder(rw).Encode(json.RawMessage(reply))
}

func (w *cleanupWorld) graph(r *http.Request) string {
	var q struct {
		Query     string
		Variables struct{ Number int }
	}
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		w.t.Error(err)
	}
	n := q.Variables.Number
	node := ""
	if strings.Contains(q.Query, "closingIssuesReferences") {
		p := w.pulls[n]
		refs := make([]string, len(w.closing))
		for i, c := range w.closing {
			refs[i] = fmt.Sprintf(`{"number":%d,"repository":{"databaseId":42}}`, c)
		}
		return fmt.Sprintf(`{"data":{"repository":{"databaseId":42,"pullRequest":{"id":"PR%d","state":"MERGED","headRefOid":%q,"baseRefName":%q,"mergeCommit":{"oid":%q},"closingIssuesReferences":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}}`,
			n, p.head, p.base, p.merge, len(refs), strings.Join(refs, ","))
	}
	if p := w.pulls[n]; p != nil {
		state := "OPEN"
		if p.closed {
			state = "CLOSED"
		}
		if p.merge != "" {
			state = "MERGED"
		}
		node = fmt.Sprintf(`{"__typename":"PullRequest","number":%d,"state":%q,"headRefName":%q,"baseRefName":%q,"mergeCommit":{"oid":%q}}`, n, state, p.headRef, p.base, p.merge)
	} else if i := w.issues[n]; i != nil {
		reason, events, child := "null", "", `{"totalCount":0,"nodes":[]}`
		if i.reason != "" {
			reason = quoted(i.reason)
		}
		switch i.closer {
		case "merge":
			events = `{"actor":null,"closer":{"__typename":"PullRequest","merged":true,"repository":{"nameWithOwner":"owner/repo"}}}`
		case "visitor":
			events = `{"actor":{"__typename":"User","login":"visitor","databaseId":5},"closer":null}`
		}
		mention := ""
		if i.child != 0 {
			for _, base := range i.others {
				mention += fmt.Sprintf(`{"source":{"__typename":"PullRequest","state":"OPEN","baseRefName":%q,"isCrossRepository":false,"repository":{"nameWithOwner":"owner/repo"}}},`, base)
			}
			source := fmt.Sprintf(`"state":"OPEN","baseRefName":%q,"repository":{"nameWithOwner":"owner/repo"}`, w.pulls[i.child].base)
			mention += `{"source":{"__typename":"PullRequest","isCrossRepository":false,` + source + `}}`
			if w.pulls[i.child].base == "main" {
				child = `{"totalCount":1,"nodes":[{` + source + `}]}`
			}
		}
		node = fmt.Sprintf(`{"__typename":"Issue","number":%d,"state":%q,"stateReason":%s,"body":%s,"timelineItems":{"nodes":[%s]},"mentions":{"nodes":[%s]},"closedByPullRequestsReferences":%s}`, n, strings.ToUpper(i.state), reason, quoted(i.body), events, mention, child)
	}
	if node == "" {
		return `{"errors":[{"message":"missing"}]}`
	}
	return `{"data":{"repository":{"databaseId":42,"nameWithOwner":"owner/repo","defaultBranchRef":{"name":"main"},"issueOrPullRequest":` + node + `}}}`
}

func (w *cleanupWorld) patch(rw http.ResponseWriter, r *http.Request, kind string, n int) {
	var change struct {
		Base, Body *string
	}
	if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
		w.t.Error(err)
	}
	apply := func() {
		switch {
		case kind == "pulls" && change.Base != nil && change.Body == nil:
			w.pulls[n].base = *change.Base
		case kind == "issues" && change.Body != nil && change.Base == nil:
			w.issues[n].body = *change.Body
		default:
			w.t.Error("unexpected change to", r.URL.Path)
		}
	}
	w.writes = append(w.writes, kind+"/"+strconv.Itoa(n))
	if w.onWrite != nil && w.onWrite(rw, r, apply) {
		return
	}
	apply()
	_, _ = io.WriteString(rw, `{}`)
}

func lostReply(apply bool) func(http.ResponseWriter, *http.Request, func()) bool {
	return func(_ http.ResponseWriter, _ *http.Request, change func()) bool {
		if apply {
			change()
		}
		panic(http.ErrAbortHandler)
	}
}

func shown(v AutomationStatus) map[string]string {
	out := map[string]string{}
	for _, c := range v.RepositoryCleanup {
		out[strconv.Itoa(c.PR)] = c.State
		for _, b := range c.Obligations {
			target := b.Branch
			if n := b.Child + b.Tracker; n > 0 {
				target = strconv.Itoa(n)
			}
			out[string(b.Action)+" "+target] = strings.TrimSpace(b.State + " " + b.Reason)
		}
	}
	return out
}

func (w *cleanupWorld) expect(v AutomationStatus, unfinished, uncertain int, want map[string]string) {
	w.t.Helper()
	got := shown(v)
	if v.Unfinished != unfinished || v.Uncertain != uncertain {
		w.t.Fatalf("unfinished %d, uncertain %d: %v", v.Unfinished, v.Uncertain, got)
	}
	for key, prefix := range want {
		if !strings.HasPrefix(got[key], prefix) || prefix == "" && got[key] != "" {
			w.t.Fatalf("%s: %q, want %q in %v", key, got[key], prefix, got)
		}
	}
}

func TestRepositoryCleanupRetargetsThenRemovesOnce(t *testing.T) {
	t.Parallel()
	w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
	w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "child", base: "change", repo: 42}
	w.pulls[31] = &cleanupPull{head: servedTipB, headRef: "moved", base: "release", repo: 42}
	w.issues[17] = &cleanupIssue{state: "closed", reason: "COMPLETED", closer: "merge"}
	w.issues[18] = &cleanupIssue{state: "open", tracker: true, body: trackerText}
	w.closing = []int{17}
	remove := w.remove
	w.remove = func(ctx context.Context, repo string, id int64, token publish.InstallationToken, e domain.AutomationEffect, guard func(func() error) error) error {
		w.mu.Lock()
		if w.pulls[30].base != "main" {
			t.Error("removed the branch before the child moved")
		}
		w.writes = append(w.writes, "delete")
		w.mu.Unlock()
		return remove(ctx, repo, id, token, e, guard)
	}
	want := map[string]string{"19": "complete", "retarget_pr 30": "confirmed", "retarget_pr 31": "", "remove_branch refs/heads/change": "confirmed", "edit_tracker 18": ""}
	w.expect(w.clean(), 0, 0, want)
	if w.tip("change") != "" || w.tip("main") == "" {
		t.Fatal("wrong branch removed")
	}
	w.restart()
	w.expect(w.clean(), 0, 0, want)
	if got := w.sent(); !slices.Equal(got, []string{"pulls/30", "delete"}) {
		t.Fatal(got)
	}
}

func TestRepositoryCleanupKeepsBranchInUse(t *testing.T) {
	t.Parallel()
	const branch = "remove_branch refs/heads/change"
	for name, c := range map[string]struct {
		change  func(*cleanupWorld)
		state   string
		removed bool
	}{
		"moved": {func(w *cleanupWorld) {
			runTestGit(t, w.remote, "update-ref", "refs/heads/change", w.tip("main"))
		}, "kept the branch moved", false},
		"protected": {func(w *cleanupWorld) { w.protected = true }, "kept GitHub protects", false},
		"protected with a child": {func(w *cleanupWorld) {
			w.protected = true
			w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "x", base: "change", repo: 42}
		}, "kept GitHub protects", false},
		"child already targets the base": {func(w *cleanupWorld) {
			w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "x", base: "change", repo: 42}
			w.pulls[31] = &cleanupPull{head: servedTipA, headRef: "x", base: "main", repo: 42}
		}, "kept open pull requests still use the branch: #30", false},
		"fork child": {func(w *cleanupWorld) {
			w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "x", base: "change", repo: 43}
		}, "kept open pull requests still use the branch: #30", false},
		"reused": {func(w *cleanupWorld) {
			w.pulls[30] = &cleanupPull{head: w.head, headRef: "change", base: "release", repo: 42}
		}, "kept open pull requests still use the branch: #30", false},
		"absent":       {func(w *cleanupWorld) { runTestGit(t, w.remote, "update-ref", "-d", "refs/heads/change") }, "unneeded the branch is already absent", true},
		"from a fork":  {func(w *cleanupWorld) { w.pulls[19].repo = 43 }, "unneeded the merged branch belongs to a fork", false},
		"nothing uses": {func(*cleanupWorld) {}, "confirmed", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
			c.change(w)
			w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", branch: c.state})
			if (w.tip("change") == "") != c.removed || len(w.sent()) != 0 {
				t.Fatal(w.tip("change"), w.sent())
			}
		})
	}
}

func TestRepositoryCleanupBranchMovesBeforeDelete(t *testing.T) {
	t.Parallel()
	w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
	remove, moved := w.remove, ""
	w.remove = func(ctx context.Context, repo string, id int64, token publish.InstallationToken, e domain.AutomationEffect, guard func(func() error) error) error {
		moved = w.tip("main")
		runTestGit(t, w.remote, "update-ref", "refs/heads/change", moved)
		return remove(ctx, repo, id, token, e, guard)
	}
	w.expect(w.clean(), 1, 0, map[string]string{"19": "incomplete"})
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "remove_branch refs/heads/change": "kept the branch moved"})
	if w.tip("change") != moved {
		t.Fatal("deleted a moved branch")
	}
}

func TestRepositoryCleanupLostRetargetReply(t *testing.T) {
	t.Parallel()
	const child, branch = "retarget_pr 30", "remove_branch refs/heads/change"
	for _, applied := range []bool{true, false} {
		t.Run(strconv.FormatBool(applied), func(t *testing.T) {
			t.Parallel()
			w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
			w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "child", base: "change", repo: 42}
			w.onWrite = lostReply(applied)
			if applied {
				w.onRead = func(r *http.Request) {
					if len(w.writes) > 0 {
						panic(http.ErrAbortHandler)
					}
				}
			}
			v, err := w.pass()
			if err == nil {
				t.Fatal("hid a lost reply")
			}
			w.expect(v, map[bool]int{true: 1, false: 2}[applied], 1, map[string]string{"19": "incomplete", child: "uncertain"})
			w.onRead, w.onWrite = nil, nil
			w.restart()
			if applied {
				w.run("pause")
				w.expect(w.clean(), 1, 0, map[string]string{"19": "incomplete", child: "confirmed"})
				w.run("resume")
				w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", child: "confirmed", branch: "confirmed"})
			} else {
				w.expect(w.clean(), 2, 1, map[string]string{"19": "incomplete", child: "uncertain", branch: "waiting"})
			}
			if got := w.sent(); !slices.Equal(got, []string{"pulls/30"}) || (w.tip("change") == "") != applied {
				t.Fatal(got)
			}
		})
	}
}

func TestRepositoryCleanupLostDeleteReply(t *testing.T) {
	t.Parallel()
	const branch = "remove_branch refs/heads/change"
	w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
	remove, calls, fail := w.remove, 0, true
	w.remove = func(ctx context.Context, repo string, id int64, token publish.InstallationToken, e domain.AutomationEffect, guard func(func() error) error) error {
		calls++
		return errors.Join(remove(ctx, repo, id, token, e, guard), io.ErrUnexpectedEOF)
	}
	w.onRead = func(r *http.Request) {
		if fail && strings.Contains(r.URL.Path, "/branches/") && calls > 0 {
			panic(http.ErrAbortHandler)
		}
	}
	v, err := w.pass()
	if err == nil {
		t.Fatal("hid a lost reply")
	}
	w.expect(v, 1, 1, map[string]string{"19": "incomplete", branch: "uncertain"})
	w.mu.Lock()
	fail = false
	w.mu.Unlock()
	w.restart()
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", branch: "confirmed"})
	if calls != 1 {
		t.Fatal("deleted twice", calls)
	}
}

func TestRepositoryCleanupTransfersOpenWork(t *testing.T) {
	t.Parallel()
	w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
	w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "child", base: "change", repo: 42}
	w.refuse.Store(true)
	v, err := w.pass()
	if !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal(err)
	}
	w.run("revoke")
	h := &w.handover
	h.Previous, h.Old, h.PreviousTransfer = h.Current, h.Next, w.decision.Transfer
	w.decision.Designation.Generation++
	h.Next, w.consent.Enrollment.Holder = w.decision.Designation, w.decision.Designation
	h.Current = engine.AutomationAssignment{Generation: 2, Landing: "standalone", Cleanup: "standalone"}
	h.LanderRead, h.CleanupRead = h.Current, h.Current
	w.publish()
	if _, err := w.a.Run(t.Context(), w.command("transfer")); err == nil {
		t.Fatal("stranded open cleanup")
	}
	for _, o := range v.RepositoryCleanup[0].Obligations {
		h.Confirmed = append(h.Confirmed, o.ID)
	}
	slices.Sort(h.Confirmed)
	w.publish()
	w.expect(w.run("transfer"), 0, 0, map[string]string{"19": "transferred", "retarget_pr 30": "confirmed", "remove_branch refs/heads/change": "confirmed"})
	if len(w.sent()) != 0 {
		t.Fatal(w.sent())
	}
}

func TestRepositoryCleanupPolicyChangeSendsNothing(t *testing.T) {
	t.Parallel()
	name := func(w *cleanupWorld) string {
		return filepath.Join(w.a.root, cleanupPolicies, contentaddr.Hex(string(w.consent.Enrollment.Bounds.Policy)))
	}
	write := func(w *cleanupWorld, policy string) {
		requireDelegation(t, os.WriteFile(name(w), []byte(policy), 0o600))
	}
	for label, change := range map[string]func(*cleanupWorld){
		"missing": func(w *cleanupWorld) { requireDelegation(t, os.Remove(name(w))) },
		"altered": func(w *cleanupWorld) { write(w, cleanupRules(t, "freeside.json")) },
		"swapped": func(w *cleanupWorld) {
			other := cleanupRules(t, "freeside.json")
			id := domain.Digest(contentaddr.Sum([]byte(other)))
			requireDelegation(t, os.WriteFile(filepath.Join(w.a.root, cleanupPolicies, contentaddr.Hex(string(id))), []byte(other), 0o600))
			w.consent.Enrollment.Bounds.Policy = id
			w.publish()
		},
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprint(label, " late=", late), func(t *testing.T) {
				t.Parallel()
				w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
				w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "child", base: "change", repo: 42}
				if late {
					mint, once := w.a.mint, sync.OnceFunc(func() { change(w) })
					w.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
						once()
						return mint(ctx, repo, h, action)
					}
				} else {
					change(w)
				}
				if _, err := w.pass(); err == nil {
					t.Fatal("hid the policy change")
				}
				if len(w.sent()) != 0 || w.tip("change") == "" {
					t.Fatal("changed the repository under another policy", w.sent())
				}
				const hold = "cleanup policy missing or different from the consent"
				if holds := w.run("preflight").Holds; slices.Contains(holds, hold) != (label != "swapped") {
					t.Fatal(holds)
				}
			})
		}
	}
}

func TestRepositoryCleanupLiveAuthority(t *testing.T) {
	t.Parallel()
	w := newCleanupWorld(t, cleanupRules(t, "no-trackers.json"))
	w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "child", base: "change", repo: 42}
	w.refuse.Store(true)
	v, err := w.pass()
	if !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal(err)
	}
	w.expect(v, 2, 0, map[string]string{"19": "incomplete", "retarget_pr 30": "ready the change was not sent"})
	w.refuse.Store(false)
	mint := w.a.mint
	w.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		w.run("pause")
		return mint(ctx, repo, h, action)
	}
	if _, err = w.pass(); err == nil || len(w.sent()) != 0 {
		t.Fatal("sent while paused", err)
	}
	w.a.mint = mint
	w.run("resume")
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "retarget_pr 30": "confirmed", "remove_branch refs/heads/change": "confirmed"})
}
