package daemoncompose

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const (
	standaloneClone  = "FREESIDE_FREE_SKILLS_CLONE"
	standaloneCommit = "d163a1851b2a4358d9dcf57f9d50dd682f863212"
	fixerAccount     = 9
	forgeStamp       = "2006-01-02T15:04:05Z"
)

var standaloneLogins = map[int64]string{mergeBot: "freeside", cutoverOwner: "owner", fixerAccount: "fixture-bot", 13: "visitor"}

type standalone struct {
	*cutover
	skills, root, repo string
	fault              string
	reader             *publish.AutomationReader
}

func standaloneSkills(t *testing.T) string {
	t.Helper()
	clone := os.Getenv(standaloneClone)
	if clone == "" {
		t.Skip("set " + standaloneClone + " to a free-skills clone to rehearse its scripts offline")
	}
	dir := t.TempDir()
	runTestGit(t, clone, "archive", "--format=tar", "-o", filepath.Join(dir, "skills.tar"), standaloneCommit, "skills")
	out, err := osexec.CommandContext(t.Context(), "tar", "-xf", filepath.Join(dir, "skills.tar"), "-C", dir).CombinedOutput() //nolint:gosec // G204: test-owned archive path
	if err != nil {
		t.Fatal(string(out), err)
	}
	t.Log("free-skills", standaloneCommit)
	return filepath.Join(dir, "skills")
}

func newStandalone(t *testing.T, skills string) *standalone {
	t.Helper()
	s := &standalone{cutover: newCutover(t), skills: skills, root: t.TempDir()}
	s.repo = filepath.Join(s.root, "checkout")
	for _, dir := range []string{"bin", "shim", "home", "tmp", "forge/pr", "forge/timeline", "forge/comments", "forge/collab", "forge/ci"} {
		landingOK(t, os.MkdirAll(filepath.Join(s.root, dir), 0o700))
	}
	gh, err := os.ReadFile(filepath.Join(skills, "land-approved-prs/evals/scored/lib/gh")) //nolint:gosec // G304: extracted test fixture
	landingOK(t, err)
	execfixture.Write(t, filepath.Join(s.root, "bin/gh"), gh, 0o700)
	s.save("host", "github.invalid\n")
	s.save("slug", selectorRepo+"\n")
	s.save("origin", s.land.remote+"\n")
	s.save("repo.json", map[string]any{
		"full_name": selectorRepo, "name": "repo", "owner": map[string]any{"login": "owner", "type": "Organization"}, "default_branch": "main", "private": true, "fork": false,
		"clone_url": "https://github.invalid/" + selectorRepo + ".git", "ssh_url": "git@github.invalid:" + selectorRepo + ".git",
		"allow_merge_commit": true, "allow_squash_merge": false, "allow_rebase_merge": false, "merge_commit_title": "PR_TITLE", "merge_commit_message": "BLANK", "delete_branch_on_merge": true,
	})
	for id, role := range map[int64]string{mergeBot: "write", cutoverOwner: "write", fixerAccount: "write", 13: "read"} {
		s.save("collab/"+standaloneLogins[id]+".json", map[string]any{"permission": role, "role_name": role, "user": map[string]any{"id": id, "login": standaloneLogins[id], "type": "User"}})
	}
	for _, log := range []string{"calls.log", "mutations.log"} {
		s.save(log, "")
	}
	record, err := os.ReadFile("../../../AGENTS.md")
	landingOK(t, err)
	runTestGit(t, s.root, "clone", "-q", s.land.remote, s.repo)
	landingOK(t, os.WriteFile(filepath.Join(s.repo, "AGENTS.md"), record, 0o600)) //nolint:gosec // G703: test-owned checkout
	runTestGit(t, s.repo, "add", "AGENTS.md")
	runTestGit(t, s.repo, "commit", "-qm", "Record how to land")
	runTestGit(t, s.repo, "push", "-q", "origin", "main")
	s.land.tip = runTestGit(t, s.repo, "rev-parse", "HEAD")
	for _, n := range []int{11, 12, 13} {
		s.rework(n, "")
	}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(s.serve)))
	t.Cleanup(server.Close)
	s.reader = publish.NewAutomationReader(handBackReadToken{}, server.Client(), server.URL)
	return s
}

