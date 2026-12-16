package publish

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	workflowAuditEncodingVersion = "freeside-workflow-audit/v3"
	auditPageSize                = 100
	auditMaxPages                = 100
)

var errAuditFeatureUnavailable = errors.New("audit feature unavailable on repository plan")

type auditUnavailableFeature struct {
	PlanUnavailable bool `json:"plan_unavailable"`
}

type WorkflowAuditor interface {
	Audit(ctx context.Context, repo, baseRef string) (domain.WorkflowAudit, error)
}

type WorkflowCommitSource interface {
	LastCommitTouching(ctx context.Context, repo, filePath, commitSHA string) (string, error)
}

type GitHubWorkflowAuditor struct {
	forge *forge
	now   func() time.Time
}

func NewGitHubWorkflowAuditor(ts TokenSource, client *http.Client, baseURL string, now func() time.Time) (*GitHubWorkflowAuditor, error) {
	if ts == nil || client == nil || now == nil {
		return nil, errors.New("workflow auditor: nil dependency")
	}
	return &GitHubWorkflowAuditor{forge: newForge(ts, client, baseURL), now: now}, nil
}

type auditedWorkflow struct {
	Path    string      `json:"path"`
	Form    auditedForm `json:"form"`
	SHA     string      `json:"sha,omitempty"`
	State   string      `json:"state"`
	Content []byte      `json:"content"`
}

type auditedFile struct {
	Path    string      `json:"path"`
	Form    auditedForm `json:"form"`
	SHA     string      `json:"sha,omitempty"`
	Content []byte      `json:"content"`
}

type auditDynamicWorkflow struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

type auditEnvironment struct {
	Name                   string   `json:"name"`
	Secrets                []string `json:"secrets"`
	ProtectionRules        any      `json:"protection_rules"`
	DeploymentBranchPolicy any      `json:"deployment_branch_policy"`
}

type auditRunner struct {
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

type workflowAuditEvidence struct {
	Version                     string                 `json:"version"`
	Repo                        string                 `json:"repo"`
	DefaultWorkflowPermissions  string                 `json:"default_workflow_permissions"`
	CanApprovePullRequestReview bool                   `json:"can_approve_pull_request_reviews"`
	ActionsPermissions          any                    `json:"actions_permissions"`
	SelectedActions             any                    `json:"selected_actions"`
	Workflows                   []auditedWorkflow      `json:"workflows"`
	DynamicWorkflows            []auditDynamicWorkflow `json:"dynamic_workflows"`
	LocalActions                []auditedFile          `json:"local_actions"`
	Environments                []auditEnvironment     `json:"environments"`
	Runners                     []auditRunner          `json:"runners"`
	BranchProtection            any                    `json:"branch_protection"`
	Rulesets                    any                    `json:"rulesets"`
}

func (a *GitHubWorkflowAuditor) Audit(ctx context.Context, repoName, baseRef string) (domain.WorkflowAudit, error) {
	repo, err := parseRepo(repoName)
	if err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: %w", err)
	}
	if baseRef == "" {
		return domain.WorkflowAudit{}, errors.New("workflow audit: empty base ref")
	}
	for attempt := 0; attempt < 2; attempt++ {
		before, err := a.forge.getRef(ctx, repo, baseRef, "")
		if err != nil {
			return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: resolve base: %w", err)
		}
		if !before.Exists {
			return domain.WorkflowAudit{}, errors.New("workflow audit: base ref does not exist")
		}
		evidence, facts, err := a.collect(ctx, repo, before.SHA, baseRef)
		if err != nil {
			return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: %w", err)
		}
		after, err := a.forge.getRef(ctx, repo, baseRef, "")
		if err != nil {
			return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: re-resolve base: %w", err)
		}
		if after.Exists && after.SHA == before.SHA {
			return a.observation(repoName, baseRef, before.SHA, evidence, facts)
		}
	}
	return domain.WorkflowAudit{}, errors.New("workflow audit: base ref changed during both collection attempts")
}

