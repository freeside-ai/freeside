package daemoncompose

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	mt "github.com/freeside-ai/freeside/daemon/internal/checkoutmaintenance/maintenancetest"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const (
	cutoverOwner = 12
	delegation   = "refs/land/delegation"
)

var cutoverLogins = map[int64]string{mergeBot: "freeside", cutoverOwner: "owner"}

type labelEvent struct {
	id, label string
	added     bool
	actor     int64
	at        time.Time
	before    string
	after     string
}

type cutover struct {
	t         *testing.T
	land      *mergeScene
	clean     *cleanupWorld
	mu        sync.Mutex
	trail     map[int][]labelEvent
	begun     map[string]bool
	sent      []string
	lose      map[string]bool
	down      bool
	holders   map[domain.AutomationRole]domain.AutomationHolder
	latest    *delegationFixture
	hosts     *hostMaintenance
	presented time.Time
	actions   []map[string]any
}

func newCutover(t *testing.T) *cutover {
	t.Helper()
	host := newAuthority(t)
	c := &cutover{
		t: t, trail: map[int][]labelEvent{}, begun: map[string]bool{}, lose: map[string]bool{},
		holders: map[domain.AutomationRole]domain.AutomationHolder{}, presented: servedNow.Add(-2 * time.Minute),
	}
	c.land = prepareMergeScene(t, host.delegate(t, domain.LandApprovedPRs, ""), map[int]string{11: "one", 12: "two", 13: "three"},
		domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework)
	c.land.decision.Probe.Permissions["pull_requests"] = "write"
	c.clean = prepareCleanupWorld(t, host.delegate(t, domain.MergeCleanup, cleanupRules(t, "no-trackers.json")))
	c.clean.remote = c.land.remote
	c.land.repository["default_branch"] = "main"
	for _, n := range []int{11, 12, 13} {
		p := c.land.pulls[n]
		p.Approved, p.History, p.Labels = false, nil, nil
	}
	admit := c.admitHandBack
	c.land.authorize.Store(&admit)
	c.land.server = httptest.NewServer(strayrequest.Ignore(c))
	t.Cleanup(c.land.server.Close)
	c.clean.server = c.land.server
	c.clean.remove = func(ctx context.Context, repo string, id int64, token publish.InstallationToken, e domain.AutomationEffect, guard func(func() error) error) error {
		c.mu.Lock()
		c.record("Bearer "+token.Token.Reveal(), "delete "+strings.TrimPrefix(*e.Branch, "refs/heads/"))
		c.mu.Unlock()
		return c.land.transport.DeleteBranch(ctx, repo, id, token, e, guard)
	}
	c.clean.onWrite = func(rw http.ResponseWriter, r *http.Request, apply func()) bool {
		apply()
		number := pathNumber(r.URL.Path)
		c.land.pulls[number].BaseRef = "refs/heads/" + c.clean.pulls[number].base
		c.answer(rw, "retarget "+strconv.Itoa(number), `{}`)
		return true
	}
	c.land.onMerge = func(rw http.ResponseWriter, p *forgePull) {
		c.land.land(p, mergeBot)
		c.answer(rw, fmt.Sprintf("merge %d", p.Number), `{"merged":true}`)
	}
	c.bind()
	return c
}

func (c *cutover) bind() {
	c.land.connect()
	c.clean.bind()
	c.land.a.maintenance = c.hosts
	c.land.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		token, err := c.land.mint(ctx, repo, h, action)
		token.Token = publish.Secret(holderToken(h))
		token.ExpiresAt = time.Now().Add(time.Hour)
		return token, err
	}
}

func holderToken(h domain.AutomationHolder) string {
	return fmt.Sprintf("%s/%s/%d", h.Scope.Role, h.Operator, h.Generation)
}

func (c *cutover) restart() {
	c.t.Helper()
	c.mu.Lock()
	c.down = false
	c.mu.Unlock()
	c.land.reopen()
	c.bind()
	landingOK(c.t, c.land.a.recoverAtStart(c.t.Context()))
	c.fresh()
}

func (c *cutover) fresh() {
	c.clean.skew.Store(0)
	for _, f := range []*delegationFixture{c.land.delegationFixture, c.clean.delegationFixture} {
		f.decision.Expires = f.now.Add(25 * time.Second)
		f.publish()
	}
}

func (c *cutover) run(f *delegationFixture, op string) AutomationStatus {
	c.t.Helper()
	c.fresh()
	return f.run(op)
}

func (c *cutover) refused(f *delegationFixture, op, why string) {
	c.t.Helper()
	c.fresh()
	if _, err := f.a.Run(c.t.Context(), f.command(op)); !errors.Is(err, domain.ErrAutomationDenied) {
		c.t.Fatalf("%s accepted %s: %v", op, why, err)
	}
}

func pathNumber(path string) int {
	for part := range strings.SplitSeq(path, "/") {
		if n, err := strconv.Atoi(part); err == nil {
			return n
		}
	}
	return 0
}

func (c *cutover) assignment() engine.AutomationAssignment {
	c.t.Helper()
	var a engine.AutomationAssignment
	for line := range strings.Lines(runTestGit(c.t, c.land.remote, "cat-file", "blob", delegation)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		value = strings.TrimPrefix(value, "delegated ")
		switch key {
		case "generation":
			a.Generation, _ = strconv.ParseInt(value, 10, 64)
		case "landing":
			a.Landing = value
		case "cleanup":
			a.Cleanup = value
		}
	}
	return a
}

func (c *cutover) assign(a engine.AutomationAssignment) string {
	c.t.Helper()
	name := func(holder string) string {
		if holder == "standalone" {
			return holder
		}
		return "delegated " + holder
	}
	body := fmt.Sprintf("format 1\ngeneration %d\nlanding %s\ncleanup %s\n", a.Generation, name(a.Landing), name(a.Cleanup))
	file := filepath.Join(c.t.TempDir(), "delegation")
	landingOK(c.t, os.WriteFile(file, []byte(body), 0o600))
	blob := runTestGit(c.t, c.land.remote, "hash-object", "-w", file)
	runTestGit(c.t, c.land.remote, "update-ref", delegation, blob)
	return blob
}

func (c *cutover) record(authorization, effect string) {
	role := domain.LandApprovedPRs
	if kind, _, _ := strings.Cut(effect, " "); kind == "retarget" || kind == "delete" {
		role = domain.MergeCleanup
	}
	a := c.assignment()
	holder := a.Landing
	if role == domain.MergeCleanup {
		holder = a.Cleanup
	}
	if want := "Bearer " + holderToken(c.holders[role]); holder != "freeside" || authorization != want {
		c.t.Errorf("%s sent by %q while %s belongs to %s as %q", effect, authorization, role, holder, want)
	}
	c.sent = append(c.sent, effect)
}