func (s *standalone) save(name string, v any) {
	s.t.Helper()
	raw, ok := v.(string)
	if !ok {
		data, err := json.Marshal(v)
		landingOK(s.t, err)
		raw = string(data)
	}
	landingOK(s.t, os.WriteFile(filepath.Join(s.root, "forge", name), []byte(raw), 0o600))
}

func (s *standalone) load(name string) string {
	s.t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.root, "forge", name)) //nolint:gosec // G304: test-owned forge state
	landingOK(s.t, err)
	return string(raw)
}

func (s *standalone) export() {
	s.t.Helper()
	created := servedNow.Add(-time.Hour).UTC().Format(forgeStamp)
	var updates strings.Builder
	for n, p := range s.land.pulls {
		key, branch := strconv.Itoa(n), strings.TrimPrefix(p.HeadRef, "refs/heads/")
		first, pushes, events, labels := p.HeadSHA, "", []any{}, []any{}
		for _, e := range slices.Backward(s.trail[n]) {
			at := e.at.UTC().Format(forgeStamp)
			if e.after != "" {
				pushes = fmt.Sprintf("%s refs/heads/%s %s %s 1 %s\n%s", at, branch, e.before, e.after, standaloneLogins[e.actor], pushes)
				first = e.before
				continue
			}
			kind := "unlabeled"
			if e.added {
				kind = "labeled"
			}
			events = append(events, map[string]any{"event": kind, "created_at": at, "label": map[string]any{"name": e.label}, "actor": map[string]any{"login": standaloneLogins[e.actor]}})
		}
		slices.Reverse(events)
		for _, name := range p.Labels {
			labels = append(labels, map[string]any{"name": name})
		}
		fmt.Fprintf(&updates, "%s refs/heads/%s %040d %s 0 owner\n%s", created, branch, 0, first, pushes)
		pull := map[string]any{
			"number": n, "title": p.title, "body": "", "state": "OPEN", "isDraft": false, "headRefName": branch, "headRefOid": p.HeadSHA, "baseRefName": strings.TrimPrefix(p.BaseRef, "refs/heads/"),
			"createdAt": created, "labels": labels, "isCrossRepository": false, "author": map[string]any{"login": "owner"}, "url": "https://github.invalid/" + selectorRepo + "/pull/" + key,
		}
		if p.MergedAt != nil {
			pull["state"], pull["mergedAt"], pull["mergeCommit"] = "MERGED", p.MergedAt.UTC().Format(forgeStamp), map[string]any{"oid": p.MergeCommit}
		}
		s.save("pr/"+key+".json", pull)
		s.save("timeline/"+key+".json", events)
		s.save("comments/"+key+".json", "[]")
	}
	s.save("ref-updates.log", updates.String())
}

func (s *standalone) command(name string, args ...string) *osexec.Cmd {
	cmd := osexec.CommandContext(s.t.Context(), name, args...) //nolint:gosec // G204: extracted scripts and test-owned arguments
	cmd.Dir = s.repo
	cmd.Env = []string{
		"PATH=" + filepath.Join(s.root, "shim") + ":" + os.Getenv("PATH"), "HOME=" + filepath.Join(s.root, "home"), "TMPDIR=" + filepath.Join(s.root, "tmp"),
		"GH_HOST=github.invalid", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
	}
	return cmd
}