func (a *GitHubWorkflowAuditor) AuditDefaultBranch(ctx context.Context, repoName, baseRef, tipSHA string) (*domain.WorkflowAudit, error) {
	id, branch, err := a.DefaultBranch(ctx, repoName)
	if err != nil || branch == baseRef {
		return nil, err
	}
	audit, err := a.Audit(ctx, repoName, branch)
	if err != nil {
		return nil, err
	}
	repo, err := parseRepo(repoName)
	if err != nil {
		return nil, err
	}
	if err := a.recheckTip(ctx, repo, baseRef, tipSHA); err != nil {
		return nil, err
	}
	currentID, currentBranch, err := a.DefaultBranch(ctx, repoName)
	if err != nil {
		return nil, err
	}
	if currentID != id || currentBranch != branch {
		return nil, errors.New("workflow audit: repository or default branch changed during collection")
	}
	return &audit, nil
}

func (a *GitHubWorkflowAuditor) AuditCandidateBase(ctx context.Context, repoName, baseRef, sha, tipSHA string) (domain.WorkflowAudit, error) {
	repo, err := parseRepo(repoName)
	if err != nil {
		return domain.WorkflowAudit{}, err
	}
	if !validCommitSHA(sha) || baseRef == "" {
		return domain.WorkflowAudit{}, errors.New("workflow audit: invalid candidate base")
	}
	evidence, facts, err := a.collect(ctx, repo, sha, baseRef)
	if err != nil {
		return domain.WorkflowAudit{}, err
	}
	if err := a.recheckTip(ctx, repo, baseRef, tipSHA); err != nil {
		return domain.WorkflowAudit{}, err
	}
	return a.observation(repoName, baseRef, sha, evidence, facts)
}

func (a *GitHubWorkflowAuditor) recheckTip(ctx context.Context, repo repoRef, baseRef, tipSHA string) error {
	tip, err := a.forge.getRef(ctx, repo, baseRef, "")
	if err != nil {
		return fmt.Errorf("recheck tip after workflow audit: %w", err)
	}
	if !tip.Exists || tip.SHA != tipSHA {
		return errors.New("workflow audit: base ref changed during collection")
	}
	return nil
}

func (a *GitHubWorkflowAuditor) observation(repoName, baseRef, sha string, evidence workflowAuditEvidence, facts workflowFacts) (domain.WorkflowAudit, error) {
	body, err := json.Marshal(evidence)
	if err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: encode evidence: %w", err)
	}
	retained, err := domain.NewWorkflowAuditEvidence(body)
	if err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: retain evidence: %w", err)
	}
	audit := domain.WorkflowAudit{
		Repo: repoName, AuditedCommitSHA: sha, AuditedRef: baseRef, AuditedAt: a.now().UTC(),
		WorkflowAuditDigest: retained.Digest(),
		Evidence:            &retained,
		EffectiveTokenPerms: facts.EffectiveTokenPerms,
		OIDCAvailable:       facts.OIDCAvailable, EnvironmentSecrets: facts.EnvironmentSecrets,
		SecretBearingPRJobs: facts.SecretBearingPRJobs, PullRequestTarget: facts.PullRequestTarget,
		ReusableWorkflows: facts.ReusableWorkflows, SelfHostedRunners: facts.SelfHostedRunners,
		PackagePublishing: facts.PackagePublishing, ArtifactConsumers: facts.ArtifactConsumers,
		IssueCommentWorkflows: facts.IssueCommentWorkflows,
		IssueWorkflows:        facts.IssueWorkflows,
		PullRequestChecks:     &facts.PullRequestChecks,
		PrivilegeSources:      facts.PrivilegeSources,
	}
	if err := audit.Validate(); err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("workflow audit: construct observation: %w", err)
	}
	return audit, nil
}