func (c *cutover) answer(w http.ResponseWriter, effect, reply string) {
	if c.lose[effect] {
		delete(c.lose, effect)
		c.down = true
		panic(http.ErrAbortHandler)
	}
	_, _ = io.WriteString(w, reply)
}

func (c *cutover) mirror() {
	c.clean.mu.Lock()
	defer c.clean.mu.Unlock()
	for n, p := range c.land.pulls {
		m := &cleanupPull{head: p.HeadSHA, headRef: strings.TrimPrefix(p.HeadRef, "refs/heads/"), base: strings.TrimPrefix(p.BaseRef, "refs/heads/"), merge: p.MergeCommit, repo: 42, closed: !p.Open}
		if p.MergedAt != nil {
			m.at = *p.MergedAt
		}
		c.clean.pulls[n] = m
	}
}

func (c *cutover) label(n int, name string, added bool, actor int64) labelEvent {
	p := c.land.pulls[n]
	e := labelEvent{id: fmt.Sprintf("label-%d-%d", n, len(c.trail[n])), label: name, added: added, actor: actor, at: c.land.now.UTC()}
	c.trail[n] = append(c.trail[n], e)
	p.UpdatedAt = e.at
	p.Labels = slices.DeleteFunc(slices.Clone(p.Labels), func(l string) bool { return l == name })
	if added {
		p.Labels = append(p.Labels, name)
	}
	if name == "approved" {
		kind := domain.WithdrawalObserved
		if added {
			kind = domain.ApprovalObserved
		}
		p.Approved = added
		p.History = append(p.History, publish.AutomationChange{ID: e.id, At: e.at, ActorID: actor, Kind: kind})
	}
	return e
}

func (c *cutover) act(kind string, n int) {
	c.actions = append(c.actions, map[string]any{"id": len(c.actions) + 1, "at": c.land.now.UTC().Format(time.RFC3339), "kind": kind, "prs": []int{n}})
}

func (c *cutover) approve(n int) domain.Digest {
	c.t.Helper()
	c.land.now = c.land.now.Add(2 * time.Second)
	c.fresh()
	c.mu.Lock()
	c.land.pulls[n].History = nil
	e := c.label(n, "approved", true, cutoverOwner)
	if slices.Contains(c.land.pulls[n].Labels, "needs-rework") {
		c.label(n, "needs-rework", false, cutoverOwner)
	}
	c.mu.Unlock()
	c.act("approve", n)
	g := c.land.grants[n]
	c.land.proposed[n] = c.land.replay(n).Before
	g.Head, g.Proposed = c.land.pulls[n].HeadSHA, c.land.proposed[n]
	g.Event.ID, g.Event.At, g.Event.Position = e.id, e.at, e.at.Unix()
	g.Attribution, g.Restoration = "individual", nil
	c.land.grants[n] = g
	c.begun[e.id] = true
	return c.land.begin(n)
}

func (c *cutover) sweep() AutomationStatus {
	c.t.Helper()
	c.mu.Lock()
	c.mirror()
	c.mu.Unlock()
	c.fresh()
	v, err := c.clean.pass()
	if err != nil {
		c.t.Fatal(err, shown(v), v.HostCleanup)
	}
	return v
}

func (c *cutover) scan() {
	c.t.Helper()
	c.fresh()
	c.land.sign(11, "")
	landingOK(c.t, c.land.scan())
}

func (c *cutover) quiet(why string, act func()) {
	c.t.Helper()
	before := len(c.sent)
	act()
	if len(c.sent) != before {
		c.t.Fatalf("%s sent %v", why, c.sent[before:])
	}
}

func (c *cutover) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		panic(http.ErrAbortHandler)
	}
	c.mirror()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		c.t.Error(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	path, query := strings.TrimPrefix(r.URL.Path, "/repos/"+selectorRepo), string(raw)
	number, authorization := pathNumber(path), r.Header.Get("Authorization")
	switch {
	case r.Method == http.MethodPut:
		c.record(authorization, fmt.Sprintf("merge %d", number))
		c.land.ServeHTTP(w, r)
	case r.Method == http.MethodPatch:
		c.record(authorization, fmt.Sprintf("retarget %d", number))
		c.clean.github(w, r)
	case path == "/graphql" && strings.HasPrefix(query, `{"query":"mutation`):
		c.mutate(w, authorization, raw)
	case path == "/graphql" && (strings.Contains(query, "issueOrPullRequest") || strings.Contains(query, "closingIssuesReferences")):
		c.clean.github(w, r)
	case path == "/graphql":
		var q struct{ Variables struct{ Number int } }
		if err := json.Unmarshal(raw, &q); err != nil || c.land.pulls[q.Variables.Number] == nil {
			c.t.Error("unexpected query", query)
			return
		}
		c.reply(w, c.timeline(c.land.pulls[q.Variables.Number]))
	case path == "" || path == "/rules/branches/main" || strings.HasSuffix(path, "/protection/required_status_checks") || strings.HasPrefix(path, "/git/commits/") || number > 0 && strings.HasPrefix(path, "/pulls/"):
		c.land.ServeHTTP(w, r)
	case path == "/pulls":
		listed := []*forgePull{}
		for _, p := range c.land.pulls {
			if p.Open || r.URL.Query().Get("state") == "all" {
				listed = append(listed, p)
			}
		}
		slices.SortFunc(listed, func(a, b *forgePull) int {
			return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(b.Number, a.Number))
		})
		open := make([]any, len(listed))
		for i, p := range listed {
			open[i] = p.json(c.land.repository)
		}
		c.reply(w, open)
	case strings.HasPrefix(path, "/labels/"):
		name := strings.TrimPrefix(path, "/labels/")
		c.reply(w, map[string]any{"name": name, "node_id": name + "-id"})
	case strings.HasPrefix(path, "/compare/"):
		branch, commit, _ := strings.Cut(strings.TrimPrefix(path, "/compare/"), "...")
		c.reply(w, map[string]any{"merge_base_commit": map[string]any{"sha": runTestGit(c.t, c.land.remote, "merge-base", "refs/heads/"+branch, commit)}})
	case path == "/collaborators/owner/permission":
		c.reply(w, map[string]any{"permission": "write", "user": map[string]any{"id": cutoverOwner, "login": "owner"}})
	default:
		c.clean.github(w, r)
	}
}

func (c *cutover) reply(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		c.t.Error(err)
	}
}

