package publish_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const auditedWorkflowYAML = `name: publish
on:
  pull_request:
permissions:
  contents: write
  id-token: write
  packages: write
jobs:
  publish:
    runs-on: [self-hosted, linux]
    environment: production
    steps:
      - uses: actions/download-artifact@v4
      - run: echo "${{ secrets.DEPLOY_KEY }}"
`

type auditFixtureServer struct {
	t                 *testing.T
	mu                sync.Mutex
	refCalls          int
	changeOnce        bool
	allowedActions    string
	environmentWait   int
	requiredApprovals int
	localAction       string
	actionScript      string
	baseOnlyWorkflow  string
	reusableWorkflow  string
	runnerOverflow    bool
	extraWorkflowRows []string
	workflow          string
	protection        string
}

func (f *auditFixtureServer) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer ") {
		f.t.Errorf("%s has no bearer token", r.URL.Path)
	}
	if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
		f.t.Errorf("%s API version = %q", r.URL.Path, got)
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/repos/freeside-ai/evidence-repo/git/ref/heads/main":
		f.refCalls++
		sha := "base-sha"
		if f.changeOnce && f.refCalls == 1 {
			sha = "old-sha"
		}
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, sha)
	case "/repos/freeside-ai/evidence-repo/actions/permissions/workflow":
		_, _ = w.Write([]byte(`{"default_workflow_permissions":"read","can_approve_pull_request_reviews":false}`))
	case "/repos/freeside-ai/evidence-repo/actions/permissions":
		allowed := f.allowedActions
		if allowed == "" {
			allowed = "all"
		}
		_, _ = fmt.Fprintf(w, `{"enabled":true,"allowed_actions":%q}`, allowed)
	case "/repos/freeside-ai/evidence-repo/actions/permissions/selected-actions":
		_, _ = w.Write([]byte(`{"github_owned_allowed":true,"verified_allowed":false,"patterns_allowed":["freeside-ai/*"]}`))
	case "/repos/freeside-ai/evidence-repo/actions/workflows":
		rows := append([]string{`{"path":".github/workflows/publish.yml","state":"active"}`}, f.extraWorkflowRows...)
		_, _ = fmt.Fprintf(w, `{"total_count":%d,"workflows":[%s]}`, len(rows), strings.Join(rows, ","))
	case "/repos/freeside-ai/evidence-repo/git/trees/base-sha", "/repos/freeside-ai/evidence-repo/git/trees/old-sha", auditRepoPath + "/git/trees/" + testBaseSHA:
		entries := []string{`{"path":".github/workflows/publish.yml","type":"blob","sha":"workflow-blob"}`}
		if f.localAction != "" {
			entries = append(entries, `{"path":".github/actions/release/action.yml","type":"blob","sha":"action-blob"}`)
		}
		if f.actionScript != "" {
			entries = append(entries, `{"path":".github/actions/release/run.sh","type":"blob","sha":"script-blob"}`)
		}
		if f.baseOnlyWorkflow != "" {
			entries = append(entries, `{"path":".github/workflows/base-only.yml","type":"blob","sha":"base-only-blob"}`)
		}
		if f.reusableWorkflow != "" {
			entries = append(entries, `{"path":".github/workflows/reusable.yml","type":"blob","sha":"reusable-blob"}`)
		}
		_, _ = fmt.Fprintf(w, `{"truncated":false,"tree":[%s]}`, strings.Join(entries, ","))
	case "/repos/freeside-ai/evidence-repo/contents/.github/workflows/publish.yml":
		if r.URL.Query().Get("ref") == "" {
			f.t.Error("workflow content request is not SHA-pinned")
		}
		workflow := f.workflow
		if workflow == "" {
			workflow = auditedWorkflowYAML
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(workflow))
		_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"workflow-blob","path":".github/workflows/publish.yml"}`, encoded)
	case "/repos/freeside-ai/evidence-repo/contents/.github/actions/release/action.yml":
		encoded := base64.StdEncoding.EncodeToString([]byte(f.localAction))
		_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"action-blob","path":".github/actions/release/action.yml"}`, encoded)
	case "/repos/freeside-ai/evidence-repo/contents/.github/actions/release/run.sh":
		encoded := base64.StdEncoding.EncodeToString([]byte(f.actionScript))
		_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"script-blob","path":".github/actions/release/run.sh"}`, encoded)
	case "/repos/freeside-ai/evidence-repo/contents/.github/workflows/base-only.yml":
		encoded := base64.StdEncoding.EncodeToString([]byte(f.baseOnlyWorkflow))
		_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"base-only-blob","path":".github/workflows/base-only.yml"}`, encoded)
	case "/repos/freeside-ai/evidence-repo/contents/.github/workflows/reusable.yml":
		encoded := base64.StdEncoding.EncodeToString([]byte(f.reusableWorkflow))
		_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"reusable-blob","path":".github/workflows/reusable.yml"}`, encoded)
	case "/repos/freeside-ai/evidence-repo/environments":
		wait := f.environmentWait
		if wait == 0 {
			wait = 10
		}
		_, _ = fmt.Fprintf(w, `{"total_count":1,"environments":[{"name":"production","protection_rules":[{"type":"wait_timer","wait_timer":%d}],"deployment_branch_policy":{"protected_branches":true,"custom_branch_policies":false}}]}`, wait)
	case "/repos/freeside-ai/evidence-repo/environments/production/secrets":
		_, _ = w.Write([]byte(`{"total_count":1,"secrets":[{"name":"DEPLOY_KEY"}]}`))
	case "/repos/freeside-ai/evidence-repo/actions/runners":
		if f.runnerOverflow {
			_, _ = w.Write([]byte(`{"total_count":10001,"runners":[`))
			for i := 0; i < 100; i++ {
				if i > 0 {
					_, _ = w.Write([]byte(","))
				}
				_, _ = fmt.Fprintf(w, `{"name":"runner-%d","labels":[{"name":"gpu"}]}`, i)
			}
			_, _ = w.Write([]byte(`]}`))
			break
		}
		_, _ = w.Write([]byte(`{"total_count":1,"runners":[{"name":"runner-1","labels":[{"name":"self-hosted"},{"name":"linux"}]}]}`))
	case "/repos/freeside-ai/evidence-repo/branches/main/protection":
		protection := f.protection
		if protection == "" {
			protection = `{"required_status_checks":{"contexts":["ci"]},"enforce_admins":{"enabled":true}}`
		}
		_, _ = w.Write([]byte(protection))
	case "/repos/freeside-ai/evidence-repo/rulesets":
		_, _ = w.Write([]byte(`[{"id":42,"name":"main","enforcement":"active"}]`))
	case "/repos/freeside-ai/evidence-repo/rulesets/42":
		approvals := f.requiredApprovals
		if approvals == 0 {
			approvals = 1
		}
		_, _ = fmt.Fprintf(w, `{"id":42,"name":"main","enforcement":"active","rules":[{"type":"pull_request","parameters":{"required_approving_review_count":%d}}]}`, approvals)
	default:
		f.t.Errorf("unexpected request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		http.NotFound(w, r)
	}
}

func runAuditFixture(t *testing.T, fixture *auditFixtureServer) domain.WorkflowAudit {
	t.Helper()
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(fixture.handler)))
	t.Cleanup(server.Close)
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatalf("NewGitHubWorkflowAuditor: %v", err)
	}
	audit, err := auditor.Audit(t.Context(), "freeside-ai/evidence-repo", "main")
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	return audit
}

func TestGitHubWorkflowAuditorProducesFreshObservation(t *testing.T) {
	t.Parallel()
	fixture := &auditFixtureServer{t: t, changeOnce: true}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(fixture.handler)))
	defer server.Close()
	now := time.Date(2026, 7, 21, 19, 0, 0, 0, time.FixedZone("CDT", -5*60*60))
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewGitHubWorkflowAuditor: %v", err)
	}
	audit, err := auditor.Audit(t.Context(), "freeside-ai/evidence-repo", "main")
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if audit.AuditedCommitSHA != "base-sha" || !audit.AuditedAt.Equal(now) || audit.AuditedAt.Location() != time.UTC {
		t.Fatalf("audit identity/time = %+v", audit)
	}
	if audit.WorkflowAuditDigest == "" || audit.EffectiveTokenPerms != domain.TokenPermissionsReadWrite ||
		!audit.OIDCAvailable || !audit.EnvironmentSecrets || !audit.SecretBearingPRJobs ||
		!audit.SelfHostedRunners || !audit.PackagePublishing || !audit.ArtifactConsumers {
		t.Fatalf("audit privileges = %+v", audit)
	}
	if audit.PullRequestTarget || audit.ReusableWorkflows {
		t.Fatalf("unexpected audit privileges = %+v", audit)
	}
	if audit.Evidence == nil {
		t.Fatal("audit omitted digest-bound evidence")
	}
	if err := audit.Evidence.ValidateBinding(audit.Repo, audit.WorkflowAuditDigest); err != nil {
		t.Fatalf("evidence binding: %v", err)
	}
	evidenceBody := string(audit.Evidence.Bytes())
	for _, want := range []string{
		`"dynamic_workflows":[]`,
		`"path":".github/workflows/publish.yml"`,
		`"form":"yaml_comments_removed"`,
		`"branch_protection"`,
		`"rulesets"`,
		`"protection_rules"`,
	} {
		if !strings.Contains(evidenceBody, want) {
			t.Errorf("retained evidence omitted %q", want)
		}
	}
	encodedWorkflow := base64.StdEncoding.EncodeToString([]byte(auditedWorkflowYAML))
	if !strings.Contains(evidenceBody, encodedWorkflow) {
		t.Error("retained evidence omitted workflow contents")
	}
	if rendered := fmt.Sprintf("%+v", audit); strings.Contains(rendered, encodedWorkflow) {
		t.Fatalf("formatted audit leaked workflow content: %s", rendered)
	}
	if fixture.refCalls != 4 {
		t.Fatalf("ref calls = %d, want 4 for one unstable and one stable collection", fixture.refCalls)
	}
}

func TestGitHubWorkflowAuditorFailsClosedOnMissingScope(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/git/ref/") {
			_, _ = w.Write([]byte(`{"ref":"refs/heads/main","object":{"sha":"base-sha"}}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"scope missing","token":"must-not-leak"}`))
	})))
	defer server.Close()
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = auditor.Audit(t.Context(), "freeside-ai/evidence-repo", "main")
	if !errors.Is(err, publish.ErrGitHubAPI) {
		t.Fatalf("error = %v, want ErrGitHubAPI", err)
	}
	if strings.Contains(err.Error(), "must-not-leak") {
		t.Fatalf("error leaked response body: %v", err)
	}
}

func TestGitHubWorkflowAuditorFailsClosedAtPaginationLimit(t *testing.T) {
	t.Parallel()
	fixture := &auditFixtureServer{t: t, runnerOverflow: true}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(fixture.handler)))
	defer server.Close()
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = auditor.Audit(t.Context(), "freeside-ai/evidence-repo", "main")
	if err == nil || !strings.Contains(err.Error(), "pagination exceeded 100 pages") {
		t.Fatalf("error = %v, want pagination limit failure", err)
	}
}

func TestAuditDefaultBranchChecksLiveWorkflowsForReleaseTarget(t *testing.T) {
	t.Parallel()
	fixture := auditFixtureServer{t: t, workflow: "on: workflow_run\njobs:\n  deploy:\n    permissions: {id-token: write}\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo deploy\n"}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case auditRepoPath:
			_, _ = w.Write([]byte(`{"id":44,"default_branch":"main"}`))
		case auditRepoPath + "/git/ref/heads/release":
			_, _ = w.Write([]byte(`{"ref":"refs/heads/release","object":{"sha":"release-sha"}}`))
		default:
			fixture.handler(w, req)
		}
	})))
	t.Cleanup(server.Close)
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := auditor.AuditDefaultBranch(t.Context(), testTrustRepo, "release", "release-sha")
	if err != nil || audit == nil || !audit.OIDCAvailable || audit.AuditedRef != "main" {
		t.Fatalf("missed the live default branch: audit %v, error %v", audit, err)
	}
}

func TestAuditCommitChecksWorkflowRemovedFromTip(t *testing.T) {
	t.Parallel()
	fixture := auditFixtureServer{
		t:                 t,
		workflow:          "on: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n",
		baseOnlyWorkflow:  "on: push\njobs:\n  deploy:\n    permissions: {id-token: write}\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo deploy\n",
		extraWorkflowRows: []string{`{"path":".github/workflows/base-only.yml","state":"deleted"}`},
	}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, auditRepoPath+"/contents/") && req.URL.Query().Get("ref") != testBaseSHA {
			t.Errorf("content read at wrong revision: %s", req.URL)
		}
		fixture.handler(w, req)
	})))
	t.Cleanup(server.Close)
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := auditor.AuditCandidateBase(t.Context(), testTrustRepo, "main", testBaseSHA, "base-sha")
	if err != nil || !audit.OIDCAvailable || audit.AuditedCommitSHA != testBaseSHA || fixture.refCalls != 1 {
		t.Fatalf("base audit: OIDC %t at %q, ref reads %d, error %v", audit.OIDCAvailable, audit.AuditedCommitSHA, fixture.refCalls, err)
	}
	if _, err := auditor.AuditCandidateBase(t.Context(), testTrustRepo, "main", testBaseSHA, "old-sha"); err == nil {
		t.Fatal("accepted a tip that moved during the candidate base audit")
	}
}

func TestGitHubWorkflowAuditorEnumeratesPinnedBaseWorkflows(t *testing.T) {
	t.Parallel()
	audit := runAuditFixture(t, &auditFixtureServer{t: t, baseOnlyWorkflow: `on: pull_request_target
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - run: true
`})
	if !audit.PullRequestTarget {
		t.Fatalf("base-only workflow was not analyzed: %+v", audit)
	}
}

func TestGitHubWorkflowAuditorAcceptsDynamicWorkflowRows(t *testing.T) {
	t.Parallel()
	baseline := runAuditFixture(t, &auditFixtureServer{t: t})
	audit := runAuditFixture(t, &auditFixtureServer{t: t, extraWorkflowRows: []string{
		`{"path":"dynamic/dependabot/dependabot-updates","state":"active"}`,
	}})
	if audit.WorkflowAuditDigest == baseline.WorkflowAuditDigest {
		t.Fatalf("dynamic row retained digest %q", audit.WorkflowAuditDigest)
	}
	baseline.WorkflowAuditDigest, audit.WorkflowAuditDigest = "", ""
	baseline.Evidence, audit.Evidence = nil, nil
	baseline.AuditedAt, audit.AuditedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(audit, baseline) {
		t.Fatalf("dynamic row changed derived facts: %+v != %+v", audit, baseline)
	}
}

func TestGitHubWorkflowAuditorDigestCoversDynamicWorkflowState(t *testing.T) {
	t.Parallel()
	active := runAuditFixture(t, &auditFixtureServer{t: t, extraWorkflowRows: []string{
		`{"path":"dynamic/dependabot/dependabot-updates","state":"active"}`,
	}})
	disabled := runAuditFixture(t, &auditFixtureServer{t: t, extraWorkflowRows: []string{
		`{"path":"dynamic/dependabot/dependabot-updates","state":"disabled_manually"}`,
	}})
	if active.WorkflowAuditDigest == disabled.WorkflowAuditDigest {
		t.Fatalf("dynamic state change retained digest %q", active.WorkflowAuditDigest)
	}
}

func TestGitHubWorkflowAuditorFailsClosedOnMalformedWorkflowRows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		rows []string
		want string
	}{
		{"unknown workflow state", []string{`{"path":".github/workflows/triage.yml","state":"unknown"}`}, "malformed workflow row state"},
		{"unknown root path", []string{`{"path":"pipelines/build.yml","state":"active"}`}, "malformed workflow row"},
		{"non-canonical dynamic path", []string{`{"path":"dynamic//dependabot","state":"active"}`}, "malformed workflow row"},
		{"empty dynamic state", []string{`{"path":"dynamic/dependabot/dependabot-updates","state":""}`}, "malformed workflow row"},
		{"duplicate dynamic path", []string{
			`{"path":"dynamic/dependabot/dependabot-updates","state":"active"}`,
			`{"path":"dynamic/dependabot/dependabot-updates","state":"active"}`,
		}, "duplicate path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &auditFixtureServer{t: t, extraWorkflowRows: tt.rows}
			server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(fixture.handler)))
			defer server.Close()
			auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			_, err = auditor.Audit(t.Context(), "freeside-ai/evidence-repo", "main")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestGitHubWorkflowAuditorDigestCoversLiveSettings(t *testing.T) {
	t.Parallel()
	baseline := runAuditFixture(t, &auditFixtureServer{t: t})
	tests := []struct {
		name    string
		fixture *auditFixtureServer
	}{
		{"selected Actions policy", &auditFixtureServer{t: t, allowedActions: "selected"}},
		{"environment protection", &auditFixtureServer{t: t, environmentWait: 20}},
		{"ruleset detail", &auditFixtureServer{t: t, requiredApprovals: 2}},
		{"local composite action", &auditFixtureServer{t: t, localAction: "name: release\nruns:\n  using: composite\n  steps: []\n"}},
		{"dynamic workflow row", &auditFixtureServer{t: t, extraWorkflowRows: []string{`{"path":"dynamic/github-code-scanning/codeql","state":"active"}`}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runAuditFixture(t, tt.fixture)
			if got.WorkflowAuditDigest == baseline.WorkflowAuditDigest {
				t.Fatalf("settings change retained digest %q", got.WorkflowAuditDigest)
			}
		})
	}
}

func TestGitHubWorkflowAuditorRecordsPullRequestChecks(t *testing.T) {
	t.Parallel()
	const manual = "on: workflow_dispatch\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: true\n"
	const reviewsOnly = `{"required_pull_request_reviews":{}}`
	dynamic := []string{`{"path":"dynamic/github-code-scanning/codeql","state":"active"}`}
	for name, tt := range map[string]struct {
		fixture *auditFixtureServer
		want    bool
	}{
		"pull request workflow": {&auditFixtureServer{t: t, protection: reviewsOnly}, true},
		"required check":        {&auditFixtureServer{t: t, workflow: manual}, true},
		"dynamic workflow only": {&auditFixtureServer{t: t, workflow: manual, protection: reviewsOnly, extraWorkflowRows: dynamic}, false},
	} {
		audit := runAuditFixture(t, tt.fixture)
		if audit.PullRequestChecks == nil || *audit.PullRequestChecks != tt.want {
			t.Errorf("%s: pull request checks = %v, want %t", name, audit.PullRequestChecks, tt.want)
		}
	}
}

func TestGitHubWorkflowAuditorListsIssueCommentWorkflows(t *testing.T) {
	t.Parallel()
	baseline := runAuditFixture(t, &auditFixtureServer{t: t})
	if baseline.IssueCommentWorkflows != nil {
		t.Fatalf("repository without issue_comment workflows listed %+v", baseline.IssueCommentWorkflows)
	}

	const bot = "on: issue_comment\njobs:\n  respond:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: ./.github/actions/release\n"
	audited := func(action string) domain.WorkflowAudit {
		return runAuditFixture(t, &auditFixtureServer{
			t:                 t,
			baseOnlyWorkflow:  bot,
			localAction:       action,
			extraWorkflowRows: []string{`{"path":".github/workflows/base-only.yml","state":"active"}`},
		})
	}
	audit := audited("runs:\n  using: composite\n  steps:\n    - run: echo one\n      shell: bash\n")
	if len(audit.IssueCommentWorkflows) != 1 || audit.IssueCommentWorkflows[0].Path != ".github/workflows/base-only.yml" ||
		audit.IssueCommentWorkflows[0].Digest == "" {
		t.Fatalf("issue_comment workflows = %+v, want base-only.yml with a digest", audit.IssueCommentWorkflows)
	}
	if err := audit.Validate(); err != nil {
		t.Fatalf("audit with an issue_comment workflow invalid: %v", err)
	}
	edited := audited("runs:\n  using: composite\n  steps:\n    - run: echo two\n      shell: bash\n")
	if len(edited.IssueCommentWorkflows) != 1 || edited.IssueCommentWorkflows[0].Digest == audit.IssueCommentWorkflows[0].Digest {
		t.Fatalf("editing the used action left the closure digest at %+v", edited.IssueCommentWorkflows)
	}
}

func TestGitHubWorkflowAuditorListsIssueWorkflows(t *testing.T) {
	t.Parallel()
	baseline := runAuditFixture(t, &auditFixtureServer{t: t})
	if baseline.IssueWorkflows != nil {
		t.Fatalf("repository without issues workflows listed %+v", baseline.IssueWorkflows)
	}

	const issuesWorkflow = `on: issues