func (a *GitHubWorkflowAuditor) RepositoryFile(ctx context.Context, repoName, filePath, commitSHA string) ([]byte, error) {
	repo, err := parseRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("read repository file: %w", err)
	}
	clean := path.Clean(filePath)
	if filePath == "" || clean != filePath || strings.HasPrefix(clean, "/") || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return nil, fmt.Errorf("read repository file: invalid path %q", filePath)
	}
	if commitSHA == "" {
		return nil, errors.New("read repository file: empty commit")
	}
	content, _, err := a.repositoryContent(ctx, repo, filePath, commitSHA)
	if err != nil {
		return nil, fmt.Errorf("read repository file %s at %s: %w", filePath, commitSHA, err)
	}
	return content, nil
}

func (a *GitHubWorkflowAuditor) LastCommitTouching(ctx context.Context, repoName, filePath, commitSHA string) (string, error) {
	repo, err := parseRepo(repoName)
	if err != nil {
		return "", fmt.Errorf("last commit touching %s: %w", filePath, err)
	}
	if filePath == "" || !validCommitSHA(commitSHA) {
		return "", fmt.Errorf("last commit touching %q at %q: invalid input", filePath, commitSHA)
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	requestPath := fmt.Sprintf("/repos/%s/commits?path=%s&sha=%s&per_page=1",
		repo.path(), url.QueryEscape(filePath), url.QueryEscape(commitSHA))
	if err := a.getJSON(ctx, repo, requestPath, &commits); err != nil {
		return "", fmt.Errorf("last commit touching %s: %w", filePath, err)
	}
	if len(commits) != 1 || !validCommitSHA(commits[0].SHA) {
		return "", fmt.Errorf("last commit touching %s: response names no commit", filePath)
	}
	return commits[0].SHA, nil
}

func (a *GitHubWorkflowAuditor) DefaultBranch(ctx context.Context, repoName string) (int64, string, error) {
	repo, err := parseRepo(repoName)
	if err != nil {
		return 0, "", fmt.Errorf("read default branch: %w", err)
	}
	id, branch, err := a.forge.getRepositoryDefaultBranch(ctx, repo)
	if err != nil {
		return 0, "", fmt.Errorf("read default branch: %w", err)
	}
	if strings.HasPrefix(branch, "refs/") || ValidateBranchName(branch) != nil {
		return 0, "", fmt.Errorf("read default branch: invalid branch name %q", branch)
	}
	return id, branch, nil
}

func (a *GitHubWorkflowAuditor) collect(ctx context.Context, repo repoRef, sha, baseRef string) (workflowAuditEvidence, workflowFacts, error) {
	actionsPermissions, selectedActions, err := a.actionsPermissions(ctx, repo)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	defaultPerms, canApprove, err := a.defaultWorkflowPermissions(ctx, repo)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	workflows, dynamicWorkflows, err := a.workflows(ctx, repo, sha)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	localActions, err := a.localActionFiles(ctx, repo, sha)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	environments, secretEnvironments, err := a.environments(ctx, repo)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	runners, err := a.runners(ctx, repo)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	branchProtection, err := a.branchProtection(ctx, repo, baseRef)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, fmt.Errorf("read branch protection: %w", err)
	}
	rulesets, err := a.rulesets(ctx, repo)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, fmt.Errorf("read rulesets: %w", err)
	}
	sources := make([]workflowSource, len(workflows))
	for i, workflow := range workflows {
		sources[i] = workflowSource{Path: workflow.Path, Content: workflow.Content, Active: workflow.State == "active"}
	}
	actionSources := make([]localActionSource, 0, len(localActions))
	for _, action := range localActions {
		actionSources = append(actionSources, localActionSource{Path: action.Path, Content: action.Content})
	}
	facts, err := analyzeWorkflows(sources, actionSources, defaultPerms, secretEnvironments, runners, baseRef)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	facts.IssueCommentWorkflows, err = issueCommentWorkflows(sources, actionSources)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	facts.IssueWorkflows, err = issueWorkflows(sources, actionSources)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	facts.PullRequestChecks, err = pullRequestChecks(sources, branchProtection, rulesets)
	if err != nil {
		return workflowAuditEvidence{}, workflowFacts{}, err
	}
	evidenceWorkflows := make([]auditedWorkflow, len(workflows))
	for i, workflow := range workflows {
		workflow.Form, workflow.SHA, workflow.Content = auditedEvidenceForm(workflow.Path, workflow.SHA, workflow.Content)
		evidenceWorkflows[i] = workflow
	}
	evidenceLocalActions := make([]auditedFile, len(localActions))
	for i, action := range localActions {
		action.Form, action.SHA, action.Content = auditedEvidenceForm(action.Path, action.SHA, action.Content)
		evidenceLocalActions[i] = action
	}
	evidence := workflowAuditEvidence{
		Version: workflowAuditEncodingVersion, Repo: repo.path(),
		DefaultWorkflowPermissions: string(defaultPerms), CanApprovePullRequestReview: canApprove,
		ActionsPermissions: actionsPermissions, SelectedActions: selectedActions,
		Workflows: evidenceWorkflows, DynamicWorkflows: dynamicWorkflows,
		LocalActions: evidenceLocalActions, Environments: environments, Runners: runners,
		BranchProtection: branchProtection, Rulesets: rulesets,
	}
	return evidence, facts, nil
}

