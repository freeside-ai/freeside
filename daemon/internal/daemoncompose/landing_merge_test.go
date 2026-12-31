package daemoncompose

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type forgePull struct {
	publish.AutomationPull
	title, tree string
	seeded      bool
	parents     []string
	mergedBy    int64
}

func (p forgePull) json(repo map[string]any) map[string]any {
	branch := func(ref string) string { return strings.TrimPrefix(ref, "refs/heads/") }
	labels := []any{}
	for _, name := range p.Labels {
		labels = append(labels, map[string]any{"name": name})
	}
	out := map[string]any{
		"number": p.Number, "node_id": fmt.Sprintf("PR%d", p.Number), "state": "open", "draft": false, "merged": false, "title": p.title,
		"updated_at": p.UpdatedAt, "labels": labels,
		"head": map[string]any{"sha": p.HeadSHA, "ref": branch(p.HeadRef), "repo": repo}, "base": map[string]any{"ref": branch(p.BaseRef), "repo": repo},
	}
	if !p.Open {
		out["state"], out["closed_at"] = "closed", p.UpdatedAt
	}
	if p.MergedAt != nil {
		out["merged"], out["merged_at"], out["merge_commit_sha"], out["merged_by"] = true, p.MergedAt, p.MergeCommit, map[string]any{"id": p.mergedBy}
	}
	return out
}

type mergeForge struct {
	repo       string
	fail       func(...any)
	repository map[string]any
	pulls      map[int]*forgePull
	rules      []any
	status     int
	puts       int
	reads      int
	onRules    func(read int)
	onMerge    func(w http.ResponseWriter, p *forgePull)
	server     *httptest.Server
}

func newMergeForge(t *testing.T, repo string, repositoryID, ownerID int64) *mergeForge {
	t.Helper()
	f := &mergeForge{repo: repo, fail: t.Error, pulls: map[int]*forgePull{}, status: http.StatusOK}
	f.repository = map[string]any{"id": repositoryID, "full_name": repo, "owner": map[string]any{"id": ownerID}, "allow_merge_commit": true, "merge_commit_title": "PR_TITLE", "merge_commit_message": "BLANK"}
	f.require("required", 15368, true)
	return f
}

func (f *mergeForge) require(name string, app int64, strict bool) {
	f.rules = []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"strict_required_status_checks_policy": strict, "required_status_checks": []any{map[string]any{"context": name, "integration_id": app}}}}}
}

func (f *mergeForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			f.fail(err)
		}
	}
	path := strings.TrimPrefix(r.URL.Path, "/repos/"+f.repo)
	if r.Method == http.MethodPut {
		for n, p := range f.pulls {
			if path == fmt.Sprintf("/pulls/%d/merge", n) {
				f.puts++
				body, err := io.ReadAll(r.Body)
				want := fmt.Sprintf(`{"sha":%q,"merge_method":"merge","commit_title":%q,"commit_message":""}`, p.HeadSHA, fmt.Sprintf("%s (#%d)", p.title, n))
				if err != nil || string(body) != want {
					f.fail(fmt.Sprintf("merge request %s, want %s", body, want))
				}
				f.onMerge(w, p)
				return
			}
		}
	}
	if r.Method != http.MethodGet && r.URL.Path != "/graphql" {
		f.fail(fmt.Sprintf("unexpected write %s %s", r.Method, r.URL.Path))
		return
	}
	switch path {
	case "":
		reply(f.repository)
		return
	case "/branches/main/protection/required_status_checks":
		http.NotFound(w, r)
		return
	case "/rules/branches/main":
		f.reads++
		if f.onRules != nil {
			f.onRules(f.reads)
		}
		if f.status != http.StatusOK {
			http.Error(w, "unreadable", f.status)
			return
		}
		reply(f.rules)
		return
	case "/graphql":
		raw, err := io.ReadAll(r.Body)
		if err != nil || strings.Contains(string(raw), "mutation") {
			f.fail(fmt.Sprintf("unexpected query %s", raw))
		}
		for n, p := range f.pulls {
			if strings.Contains(string(raw), fmt.Sprintf(`"number":%d`, n)) {
				reply(f.timeline(p))
				return
			}
		}
	}
	for n, p := range f.pulls {
		if path == fmt.Sprintf("/pulls/%d", n) {
			reply(p.json(f.repository))
			return
		}
		if p.MergeCommit != "" && path == "/git/commits/"+p.MergeCommit {
			var parents []any
			for _, sha := range p.parents {
				parents = append(parents, map[string]any{"sha": sha})
			}
			reply(map[string]any{"sha": p.MergeCommit, "tree": map[string]any{"sha": p.tree}, "parents": parents})
			return
		}
	}
	f.fail(fmt.Sprintf("unexpected read %s", r.URL))
}