jobs:
  label:
    runs-on: ubuntu-latest
    steps:
      - uses: ./.github/actions/release
  shared:
    uses: ./.github/workflows/reusable.yml
`
	const reusableV1 = "on: workflow_call\njobs:\n  inner:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo v1\n"
	const reusableV2 = "on: workflow_call\njobs:\n  inner:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo v2\n"
	const actionV1 = "runs:\n  using: composite\n  steps:\n    - run: echo one\n      shell: bash\n"
	const actionV2 = "runs:\n  using: composite\n  steps:\n    - run: echo two\n      shell: bash\n"

	audited := func(workflow, reusable, action string) domain.WorkflowAudit {
		rows := []string{`{"path":".github/workflows/base-only.yml","state":"active"}`}
		if reusable != "" {
			rows = append(rows, `{"path":".github/workflows/reusable.yml","state":"active"}`)
		}
		return runAuditFixture(t, &auditFixtureServer{
			t:                 t,
			baseOnlyWorkflow:  workflow,
			reusableWorkflow:  reusable,
			localAction:       action,
			extraWorkflowRows: rows,
		})
	}
	audit := audited(issuesWorkflow, reusableV1, actionV1)
	if len(audit.IssueWorkflows) != 1 || audit.IssueWorkflows[0].Path != ".github/workflows/base-only.yml" ||
		audit.IssueWorkflows[0].Digest == "" {
		t.Fatalf("issues workflows = %+v, want base-only.yml with a digest", audit.IssueWorkflows)
	}
	if audit.IssueCommentWorkflows != nil {
		t.Fatalf("issues-only workflow entered issue_comment set: %+v", audit.IssueCommentWorkflows)
	}
	if err := audit.Validate(); err != nil {
		t.Fatalf("audit with an issues workflow invalid: %v", err)
	}
	if editedAction := audited(issuesWorkflow, reusableV1, actionV2); editedAction.IssueWorkflows[0].Digest == audit.IssueWorkflows[0].Digest {
		t.Fatal("editing the composite action left the issues closure digest unchanged")
	}
	if editedReusable := audited(issuesWorkflow, reusableV2, actionV1); editedReusable.IssueWorkflows[0].Digest == audit.IssueWorkflows[0].Digest {
		t.Fatal("editing the reusable workflow left the issues closure digest unchanged")
	}

	both := audited("on: [issue_comment, issues]\n"+issuesWorkflow[len("on: issues\n"):], reusableV1, actionV1)
	if len(both.IssueCommentWorkflows) != 1 || len(both.IssueWorkflows) != 1 ||
		both.IssueCommentWorkflows[0] != both.IssueWorkflows[0] {
		t.Fatalf("shared workflow diverged: issue_comment=%+v issues=%+v", both.IssueCommentWorkflows, both.IssueWorkflows)
	}

	broken := &auditFixtureServer{
		t:                 t,
		baseOnlyWorkflow:  "on: issues\njobs: [unclosed\n",
		extraWorkflowRows: []string{`{"path":".github/workflows/base-only.yml","state":"active"}`},
	}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(broken.handler)))
	defer server.Close()
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auditor.Audit(t.Context(), "freeside-ai/evidence-repo", "main"); err == nil {
		t.Fatal("unparsable issues workflow succeeded")
	}
}

func TestGitHubWorkflowAuditorRepositoryFileAndDefaultBranch(t *testing.T) {
	t.Parallel()
	const recipeBody = `{"commands":[["go","test","./..."]],"capture":"none"}`
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer ") {
			t.Errorf("%s has no bearer token", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/freeside-ai/evidence-repo":
			_, _ = w.Write([]byte(`{"id":44,"default_branch":"main"}`))
		case "/repos/freeside-ai/bad-branch":
			_, _ = w.Write([]byte(`{"id":45,"default_branch":"refs/heads/main"}`))
		case "/repos/freeside-ai/evidence-repo/contents/.freeside/verify.json":
			if r.URL.Query().Get("ref") != "abc123" {
				http.NotFound(w, r)
				return
			}
			encoded := base64.StdEncoding.EncodeToString([]byte(recipeBody))
			_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"recipe-blob","path":".freeside/verify.json"}`, encoded)
		default:
			http.NotFound(w, r)
		}
	})))
	defer server.Close()
	auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := auditor.RepositoryFile(t.Context(), "freeside-ai/evidence-repo", ".freeside/verify.json", "abc123")
	if err != nil || string(got) != recipeBody {
		t.Fatalf("RepositoryFile = %q, %v; want %q", got, err, recipeBody)
	}
	_, err = auditor.RepositoryFile(t.Context(), "freeside-ai/evidence-repo", ".freeside/verify.json", "missing")
	var apiErr *publish.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("missing file err = %v, want 404 APIError", err)
	}
	if _, err := auditor.RepositoryFile(t.Context(), "freeside-ai/evidence-repo", "../secret", "abc123"); err == nil {
		t.Fatal("RepositoryFile accepted non-canonical path")
	}
	repoID, branch, err := auditor.DefaultBranch(t.Context(), "freeside-ai/evidence-repo")
	if err != nil || repoID != 44 || branch != "main" {
		t.Fatalf("DefaultBranch = (%d, %q, %v), want (44, main, nil)", repoID, branch, err)
	}
	if _, _, err := auditor.DefaultBranch(t.Context(), "freeside-ai/bad-branch"); err == nil {
		t.Fatal("DefaultBranch accepted refs/heads/ branch")
	}
}