func (a *GitHubWorkflowAuditor) localActionFiles(ctx context.Context, repo repoRef, sha string) ([]auditedFile, error) {
	var decoded struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	requestPath := "/repos/" + repo.path() + "/git/trees/" + url.PathEscape(sha) + "?recursive=1"
	if err := a.getJSON(ctx, repo, requestPath, &decoded); err != nil {
		return nil, fmt.Errorf("list local action files: %w", err)
	}
	if decoded.Truncated {
		return nil, errors.New("list local action files: recursive tree is truncated")
	}
	if decoded.Tree == nil {
		return nil, errors.New("list local action files: response is not a tree")
	}
	var files []auditedFile
	for _, entry := range decoded.Tree {
		if !strings.HasPrefix(entry.Path, ".github/actions/") {
			continue
		}
		if entry.Type == "tree" {
			continue
		}
		if entry.Type != "blob" || entry.SHA == "" {
			return nil, fmt.Errorf("list local action files: unsupported entry %q of type %q", entry.Path, entry.Type)
		}
		content, blobSHA, err := a.repositoryContent(ctx, repo, entry.Path, sha)
		if err != nil {
			return nil, fmt.Errorf("read local action file %s: %w", entry.Path, err)
		}
		if blobSHA != entry.SHA {
			return nil, fmt.Errorf("read local action file %s: tree/content SHA mismatch", entry.Path)
		}
		files = append(files, auditedFile{Path: entry.Path, SHA: blobSHA, Content: content})
	}
	slices.SortFunc(files, func(x, y auditedFile) int { return strings.Compare(x.Path, y.Path) })
	return files, nil
}

func (a *GitHubWorkflowAuditor) actionsPermissions(ctx context.Context, repo repoRef) (any, any, error) {
	var permissions map[string]any
	requestPath := "/repos/" + repo.path() + "/actions/permissions"
	if err := a.getJSON(ctx, repo, requestPath, &permissions); err != nil {
		return nil, nil, fmt.Errorf("read Actions permissions: %w", err)
	}
	allowedActions, ok := permissions["allowed_actions"].(string)
	if !ok || allowedActions == "" {
		return nil, nil, errors.New("read Actions permissions: missing allowed_actions")
	}
	if allowedActions != "selected" {
		return permissions, nil, nil
	}
	var selected map[string]any
	requestPath += "/selected-actions"
	if err := a.getJSON(ctx, repo, requestPath, &selected); err != nil {
		return nil, nil, fmt.Errorf("read selected Actions permissions: %w", err)
	}
	return permissions, selected, nil
}