func (f *mergeForge) timeline(p *forgePull) any {
	id := fmt.Sprintf("PR%d", p.Number)
	nodes := []any{}
	for _, c := range p.History {
		if p.seeded && c.Kind == domain.ApprovalObserved {
			continue
		}
		node := map[string]any{"id": c.ID, "createdAt": c.At, "actor": map[string]any{"__typename": "User", "login": "actor", "databaseId": c.ActorID}}
		switch c.Kind {
		case domain.ApprovalObserved:
			node["__typename"], node["label"], node["labelable"] = "LabeledEvent", map[string]any{"name": "approved"}, map[string]any{"id": id}
		case domain.HeadChangeObserved:
			node["__typename"], node["pullRequest"], node["beforeCommit"], node["afterCommit"] = "HeadRefForcePushedEvent", map[string]any{"id": id}, map[string]any{"oid": c.Before}, map[string]any{"oid": c.After}
		case domain.WithdrawalObserved, domain.MergeObserved:
			f.fail("unexpected history", c)
		}
		nodes = append(nodes, node)
	}
	state := "CLOSED"
	if p.MergedAt != nil {
		state = "MERGED"
	}
	return map[string]any{"data": map[string]any{"repository": map[string]any{"databaseId": f.repository["id"], "pullRequest": map[string]any{
		"id": id, "headRefOid": p.HeadSHA, "baseRefName": strings.TrimPrefix(p.BaseRef, "refs/heads/"), "headRefName": strings.TrimPrefix(p.HeadRef, "refs/heads/"), "state": state, "updatedAt": p.UpdatedAt,
		"timelineItems": map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes},
	}}}}
}

func (f *mergeForge) bind(t *testing.T, a *AutomationController) {
	t.Helper()
	server := f.server
	if server == nil {
		server = httptest.NewServer(strayrequest.Ignore(f))
		t.Cleanup(server.Close)
	}
	reader := publish.NewAutomationReader(handBackReadToken{}, server.Client(), server.URL)
	merger := publish.NewLandingMerger(handBackReadToken{}, handBackReadToken{}, server.Client(), server.URL)
	a.reader = func() *publish.AutomationReader { return reader }
	a.merger = func(domain.AutomationHolder) *publish.LandingMerger { return merger }
}

type mergeScene struct {
	*delegationFixture
	*mergeForge
	r         ActiveResourceReconciler
	runtime   *landingRuntime
	project   ServedProject
	transport *engine.GitPublicationTransport
	remote    string
	tip       string
	grants    map[int]engine.LandingGrant
	proposed  map[int][]domain.LandingTreeChange
	replays   map[string]publish.LandingReplay
	artifacts reviewInstructionBlobs
	threads   uint64
	role      string
	check     string
}

const mergeBot = 4

func newMergeScene(t *testing.T) *mergeScene {
	t.Helper()
	s := prepareMergeScene(t, newDelegation(t), map[int]string{11: "one", 12: "two"})
	s.run("setup")
	s.run("resume")
	s.connect()
	return s
}

func prepareMergeScene(t *testing.T, f *delegationFixture, branches map[int]string, actions ...domain.AutomationAction) *mergeScene {
	t.Helper()
	ctx := t.Context()
	s := &mergeScene{delegationFixture: f, mergeForge: newMergeForge(t, selectorRepo, 42, 7), role: "write", check: "success", replays: map[string]publish.LandingReplay{}, artifacts: reviewInstructionBlobs{}, grants: map[int]engine.LandingGrant{}, proposed: map[int][]domain.LandingTreeChange{}}
	s.onMerge = s.merged
	work, _ := newRecipeRepo(t)
	dir := t.TempDir()
	git := func(args ...string) string { return runTestGit(t, work, args...) }
	s.remote = filepath.Join(dir, selectorRepo+".git")
	git("init", "--bare", s.remote)
	landingOK(t, os.Mkdir(filepath.Join(work, "src"), 0o700))
	commit := func(path, data string) string {
		landingOK(t, os.WriteFile(filepath.Join(work, "src", path), []byte(data), 0o600))
		git("add", "-A")
		git("commit", "-qm", "Change "+path)
		return git("rev-parse", "HEAD")
	}
	numbers := slices.Sorted(maps.Keys(branches))
	for _, n := range numbers {
		s.tip = commit(branches[n]+".txt", "old\n")
	}
	for _, n := range numbers {
		name := branches[n]
		git("checkout", "-q", "-b", name, s.tip)
		at := s.now.Add(time.Duration(n) * time.Second).Add(-time.Minute)
		s.pulls[n] = &forgePull{title: "Land " + name, AutomationPull: publish.AutomationPull{
			Number: n, Open: true, Approved: true, HeadRepositoryID: 42, HeadSHA: commit(name+".txt", "new\n"), HeadRef: "refs/heads/" + name, BaseRef: "refs/heads/main", UpdatedAt: at, Labels: []string{"approved"},
			History: []publish.AutomationChange{{ID: "approve-" + name, At: at, ActorID: 12, Kind: domain.ApprovalObserved}},
		}}
		git("push", "-q", s.remote, name, name+fmt.Sprintf(":refs/pull/%d/head", n))
	}
	git("push", "-q", s.remote, "main")
	s.transport = landingTransport(t, dir)
	first := s.decision.Grants[0]
	first.Uses, first.Attempts, first.Cost = 100, 100, 100
	s.decision.Grants = nil
	for _, action := range append([]domain.AutomationAction{domain.UpdatePRRef, domain.MergePR}, actions...) {
		first.Action = action
		s.decision.Grants = append(s.decision.Grants, first)
	}
	prepareLandingEnrollment(t, s.delegationFixture)
	for i := range s.decision.Grants[1:] {
		g := &s.decision.Grants[i+1]
		g.Bounds = s.decision.Grants[0].Bounds
		id, err := g.ID()
		landingOK(t, err)
		s.consent.Enrollment.Grants = append(s.consent.Enrollment.Grants, id)
	}
	s.decision.Snapshot.Grants = s.consent.Enrollment.Grants
	probe := &s.decision.Probe
	probe.Permissions["contents"], probe.Lease = "write", true
	probe.Target, probe.TargetOnly, probe.Strict, probe.NoBypass, probe.RaceAccepted = "main", true, true, true, true
	s.publish()
	s.put("evidence/"+contentaddr.Hex(string(first.Bounds.Policy)), `"policy"`)
	landingOK(t, s.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordDefaultBranchRecipe(ctx, domain.DefaultBranchRecipe{RepositoryID: 42, Branch: "main", CommitSHA: s.tip, ObservedAt: s.now, RecipeDigest: verify.RecipeDigest([]byte(testRecipe))})
	}))
	for n, p := range s.pulls {
		s.proposed[n] = s.replay(n).Before
		event := pullEvents(publish.AutomationWatch{Scope: s.decision.Designation.Scope}, p.AutomationPull, s.now)[0]
		event.Approval = &domain.AutomationLabelEvent{ActorID: 12}
		grant := engine.LandingGrant{Event: event, BaseRef: p.BaseRef, HeadRef: p.HeadRef, Head: p.HeadSHA, Permission: "write", Attribution: "individual", RefVersion: 1, Witness: delegationID(t, p.HeadRef), Proposed: s.proposed[n]}
		record := witnessedApproval{Holder: s.decision.Designation, At: event.At, Grant: grant}
		msg, err := json.Marshal(record)
		landingOK(t, err)
		s.put("evidence/"+contentaddr.Hex(string(delegationID(t, record))), approvalSignatures{ed25519.Sign(s.admin, msg), ed25519.Sign(s.machine, msg)})
		s.grants[n] = grant
	}
	s.project = imageServed(s.decision.Designation.Scope.Project, selectorRepo, 42)
	return s
}