func (c *cutover) mutate(w http.ResponseWriter, authorization string, raw []byte) {
	var q struct {
		Query     string
		Variables map[string]any
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		c.t.Error(err)
		return
	}
	var id string
	for _, v := range q.Variables {
		if s, ok := v.(string); ok && strings.HasPrefix(s, "PR") {
			id = s
		}
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "PR"))
	if c.land.pulls[n] == nil {
		c.t.Errorf("mutation without a pull request: %s", raw)
		return
	}
	switch {
	case strings.Contains(q.Query, "addComment"):
		effect := fmt.Sprintf("report %d", n)
		c.record(authorization, effect)
		body, err := json.Marshal(map[string]any{"data": map[string]any{"addComment": map[string]any{"subject": map[string]any{"id": id}, "commentEdge": map[string]any{"node": map[string]any{"id": "report-" + id, "body": q.Variables["body"], "author": map[string]any{"databaseId": mergeBot}}}}}})
		if err != nil {
			c.t.Error(err)
		}
		c.answer(w, effect, string(body))
	case strings.Contains(q.Query, "removeLabelsFromLabelable") && strings.Contains(q.Query, "addLabelsToLabelable"):
		effect := fmt.Sprintf("swap %d", n)
		c.record(authorization, effect)
		c.label(n, "approved", false, mergeBot)
		c.label(n, "needs-rework", true, mergeBot)
		c.answer(w, effect, fmt.Sprintf(`{"data":{"withdraw":{"labelable":{"id":%q}},"mark":{"labelable":{"id":%q}}}}`, id, id))
	default:
		c.t.Errorf("unexpected mutation %s", q.Query)
	}
}

func (c *cutover) timeline(p *forgePull) any {
	id, state := fmt.Sprintf("PR%d", p.Number), "OPEN"
	if p.MergedAt != nil {
		state = "MERGED"
	}
	nodes := []any{}
	for _, e := range c.trail[p.Number] {
		if !p.Open && c.begun[e.id] {
			continue
		}
		node := map[string]any{"id": e.id, "createdAt": e.at, "actor": map[string]any{"__typename": "User", "login": cutoverLogins[e.actor], "databaseId": e.actor}}
		switch {
		case e.after != "":
			node["__typename"], node["pullRequest"], node["beforeCommit"], node["afterCommit"] = "HeadRefForcePushedEvent", map[string]any{"id": id}, map[string]any{"oid": e.before}, map[string]any{"oid": e.after}
		default:
			node["__typename"], node["label"], node["labelable"] = "UnlabeledEvent", map[string]any{"name": e.label}, map[string]any{"id": id}
			if e.added {
				node["__typename"] = "LabeledEvent"
			}
		}
		nodes = append(nodes, node)
	}
	return map[string]any{"data": map[string]any{"repository": map[string]any{"databaseId": 42, "pullRequest": map[string]any{
		"id": id, "headRefOid": p.HeadSHA, "baseRefName": strings.TrimPrefix(p.BaseRef, "refs/heads/"), "headRefName": strings.TrimPrefix(p.HeadRef, "refs/heads/"), "state": state, "updatedAt": p.UpdatedAt,
		"timelineItems": map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes},
	}}}}
}

func (c *cutover) designate(f *delegationFixture, alter func(*domain.AutomationHolder)) {
	c.t.Helper()
	d := &f.decision
	alter(&d.Designation)
	landingOK(c.t, f.a.st.Read(c.t.Context(), func(tx *store.ReadTx) error {
		last, err := tx.LastAutomationSnapshot(c.t.Context(), d.Designation.Scope)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		d.Snapshot.Revision = last.Revision + 1
		return err
	}))
	f.consent.Enrollment.Holder, d.Snapshot.Holder = d.Designation, d.Designation
	d.Grants, d.Snapshot.Grants = slices.Clone(d.Grants), nil
	for i := range d.Grants {
		d.Grants[i].Holder = d.Designation
		id, err := d.Grants[i].ID()
		landingOK(c.t, err)
		d.Snapshot.Grants = append(d.Snapshot.Grants, id)
	}
	f.consent.Enrollment.Grants = d.Snapshot.Grants
}

func (c *cutover) propose(f *delegationFixture, landing, cleanup string, alter func(*engine.AutomationHandover)) {
	from := c.latest
	var h engine.AutomationHandover
	if from == nil {
		h = f.handover
	} else {
		h = from.handover
		h.Previous, h.PreviousTransfer = h.Current, from.decision.Transfer
	}
	h.Old = c.holders[f.decision.Designation.Scope.Role]
	h.Current = engine.AutomationAssignment{Generation: h.Previous.Generation + 1, Landing: landing, Cleanup: cleanup}
	h.LanderRead, h.CleanupRead = h.Current, h.Current
	h.Next = f.decision.Designation
	h.Cutoff, h.ReplayFrom = f.now, 0
	h.Releases, h.Confirmed, h.PendingApprovals, h.HandBacks, h.UnfinishedCleanup = nil, []domain.Digest{}, []domain.Digest{}, []domain.Digest{}, []domain.Digest{}
	h.Installations = slices.Clone(h.Installations)
	h.Installations[0].Pending = []int{}
	if alter != nil {
		alter(&h)
	}
	f.shared = ""
	f.handover = h
}

func (c *cutover) move(f *delegationFixture, landing, cleanup string, alter func(*engine.AutomationHandover)) {
	c.t.Helper()
	role := f.decision.Designation.Scope.Role
	other := c.land.delegationFixture
	if role == domain.LandApprovedPRs {
		other = c.clean.delegationFixture
	}
	held, op := c.holders[other.decision.Designation.Scope.Role], "setup"
	if f.run("inspect").Revision > 0 {
		op = "transfer"
	}
	c.propose(f, landing, cleanup, alter)
	h := f.handover
	if op == "transfer" {
		c.refused(f, op, "a running holder")
		if v := c.run(f, "drain"); v.Uncertain != 0 {
			c.t.Fatal("call in flight at the transfer", v)
		}
	}
	if held != (domain.AutomationHolder{}) {
		c.refused(f, op, "an unpaused retained role")
		if v := c.run(other, "drain"); v.Uncertain != 0 {
			c.t.Fatal("call in flight in the retained role", v)
		}
	}
	f.handover.Drained = false
	c.refused(f, op, "an undrained standalone writer")
	f.handover.Drained = true
	f.handover.Installations[0].LockAbsent = false
	c.refused(f, op, "a held standalone lock")
	f.handover.Installations[0].LockAbsent = true
	f.handover.Blob = c.assign(h.Current)
	f.handover.RemoteBlob = runTestGit(c.t, c.land.remote, "rev-parse", delegation)
	if v := c.run(f, op); !v.Paused || v.Generation != h.Current.Generation {
		c.t.Fatal("transfer", v)
	}
	c.latest = f
	c.holders[role] = f.decision.Designation
	if h.Standalone() {
		delete(c.holders, role)
		c.refused(f, "resume", "a returned role")
	}
	if held != (domain.AutomationHolder{}) {
		c.refused(other, "resume", "a stale shared generation")
		other.shared = f.decision.Transfer
		c.run(other, "resume")
	}
	if got := c.assignment(); got != h.Current {
		c.t.Fatal("assignment", got)
	}
}