func (a *GitHubWorkflowAuditor) defaultWorkflowPermissions(ctx context.Context, repo repoRef) (domain.TokenPermissionsMode, bool, error) {
	var decoded struct {
		Default string `json:"default_workflow_permissions"`
		Approve bool   `json:"can_approve_pull_request_reviews"`
	}
	path := "/repos/" + repo.path() + "/actions/permissions/workflow"
	if err := a.getJSON(ctx, repo, path, &decoded); err != nil {
		return "", false, fmt.Errorf("read default workflow permissions: %w", err)
	}
	switch decoded.Default {
	case "read":
		return domain.TokenPermissionsReadOnly, decoded.Approve, nil
	case "write":
		return domain.TokenPermissionsReadWrite, decoded.Approve, nil
	default:
		return "", false, fmt.Errorf("read default workflow permissions: unsupported value %q", decoded.Default)
	}
}

func (a *GitHubWorkflowAuditor) workflows(ctx context.Context, repo repoRef, sha string) ([]auditedWorkflow, []auditDynamicWorkflow, error) {
	states := map[string]string{}
	dynamicStates := map[string]string{}
	for page := 1; page <= auditMaxPages; page++ {
		var decoded struct {
			Total     int `json:"total_count"`
			Workflows []struct {
				Path  string `json:"path"`
				State string `json:"state"`
			} `json:"workflows"`
		}
		requestPath := fmt.Sprintf("/repos/%s/actions/workflows?per_page=%d&page=%d", repo.path(), auditPageSize, page)
		if err := a.getJSON(ctx, repo, requestPath, &decoded); err != nil {
			return nil, nil, fmt.Errorf("list workflows: %w", err)
		}
		if decoded.Workflows == nil {
			return nil, nil, errors.New("list workflows: response is not a list")
		}
		for _, item := range decoded.Workflows {
			clean := path.Clean(item.Path)
			if clean != item.Path {
				return nil, nil, errors.New("list workflows: malformed workflow row")
			}
			switch item.State {
			case "active", "deleted", "disabled_fork", "disabled_inactivity", "disabled_manually":
			default:
				return nil, nil, errors.New("list workflows: malformed workflow row state")
			}
			switch {
			case strings.HasPrefix(clean, ".github/workflows/"):
				if _, exists := states[clean]; exists {
					return nil, nil, fmt.Errorf("list workflows: duplicate path %q", clean)
				}
				states[clean] = item.State
			case strings.HasPrefix(clean, "dynamic/"):
				if _, exists := dynamicStates[clean]; exists {
					return nil, nil, fmt.Errorf("list workflows: duplicate path %q", clean)
				}
				dynamicStates[clean] = item.State
			default:
				return nil, nil, errors.New("list workflows: malformed workflow row")
			}
		}
		if len(states)+len(dynamicStates) >= decoded.Total {
			break
		}
		if len(decoded.Workflows) < auditPageSize {
			return nil, nil, errors.New("list workflows: pagination ended before total_count")
		}
		if page == auditMaxPages {
			return nil, nil, errors.New("list workflows: pagination exceeded 100 pages")
		}
	}
	dynamic := make([]auditDynamicWorkflow, 0, len(dynamicStates))
	for dynamicPath, state := range dynamicStates {
		dynamic = append(dynamic, auditDynamicWorkflow{Path: dynamicPath, State: state})
	}
	slices.SortFunc(dynamic, func(x, y auditDynamicWorkflow) int { return strings.Compare(x.Path, y.Path) })

	var tree struct {
		Truncated bool `json:"truncated"`
		Entries   []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	requestPath := "/repos/" + repo.path() + "/git/trees/" + url.PathEscape(sha) + "?recursive=1"
	if err := a.getJSON(ctx, repo, requestPath, &tree); err != nil {
		return nil, nil, fmt.Errorf("list workflow files: %w", err)
	}
	if tree.Truncated {
		return nil, nil, errors.New("list workflow files: recursive tree is truncated")
	}
	if tree.Entries == nil {
		return nil, nil, errors.New("list workflow files: response is not a tree")
	}
	var all []auditedWorkflow
	seen := map[string]bool{}
	for _, entry := range tree.Entries {
		if path.Clean(entry.Path) != entry.Path {
			return nil, nil, fmt.Errorf("list workflow files: non-canonical path %q", entry.Path)
		}
		if !strings.HasPrefix(entry.Path, ".github/workflows/") ||
			(path.Ext(entry.Path) != ".yml" && path.Ext(entry.Path) != ".yaml") {
			continue
		}
		if seen[entry.Path] {
			return nil, nil, fmt.Errorf("list workflow files: duplicate path %q", entry.Path)
		}
		seen[entry.Path] = true
		if entry.Type != "blob" || entry.SHA == "" {
			return nil, nil, fmt.Errorf("list workflow files: unsupported entry %q of type %q", entry.Path, entry.Type)
		}
		content, blobSHA, err := a.repositoryContent(ctx, repo, entry.Path, sha)
		if err != nil {
			return nil, nil, fmt.Errorf("read workflow %s: %w", entry.Path, err)
		}
		if blobSHA != entry.SHA {
			return nil, nil, fmt.Errorf("read workflow %s: tree/content SHA mismatch", entry.Path)
		}
		state := states[entry.Path]
		if state == "" || state == "deleted" {
			state = "active"
		}
		all = append(all, auditedWorkflow{Path: entry.Path, SHA: blobSHA, State: state, Content: content})
	}
	slices.SortFunc(all, func(x, y auditedWorkflow) int { return strings.Compare(x.Path, y.Path) })
	return all, dynamic, nil
}

func (a *GitHubWorkflowAuditor) repositoryContent(ctx context.Context, repo repoRef, filePath, ref string) ([]byte, string, error) {
	segments := strings.Split(filePath, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	var decoded struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		SHA      string `json:"sha"`
		Path     string `json:"path"`
	}
	requestPath := "/repos/" + repo.path() + "/contents/" + strings.Join(segments, "/") + "?ref=" + url.QueryEscape(ref)
	if err := a.getJSON(ctx, repo, requestPath, &decoded); err != nil {
		return nil, "", err
	}
	if decoded.Type != "file" || decoded.Encoding != "base64" || decoded.SHA == "" || decoded.Path != filePath {
		return nil, "", errors.New("content response does not identify the requested file")
	}
	content, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(decoded.Content, "\n", ""))
	if err != nil {
		return nil, "", errors.New("content response is not valid base64")
	}
	return content, decoded.SHA, nil
}