func (s *mergeScene) connect() {
	ctx := s.t.Context()
	s.bind(s.t, s.a)
	var profile domain.AutomationTrustProfile
	landingOK(s.t, s.a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.LatestTrustProfile(ctx, selectorRepo)
		return err
	}))
	s.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		tok, err := s.mint(ctx, repo, h, action)
		tok.ExpiresAt = time.Now().Add(time.Hour)
		return tok, err
	}
	s.runtime = &landingRuntime{git: s.transport, configuration: profile.Review.ConfigDigest, recipes: map[domain.Digest]bool{verify.RecipeDigest([]byte(testRecipe)): true}, artifacts: s.artifacts, check: func(_ context.Context, c engine.HostCheck) (int, error) {
		c.Ended(engine.HostCheckCommand{Position: 1, Argv: c.Commands[0].Argv, Outcome: engine.HostCheckExited})
		return 0, nil
	}, review: func(ctx context.Context, id domain.Digest, read engine.ReadJudgmentFacts, _ engine.PublicationCheckout) (exec.ReviewResult, error) {
		facts, err := read(ctx)
		if err != nil {
			return exec.ReviewResult{}, err
		}
		d := delegationID(s.t, facts)
		admission, err := domain.NewReviewAdmission(domain.ReviewAdmission{InvocationID: "review", Role: domain.RoleReviewer, AuthIdentityID: "reviewer", RunnerClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID, AdmittedAt: s.now, Automation: &domain.OccurrenceReview{Occurrence: id, Facts: d, Deadline: s.now.Add(time.Minute)}, AgentBinding: domain.AdmissionAgentBinding{AgentDigest: d, LaunchDigest: d, TreatmentDigest: d, PricingRevision: "revision", LineupRevision: d, EnrollmentID: "reviewer", EnrollmentGeneration: 1, StoreManifestDigest: &d, EffectiveEgress: []string{"example.invalid:443"}, RouteModelID: "review", RequestedEffort: domain.EffortHigh, NativeEffort: "high", SelectionSource: domain.AgentSelectionSourceLineup}})
		return exec.ReviewResult{InvocationID: "review", Admission: admission, ConfigurationDigest: profile.Review.ConfigDigest, InstructionDigest: d, CompletionEvidence: d, BaseSHA: facts.Base, HeadSHA: facts.Review.HeadSHA, Findings: []domain.Finding{}, CompletedAt: s.now}, err
	}}
	s.r = ActiveResourceReconciler{
		Store: s.a.st, Now: s.a.now, automation: s.a, landing: s.runtime,
		landingReader:      func(domain.AutomationHolder) landingReader { return s },
		automationProjects: func() []ServedProject { return []ServedProject{s.project} },
		discoverAutomation: func(context.Context, publish.AutomationWatch) ([]publish.AutomationPull, error) {
			return s.listed(), nil
		},
		Pull: func(_ context.Context, _ string, n int) (publish.PullObservation, error) {
			p := s.pulls[n]
			return publish.PullObservation{Number: n, State: "open", HeadSHA: p.HeadSHA, HeadRef: strings.TrimPrefix(p.HeadRef, "refs/heads/"), BaseRef: "main", BaseRepoID: 42}, nil
		},
		Review: func(context.Context, string, int) (publish.PullReviewObservation, error) {
			return publish.PullReviewObservation{}, nil
		},
		reviewInvalidate: func(string, int) {},
	}
}

func (s *mergeScene) merged(w http.ResponseWriter, p *forgePull) {
	s.land(p, mergeBot)
	_, _ = fmt.Fprint(w, `{"merged":true}`)
}

func (s *mergeScene) land(p *forgePull, actor int64) {
	p.tree = runTestGit(s.t, s.remote, "rev-parse", p.HeadSHA+"^{tree}")
	p.parents = []string{s.tip, p.HeadSHA}
	p.MergeCommit = runTestGit(s.t, s.remote, "commit-tree", p.tree, "-p", s.tip, "-p", p.HeadSHA, "-m", p.title)
	runTestGit(s.t, s.remote, "update-ref", "refs/heads/main", p.MergeCommit)
	s.tip = p.MergeCommit
	p.Open, p.mergedBy, p.MergedAt, p.UpdatedAt = false, actor, new(s.now.UTC()), s.now.UTC()
}