func (c *cutover) exact(want ...string) {
	c.t.Helper()
	if !slices.Equal(c.sent, want) {
		c.t.Fatalf("sent %v, want %v", c.sent, want)
	}
}

func (c *cutover) child(n int, branch, base string) {
	c.t.Helper()
	runTestGit(c.t, c.land.remote, "update-ref", "refs/heads/"+branch, "refs/heads/main")
	c.land.pulls[n] = &forgePull{title: "Extend " + base, AutomationPull: publish.AutomationPull{
		Number: n, Open: true, HeadRepositoryID: 42, HeadSHA: runTestGit(c.t, c.land.remote, "rev-parse", "refs/heads/main"), HeadRef: "refs/heads/" + branch, BaseRef: "refs/heads/" + base, UpdatedAt: servedNow.Add(-time.Hour),
	}}
}

type cutoverHosts struct {
	clean        *delegationFixture
	named, dirty *mt.Fixture
	local        *cleanupRegistry
	online       bool
	calls        int
}

func (c *cutover) adoptManual() *cutoverHosts {
	c.t.Helper()
	f := c.clean.delegationFixture
	dirty := f.registerCheckout(domain.DaemonHostID, "local", domain.RemoveCheckout, true)
	named := f.registerCheckout(namedTestHost, "remote", domain.FastForwardLocalBase, true)
	h := &cutoverHosts{clean: f, named: mt.New(c.t, *named.Registration, false), dirty: mt.New(c.t, *dirty.Registration, true)}
	h.dirty.Proof.UID, h.dirty.Proof.Account = dirty.Scope.UID, dirty.Scope.Name
	h.dirty.Write(c.t, "tree/untracked", "retain")
	h.dirty.Git(c.t, "repo", "fetch", "--no-tags", h.named.Root+"/repo", "change")
	h.dirty.Git(c.t, "repo", "update-ref", "refs/heads/change", h.named.Head)
	h.dirty.Git(c.t, "repo", "fetch", "--no-tags", h.named.Root+"/source", "idle")
	h.dirty.Head, h.dirty.Target = h.named.Head, h.named.Target
	runTestGit(c.t, h.named.Root+"/repo", "push", "-q", c.land.remote, "change", "change:refs/pull/19/head")
	runTestGit(c.t, h.named.Root+"/source", "push", "-q", c.land.remote, "HEAD:refs/pull/19/merge")
	tree := runTestGit(c.t, c.land.remote, "merge-tree", "--write-tree", "--allow-unrelated-histories", c.land.tip, h.named.Target)
	c.land.tip = runTestGit(c.t, c.land.remote, "commit-tree", tree, "-p", c.land.tip, "-p", h.named.Target, "-m", "Join the fixture histories")
	runTestGit(c.t, c.land.remote, "update-ref", "refs/heads/main", c.land.tip)
	at := servedNow.Add(-time.Minute)
	c.land.pulls[19] = &forgePull{title: "Merge by hand", mergedBy: cutoverOwner, AutomationPull: publish.AutomationPull{
		Number: 19, HeadRepositoryID: 42, HeadSHA: h.named.Head, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", UpdatedAt: at, MergedAt: &at, MergeCommit: h.named.Target,
	}}
	c.trail[19] = []labelEvent{{id: "label-19-0", label: "approved", added: true, actor: cutoverOwner, at: at.Add(-time.Minute)}}
	c.actions = append(c.actions, map[string]any{"id": len(c.actions) + 1, "at": at.UTC().Format(time.RFC3339), "kind": "finish", "prs": []int{19}})
	h.local = &cleanupRegistry{root: c.t.TempDir(), inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{h.dirty.Registration}}}
	remote := &cleanupRegistry{root: c.t.TempDir(), inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{h.named.Registration}}}
	send := func(ctx context.Context, q domain.MaintenanceRequest, auth cordonhost.MaintenanceAuthority) (domain.MaintenanceResult, error) {
		var r domain.MaintenanceResult
		if !h.online {
			return r, errors.New("host unreachable")
		}
		if q.Discover {
			r.Discovery = &remote.inventory
			return r, nil
		}
		if q.Inspect != nil {
			i, err := h.named.Executor().Inspect(ctx, *q.Inspect)
			r.Inspection = &i
			return r, err
		}
		var proof cordonhost.MaintenanceProof
		if err := auth.(cordonhost.MaintenanceDispatch).StartMaintenance(func() error {
			var err error
			proof, err = auth.Current(ctx, q.Apply.Attempt)
			return err
		}); err != nil {
			return r, err
		}
		h.calls++
		if err := remote.AdmitOnce(ctx, *q.Apply); err != nil {
			return r, err
		}
		out, err := h.named.Executor().CompareAndApply(ctx, *q.Apply, proof.VerifiedBundle)
		r.Outcome = &out
		return r, err
	}
	host := domain.ExecutionHost{ID: namedTestHost, Name: "fixture", Reach: named.Reach, RunAccount: f.decision.Grants[len(f.decision.Grants)-1].Host.Account}
	c.hosts = &hostMaintenance{
		local: h.local.localGate(h.dirty),
		named: &namedHosts{observers: map[domain.ExecutionHostID]*hostObserver{namedTestHost: {maintenanceReach: host.Reach, maintenance: namedMaintenance(host, send)}}},
		verify: func(ctx context.Context, s domain.AutomationScope, _ int) (domain.PullMergeFact, domain.CleanupArtifact, error) {
			o := c.occurrence(s, 19)
			return *o.Event.Merge, *o.Cleanup, nil
		},
		fetch: func(context.Context, domain.PullMergeFact, string) (*domain.MaintenanceBundle, []byte, error) {
			return mt.Bundle(h.named.Old, h.named.Bundle), h.named.Bundle, nil
		},
	}
	c.land.a.maintenance = c.hosts
	return h
}