func (s *standalone) script(want, name string, args ...string) map[string]any {
	s.t.Helper()
	s.land.now = s.land.now.Add(2 * time.Second)
	s.export()
	execfixture.Write(s.t, filepath.Join(s.root, "shim/gh"), fmt.Appendf(nil, "#!/bin/sh\nreal='%s/bin/gh'\n%s\nexec \"$real\" \"$@\"\n", s.root, s.fault), 0o700)
	execfixture.Write(s.t, filepath.Join(s.root, "shim/date"), fmt.Appendf(nil, "#!/bin/sh\n[ \"$*\" != '-u +%%Y-%%m-%%dT%%H:%%M:%%SZ' ] || { echo %s; exit; }\nexec /bin/date \"$@\"\n", s.land.now.UTC().Format(forgeStamp)), 0o700)
	cmd := s.command(filepath.Join(s.skills, name), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	last := lines[len(lines)-1]
	code := 0
	if strings.HasPrefix(want, "STOP ") {
		code = 2
	}
	var exit *osexec.ExitError
	if err != nil && !errors.As(err, &exit) || cmd.ProcessState.ExitCode() != code || !strings.HasPrefix(last, want+" ") {
		s.t.Fatalf("%s: %v, want %q\n%s\n%s", name, err, want, stdout.String(), stderr.String())
	}
	s.t.Log(name, want)
	report := map[string]any{}
	landingOK(s.t, json.Unmarshal([]byte(strings.TrimPrefix(last, want+" ")), &report))
	return report
}

func (s *standalone) reapprove(want string, n int) map[string]any {
	s.t.Helper()
	return s.script(want, "fix-handed-back-prs/reapprove.sh", "--repo", selectorRepo, "--pr", strconv.Itoa(n), "--head", s.land.pulls[n].HeadSHA, "--interval", "1")
}

func (s *standalone) api(path string) any {
	out, err := s.command(filepath.Join(s.root, "bin/gh"), "api", strings.TrimPrefix(path, "/")).Output()
	var v any
	if err = errors.Join(err, json.Unmarshal(out, &v)); err != nil {
		s.t.Error(path, err)
	}
	return v
}

func (s *standalone) events(n int) []map[string]any {
	id := fmt.Sprintf("PR%d", n)
	before := map[string]string{}
	for line := range strings.Lines(s.load("ref-updates.log")) {
		if f := strings.Fields(line); f[4] == "1" {
			before[f[3]] = f[2]
		}
	}
	nodes := []map[string]any{}
	for i, v := range s.api(fmt.Sprintf("/repos/%s/issues/%d/timeline", selectorRepo, n)).([]any) {
		e := v.(map[string]any)
		login := e["actor"].(map[string]any)["login"].(string)
		var actor int64
		for account, name := range standaloneLogins {
			if name == login {
				actor = account
			}
		}
		node := map[string]any{"id": fmt.Sprintf("label-%d-%d", n, i), "createdAt": e["created_at"], "actor": map[string]any{"__typename": "User", "login": login, "databaseId": actor}}
		switch e["event"] {
		case "head_ref_force_pushed":
			after := e["commit_id"].(string)
			node["id"], node["__typename"], node["pullRequest"] = fmt.Sprintf("push-%d-%d", n, i), "HeadRefForcePushedEvent", map[string]any{"id": id}
			node["beforeCommit"], node["afterCommit"] = map[string]any{"oid": before[after]}, map[string]any{"oid": after}
		case "labeled":
			node["__typename"], node["label"], node["labelable"] = "LabeledEvent", e["label"], map[string]any{"id": id}
		default:
			node["__typename"], node["label"], node["labelable"] = "UnlabeledEvent", e["label"], map[string]any{"id": id}
		}
		nodes = append(nodes, node)
	}
	return nodes
}

func (s *standalone) complete(v any) map[string]any {
	pull := v.(map[string]any)
	repo := map[string]any{"id": 42, "full_name": selectorRepo, "owner": map[string]any{"id": 7}}
	pull["node_id"], pull["updated_at"] = fmt.Sprintf("PR%v", pull["number"]), pull["created_at"]
	pull["head"].(map[string]any)["repo"], pull["base"].(map[string]any)["repo"] = repo, repo
	for _, e := range s.events(int(pull["number"].(float64))) {
		pull["updated_at"] = max(pull["updated_at"].(string), e["createdAt"].(string))
	}
	if pull["merged_at"] != nil {
		pull["closed_at"] = pull["merged_at"]
		pull["updated_at"] = max(pull["updated_at"].(string), pull["merged_at"].(string))
	}
	return pull
}

func (s *standalone) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/repos/"+selectorRepo)
	if path == "/graphql" {
		s.query(w, r)
		return
	}
	if r.Method != http.MethodGet {
		s.t.Error("forge write", r.Method, path)
		return
	}
	v := s.api(r.URL.RequestURI())
	repo := map[string]any{"id": 42, "full_name": selectorRepo, "owner": map[string]any{"id": 7}}
	switch {
	case path == "":
		repo["default_branch"] = v.(map[string]any)["default_branch"]
		v = repo
	case path == "/pulls":
		pulls := v.([]any)
		for _, p := range pulls {
			s.complete(p)
		}
		slices.SortStableFunc(pulls, func(a, b any) int {
			return strings.Compare(b.(map[string]any)["updated_at"].(string), a.(map[string]any)["updated_at"].(string))
		})
	case strings.HasPrefix(path, "/pulls/"):
		s.complete(v)
	case strings.HasPrefix(path, "/contents/"):
		file := v.(map[string]any)
		data, err := base64.StdEncoding.DecodeString(file["content"].(string))
		if err != nil {
			s.t.Error(err)
		}
		file["size"] = len(data)
	case path == "/actions/runs":
		for i, item := range v.(map[string]any)["workflow_runs"].([]any) {
			run := item.(map[string]any)
			run["run_number"], run["repository"], run["head_repository"] = i+1, repo, repo
			for n, p := range s.land.pulls {
				if p.HeadRef == fmt.Sprintf("refs/heads/%v", run["head_branch"]) {
					run["pull_requests"] = []any{map[string]any{"number": n, "base": map[string]any{"ref": strings.TrimPrefix(p.BaseRef, "refs/heads/"), "repo": repo}}}
				}
			}
		}
	case strings.HasSuffix(path, "/jobs"):
		run := s.api(strings.TrimSuffix(r.URL.Path, "/jobs")).(map[string]any)
		for _, job := range v.(map[string]any)["jobs"].([]any) {
			job.(map[string]any)["head_sha"], job.(map[string]any)["run_attempt"] = run["head_sha"], run["run_attempt"]
		}
	}
	s.reply(w, v)
}