func (s *mergeScene) listed() []publish.AutomationPull {
	var out []publish.AutomationPull
	for _, n := range slices.Sorted(maps.Keys(s.pulls)) {
		p := s.pulls[n]
		if !p.Open {
			out = append(out, publish.AutomationPull{Number: n, UpdatedAt: p.UpdatedAt})
			continue
		}
		pull := p.AutomationPull
		pull.History, pull.Labels = slices.Clone(p.History), slices.Clone(p.Labels)
		out = append(out, pull)
	}
	return out
}

func (s *mergeScene) LandingTarget(context.Context, publish.AutomationWatch) (publish.LandingTarget, error) {
	return publish.LandingTarget{Branch: "main", Tip: s.tip, Policy: delegationID(s.t, "AGENTS"), Permission: "write", HandBack: "needs-rework", Reviewer: "none"}, nil
}

func (s *mergeScene) LandingFacts(_ context.Context, _ publish.AutomationWatch, listed publish.AutomationPull, _ string, _ publish.LandingTarget) (publish.LandingFacts, error) {
	p := s.pulls[listed.Number]
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	granted := p.History[0].At
	head := s.grants[p.Number].Head
	facts := landreadiness.Facts{
		Head: p.HeadSHA, BaseBranch: "main", DefaultBranch: "main", Labels: slices.Clone(p.Labels), ApprovalLabel: "approved", HandBackLabel: "needs-rework", Reviewer: "none", ApproverPermission: "write",
		CreatedAt: at(granted.Add(-time.Hour)), Roles: []landreadiness.Role{{Login: "owner", Permission: s.role}}, OpenThreads: new(s.threads), CompletedReviews: []string{},
		CIRuns: []landreadiness.Run{{CreatedAt: at(granted.Add(-time.Minute)), Head: head}},
	}
	var approver int64
	for _, c := range p.History {
		if c.Kind == domain.ApprovalObserved {
			approver = c.ActorID
		}
		event := landreadiness.Event{Kind: "labeled", At: at(c.At), Actor: "owner", Label: "approved", Commit: "-"}
		if c.Kind == domain.WithdrawalObserved {
			event.Kind = "unlabeled"
		}
		if c.Kind == domain.HeadChangeObserved {
			event = landreadiness.Event{Kind: "head_ref_force_pushed", At: at(c.At), Actor: "app", Label: "-", Commit: c.After}
			facts.CIRuns = append(facts.CIRuns, landreadiness.Run{CreatedAt: at(c.At), Head: c.After})
		}
		facts.Timeline = append(facts.Timeline, event)
	}
	job := publish.CheckJob{ID: 5, RunID: int64(p.Number), RunAttempt: 1, Name: "required", Status: "completed", Conclusion: s.check}
	return publish.LandingFacts{Facts: facts, ActorID: approver, Permission: s.role, Runs: []publish.LandingRun{{ID: int64(p.Number), Workflow: 3, Number: int64(len(p.History)), Attempt: 1, Head: p.HeadSHA, BaseBranch: "main", Jobs: []publish.CheckJob{job}}}}, nil
}

func (s *mergeScene) replay(n int) publish.LandingReplay {
	s.t.Helper()
	key := s.tip + s.pulls[n].HeadSHA
	if out, ok := s.replays[key]; ok {
		return out
	}
	ctx := s.t.Context()
	co, err := s.transport.FetchBase(ctx, selectorRepo, "main", s.tip, filepath.Join(s.t.TempDir(), "checkout"))
	landingOK(s.t, err)
	out, err := s.transport.ReplayLanding(ctx, co, 42, n, s.pulls[n].HeadSHA)
	landingOK(s.t, err)
	s.replays[key] = out
	return out
}

func (s *mergeScene) inventory() engine.LandingInventory {
	open, err := openPullDigest(s.listed())
	landingOK(s.t, err)
	target, err := s.LandingTarget(s.t.Context(), publish.AutomationWatch{})
	landingOK(s.t, err)
	out := engine.LandingInventory{OpenPulls: open, Holder: s.decision.Designation, Target: target, Release: delegationID(s.t, "release"), Grants: map[string]engine.LandingWitness{}, OwnerOrder: []engine.LandingOrder{}}
	for n, g := range s.grants {
		pushes := []domain.AutomationEvent{}
		for _, e := range pullEvents(publish.AutomationWatch{Scope: g.Event.Scope}, s.pulls[n].AutomationPull, s.now) {
			if e.Push != nil {
				pushes = append(pushes, e)
			}
		}
		out.Grants[g.Event.ID] = engine.LandingWitness{Grant: g, Scope: []string{"src/**"}, ThroughVersion: int64(len(pushes) + 1), HistoryComplete: true, Pushes: pushes, StandalonePR: true, PrerequisitesMerged: true, RequiredComplete: true, Required: []engine.LandingCheck{{Workflow: 3, Run: int64(n), Job: 5, Name: "required"}}}
	}
	return out
}