func (c *cutover) occurrence(s domain.AutomationScope, pr int) domain.AutomationOccurrence {
	var found domain.AutomationOccurrence
	err := c.land.a.st.Read(context.Background(), func(tx *store.ReadTx) error {
		all, err := tx.AutomationOccurrences(context.Background(), s)
		for _, o := range all {
			if o.Event.PR == pr {
				found = o
			}
		}
		return err
	})
	if err != nil || found.Event.PR != pr {
		c.t.Error("missing occurrence", pr, err)
	}
	return found
}

func (h *cutoverHosts) authorize(c *cutover) {
	o := c.occurrence(h.clean.decision.Designation.Scope, 19)
	effects := map[domain.Digest]automationAuthorization{}
	for _, g := range h.clean.decision.Grants {
		if g.Host == nil {
			continue
		}
		tree := h.named
		if g.Host.ID == domain.DaemonHostID {
			tree = h.dirty
		}
		h.clean.authorizeMaintenance(o, tree, g)
		effects[h.clean.decision.Effect.Payload] = *h.clean.decision.Effect
	}
	h.clean.decision.Effect = nil
	h.clean.effects.Store(&effects)
}

func (c *cutover) blockedByCall(f *delegationFixture, landing, cleanup string) {
	c.t.Helper()
	handover, decision, enrollment, shared := f.handover, f.decision, f.consent.Enrollment, f.shared
	if v := c.run(f, "drain"); v.Uncertain != 1 {
		c.t.Fatal("the lost call left no trace", v)
	}
	c.run(c.land.delegationFixture, "pause")
	c.designate(f, func(h *domain.AutomationHolder) { h.Generation = c.latest.handover.Current.Generation + 1 })
	c.propose(f, landing, cleanup, func(h *engine.AutomationHandover) {
		landingOK(c.t, f.a.st.Read(c.t.Context(), func(tx *store.ReadTx) error {
			work, err := f.a.automationBacklog(c.t.Context(), tx, f.decision.Designation.Scope)
			h.Confirmed = work.unfinished
			return err
		}))
	})
	c.refused(f, "transfer", "a call in flight")
	f.handover, f.decision, f.consent.Enrollment, f.shared = handover, decision, enrollment, shared
	c.run(c.land.delegationFixture, "resume")
}

func (c *cutover) rebased(n int) string {
	c.t.Helper()
	p := c.land.pulls[n]
	tree := runTestGit(c.t, c.land.remote, "merge-tree", "--write-tree", "-X", "theirs", c.land.tip, p.HeadSHA)
	return runTestGit(c.t, c.land.remote, "commit-tree", tree, "-p", c.land.tip, "-m", fmt.Sprintf("Rework %s after %d events", p.title, len(c.trail[n])))
}

func (c *cutover) rework(n int, kind string) {
	c.t.Helper()
	c.push(n, c.rebased(n))
	if kind != "" {
		c.act(kind, n)
	}
}

func (c *cutover) push(n int, head string) {
	c.t.Helper()
	c.land.now = c.land.now.Add(2 * time.Second)
	p, before := c.land.pulls[n], c.land.pulls[n].HeadSHA
	p.HeadSHA = head
	for _, ref := range []string{p.HeadRef, fmt.Sprintf("refs/pull/%d/head", n)} {
		runTestGit(c.t, c.land.remote, "update-ref", ref, p.HeadSHA)
	}
	p.UpdatedAt = c.land.now.UTC()
	id := fmt.Sprintf("push-%d-%d", n, len(c.trail[n]))
	c.trail[n] = append(c.trail[n], labelEvent{id: id, actor: cutoverOwner, at: p.UpdatedAt, before: before, after: p.HeadSHA})
	p.History = append(p.History, publish.AutomationChange{ID: id, At: p.UpdatedAt, ActorID: cutoverOwner, Kind: domain.HeadChangeObserved, Before: before, After: p.HeadSHA})
}

func (c *cutover) amend(n int, file, data string) {
	c.t.Helper()
	p, dir := c.land.pulls[n], c.t.TempDir()
	runTestGit(c.t, dir, "clone", "-q", "-b", strings.TrimPrefix(p.HeadRef, "refs/heads/"), c.land.remote, "work")
	work := filepath.Join(dir, "work")
	landingOK(c.t, os.WriteFile(filepath.Join(work, file), []byte(data), 0o600))
	runTestGit(c.t, work, "commit", "-qam", "Change "+file)
	runTestGit(c.t, work, "push", "-q", "origin", "HEAD:"+p.HeadRef, fmt.Sprintf("HEAD:refs/pull/%d/head", n))
	p.HeadSHA = runTestGit(c.t, work, "rev-parse", "HEAD")
}

func (c *cutover) conflict(n int) {
	c.t.Helper()
	ctx, head := c.t.Context(), c.land.pulls[n].HeadSHA
	co, err := c.land.transport.FetchBase(ctx, selectorRepo, "main", c.land.tip, filepath.Join(c.t.TempDir(), "checkout"))
	landingOK(c.t, err)
	out, err := c.land.transport.ReplayLanding(ctx, co, 42, n, head)
	if !errors.Is(err, publish.ErrLandingDecision) {
		c.t.Fatal("no conflict", n, err)
	}
	out.Head = head
	c.land.replays[c.land.tip+head] = out
}

func (c *cutover) admitHandBack(d *automationDecision) {
	if d.Challenge.Payload == "" || d.Effect != nil {
		return
	}
	_ = c.land.a.st.Read(context.Background(), func(tx *store.ReadTx) error {
		all, err := tx.AutomationOccurrences(context.Background(), d.Challenge.Scope)
		for _, o := range all {
			id, _ := domain.AutomationDigest(o)
			effects, _ := tx.AutomationEffects(context.Background(), id)
			for _, e := range effects {
				payload, _ := domain.AutomationDigest(e)
				i := slices.Index([]domain.AutomationAction{domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework}, e.Action)
				if payload != d.Challenge.Payload || i < 0 {
					continue
				}
				changes := c.land.proposed[o.Event.PR]
				d.Effect = &automationAuthorization{Payload: payload, Grant: d.Snapshot.Grants[i+2], PR: o.Event.PR, Head: c.land.grants[o.Event.PR].Head, Base: "refs/heads/main", Changes: engine.AutomationChanges{Complete: true, Proposed: changes, Integrated: changes}}
			}
		}
		return err
	})
}

func (c *cutover) decision(n int) domain.LandingHandBack {
	c.t.Helper()
	var d domain.LandingHandBack
	landingOK(c.t, c.land.a.st.Read(c.t.Context(), func(tx *store.ReadTx) error {
		slot, _, err := tx.RepairSlot(c.t.Context(), 42, n)
		if err != nil {
			return err
		}
		d, err = tx.LandingDecision(c.t.Context(), slot.Decision)
		return err
	}))
	return d
}