func TestGitHubWorkflowAuditorNamesTheLastCommitTouchingAWorkflow(t *testing.T) {
	t.Parallel()
	const audited = "1111111111111111111111111111111111111111"
	const introducing = "2222222222222222222222222222222222222222"
	tests := map[string]struct {
		body    string
		want    string
		wantErr bool
	}{
		"one commit":       {body: `[{"sha":"` + introducing + `"}]`, want: introducing},
		"no commit":        {body: `[]`, wantErr: true},
		"malformed commit": {body: `[{"sha":"not-a-sha"}]`, wantErr: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if r.URL.Path != "/repos/freeside-ai/evidence-repo/commits" ||
					query.Get("path") != ".github/workflows/deploy.yml" || query.Get("sha") != audited || query.Get("per_page") != "1" {
					t.Errorf("unexpected request %s?%s", r.URL.Path, r.URL.RawQuery)
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(tt.body))
			})))
			t.Cleanup(server.Close)
			auditor, err := publish.NewGitHubWorkflowAuditor(testTokenSource(), server.Client(), server.URL, time.Now)
			if err != nil {
				t.Fatalf("NewGitHubWorkflowAuditor: %v", err)
			}
			got, err := auditor.LastCommitTouching(t.Context(), "freeside-ai/evidence-repo", ".github/workflows/deploy.yml", audited)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("LastCommitTouching = %q, %v; want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