func (s *mergeScene) sign(n int, occurrence domain.Digest) {
	s.t.Helper()
	p := s.pulls[n]
	effects := map[domain.Digest]automationAuthorization{}
	if p.Open && occurrence != "" {
		replay := s.replay(n)
		admit := func(grant domain.AutomationGrantID, e domain.AutomationEffect) {
			payload := delegationID(s.t, e)
			effects[payload] = automationAuthorization{Payload: payload, Grant: grant, PR: n, Head: e.Head, Base: p.BaseRef, Cost: 1, Changes: engine.AutomationChanges{Complete: true, Proposed: s.proposed[n], Integrated: replay.Changes}}
		}
		ids := s.decision.Snapshot.Grants
		if replay.Head != p.HeadSHA {
			admit(ids[0], domain.AutomationEffect{Occurrence: occurrence, Action: domain.UpdatePRRef, Head: p.HeadSHA, Update: &domain.AutomationRefUpdate{Ref: p.HeadRef, NewHead: replay.Head}})
		} else {
			admit(ids[1], domain.AutomationEffect{Occurrence: occurrence, Action: domain.MergePR, Head: p.HeadSHA, Merge: &domain.AutomationMerge{BaseRef: p.BaseRef, Tip: s.tip}})
		}
	}
	s.effects.Store(&effects)
	s.decision.Landing = new(s.inventory())
	s.decision.Expires = s.now.Add(25 * time.Second)
	s.publish()
}

func (s *mergeScene) scan() error {
	s.t.Helper()
	s.now = s.now.Add(2 * time.Second)
	_, err := s.r.reconcileAutomation(s.t.Context(), s.project, s.decision.Designation.Scope)
	return err
}

func (s *mergeScene) begin(n int) domain.Digest {
	s.t.Helper()
	id, err := s.a.Begin(s.t.Context(), s.witness(n, 12))
	landingOK(s.t, err)
	return id
}

func (s *mergeScene) witness(n int, actor int64) domain.AutomationOccurrence {
	s.t.Helper()
	ctx := s.t.Context()
	g := s.grants[n]
	e := g.Event
	e.Approval = &domain.AutomationLabelEvent{ActorID: actor, Head: g.Head}
	g.Event = e
	s.grants[n] = g
	s.pulls[n].seeded = true
	record := witnessedApproval{Holder: s.decision.Designation, At: e.At, Grant: g}
	msg, err := json.Marshal(record)
	landingOK(s.t, err)
	s.put("evidence/"+contentaddr.Hex(string(delegationID(s.t, record))), approvalSignatures{ed25519.Sign(s.admin, msg), ed25519.Sign(s.machine, msg)})
	landingOK(s.t, s.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		progress, err := tx.AutomationProgress(ctx, e.Scope)
		if err != nil {
			return err
		}
		progress.Scope, progress.Cutoff, progress.Through = e.Scope, s.handover.Cutoff.Unix(), s.now.Unix()
		progress.Revision++
		return tx.ObserveAutomation(ctx, e, &progress)
	}))
	return domain.AutomationOccurrence{Event: e, Landing: &domain.LandingArtifact{HeadRef: g.HeadRef, BaseRef: g.BaseRef, Proof: delegationID(s.t, record), Permission: "write", DeclaredScope: []string{"src/**"}}}
}

func (s *mergeScene) attempt(n int, id domain.Digest) (string, error) {
	s.t.Helper()
	ctx := s.t.Context()
	s.now = s.now.Add(2 * time.Second)
	s.reads = 0
	s.sign(n, id)
	g := s.grants[n]
	scope := g.Event.Scope
	watch := publish.AutomationWatch{Repo: selectorRepo, Scope: scope, OwnerID: 7}
	facts, err := s.LandingFacts(ctx, watch, s.pulls[n].AutomationPull, "", publish.LandingTarget{})
	landingOK(s.t, err)
	inventory := s.inventory()
	witness := inventory.Grants[g.Event.ID]
	p := landingPass{watch: watch, pull: s.listed()[slices.IndexFunc(s.listed(), func(p publish.AutomationPull) bool { return p.Number == n })], reader: s, inventory: inventory, facts: facts}
	var revision int64
	landingOK(s.t, s.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		o, err := tx.AutomationOccurrence(ctx, id)
		if err != nil {
			return err
		}
		p.pin, err = tx.AutomationSnapshot(ctx, o.Snapshot)
		if err != nil {
			return err
		}
		p.latest = p.pin
		profile, err := tx.LatestTrustProfile(ctx, selectorRepo)
		if err != nil {
			return err
		}
		control, err := tx.CurrentAutomationControl(ctx, scope)
		if err != nil {
			return err
		}
		revision = control.Revision
		held, err := tx.LandingSelection(ctx, 42)
		if err != nil {
			return err
		}
		advice := delegationID(s.t, "advice")
		p.next = store.LandingSelection{Serial: held.Serial, Occurrence: id, Event: g.Event.ID, PR: n, ApprovedHead: g.Head, Head: s.pulls[n].HeadSHA, Tip: s.tip, GrantEvidence: o.Landing.Proof, Advice: advice}
		p.chosen = &store.LandingProof{Occurrence: o, Request: store.ReadinessRequest{Scope: scope, PR: n, Occurrence: id, Admission: store.ReadinessAdmission{Snapshot: o.Snapshot, Decision: inventory.Release}, Facts: facts.Facts}, Proposed: g.Proposed, GrantEvidence: o.Landing.Proof, Advice: advice, Bounds: s.decision.Grants[0].Bounds, Allowed: witness.Scope, Protected: store.LandingExclusions(profile, engine.AutomationControlPaths), Pushes: witness.Pushes}
		progress, err := tx.AutomationProgress(ctx, scope)
		if err != nil {
			return err
		}
		return tx.SaveLandingSelection(ctx, progress, p.next)
	}))
	p.live, err = s.a.admit(ctx, automationChallenge{Scope: scope, Snapshot: p.chosen.Occurrence.Snapshot, Operation: "landing-select", Revision: revision, Payload: delegationID(s.t, inventory)})
	landingOK(s.t, err)
	err = s.r.refreshLanding(ctx, &p)
	return s.hold(), err
}