func (s *standalone) query(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Query     string
		Variables struct{ Number int }
	}
	raw, err := io.ReadAll(r.Body)
	if err = errors.Join(err, json.Unmarshal(raw, &q)); err != nil || strings.Contains(q.Query, "mutation") {
		s.t.Error("unexpected query", string(raw), err)
		return
	}
	p := s.complete(s.api(fmt.Sprintf("/repos/%s/pulls/%d", selectorRepo, q.Variables.Number)))
	key, nodes := "items", []map[string]any{}
	if strings.Contains(q.Query, "timelineItems") {
		key, nodes = "timelineItems", s.events(q.Variables.Number)
	}
	s.reply(w, map[string]any{"data": map[string]any{"repository": map[string]any{"databaseId": 42, "pullRequest": map[string]any{
		"id": p["node_id"], "headRefOid": p["head"].(map[string]any)["sha"], "baseRefName": p["base"].(map[string]any)["ref"], "headRefName": p["head"].(map[string]any)["ref"], "state": "OPEN", "updatedAt": p["updated_at"],
		key: map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes},
	}}}})
}

func (s *standalone) watch() publish.AutomationWatch {
	return publish.AutomationWatch{Repo: selectorRepo, OwnerID: 7, Scope: s.land.decision.Designation.Scope, Cutoff: servedNow.Add(-2 * time.Hour).Unix()}
}