func (c *cutover) guide(f *delegationFixture) {
	c.t.Helper()
	c.fresh()
	landingOK(c.t, f.a.st.RefreshGuidance(c.t.Context(), f.decision.Designation.Scope, upstreamGuidance(c.t), store.GuidanceUpdate{}))
}

func (c *cutover) merge(n int, id domain.Digest) {
	c.t.Helper()
	c.fresh()
	if hold := c.selectionHold(n); hold != "" {
		c.t.Fatal("refused a live approval", n, hold)
	}
	if hold, err := c.land.attempt(n, id); err != nil {
		c.t.Fatal("merge", n, hold, err)
	}
	c.scan()
	if p := c.land.pulls[n]; p.Open || p.mergedBy != mergeBot {
		c.t.Fatal("not merged", n)
	}
}

func TestAutomationCutover(t *testing.T) {
	t.Parallel()
	c := newCutover(t)
	land, clean := c.land.delegationFixture, c.clean.delegationFixture

	c.child(30, "child", "change")
	c.quiet("a standalone repository", func() {
		landingOK(t, c.land.scan())
		c.sweep()
	})

	c.move(land, "freeside", "standalone", nil)
	c.run(land, "resume")
	c.quiet("landing without an approval", c.scan)
	c.quiet("cleanup before its own transfer", func() { c.sweep() })

	c.designate(clean, func(h *domain.AutomationHolder) { h.Generation = 2 })
	hosts := c.adoptManual()
	manual := c.land.pulls[19]
	c.move(clean, "freeside", "freeside", func(h *engine.AutomationHandover) {
		h.ReplayFrom = manual.MergedAt.Unix() - 1
		h.Installations[0].Pending = []int{19}
		h.Releases = []engine.AutomationRelease{{Role: domain.MergeCleanup, PR: 19, Generation: h.Current.Generation, Head: manual.HeadSHA, LiveHead: manual.HeadSHA, Merged: true, MergeCommit: manual.MergeCommit, To: "freeside"}}
		episode, err := engine.AutomationEpisode(42, domain.MergeCleanup, 19, manual.MergeCommit)
		landingOK(t, err)
		h.UnfinishedCleanup = []domain.Digest{episode}
	})
	c.fresh()
	c.guide(clean)
	c.quiet("a paused role", func() { c.sweep() })
	c.run(clean, "resume")
	c.lose["retarget 30"] = true
	c.mirror()
	c.fresh()
	if _, err := c.clean.pass(); err == nil {
		t.Fatal("a lost reply passed for a result")
	}
	c.blockedByCall(clean, "freeside", "freeside")
	c.restart()
	c.refused(clean, "resume", "a call in flight")
	c.quiet("a settled retarget", func() { c.sweep() })
	c.run(clean, "resume")
	v := c.sweep()
	if shown(v)["19"] != "complete" || v.Uncertain != 0 || v.Unfinished != 2 {
		t.Fatal(shown(v), v.HostCleanup)
	}
	c.exact("retarget 30", "delete change")

	hosts.settle(c)

	clean.decision.Grants = slices.DeleteFunc(clean.decision.Grants, func(g domain.AutomationGrant) bool { return g.Host != nil })
	c.designate(clean, func(h *domain.AutomationHolder) { h.Generation, h.Operator = 3, "second-operator" })
	c.move(clean, "freeside", "freeside", nil)
	c.guide(clean)
	c.run(clean, "resume")
	c.quiet("a new operator with nothing to do", func() { c.sweep() })

	c.amend(11, "src/three.txt", "another\n")
	c.rework(11, "")
	id := c.approve(11)
	c.land.onRules = func(read int) {
		if read == 2 {
			c.land.run("pause")
		}
	}
	c.quiet("a paused landing", func() {
		if _, err := c.land.attempt(11, id); err == nil {
			t.Fatal("merged while paused")
		}
	})
	c.land.onRules = nil
	c.run(land, "resume")
	c.lose["merge 11"] = true
	if _, err := c.land.attempt(11, id); err == nil {
		t.Fatal("a lost merge reply passed for a result")
	}
	c.restart()
	c.scan()
	if v := land.run("inspect"); v.Uncertain != 0 || v.Unfinished != 0 {
		t.Fatal("unsettled merge", v)
	}
	c.sweep()
	c.exact("retarget 30", "delete change", "merge 11", "delete one")

	c.conflict(13)
	id = c.approve(13)
	c.lose["swap 13"] = true
	if hold, err := c.land.attempt(13, id); err == nil || c.decision(13).Reason != ambiguousReplay {
		t.Fatal("no ambiguous hand-back", hold, err)
	}
	c.restart()
	for range 2 {
		landingOK(t, c.land.a.ReportHandBack(t.Context(), id))
	}
	c.waits(13, id)
	c.rework(13, "repair")
	id = c.approve(13)
	c.merge(13, id)
	c.sweep()
	c.exact("retarget 30", "delete change", "merge 11", "delete one", "report 13", "swap 13", "merge 13", "delete three")

	c.rework(12, "")
	id = c.approve(12)
	c.handBack(12, id)
	c.repair(12, id)
	c.exact("retarget 30", "delete change", "merge 11", "delete one", "report 13", "swap 13", "merge 13", "delete three", "report 12", "swap 12")
	c.waits(12, id)

	c.designate(land, func(h *domain.AutomationHolder) { h.Generation = 4 })
	c.move(land, "standalone", "freeside", nil)
	c.quiet("landing returned to standalone", func() {
		c.finish(12, func() { landingOK(t, c.land.scan()) })
	})
	c.sweep()
	c.exact("retarget 30", "delete change", "merge 11", "delete one", "report 13", "swap 13", "merge 13", "delete three", "report 12", "swap 12", "delete two")

	c.designate(clean, func(h *domain.AutomationHolder) { h.Generation = 5 })
	c.move(clean, "standalone", "standalone", nil)
	c.quiet("a repository returned to standalone", func() {
		c.rework(30, "")
		c.finish(30, func() { landingOK(t, c.land.scan()) })
		c.sweep()
	})
	if c.clean.tip("child") == "" {
		t.Fatal("cleaned up without the duty")
	}
	c.attention()
}