func (s *mergeScene) hold() string {
	s.t.Helper()
	var held store.LandingSelection
	landingOK(s.t, s.a.st.Read(s.t.Context(), func(tx *store.ReadTx) error {
		var err error
		held, err = tx.LandingSelection(s.t.Context(), 42)
		return err
	}))
	if len(held.Holds) == 0 {
		return ""
	}
	return held.Holds[0]
}

func (s *mergeScene) restart() {
	s.t.Helper()
	s.reopen()
	s.connect()
	landingOK(s.t, s.a.recoverAtStart(s.t.Context()))
}

func (s *mergeScene) reopen() {
	old := s.a
	s.a = installedAutomation(old.st, StartOptions{Now: old.now})
	s.a.root, s.a.mode, s.a.runningBuild, s.a.session, s.a.transports = old.root, old.mode, old.runningBuild, old.session, old.transports
}

func TestLandingMergeRechecksEveryGuarantee(t *testing.T) {
	t.Parallel()
	s := newMergeScene(t)
	delete(s.pulls, 12)
	delete(s.grants, 12)
	id := s.begin(11)
	p := s.pulls[11]
	head, probe := p.HeadSHA, s.decision.Probe
	tip := s.tip
	other := strings.Repeat("9", 40)
	alterDecision := func(alter func(*automationDecision)) {
		d := s.decision
		alter(&d)
		s.response.Store(&d)
	}
	restore := func() {
		s.require("required", 15368, true)
		s.status, s.onRules, s.tip = http.StatusOK, nil, tip
		s.repository["allow_merge_commit"], s.repository["merge_commit_title"], s.repository["merge_commit_message"] = true, "PR_TITLE", "BLANK"
		s.threads, s.role, s.check, s.decision.Probe = 0, "write", "success", probe
		p.HeadSHA, p.BaseRef, p.title, p.Approved, p.History = head, "refs/heads/main", "Land one", true, p.History[:1]
		if s.run("inspect").Paused {
			s.run("resume")
		}
	}
	for _, c := range []struct {
		name, hold string
		read       int
		change     func()
	}{
		{"no required check", "requires no status check", 0, func() { s.rules = []any{} }},
		{"loose base", "up to date", 0, func() { s.require("required", 15368, false) }},
		{"queue", "merge queue", 0, func() { s.rules = append(s.rules, map[string]any{"type": "merge_queue"}) }},
		{"foreign producer", "no trusted producer", 0, func() { s.require("required", 99, true) }},
		{"unwitnessed check", "no trusted producer", 0, func() { s.require("other", 15368, true) }},
		{"unreadable rules", "live rules readable", 0, func() { s.status = http.StatusForbidden }},
		{"merge commits off", "Allow merge commits", 0, func() { s.repository["allow_merge_commit"] = false }},
		{"merge body", "blank body", 0, func() { s.repository["merge_commit_message"] = "PR_BODY" }},
		{"title", "one-line title", 0, func() { p.title = "two\nlines" }},
		{"target", "exact base", 0, func() { s.decision.Probe.TargetOnly = false }},
		{"bypass", "without bypass", 0, func() { s.decision.Probe.NoBypass = false }},
		{"race", "acceptance of the race", 0, func() { s.decision.Probe.RaceAccepted = false }},
		{"head", "Refresh", 1, func() { p.HeadSHA = other }},
		{"tip", "Refresh", 1, func() { s.tip = other }},
		{"withdrawal", "Refresh", 1, func() { p.Approved = false }},
		{"new approval", "Refresh", 1, func() {
			p.History = append(p.History, publish.AutomationChange{ID: "again", At: s.now, ActorID: 12, Kind: domain.ApprovalObserved})
		}},
		{"permission", "Refresh", 1, func() { s.role = "read" }},
		{"thread", "Refresh", 1, func() { s.threads = 1 }},
		{"check", "Refresh", 1, func() { s.check = "failure" }},
		{"late retarget", "Refresh the pull request", 2, func() { p.BaseRef = "refs/heads/release" }},
		{"late head", "Refresh the pull request", 2, func() { p.HeadSHA = other }},
		{"late rule", "up to date", 2, func() { s.require("required", 15368, false) }},
		{"late setting", "Allow merge commits", 2, func() { s.repository["allow_merge_commit"] = false }},
		{"late title", "current signed authority", 2, func() { p.title = "Another title" }},
		{"late fence", "current signed authority", 2, func() { alterDecision(func(d *automationDecision) { d.Fence++ }) }},
		{"late exclusion", "current signed authority", 2, func() { alterDecision(func(d *automationDecision) { d.Exclusive = false }) }},
		{"late race", "acceptance of the race", 2, func() { alterDecision(func(d *automationDecision) { d.Probe.RaceAccepted = false }) }},
		{"late pause", "current signed authority", 2, func() { s.run("pause") }},
	} {
		if c.read == 0 {
			c.change()
		} else {
			s.onRules = func(read int) {
				if read == c.read {
					c.change()
				}
			}
		}
		hold, err := s.attempt(11, id)
		if err == nil || s.puts != 0 || c.name != "late pause" && (!strings.HasPrefix(hold, "PR #11: ") || !strings.Contains(hold, c.hold)) {
			t.Fatalf("%s: %d requests, hold %q, error %v", c.name, s.puts, hold, err)
		}
		if v := s.run("inspect"); v.Uncertain != 0 {
			t.Fatal(c.name, "left an unknown outcome")
		}
		restore()
	}
	s.onRules = func(read int) {
		if read == 2 {
			s.run("revoke")
		}
	}
	if _, err := s.attempt(11, id); err == nil || s.puts != 0 {
		t.Fatal("merged after revocation", err)
	}
}