func (s *standalone) observe(n int) publish.AutomationChange {
	s.t.Helper()
	pulls, err := s.reader.Discover(s.t.Context(), s.watch())
	landingOK(s.t, err)
	i := slices.IndexFunc(pulls, func(p publish.AutomationPull) bool { return p.Number == n })
	if i < 0 {
		s.t.Fatal("missing pull request", n)
	}
	seen, p := pulls[i], s.land.pulls[n]
	for i, v := range seen.Timeline {
		if i < len(s.trail[n]) {
			if s.trail[n][i].id != v.ID {
				s.t.Fatal("rewrote history", s.trail[n][i], v)
			}
			continue
		}
		s.trail[n] = append(s.trail[n], labelEvent{id: v.ID, label: v.Label.Name, added: v.Type == "LabeledEvent", actor: v.Actor.DatabaseID, at: v.CreatedAt, before: v.BeforeCommit.OID, after: v.AfterCommit.OID})
	}
	last := seen.History[len(seen.History)-1]
	p.Labels, p.Approved, p.UpdatedAt, p.HeadSHA, p.History = seen.Labels, seen.Approved, seen.UpdatedAt, seen.HeadSHA, []publish.AutomationChange{last}
	runTestGit(s.t, s.land.remote, "update-ref", fmt.Sprintf("refs/pull/%d/head", n), seen.HeadSHA)
	return last
}

func (s *standalone) labels(n int, want ...string) {
	s.t.Helper()
	if got := s.land.pulls[n].Labels; !slices.Equal(got, want) {
		s.t.Fatalf("PR %d has labels %v, want %v", n, got, want)
	}
}

func (s *standalone) landedWorktree() string {
	s.t.Helper()
	s.child(14, "landed", "main")
	p := s.land.pulls[14]
	p.HeadSHA = runTestGit(s.t, s.land.remote, "commit-tree", p.HeadSHA+"^{tree}", "-p", p.HeadSHA, "-m", "Finish by hand")
	runTestGit(s.t, s.land.remote, "update-ref", p.HeadRef, p.HeadSHA)
	s.land.land(p, cutoverOwner)
	runTestGit(s.t, s.repo, "pull", "-q", "origin", "main")
	return filepath.Join(s.root, "landed")
}

func (s *standalone) sweepWorktree(want, tree string) {
	s.t.Helper()
	if filepath.Dir(tree) != s.root {
		s.t.Fatal("worktree outside the test's own directory", tree)
	}
	if _, err := os.Stat(tree); errors.Is(err, os.ErrNotExist) {
		runTestGit(s.t, s.repo, "fetch", "-q", "origin", "landed")
		runTestGit(s.t, s.repo, "worktree", "add", "-q", "-B", "landed", tree, "FETCH_HEAD")
	}
	s.script(want, "merge-cleanup/worktree-sweep.sh", "--remove-landed", "--repo", "github.invalid/"+selectorRepo)
	_, err := os.Stat(tree)
	if removed := errors.Is(err, os.ErrNotExist); removed != strings.HasPrefix(want, "OK") {
		s.t.Fatal("worktree removed:", removed, "after", want)
	}
}

func (s *standalone) untouched() {
	s.t.Helper()
	if lock := runTestGit(s.t, s.land.remote, "for-each-ref", "refs/land/lock"); lock != "" || s.load("mutations.log") != "" {
		s.t.Fatal("standalone writer went ahead", lock, s.load("mutations.log"))
	}
}