func (c *cutover) handBack(n int, id domain.Digest) {
	c.t.Helper()
	review := c.land.runtime.review
	path := "src/" + strings.TrimPrefix(c.land.pulls[n].HeadRef, "refs/heads/") + ".txt"
	c.land.runtime.review = func(ctx context.Context, id domain.Digest, read engine.ReadJudgmentFacts, co engine.PublicationCheckout) (exec.ReviewResult, error) {
		out, err := review(ctx, id, read, co)
		out.Findings = []domain.Finding{{ID: "missing-check", Source: "review", Severity: domain.FindingSeverityP1, Location: &domain.FindingLocation{Path: path, StartLine: 1, EndLine: 1}, Message: "Keep the old line", RawText: "Keep the old line", CreatedAt: out.CompletedAt}}
		return out, err
	}
	if hold, err := c.land.attempt(n, id); err != nil || !strings.HasPrefix(c.decision(n).Reason, "Independent review found issues") {
		c.t.Fatal("no hand-back for the review finding", hold, err)
	}
	c.land.runtime.review = review
}

func (c *cutover) finish(n int, approved func()) {
	c.t.Helper()
	c.land.now = c.land.now.Add(2 * time.Second)
	c.label(n, "approved", true, cutoverOwner)
	c.fresh()
	approved()
	c.land.land(c.land.pulls[n], cutoverOwner)
	c.act("finish", n)
}

func (c *cutover) attention() {
	c.t.Helper()
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	start, end := c.presented.Add(-time.Minute), c.land.now.Add(time.Minute)
	pulls, timelines, facts := []any{}, map[string]any{}, map[string]any{}
	for n, p := range c.land.pulls {
		branch, key := strings.TrimPrefix(p.HeadRef, "refs/heads/"), strconv.Itoa(n)
		events := []any{}
		for _, e := range c.trail[n] {
			kind := "unlabeled"
			if e.added {
				kind = "labeled"
			}
			if e.after == "" {
				events = append(events, map[string]any{"event": kind, "created_at": stamp(e.at), "user": cutoverLogins[e.actor], "label": e.label})
			}
		}
		timelines[key] = events
		pulls = append(pulls, map[string]any{"number": n, "title": p.title, "author": map[string]any{"login": "owner"}, "isDraft": false, "isCrossRepository": false, "createdAt": stamp(c.presented), "closedAt": stamp(*p.MergedAt), "mergedAt": stamp(*p.MergedAt), "mergeCommit": map[string]any{"oid": p.MergeCommit}, "headRefOid": p.HeadSHA, "headRefName": branch, "baseRefName": "main", "body": ""})
		by := func(freeside bool) string {
			if freeside {
				return "auto"
			}
			return "manual"
		}
		outcome := "done"
		if c.clean.tip(branch) != "" {
			outcome = "pending"
		}
		facts[key] = map[string]any{"origin": "other", "eligible": "yes", "route": "external", "landing": by(p.mergedBy == mergeBot), "cleanup": by(slices.Contains(c.sent, "delete "+branch)), "outcome": outcome, "failed": "no", "hosts": 0, "tokens": 0, "incidents": []string{}}
	}
	dir := c.t.TempDir()
	save := func(name string, v any) string {
		raw, err := json.Marshal(v)
		landingOK(c.t, err)
		path := filepath.Join(dir, name)
		landingOK(c.t, os.WriteFile(path, raw, 0o600))
		return path
	}
	save("forge.json", map[string]any{
		"meta": map[string]any{"repo": selectorRepo, "default_branch": "main", "base_sha": c.land.tip, "since": stamp(start), "until": stamp(end), "read_at": stamp(end)},
		"prs":  pulls, "runs": []any{}, "jobs": map[string]any{}, "timelines": timelines, "roles": map[string]string{"owner": "write"},
	})
	tally := save("tally.json", map[string]any{"repo": selectorRepo, "phase": "trial", "start": stamp(start), "end": stamp(end), "cutoff": stamp(end), "coverage": true, "actions_complete": true, "actions": c.actions, "events": []any{}, "prs": facts})
	cmd := osexec.CommandContext(c.t.Context(), "python3", "-I", "../../../scripts/landing-measures.py", "--offline", "--snapshot", dir, "--attention", tally) //nolint:gosec // G204: fixed script and test-owned paths
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatal(string(out), err)
	}
	for _, want := range []string{
		"Interventions per presented PR: 5/5 (1.000)",
		"Coverage: complete. Actions: recorded.",
		"Presented: 5. Merged: 5. Unmerged: 0.",
		"PRs handed back: 2/5 (0.400)",
		"Safety incidents: clear=5.",
		"Evidence flags including carryovers and missing entries: none.",
	} {
		if !strings.Contains(string(out), want) {
			c.t.Errorf("attention report lacks %q:\n%s", want, out)
		}
	}
}

func (c *cutover) selectionHold(n int) string {
	c.t.Helper()
	pulls := c.land.listed()
	pull := pulls[slices.IndexFunc(pulls, func(p publish.AutomationPull) bool { return p.Number == n })]
	facts, err := c.land.LandingFacts(c.t.Context(), publish.AutomationWatch{}, pull, "", publish.LandingTarget{})
	landingOK(c.t, err)
	for _, e := range c.trail[n] {
		if e.label == "needs-rework" && e.added {
			facts.LastHandBack = e.at
		}
	}
	return c.land.inventory().LandingHold(pull, c.land.grants[n].Event, facts, false, landreadiness.Advice{Decision: landreadiness.Ready})
}

func (c *cutover) waits(n int, id domain.Digest) {
	c.t.Helper()
	if c.selectionHold(n) == "" {
		c.t.Fatal("selected a pull request without a live approval", n)
	}
	c.quiet("a handed-back pull request", func() {
		if hold, err := c.land.attempt(n, id); err == nil {
			c.t.Fatal("reused a withdrawn approval", hold)
		}
	})
	if p := c.land.pulls[n]; !p.Open || p.Approved {
		c.t.Fatal("restored its own approval", n)
	}
}

type repairSlot struct {
	c      *cutover
	id     domain.Digest
	target repairTransfer
	seen   repairObservation
	runner *gitrun.Runner
}