func (a *GitHubWorkflowAuditor) environments(ctx context.Context, repo repoRef) ([]auditEnvironment, map[string]bool, error) {
	var environments []auditEnvironment
	secretEnvironments := map[string]bool{}
	for page := 1; page <= auditMaxPages; page++ {
		var decoded struct {
			Total        int `json:"total_count"`
			Environments []struct {
				Name                   string `json:"name"`
				ProtectionRules        any    `json:"protection_rules"`
				DeploymentBranchPolicy any    `json:"deployment_branch_policy"`
			} `json:"environments"`
		}
		requestPath := fmt.Sprintf("/repos/%s/environments?per_page=%d&page=%d", repo.path(), auditPageSize, page)
		if err := a.getJSON(ctx, repo, requestPath, &decoded); err != nil {
			return nil, nil, fmt.Errorf("list environments: %w", err)
		}
		if decoded.Environments == nil {
			return nil, nil, errors.New("list environments: response is not a list")
		}
		for _, env := range decoded.Environments {
			if env.Name == "" {
				return nil, nil, errors.New("list environments: empty name")
			}
			secrets, err := a.environmentSecrets(ctx, repo, env.Name)
			if err != nil {
				return nil, nil, fmt.Errorf("list environment %q secrets: %w", env.Name, err)
			}
			secretEnvironments[env.Name] = len(secrets) > 0
			environments = append(environments, auditEnvironment{
				Name: env.Name, Secrets: secrets,
				ProtectionRules: env.ProtectionRules, DeploymentBranchPolicy: env.DeploymentBranchPolicy,
			})
		}
		if len(environments) >= decoded.Total {
			break
		}
		if len(decoded.Environments) < auditPageSize {
			return nil, nil, errors.New("list environments: pagination ended before total_count")
		}
		if page == auditMaxPages {
			return nil, nil, errors.New("list environments: pagination exceeded 100 pages")
		}
	}
	slices.SortFunc(environments, func(x, y auditEnvironment) int { return strings.Compare(x.Name, y.Name) })
	return environments, secretEnvironments, nil
}