func TestLandingMergeSettlesOnlyByReading(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"paused", "revoked", "another merger", "wrong tree"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s := newMergeScene(t)
			delete(s.pulls, 12)
			delete(s.grants, 12)
			id := s.begin(11)
			p := s.pulls[11]
			var refused domain.Digest
			s.onMerge = func(w http.ResponseWriter, _ *forgePull) { http.Error(w, "refused", http.StatusMethodNotAllowed) }
			if hold, err := s.attempt(11, id); !errors.Is(err, publish.ErrLandingMergeRefused) || !strings.Contains(hold, "GitHub refused the merge") {
				t.Fatal("refusal", hold, err)
			}
			landingOK(t, s.a.st.Read(ctx, func(tx *store.ReadTx) error {
				backlog, err := s.a.automationBacklog(ctx, tx, s.decision.Designation.Scope)
				if err != nil {
					return err
				}
				pass := landingPass{snap: automationSnapshot{selection: store.LandingSelection{Occurrence: id}}}
				if len(backlog.unfinished) != 1 || !canRetryLanding(ctx, tx, &pass, backlog) {
					t.Fatal("a refused merge cannot be retried", backlog)
				}
				work, err := tx.UnfinishedAutomation(ctx, id)
				if err != nil {
					return err
				}
				refused, err = work[0].Effect.Key()
				return err
			}))
			if err := s.a.Dispatch(ctx, refused); !errors.Is(err, domain.ErrAutomationDenied) || s.puts != 1 {
				t.Fatal("the generic dispatcher accepted a merge", s.puts, err)
			}
			s.now = s.now.Add(-2 * time.Second)
			if hold, err := s.attempt(11, id); err == nil || s.puts != 1 || !strings.Contains(hold, "retries after") {
				t.Fatal("ignored the backoff", s.puts, hold, err)
			}
			s.onMerge = func(w http.ResponseWriter, _ *forgePull) { http.Error(w, "lost", http.StatusBadGateway) }
			if hold, err := s.attempt(11, id); err == nil || s.puts != 2 || !strings.Contains(hold, "no confirmed result") {
				t.Fatal("unknown outcome", s.puts, hold, err)
			}
			unknown := func() {
				t.Helper()
				s.restart()
				s.now = s.now.Add(10 * time.Second)
				if _, err := s.attempt(11, id); err == nil || !strings.Contains(err.Error(), "result unknown") || s.puts != 2 {
					t.Fatal("sent a second request for an unknown outcome", s.puts, err)
				}
				watch := publish.AutomationWatch{Repo: selectorRepo, Scope: s.decision.Designation.Scope, OwnerID: 7}
				if hold, err := s.r.confirmMerges(ctx, watch, automationSnapshot{}, s.listed()); err == nil || s.puts != 2 || !strings.Contains(hold, "no confirmed result") {
					t.Fatal("settled an open pull request", s.puts, hold, err)
				}
				if v := s.run("drain"); v.Uncertain != 1 || !strings.Contains(strings.Join(v.Holds, " "), "PR #11: Merge attempt") {
					t.Fatal("drained an unknown merge", v)
				}
				if _, err := s.a.Run(ctx, s.command("resume")); err == nil {
					t.Fatal("resumed over an unknown merge")
				}
			}
			unknown()
			var pending []pendingMerge
			landingOK(t, s.a.st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				pending, err = s.a.scopeMerges(ctx, tx, s.decision.Designation.Scope)
				return err
			}))
			absence := delegationID(t, "still open")
			receipt := domain.AutomationReceipt{Attempt: pending[0].attempt, Payload: pending[0].Intent.Payload, Absence: &absence, Observed: s.now}
			body, err := json.Marshal(receipt)
			landingOK(t, err)
			s.put("receipts/"+contentaddr.Hex(string(receipt.Attempt)), observedAutomation{Receipt: receipt, Signature: ed25519.Sign(s.admin, body)})
			if v := s.run("drain"); v.Uncertain != 0 {
				t.Fatal("ignored signed evidence", v)
			}
			s.sign(11, id)
			s.run("resume")
			s.onMerge = func(_ http.ResponseWriter, p *forgePull) {
				actor := int64(mergeBot)
				if end == "another merger" {
					actor = 12
				}
				s.land(p, actor)
				if end == "wrong tree" {
					p.tree = strings.Repeat("9", 40)
				}
				panic(http.ErrAbortHandler)
			}
			if _, err := s.attempt(11, id); err == nil || s.puts != 3 || p.Open {
				t.Fatal("lost reply", s.puts, err)
			}
			s.restart()
			switch end {
			case "paused":
				s.run("pause")
			case "revoked":
				s.run("revoke")
			}
			if v := s.run("inspect"); v.Uncertain != 1 {
				t.Fatal("the reply alone settled the merge", v)
			}
			s.sign(11, "")
			err = s.scan()
			v := s.run("inspect")
			var settled *domain.AutomationReceipt
			var merge *domain.LandingMerge
			landingOK(t, s.a.st.Read(ctx, func(tx *store.ReadTx) error {
				attempts, err := tx.AutomationAttempts(ctx, pending[0].Intent.Obligation)
				if err != nil {
					return err
				}
				settled = attempts[len(attempts)-1].Receipt
				found, err := tx.LandingMerge(ctx, 42, 11)
				if err == nil {
					merge = &found
				} else if errors.Is(err, store.ErrNotFound) {
					err = nil
				}
				return err
			}))
			switch end {
			case "wrong tree":
				if err == nil || v.Uncertain != 1 || settled != nil || merge != nil {
					t.Fatal("adopted a merge of another tree", v, settled, merge, err)
				}
			case "another merger":
				if err != nil || v.Uncertain != 0 || v.Unfinished != 0 || settled == nil || settled.Landing != nil || merge != nil {
					t.Fatal("claimed another merger's work", v, settled, merge, err)
				}
			default:
				if err != nil || v.Uncertain != 0 || v.Unfinished != 0 || settled == nil || settled.Landing == nil || merge == nil || merge.Pull.MergeCommitSHA != p.MergeCommit {
					t.Fatal("did not adopt the merge", v, settled, merge, err)
				}
			}
			if s.puts != 3 {
				t.Fatal("extra merge requests", s.puts)
			}
		})
	}
}