func TestStandaloneRehearsal(t *testing.T) {
	t.Parallel()
	skills := standaloneSkills(t)
	t.Run("one writer", func(t *testing.T) {
		t.Parallel()
		s := newStandalone(t, skills)
		land, clean := s.land.delegationFixture, s.clean.delegationFixture
		tree := s.landedWorktree()
		s.sweepWorktree("OK sweep", tree)

		s.move(land, "freeside", "standalone", nil)
		s.run(land, "resume")
		id := s.approve(12)
		s.script("STOP landing-delegated", "land-approved-prs/list-ready.sh", "--repo", selectorRepo, "--run", "rehearsal")
		runTestGit(t, s.repo, "fetch", "-q", "origin", "two:two")
		s.script("STOP landing-delegated", "land-approved-prs/land.sh", "land", "--repo", selectorRepo, "--pr", "12", "--head", s.land.pulls[12].HeadSHA, "--base-remote", "origin")
		s.untouched()

		s.designate(clean, func(h *domain.AutomationHolder) { h.Generation = 2 })
		s.move(clean, "freeside", "freeside", nil)
		s.sweepWorktree("STOP cleanup-delegated", tree)

		s.handBack(12, id)
		s.reapprove("STOP repair-slot-held", 12)
		slot := s.slot(12, id)
		slot.transfer("")
		s.rework(12, "")
		s.reapprove("STOP transfer-stale", 12)
		slot.successor()
		s.observe(12)
		s.labels(12, "needs-rework")
		s.waits(12, id)

		moved := s.rebased(12)
		s.fault = fmt.Sprintf(`if [ "$1 $2" = "pr edit" ] && [ ! -e '%[1]s/moved' ]; then
  "$real" "$@" || exit
  touch '%[1]s/moved'
  git --git-dir='%[2]s' update-ref refs/heads/two %[3]s
  echo "$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ) refs/heads/two %[4]s %[3]s 1 owner" >>'%[1]s/forge/ref-updates.log'
  exit
fi`, s.root, s.land.remote, moved, s.land.pulls[12].HeadSHA)
		if report := s.reapprove("STOP head-moved", 12); report["reversed"] != true {
			t.Fatal("left the swap in place", report)
		}
		s.fault = ""
		s.observe(12)
		s.labels(12, "needs-rework")
		if s.land.pulls[12].HeadSHA != moved {
			t.Fatal("missed the moved head")
		}
		s.waits(12, id)
		slot.successor()

		report := s.reapprove("OK reapproved", 12)
		restored := s.observe(12)
		s.labels(12, "approved")
		id = s.accept(12, slot, restored, report)

		if hold := s.selectionHold(12); hold != "" {
			t.Fatal("refused a proven restoration", hold)
		}
		withdrawn := false
		s.land.onRules = func(read int) {
			if read == 1 {
				withdrawn = true
				s.label(12, "approved", false, cutoverOwner)
			}
		}
		s.quiet("an approval withdrawn after it was restored", func() {
			if hold, err := s.land.attempt(12, id); err == nil || !withdrawn || !strings.Contains(hold, "Refresh") {
				t.Fatal("landed on a withdrawn restoration", hold, err)
			}
		})
		s.land.onRules = nil
		if s.selectionHold(12) == "" {
			t.Fatal("selected a withdrawn restoration")
		}
		land.decision.Restoration = nil
		id = s.approve(12)
		s.merge(12, id)

		s.rework(13, "")
		id = s.approve(13)
		s.handBack(13, id)
		slot = s.slot(13, id)
		slot.transfer("")
		s.save("mutations.log", "")
		s.fault = `if [ "$1 $2 $6" = "pr edit --remove-label" ]; then exec "$real" pr edit "$3" --repo "$5" --remove-label "$7"; fi`
		s.reapprove("STOP swap-partial", 13)
		s.fault = ""
		s.observe(13)
		s.reapprove("STOP no-hand-back-label", 13)
		s.labels(13)
		if log := s.load("mutations.log"); strings.Contains(log, "label+") {
			t.Fatal("re-added a label after a partial swap", log)
		}
		s.waits(13, id)
		slot.giveBack()
		s.waits(13, id)
		id = s.approve(13)
		s.merge(13, id)
	})
	t.Run("ready list", func(t *testing.T) {
		t.Parallel()
		s := newStandalone(t, skills)
		s.compareReady()
	})
	t.Run("tracker text", func(t *testing.T) {
		t.Parallel()
		compareTracker(t, skills)
	})
}