func (a *GitHubWorkflowAuditor) rulesets(ctx context.Context, repo repoRef) (any, error) {
	summaries, err := a.rulesetSummaries(ctx, repo)
	if errors.Is(err, errAuditFeatureUnavailable) {
		return auditUnavailableFeature{PlanUnavailable: true}, nil
	}
	if err != nil {
		return nil, err
	}
	details := make([]any, 0, len(summaries))
	for _, summary := range summaries {
		row, ok := summary.(map[string]any)
		if !ok {
			return nil, errors.New("ruleset summary is not an object")
		}
		id, ok := row["id"].(float64)
		if !ok || id <= 0 || id != float64(int64(id)) {
			return nil, errors.New("ruleset summary has invalid id")
		}
		var detail map[string]any
		requestPath := fmt.Sprintf("/repos/%s/rulesets/%d?includes_parents=true", repo.path(), int64(id))
		if err := a.getJSON(ctx, repo, requestPath, &detail); err != nil {
			return nil, err
		}
		details = append(details, detail)
	}
	if err := sortJSONValues(details); err != nil {
		return nil, err
	}
	return details, nil
}

func sortJSONValues(values []any) error {
	type encodedValue struct {
		value   any
		encoded string
	}
	encoded := make([]encodedValue, len(values))
	for i, value := range values {
		body, err := json.Marshal(value)
		if err != nil {
			return err
		}
		encoded[i] = encodedValue{value: value, encoded: string(body)}
	}
	slices.SortFunc(encoded, func(x, y encodedValue) int { return strings.Compare(x.encoded, y.encoded) })
	for i := range encoded {
		values[i] = encoded[i].value
	}
	return nil
}

func (a *GitHubWorkflowAuditor) environmentSecrets(ctx context.Context, repo repoRef, environment string) ([]string, error) {
	var names []string
	for page := 1; page <= auditMaxPages; page++ {
		var decoded struct {
			Total   int `json:"total_count"`
			Secrets []struct {
				Name string `json:"name"`
			} `json:"secrets"`
		}
		requestPath := fmt.Sprintf("/repos/%s/environments/%s/secrets?per_page=%d&page=%d", repo.path(), url.PathEscape(environment), auditPageSize, page)
		if err := a.getJSON(ctx, repo, requestPath, &decoded); err != nil {
			return nil, err
		}
		if decoded.Secrets == nil {
			return nil, errors.New("response is not a list")
		}
		for _, secret := range decoded.Secrets {
			if secret.Name == "" {
				return nil, errors.New("response carries empty secret name")
			}
			names = append(names, secret.Name)
		}
		if len(names) >= decoded.Total {
			break
		}
		if len(decoded.Secrets) < auditPageSize {
			return nil, errors.New("pagination ended before total_count")
		}
		if page == auditMaxPages {
			return nil, errors.New("pagination exceeded 100 pages")
		}
	}
	slices.Sort(names)
	return names, nil
}