func TestLandingMergeSendsOnceForDuplicateActors(t *testing.T) {
	t.Parallel()
	s := newMergeScene(t)
	delete(s.pulls, 12)
	delete(s.grants, 12)
	id := s.begin(11)
	s.onMerge = func(w http.ResponseWriter, p *forgePull) {
		original, reconciler, landing := s.a, s.r, s.runtime
		s.restart()
		if _, err := s.attempt(11, id); err == nil || !strings.Contains(err.Error(), "result unknown") {
			t.Error("a second controller merged", err)
		}
		s.a, s.r, s.runtime = original, reconciler, landing
		if s.puts > 1 {
			t.Error("a second controller sent a request")
			return
		}
		s.merged(w, p)
	}
	_, _ = s.attempt(11, id)
	s.sign(11, "")
	landingOK(t, s.scan())
	if v := s.run("inspect"); s.puts != 1 || v.Uncertain != 0 || v.Unfinished != 0 {
		t.Fatal(s.puts, v)
	}
}

func TestLandingMergeQueue(t *testing.T) {
	t.Parallel()
	s := newMergeScene(t)
	facts, err := s.LandingFacts(t.Context(), publish.AutomationWatch{}, s.pulls[11].AutomationPull, "", publish.LandingTarget{})
	landingOK(t, err)
	probe, err := facts.Facts.Encode([]string{})
	landingOK(t, err)
	if _, err := probe.Evaluate(t.Context()); err != nil {
		if runtime.GOOS == "darwin" && os.Getenv("DAEMON_TEST_SANDBOX") == "0" {
			t.Fatal(err)
		}
		t.Skip("this host cannot run the readiness evaluator")
	}
	pass := func(n int) error {
		t.Helper()
		v := s.run("inspect")
		if v.Landing.PR != n {
			s.sign(n, "")
			landing := s.r.landing
			s.r.landing = nil
			err := s.scan()
			s.r.landing = landing
			if err != nil {
				return err
			}
			v = s.run("inspect")
		}
		if v.Landing.PR != n {
			return fmt.Errorf("selected PR %d: %v", v.Landing.PR, v.Landing.Holds)
		}
		s.sign(n, v.Landing.Occurrence)
		return s.scan()
	}
	s.onMerge = func(w http.ResponseWriter, _ *forgePull) { http.Error(w, "lost", http.StatusBadGateway) }
	if err := pass(11); err == nil || s.puts != 1 {
		t.Fatal("lost reply", s.puts, err)
	}
	for range 2 {
		s.restart()
		if err := pass(11); err == nil || s.puts != 1 || !strings.Contains(s.hold(), "no confirmed result") {
			t.Fatal("moved past an unknown merge", s.puts, s.hold(), err)
		}
	}
	s.land(s.pulls[11], mergeBot)
	s.onMerge = s.merged
	if v := s.run("inspect"); v.Uncertain != 1 || v.Landing.PR != 11 {
		t.Fatal("selected before confirming the merge", v)
	}
	before := s.pulls[12].HeadSHA
	landingOK(t, pass(12))
	second := s.pulls[12]
	if v := s.run("inspect"); v.Landing.PR != 12 || v.Landing.Tip != s.tip || s.puts != 1 {
		t.Fatal("second selection", v, s.puts)
	}
	second.HeadSHA = runTestGit(t, s.remote, "rev-parse", "two")
	if second.HeadSHA == before || runTestGit(t, s.remote, "rev-parse", "two^") != s.tip {
		t.Fatal("merged without a refresh onto the new tip")
	}
	runTestGit(t, s.remote, "update-ref", "refs/pull/12/head", second.HeadSHA)
	s.now = s.now.Add(time.Second)
	second.UpdatedAt = s.now
	second.History = append(second.History, publish.AutomationChange{ID: "push", At: s.now, ActorID: mergeBot, Kind: domain.HeadChangeObserved, Before: before, After: second.HeadSHA})
	landingOK(t, pass(12))
	if s.puts != 2 || second.Open {
		t.Fatal("second merge", s.puts, s.hold())
	}
	s.sign(12, "")
	landingOK(t, s.scan())
	if v := s.run("inspect"); v.Uncertain != 0 || v.Unfinished != 0 || v.Landing.Occurrence != "" || s.puts != 2 {
		t.Fatal("unsettled queue", v)
	}
}