func (s *standalone) accept(n int, slot *repairSlot, restored publish.AutomationChange, report map[string]any) domain.Digest {
	s.t.Helper()
	f := s.land.delegationFixture
	if standaloneLogins[restored.ActorID] != report["actor"] || restored.Kind != domain.ApprovalObserved {
		s.t.Fatal("the forge and the script name different writers", restored, report)
	}
	direction := restorationEvidence{Repository: 42, PR: n, OwnerDirected: true, Decision: slot.target.Decision, Generation: slot.target.Generation, Attribution: delegationID(s.t, "the owner's direction")}
	run := direction
	run.Run, run.VerifiedHead, run.VerifiedAt, run.Verification = "rehearsal", report["pinned_head"].(string), restored.At.Add(-time.Second), delegationID(s.t, report)
	full := run
	full.Actor, full.Event, full.LabelAt, full.EventHead, full.PostLabelHead, full.Ordered = restored.ActorID, restored.ID, restored.At, s.land.pulls[n].HeadSHA, s.land.pulls[n].HeadSHA, true

	g := s.land.grants[n]
	s.land.proposed[n] = s.land.replay(n).Before
	g.Head, g.Proposed, g.Event.ID, g.Event.At, g.Event.Position = s.land.pulls[n].HeadSHA, s.land.proposed[n], restored.ID, restored.At, restored.At.Unix()
	g.Attribution, g.Restoration = "restoration", &engine.LandingRestoration{Run: delegationID(s.t, run.Run), Verification: run.Verification, PR: n, Event: restored.ID, Head: run.VerifiedHead, VerifiedRefVersion: g.RefVersion, VerifiedAt: run.VerifiedAt, OwnerAccepted: true}
	s.land.grants[n] = g
	s.begun[restored.ID] = true
	occurrence := s.land.witness(n, restored.ActorID)
	begin := func(why string, evidence *restorationEvidence) domain.Digest {
		s.t.Helper()
		f.decision.SharedAccounts, f.decision.Restoration = []int64{fixerAccount}, evidence
		s.fresh()
		id, err := f.a.Begin(s.t.Context(), occurrence)
		if (err == nil) != (why == "") {
			s.t.Fatalf("restored approval with %s: %v", why, err)
		}
		return id
	}
	begin("the slot still released", &full)
	slot.giveBack()
	begin("no evidence", nil)
	for why, alter := range map[string]func(*restorationEvidence){
		"a fix request but no direction": func(r *restorationEvidence) { r.OwnerDirected = false },
		"no run":                         func(r *restorationEvidence) { r.Run = "" },
		"a head nobody verified":         func(r *restorationEvidence) { r.VerifiedHead = strings.Repeat("a", 40) },
		"a head that moved":              func(r *restorationEvidence) { r.PostLabelHead = s.land.tip },
	} {
		evidence := full
		alter(&evidence)
		begin(why, &evidence)
	}
	return begin("", &full)
}