func (c *cutover) slot(n int, id domain.Digest) *repairSlot {
	c.t.Helper()
	runner, err := gitrun.New(gitrun.Options{Scratch: c.t.TempDir(), ConfigExtra: []string{"--git-dir=" + c.land.remote, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid"}})
	landingOK(c.t, err)
	r := repairTransfer{Repository: 42, PR: n, Decision: delegationID(c.t, c.decision(n)), Generation: c.latest.handover.Current.Generation, Head: c.land.pulls[n].HeadSHA}
	return &repairSlot{c: c, id: id, target: r, runner: runner, seen: repairObservation{Drained: true, Reconciled: true, Rework: true, Ref: r.ref()}}
}

func (s *repairSlot) transfer(why string) {
	c, f := s.c, s.c.land.delegationFixture
	c.t.Helper()
	current := s.seen
	current.Target, current.LiveHead = s.target, c.land.pulls[s.target.PR].HeadSHA
	f.decision.Repair = &current
	c.fresh()
	err := f.a.TransferRepair(c.t.Context(), s.id, s.target.Head, s.target.Generation, s.target.Return, localTransfer{f: f, runner: s.runner})
	if (err == nil) != (why == "") {
		c.t.Fatalf("repair slot with %s: %v", cmp.Or(why, "full evidence"), err)
	}
	s.seen, f.decision.Repair = *f.decision.Repair, nil
	want := s.seen.Commit
	if got := runTestGit(c.t, c.land.remote, "for-each-ref", "--format=%(objectname)", s.target.ref()); got != want {
		c.t.Fatalf("published release %q, want %q", got, want)
	}
}

func (s *repairSlot) successor() {
	s.c.t.Helper()
	r := &s.target
	r.Previous, r.PreviousGeneration, r.Head = r.Head, r.Generation, s.c.land.pulls[r.PR].HeadSHA
	s.seen.VerifiedSuccessor = ""
	s.transfer("an unverified successor")
	s.seen.VerifiedSuccessor = delegationID(s.c.t, "verified successor")
	s.transfer("")
}

func (s *repairSlot) giveBack() {
	s.c.t.Helper()
	s.target.Return, s.target.Previous, s.target.PreviousGeneration, s.seen.Rework = true, s.target.Head, s.target.Generation, false
	s.transfer("a slot the fixer still holds")
	s.seen.Relinquished = true
	s.transfer("")
}

func (c *cutover) repair(n int, id domain.Digest) {
	c.t.Helper()
	s := c.slot(n, id)
	s.transfer("")
	c.rework(n, "dictate")
	s.successor()
	c.label(n, "needs-rework", false, cutoverOwner)
	s.giveBack()
}

func (h *cutoverHosts) settle(c *cutover) {
	c.t.Helper()
	h.authorize(c)
	pass := func() (local, named hostCleanupStatus) {
		c.fresh()
		for _, s := range h.clean.pass().HostCleanup {
			if s.Host == domain.DaemonHostID {
				local = s
			} else {
				named = s
			}
		}
		return local, named
	}
	local, named := pass()
	if local.State != "uncertain" || named.State != "pending" || named.Hold != "reconnect and complete host inventory" {
		c.t.Fatal(local, named)
	}
	data, err := os.ReadFile(h.dirty.Root + "/tree/untracked")
	landingOK(c.t, err)
	if string(data) != "retain" || h.dirty.Git(c.t, "repo", "rev-parse", "change") != h.dirty.Head {
		c.t.Fatal("changed uncommitted work")
	}
	call := h.local.call
	receipt := domain.AutomationReceipt{Attempt: call.Attempt, Payload: call.Intent.Payload, Observed: h.clean.now, Absence: new(delegationID(c.t, "verified no change"))}
	msg, err := json.Marshal(receipt)
	landingOK(c.t, err)
	h.clean.put("receipts/"+contentaddr.Hex(string(receipt.Attempt)), observedAutomation{Receipt: receipt, Signature: ed25519.Sign(h.clean.admin, msg)})
	landingOK(c.t, h.clean.a.Recover(c.t.Context(), h.clean.decision.Designation.Scope))
	h.clean.retire(local, local.hostTarget)
	c.restart()
	if local, named = pass(); local.State != "retired" || named.State != "pending" || h.calls != 0 {
		c.t.Fatal(local, named, h.calls)
	}
	h.online = true
	for range 2 {
		if local, named = pass(); named.State != "confirmed" || h.calls != 1 || h.named.Git(c.t, "repo", "rev-parse", "main") != h.named.Target {
			c.t.Fatal(named, h.calls)
		}
	}
	if _, err = os.Stat(h.dirty.Root + "/tree/untracked"); err != nil {
		c.t.Fatal("lost uncommitted work", err)
	}
}

func TestAutomationGuidanceReachesOnlyTheNextOccurrence(t *testing.T) {
	t.Parallel()
	for _, role := range domain.AllAutomationRoles {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			f := newRoleDelegation(t, role)
			f.run("setup")
			f.refresh("a", "v1")
			f.run("resume")
			first := f.start(11)
			before := f.pinned(first)
			f.refresh("b", "v2")
			next := f.pinned(f.start(12))
			if after := f.pinned(first); !reflect.DeepEqual(after, before) || before.Guidance.Commit != guidancetest.Revision("a") {
				t.Fatal("changed the pin of a started occurrence", after)
			}
			if next.Guidance.Commit != guidancetest.Revision("b") || bytes.Equal(next.Guidance.Bytes, before.Guidance.Bytes) || next.Build != before.Build {
				t.Fatal("wrong pin for the next occurrence", next)
			}
		})
	}
}

func (f *delegationFixture) start(pr int) domain.Digest {
	f.t.Helper()
	ctx := f.t.Context()
	o := domain.AutomationOccurrence{}
	if f.decision.Designation.Scope.Role == domain.LandApprovedPRs {
		o = f.observe(pr)
	} else {
		s := f.decision.Designation.Scope
		pull := publish.AutomationPull{Number: pr, MergedAt: &f.now, HeadRepositoryID: s.RepositoryID, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", HeadSHA: servedTipA, MergeCommit: servedTipB}
		o.Event = pullEvents(publish.AutomationWatch{Scope: s, Repo: selectorRepo, Cutoff: f.handover.Cutoff.Unix()}, pull, f.now)[0]
		f.record(o.Event)
		o.Cleanup = &domain.CleanupArtifact{HeadRepositoryID: s.RepositoryID, HeadRef: pull.HeadRef, ClosingIssues: []int{}, Proof: delegationID(f.t, o.Event)}
	}
	id, err := f.a.Begin(ctx, o)
	requireDelegation(f.t, err)
	return id
}

func (f *delegationFixture) pinned(occurrence domain.Digest) domain.AutomationSnapshot {
	f.t.Helper()
	ctx := f.t.Context()
	reopened, err := store.OpenReadOnly(ctx, f.database, store.Options{})
	requireDelegation(f.t, err)
	defer func() { requireDelegation(f.t, reopened.Close()) }()
	var pin domain.AutomationSnapshot
	requireDelegation(f.t, reopened.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.PinnedGuidance(ctx, occurrence); err != nil {
			return err
		}
		o, err := tx.AutomationOccurrence(ctx, occurrence)
		if err != nil {
			return err
		}
		pin, err = tx.AutomationSnapshot(ctx, o.Snapshot)
		return err
	}))
	return pin
}