func (a *GitHubWorkflowAuditor) runners(ctx context.Context, repo repoRef) ([]auditRunner, error) {
	var runners []auditRunner
	for page := 1; page <= auditMaxPages; page++ {
		var decoded struct {
			Total   int `json:"total_count"`
			Runners []struct {
				Name   string `json:"name"`
				Labels []struct {
					Name string `json:"name"`
				} `json:"labels"`
			} `json:"runners"`
		}
		requestPath := fmt.Sprintf("/repos/%s/actions/runners?per_page=%d&page=%d", repo.path(), auditPageSize, page)
		if err := a.getJSON(ctx, repo, requestPath, &decoded); err != nil {
			return nil, fmt.Errorf("list self-hosted runners: %w", err)
		}
		if decoded.Runners == nil {
			return nil, errors.New("list self-hosted runners: response is not a list")
		}
		for _, runner := range decoded.Runners {
			if runner.Name == "" || runner.Labels == nil {
				return nil, errors.New("list self-hosted runners: malformed row")
			}
			labels := make([]string, len(runner.Labels))
			for i, label := range runner.Labels {
				if label.Name == "" {
					return nil, errors.New("list self-hosted runners: empty label")
				}
				labels[i] = label.Name
			}
			slices.Sort(labels)
			runners = append(runners, auditRunner{Name: runner.Name, Labels: labels})
		}
		if len(runners) >= decoded.Total {
			break
		}
		if len(decoded.Runners) < auditPageSize {
			return nil, errors.New("list self-hosted runners: pagination ended before total_count")
		}
		if page == auditMaxPages {
			return nil, errors.New("list self-hosted runners: pagination exceeded 100 pages")
		}
	}
	slices.SortFunc(runners, func(x, y auditRunner) int { return strings.Compare(x.Name, y.Name) })
	return runners, nil
}

func (a *GitHubWorkflowAuditor) branchProtection(ctx context.Context, repo repoRef, baseRef string) (any, error) {
	requestPath := "/repos/" + repo.path() + "/branches/" + url.PathEscape(baseRef) + "/protection"
	resp, err := a.forge.do(ctx, http.MethodGet, repo, requestPath, "", nil)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if auditFeatureUnavailable(resp) {
		return auditUnavailableFeature{PlanUnavailable: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, RequestPath: requestPath}
	}
	var decoded any
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return nil, err
	}
	if _, ok := decoded.(map[string]any); !ok {
		return nil, errors.New("response is not an object")
	}
	return decoded, nil
}

func (a *GitHubWorkflowAuditor) rulesetSummaries(ctx context.Context, repo repoRef) ([]any, error) {
	var all []any
	for page := 1; page <= auditMaxPages; page++ {
		decoded, err := a.rulesetPage(ctx, repo, page)
		if err != nil {
			return nil, err
		}
		if decoded == nil {
			return nil, errors.New("response is not a list")
		}
		all = append(all, decoded...)
		if len(decoded) < auditPageSize {
			return all, nil
		}
	}
	return nil, errors.New("pagination exceeded 100 pages")
}

func (a *GitHubWorkflowAuditor) rulesetPage(ctx context.Context, repo repoRef, page int) ([]any, error) {
	requestPath := fmt.Sprintf("/repos/%s/rulesets?includes_parents=true&per_page=%d&page=%d", repo.path(), auditPageSize, page)
	resp, err := a.forge.do(ctx, http.MethodGet, repo, requestPath, "", nil)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp.Body)
	if page == 1 && auditFeatureUnavailable(resp) {
		return nil, errAuditFeatureUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, RequestPath: requestPath}
	}
	var decoded []any
	if err := decodeResponse(resp.Body, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

func auditFeatureUnavailable(resp *http.Response) bool {
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	var decoded struct {
		Message string `json:"message"`
	}
	return decodeResponse(resp.Body, &decoded) == nil &&
		decoded.Message == "Upgrade to GitHub Pro or make this repository public to enable this feature."
}

func (a *GitHubWorkflowAuditor) getJSON(ctx context.Context, repo repoRef, requestPath string, out any) error {
	resp, err := a.forge.do(ctx, http.MethodGet, repo, requestPath, "", nil)
	if err != nil {
		return err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return &APIError{Status: resp.StatusCode, RequestPath: requestPath}
	}
	return decodeResponse(resp.Body, out)
}

var (
	_ WorkflowAuditor      = (*GitHubWorkflowAuditor)(nil)
	_ WorkflowCommitSource = (*GitHubWorkflowAuditor)(nil)
)