func (s *standalone) compareReady() {
	t := s.t
	t.Helper()
	sample, err := s.land.LandingFacts(t.Context(), s.watch(), s.land.pulls[11].AutomationPull, "", publish.LandingTarget{})
	landingOK(t, err)
	probe, err := sample.Facts.Encode([]string{})
	landingOK(t, err)
	if _, err := probe.Evaluate(t.Context()); err != nil && (runtime.GOOS != "darwin" || os.Getenv("DAEMON_TEST_SANDBOX") != "0") {
		t.Skip("the pinned readiness evaluator doesn't run on this host:", err)
	}
	tick := func(act func()) {
		s.land.now = s.land.now.Add(2 * time.Second)
		act()
	}
	approve := func(n int, actor int64) { tick(func() { s.label(n, "approved", true, actor) }) }
	for n, branch := range map[int]string{21: "visitor", 22: "waiting", 23: "again", 24: "stacked", 25: "withdrawn"} {
		s.child(n, branch, "main")
	}
	s.land.pulls[24].BaseRef = "refs/heads/waiting"
	approve(11, cutoverOwner)
	approve(12, cutoverOwner)
	s.rework(12, "")
	approve(13, cutoverOwner)
	tick(func() { s.label(13, "needs-rework", true, mergeBot) })
	approve(21, 13)
	approve(23, cutoverOwner)
	s.rework(23, "")
	tick(func() { s.label(23, "approved", false, cutoverOwner) })
	approve(23, cutoverOwner)
	approve(24, cutoverOwner)
	approve(25, cutoverOwner)
	tick(func() { s.label(25, "approved", false, cutoverOwner) })

	report := s.script("OK list", "land-approved-prs/list-ready.sh", "--repo", selectorRepo, "--run", "rehearsal")
	var standaloneReady, freesideReady []int
	for _, v := range report["ready"].([]any) {
		standaloneReady = append(standaloneReady, int(v.(map[string]any)["number"].(float64)))
	}
	target, err := s.reader.LandingTarget(t.Context(), s.watch())
	landingOK(t, err)
	pulls, err := s.reader.Discover(t.Context(), s.watch())
	landingOK(t, err)
	for _, p := range pulls {
		if !p.Approved || p.BaseRef != "refs/heads/"+target.Branch {
			continue
		}
		approval := ""
		for _, e := range p.History {
			if e.Kind == domain.ApprovalObserved {
				approval = e.ID
			}
		}
		facts, err := s.reader.LandingFacts(t.Context(), s.watch(), p, approval, target)
		landingOK(t, err)
		input, err := facts.Facts.Encode(nil)
		landingOK(t, err)
		advice, err := input.Evaluate(t.Context())
		landingOK(t, err)
		if advice.Decision == landreadiness.Ready {
			freesideReady = append(freesideReady, p.Number)
		}
	}
	slices.Sort(standaloneReady)
	slices.Sort(freesideReady)
	if want := []int{11, 23}; !slices.Equal(standaloneReady, want) || !slices.Equal(freesideReady, want) {
		t.Fatal("standalone", standaloneReady, "freeside", freesideReady, "want", want, report)
	}
}

func compareTracker(t *testing.T, skills string) {
	t.Helper()
	w := newTrackerWorld(t)
	w.issues[21] = &cleanupIssue{state: "open", body: "### Dependencies\n\n- starts-after #20\n"}
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "edit_tracker 50": "confirmed"})
	dir := t.TempDir()
	for n, v := range w.issues {
		body, reason := v.body, ""
		if n == 50 {
			body = trackerText
		}
		if v.state == "closed" {
			reason = v.reason
		}
		raw, err := json.Marshal(map[string]any{"state": strings.ToUpper(v.state), "stateReason": reason, "body": body})
		landingOK(t, err)
		landingOK(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", n)), raw, 0o600))
	}
	closed := `{"data":{"repository":{"issue":{"timelineItems":{"nodes":[{"actor":{"__typename":"User","login":"owner"},"closer":{"__typename":"PullRequest","merged":true,"repository":{"nameWithOwner":"owner/repo"}}}]}}}}}`
	landingOK(t, os.WriteFile(filepath.Join(dir, "close.json"), []byte(closed), 0o600))
	execfixture.Write(t, filepath.Join(dir, "gh"), fmt.Appendf(nil, `#!/bin/sh
for last; do :; done
case "$1 $2" in
  "issue view") exec jq -r "$last" '%[1]s'/"$3".json ;;
  "api graphql") case "$*" in *"number=17"*) exec jq -r "$last" '%[1]s/close.json' ;; esac ;;
esac
echo "unserved: $1 $2" >&2
exit 1
`, dir), 0o700)
	cmd := osexec.CommandContext(t.Context(), filepath.Join(skills, "merge-cleanup/tracker-refresh.sh"), "--repo", "github.invalid/owner/repo", "--issue", "50") //nolint:gosec // G204: extracted script
	cmd.Dir, cmd.Env = dir, []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(stderr.String(), err)
	}
	if got := w.body(50); string(out) != got || got == trackerText {
		t.Fatalf("standalone:\n%s\nfreeside:\n%s\n%s", out, got, stderr.String())
	}
}
