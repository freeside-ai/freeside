package domain

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const trustProfileEncodingVersion = "freeside-trust-profile/v6"

type ProtectedPathConfig struct {
	ExtraAutomationControlPatterns   []string `json:"extra_automation_control_patterns"`
	ExtraReviewerInstructionPatterns []string `json:"extra_reviewer_instruction_patterns"`
	ExtraGitMetadataPatterns         []string `json:"extra_git_metadata_patterns"`
	ExtraVerificationControlPatterns []string `json:"extra_verification_control_patterns"`
	ExtraPromptsAndPolicyPatterns    []string `json:"extra_prompts_and_policy_patterns"`
	ExtraEgressAndTrustPatterns      []string `json:"extra_egress_and_trust_patterns"`
	ExtraMaterialityRulesPatterns    []string `json:"extra_materiality_rules_patterns"`
}

func (c ProtectedPathConfig) Validate() error {
	for _, list := range []struct {
		name     string
		patterns []string
	}{
		{"extra_automation_control_patterns", c.ExtraAutomationControlPatterns},
		{"extra_reviewer_instruction_patterns", c.ExtraReviewerInstructionPatterns},
		{"extra_git_metadata_patterns", c.ExtraGitMetadataPatterns},
		{"extra_verification_control_patterns", c.ExtraVerificationControlPatterns},
		{"extra_prompts_and_policy_patterns", c.ExtraPromptsAndPolicyPatterns},
		{"extra_egress_and_trust_patterns", c.ExtraEgressAndTrustPatterns},
		{"extra_materiality_rules_patterns", c.ExtraMaterialityRulesPatterns},
	} {
		if list.patterns != nil && len(list.patterns) == 0 {
			return fmt.Errorf("protected paths %s: empty list must be nil: %w", list.name, ErrPatternsNotCanonical)
		}
		for i, pat := range list.patterns {
			if pat == "" {
				return fmt.Errorf("protected paths %s: %w", list.name, ErrEmptyField)
			}
			if pat[0] == '/' {
				return fmt.Errorf("protected paths %s %q: pattern must be repository-relative: %w", list.name, pat, ErrPatternsNotCanonical)
			}
			for _, seg := range strings.Split(pat, "/") {
				if seg == "" || seg == "." || seg == ".." {
					return fmt.Errorf("protected paths %s %q: unmatchable %q segment: %w", list.name, pat, seg, ErrPatternsNotCanonical)
				}
			}
			if _, err := path.Match(pat, ""); err != nil {
				return fmt.Errorf("protected paths %s %q: %w", list.name, pat, err)
			}
			if i > 0 && list.patterns[i-1] >= pat {
				return fmt.Errorf("protected paths %s %q after %q: %w", list.name, pat, list.patterns[i-1], ErrPatternsNotCanonical)
			}
		}
	}
	return nil
}

func (c ProtectedPathConfig) canonicalize() ProtectedPathConfig {
	c.ExtraAutomationControlPatterns = canonicalPatterns(c.ExtraAutomationControlPatterns)
	c.ExtraReviewerInstructionPatterns = canonicalPatterns(c.ExtraReviewerInstructionPatterns)
	c.ExtraGitMetadataPatterns = canonicalPatterns(c.ExtraGitMetadataPatterns)
	c.ExtraVerificationControlPatterns = canonicalPatterns(c.ExtraVerificationControlPatterns)
	c.ExtraPromptsAndPolicyPatterns = canonicalPatterns(c.ExtraPromptsAndPolicyPatterns)
	c.ExtraEgressAndTrustPatterns = canonicalPatterns(c.ExtraEgressAndTrustPatterns)
	c.ExtraMaterialityRulesPatterns = canonicalPatterns(c.ExtraMaterialityRulesPatterns)
	return c
}

func canonicalPatterns(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string(nil), in...)
	slices.Sort(out)
	return slices.Compact(out)
}

type ReviewSettings struct {
	Mode         ReviewMode `json:"mode"`
	ConfigDigest Digest     `json:"config_digest"`
}

func (r ReviewSettings) Validate() error {
	if !r.Mode.valid() {
		return fmt.Errorf("review mode %q: %w", r.Mode, ErrInvalidReviewMode)
	}
	if r.ConfigDigest == "" {
		return fmt.Errorf("review config_digest: %w", ErrEmptyField)
	}
	return nil
}

type ExternalReviewer struct {
	Forge     ExternalReviewForge     `json:"forge"`
	AccountID int64                   `json:"account_id"`
	Login     string                  `json:"login"`
	Authority ExternalReviewAuthority `json:"authority"`
}

func (r ExternalReviewer) Validate() error {
	if !r.Forge.valid() {
		return fmt.Errorf("external reviewer forge %q: %w", r.Forge, ErrInvalidExternalReviewForge)
	}
	if r.AccountID <= 0 {
		return fmt.Errorf("external reviewer account_id %d: %w", r.AccountID, ErrNonPositive)
	}
	if err := validateExternalReviewerLogin(r.Login); err != nil {
		return err
	}
	if !r.Authority.valid() {
		return fmt.Errorf("external reviewer %q authority %q: %w", r.Login, r.Authority, ErrInvalidExternalReviewAuthority)
	}
	return nil
}

func validateExternalReviewerLogin(login string) error {
	if login == "" {
		return fmt.Errorf("external reviewer login: %w", ErrEmptyField)
	}
	if !utf8.ValidString(login) {
		return fmt.Errorf("external reviewer login: %w", ErrExternalReviewerLoginInvalid)
	}
	for _, r := range login {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("external reviewer login %q: %w", login, ErrExternalReviewerLoginInvalid)
		}
	}
	return nil
}

func compareExternalReviewerIdentity(a, b ExternalReviewer) int {
	return cmp.Or(cmp.Compare(a.Forge, b.Forge), cmp.Compare(a.AccountID, b.AccountID))
}

func canonicalExternalReviewers(in []ExternalReviewer) []ExternalReviewer {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b ExternalReviewer) int {
		return cmp.Or(
			compareExternalReviewerIdentity(a, b),
			cmp.Compare(a.Login, b.Login),
			cmp.Compare(a.Authority, b.Authority),
		)
	})
	return slices.Compact(out)
}

func validateExternalReviewers(list []ExternalReviewer) error {
	if list != nil && len(list) == 0 {
		return fmt.Errorf("external_reviewers: empty list must be nil: %w", ErrExternalReviewersNotCanonical)
	}
	for i, r := range list {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("external_reviewers[%d]: %w", i, err)
		}
		if i > 0 && compareExternalReviewerIdentity(list[i-1], r) >= 0 {
			return fmt.Errorf("external_reviewers[%d] %s:%d after %s:%d: %w",
				i, r.Forge, r.AccountID, list[i-1].Forge, list[i-1].AccountID, ErrExternalReviewersNotCanonical)
		}
	}
	return nil
}

type IssueCommentWorkflow struct {
	Path   string `json:"path"`
	Digest Digest `json:"digest"`
}

func (w IssueCommentWorkflow) Validate() error {
	return validateWorkflowEntry(w, "issue_comment", ErrIssueCommentWorkflowsInvalid)
}

func validateWorkflowEntry(w IssueCommentWorkflow, label string, invalidErr error) error {
	if w.Path == "" {
		return fmt.Errorf("%s workflow path: %w", label, ErrEmptyField)
	}
	if !strings.HasPrefix(w.Path, ".github/workflows/") || path.Clean(w.Path) != w.Path {
		return fmt.Errorf("%s workflow path %q is not a canonical .github/workflows/ path: %w", label, w.Path, invalidErr)
	}
	if w.Digest == "" {
		return fmt.Errorf("%s workflow %s digest: %w", label, w.Path, ErrEmptyField)
	}
	return nil
}

func canonicalIssueCommentWorkflows(in []IssueCommentWorkflow) []IssueCommentWorkflow {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b IssueCommentWorkflow) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Digest, b.Digest))
	})
	return slices.Compact(out)
}

func validateWorkflowSet(list []IssueCommentWorkflow, field, label string, invalidErr error) error {
	if list != nil && len(list) == 0 {
		return fmt.Errorf("%s: empty list must be nil: %w", field, invalidErr)
	}
	for i, w := range list {
		if err := validateWorkflowEntry(w, label, invalidErr); err != nil {
			return fmt.Errorf("%s[%d]: %w", field, i, err)
		}
		if i > 0 && list[i-1].Path >= w.Path {
			return fmt.Errorf("%s[%d] %s after %s: %w", field, i, w.Path, list[i-1].Path, invalidErr)
		}
	}
	return nil
}

func validateIssueCommentWorkflows(list []IssueCommentWorkflow) error {
	return validateWorkflowSet(list, "issue_comment_workflows", "issue_comment", ErrIssueCommentWorkflowsInvalid)
}

func validateIssueWorkflows(list []IssueCommentWorkflow) error {
	return validateWorkflowSet(list, "issue_workflows", "issues", ErrIssueWorkflowsInvalid)
}

type AutomationTrustProfile struct {
	Repo                       string                 `json:"repo"`
	RepositoryID               int64                  `json:"repository_id"`
	PRExecution                PRExecutionMode        `json:"pr_execution"`
	CandidateAutomationChanges AutomationChangePolicy `json:"candidate_automation_changes"`
	PRGitHubTokenPermissions   TokenPermissionsMode   `json:"pr_github_token_permissions"`
	AllowOIDC                  bool                   `json:"allow_oidc"`
	AllowEnvironmentSecrets    bool                   `json:"allow_environment_secrets"`
	AllowSecretBearingPRJobs   bool                   `json:"allow_secret_bearing_pr_jobs"`
	AllowSelfHostedCI          bool                   `json:"allow_self_hosted_ci"`
	AllowPullRequestTarget     bool                   `json:"allow_pull_request_target"`
	AllowReusableWorkflows     bool                   `json:"allow_reusable_workflows"`
	AllowPackagePublishing     bool                   `json:"allow_package_publishing"`
	AllowArtifactConsumers     bool                   `json:"allow_artifact_consumers"`
	AllowIssueCommentWorkflows bool                   `json:"allow_issue_comment_workflows,omitempty"`
	AllowIssueWorkflows        bool                   `json:"allow_issue_workflows,omitempty"`
	CommitPlan                 CommitPlanMode         `json:"commit_plan"`
	MessageRuleset             MessageRuleset         `json:"message_ruleset"`
	WorkflowAuditDigest        Digest                 `json:"workflow_audit_digest"`
	Review                     ReviewSettings         `json:"review"`
	ProtectedPaths             ProtectedPathConfig    `json:"protected_paths"`
	IssueCommentWorkflows      []IssueCommentWorkflow `json:"issue_comment_workflows,omitempty"`
	IssueWorkflows             []IssueCommentWorkflow `json:"issue_workflows,omitempty"`
	ExternalReviewers          []ExternalReviewer     `json:"external_reviewers,omitempty"`
	ProfileDigest              Digest                 `json:"profile_digest"`
}

func (c ControlPlaneCategory) AdvisoryUnder(policy AutomationChangePolicy) bool {
	switch c {
	case ControlPlaneReviewerInstructions:
		return true
	case ControlPlaneWorkflowConfiguration:
		switch policy {
		case AutomationChangesAdvisory:
			return true
		case AutomationChangesBlocked:
			return false
		}
		return false
	case ControlPlanePromptsAndPolicy, ControlPlaneEgressAndTrust,
		ControlPlaneVerificationRecipes, ControlPlaneMaterialityRules:
		return false
	}
	return false
}

type AutomationTrustProfileInput struct {
	Repo                       string
	RepositoryID               int64
	PRExecution                PRExecutionMode
	CandidateAutomationChanges AutomationChangePolicy
	PRGitHubTokenPermissions   TokenPermissionsMode
	AllowOIDC                  bool
	AllowEnvironmentSecrets    bool
	AllowSecretBearingPRJobs   bool
	AllowSelfHostedCI          bool
	AllowPullRequestTarget     bool
	AllowReusableWorkflows     bool
	AllowPackagePublishing     bool
	AllowArtifactConsumers     bool
	AllowIssueCommentWorkflows bool
	AllowIssueWorkflows        bool
	CommitPlan                 CommitPlanMode
	MessageRuleset             MessageRuleset
	WorkflowAuditDigest        Digest
	Review                     ReviewSettings
	ProtectedPaths             ProtectedPathConfig
	IssueCommentWorkflows      []IssueCommentWorkflow
	IssueWorkflows             []IssueCommentWorkflow
	ExternalReviewers          []ExternalReviewer
}

func NewAutomationTrustProfile(in AutomationTrustProfileInput) (AutomationTrustProfile, error) {
	p := AutomationTrustProfile{
		Repo:                       in.Repo,
		RepositoryID:               in.RepositoryID,
		PRExecution:                in.PRExecution,
		CandidateAutomationChanges: in.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   in.PRGitHubTokenPermissions,
		AllowOIDC:                  in.AllowOIDC,
		AllowEnvironmentSecrets:    in.AllowEnvironmentSecrets,
		AllowSecretBearingPRJobs:   in.AllowSecretBearingPRJobs,
		AllowSelfHostedCI:          in.AllowSelfHostedCI,
		AllowPullRequestTarget:     in.AllowPullRequestTarget,
		AllowReusableWorkflows:     in.AllowReusableWorkflows,
		AllowPackagePublishing:     in.AllowPackagePublishing,
		AllowArtifactConsumers:     in.AllowArtifactConsumers,
		AllowIssueCommentWorkflows: in.AllowIssueCommentWorkflows,
		AllowIssueWorkflows:        in.AllowIssueWorkflows,
		CommitPlan:                 in.CommitPlan,
		MessageRuleset:             in.MessageRuleset,
		WorkflowAuditDigest:        in.WorkflowAuditDigest,
		Review:                     in.Review,
		ProtectedPaths:             in.ProtectedPaths.canonicalize(),
		IssueCommentWorkflows:      canonicalIssueCommentWorkflows(in.IssueCommentWorkflows),
		IssueWorkflows:             canonicalIssueCommentWorkflows(in.IssueWorkflows),
		ExternalReviewers:          canonicalExternalReviewers(in.ExternalReviewers),
	}
	digest, err := p.ComputeDigest()
	if err != nil {
		return AutomationTrustProfile{}, err
	}
	p.ProfileDigest = digest
	if err := p.Validate(); err != nil {
		return AutomationTrustProfile{}, err
	}
	return p, nil
}

type canonicalTrustProfile struct {
	Version                    string                 `json:"version"`
	Repo                       string                 `json:"repo"`
	RepositoryID               int64                  `json:"repository_id"`
	PRExecution                PRExecutionMode        `json:"pr_execution"`
	CandidateAutomationChanges AutomationChangePolicy `json:"candidate_automation_changes"`
	PRGitHubTokenPermissions   TokenPermissionsMode   `json:"pr_github_token_permissions"`
	AllowOIDC                  bool                   `json:"allow_oidc"`
	AllowEnvironmentSecrets    bool                   `json:"allow_environment_secrets"`
	AllowSecretBearingPRJobs   bool                   `json:"allow_secret_bearing_pr_jobs"`
	AllowSelfHostedCI          bool                   `json:"allow_self_hosted_ci"`
	AllowPullRequestTarget     bool                   `json:"allow_pull_request_target"`
	AllowReusableWorkflows     bool                   `json:"allow_reusable_workflows"`
	AllowPackagePublishing     bool                   `json:"allow_package_publishing"`
	AllowArtifactConsumers     bool                   `json:"allow_artifact_consumers"`
	AllowIssueCommentWorkflows bool                   `json:"allow_issue_comment_workflows,omitempty"`
	AllowIssueWorkflows        bool                   `json:"allow_issue_workflows,omitempty"`
	CommitPlan                 CommitPlanMode         `json:"commit_plan"`
	MessageRuleset             MessageRuleset         `json:"message_ruleset"`
	WorkflowAuditDigest        Digest                 `json:"workflow_audit_digest"`
	Review                     ReviewSettings         `json:"review"`
	ProtectedPaths             ProtectedPathConfig    `json:"protected_paths"`
	IssueCommentWorkflows      []IssueCommentWorkflow `json:"issue_comment_workflows,omitempty"`
	IssueWorkflows             []IssueCommentWorkflow `json:"issue_workflows,omitempty"`
	ExternalReviewers          []ExternalReviewer     `json:"external_reviewers,omitempty"`
}

func (p AutomationTrustProfile) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(canonicalTrustProfile{
		Version:                    trustProfileEncodingVersion,
		Repo:                       p.Repo,
		RepositoryID:               p.RepositoryID,
		PRExecution:                p.PRExecution,
		CandidateAutomationChanges: p.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   p.PRGitHubTokenPermissions,
		AllowOIDC:                  p.AllowOIDC,
		AllowEnvironmentSecrets:    p.AllowEnvironmentSecrets,
		AllowSecretBearingPRJobs:   p.AllowSecretBearingPRJobs,
		AllowSelfHostedCI:          p.AllowSelfHostedCI,
		AllowPullRequestTarget:     p.AllowPullRequestTarget,
		AllowReusableWorkflows:     p.AllowReusableWorkflows,
		AllowPackagePublishing:     p.AllowPackagePublishing,
		AllowArtifactConsumers:     p.AllowArtifactConsumers,
		AllowIssueCommentWorkflows: p.AllowIssueCommentWorkflows,
		AllowIssueWorkflows:        p.AllowIssueWorkflows,
		CommitPlan:                 p.CommitPlan,
		MessageRuleset:             p.MessageRuleset,
		WorkflowAuditDigest:        p.WorkflowAuditDigest,
		Review:                     p.Review,
		ProtectedPaths:             p.ProtectedPaths.canonicalize(),
		IssueCommentWorkflows:      canonicalIssueCommentWorkflows(p.IssueCommentWorkflows),
		IssueWorkflows:             canonicalIssueCommentWorkflows(p.IssueWorkflows),
		ExternalReviewers:          canonicalExternalReviewers(p.ExternalReviewers),
	})
	if err != nil {
		return "", fmt.Errorf("trust profile digest: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (p AutomationTrustProfile) Validate() error {
	if p.Repo == "" {
		return fmt.Errorf("trust profile repo: %w", ErrEmptyField)
	}
	if p.RepositoryID <= 0 {
		return fmt.Errorf("trust profile repository_id %d: %w", p.RepositoryID, ErrNonPositive)
	}
	if !p.PRExecution.valid() {
		return fmt.Errorf("trust profile pr_execution %q: %w", p.PRExecution, ErrInvalidPRExecutionMode)
	}
	if !p.CandidateAutomationChanges.valid() {
		return fmt.Errorf("trust profile candidate_automation_changes %q: %w", p.CandidateAutomationChanges, ErrInvalidAutomationChanges)
	}
	if !p.PRGitHubTokenPermissions.valid() {
		return fmt.Errorf("trust profile pr_github_token_permissions %q: %w", p.PRGitHubTokenPermissions, ErrInvalidTokenPermissions)
	}
	if !p.CommitPlan.valid() {
		return fmt.Errorf("trust profile commit_plan %q: %w", p.CommitPlan, ErrInvalidCommitPlanMode)
	}
	if !p.MessageRuleset.valid() {
		return fmt.Errorf("trust profile message_ruleset %q: %w", p.MessageRuleset, ErrUnknownMessageRuleset)
	}
	if p.WorkflowAuditDigest == "" {
		return fmt.Errorf("trust profile workflow_audit_digest: %w", ErrEmptyField)
	}
	if err := p.Review.Validate(); err != nil {
		return fmt.Errorf("trust profile %s: %w", p.Repo, err)
	}
	if err := p.ProtectedPaths.Validate(); err != nil {
		return fmt.Errorf("trust profile %s: %w", p.Repo, err)
	}
	if err := validateIssueCommentWorkflows(p.IssueCommentWorkflows); err != nil {
		return fmt.Errorf("trust profile %s: %w", p.Repo, err)
	}
	if !p.AllowIssueCommentWorkflows && len(p.IssueCommentWorkflows) > 0 {
		return fmt.Errorf("trust profile %s allow_issue_comment_workflows %t with %d listed workflows: %w",
			p.Repo, p.AllowIssueCommentWorkflows, len(p.IssueCommentWorkflows), ErrIssueCommentWorkflowsInvalid)
	}
	if err := validateIssueWorkflows(p.IssueWorkflows); err != nil {
		return fmt.Errorf("trust profile %s: %w", p.Repo, err)
	}
	if !p.AllowIssueWorkflows && len(p.IssueWorkflows) > 0 {
		return fmt.Errorf("trust profile %s allow_issue_workflows %t with %d listed workflows: %w",
			p.Repo, p.AllowIssueWorkflows, len(p.IssueWorkflows), ErrIssueWorkflowsInvalid)
	}
	if err := validateExternalReviewers(p.ExternalReviewers); err != nil {
		return fmt.Errorf("trust profile %s: %w", p.Repo, err)
	}
	if p.ProfileDigest == "" {
		return fmt.Errorf("trust profile profile_digest: %w", ErrEmptyField)
	}
	computed, err := p.ComputeDigest()
	if err != nil {
		return err
	}
	if p.ProfileDigest != computed {
		return fmt.Errorf("trust profile %s digest %q, content resolves to %q: %w", p.Repo, p.ProfileDigest, computed, ErrProfileDigestMismatch)
	}
	return nil
}

func (p AutomationTrustProfile) ExternalReviewAuthorityFor(
	forge ExternalReviewForge, accountID int64, login string,
) (ExternalReviewAuthority, bool) {
	for _, r := range p.ExternalReviewers {
		if r.Forge == forge && r.AccountID == accountID && r.Login == login {
			return r.Authority, true
		}
	}
	return "", false
}

type WorkflowAudit struct {
	Repo                  string                 `json:"repo"`
	AuditedCommitSHA      string                 `json:"audited_commit_sha"`
	AuditedRef            string                 `json:"audited_ref"`
	AuditedAt             time.Time              `json:"audited_at"`
	WorkflowAuditDigest   Digest                 `json:"workflow_audit_digest"`
	Evidence              *WorkflowAuditEvidence `json:"-"`
	EffectiveTokenPerms   TokenPermissionsMode   `json:"effective_token_permissions"`
	OIDCAvailable         bool                   `json:"oidc_available"`
	EnvironmentSecrets    bool                   `json:"environment_secrets"`
	SecretBearingPRJobs   bool                   `json:"secret_bearing_pr_jobs"`
	PullRequestTarget     bool                   `json:"pull_request_target"`
	ReusableWorkflows     bool                   `json:"reusable_workflows"`
	SelfHostedRunners     bool                   `json:"self_hosted_runners"`
	PackagePublishing     bool                   `json:"package_publishing"`
	ArtifactConsumers     bool                   `json:"artifact_consuming_workflows"`
	IssueCommentWorkflows []IssueCommentWorkflow `json:"issue_comment_workflows"`
	IssueWorkflows        []IssueCommentWorkflow `json:"issue_workflows"`
	PullRequestChecks     *bool                  `json:"pull_request_checks"`
	ReviewDecisionRef     string                 `json:"review_decision_ref,omitempty"`
	PrivilegeSources      []PrivilegeSource      `json:"privilege_sources,omitempty"`
}

type PrivilegeSource struct {
	Axis     PrivilegeAxis `json:"axis"`
	Workflow string        `json:"workflow,omitempty"`
	Job      string        `json:"job,omitempty"`
	Setting  string        `json:"setting,omitempty"`
}

func (a WorkflowAudit) privilegeSource(axis PrivilegeAxis) PrivilegeSource {
	for _, source := range a.PrivilegeSources {
		if source.Axis == axis {
			return source
		}
	}
	return PrivilegeSource{Axis: axis}
}

func (a WorkflowAudit) Validate() error {
	if a.Repo == "" {
		return fmt.Errorf("workflow audit repo: %w", ErrEmptyField)
	}
	if a.AuditedCommitSHA == "" {
		return fmt.Errorf("workflow audit %s audited_commit_sha: %w", a.Repo, ErrEmptyField)
	}
	if a.AuditedAt.IsZero() {
		return fmt.Errorf("workflow audit %s audited_at: %w", a.Repo, ErrMissingTimestamp)
	}
	if a.WorkflowAuditDigest == "" {
		return fmt.Errorf("workflow audit %s workflow_audit_digest: %w", a.Repo, ErrEmptyField)
	}
	if a.Evidence != nil {
		if err := a.Evidence.ValidateBinding(a.Repo, a.WorkflowAuditDigest); err != nil {
			return err
		}
	}
	if !a.EffectiveTokenPerms.valid() {
		return fmt.Errorf("workflow audit %s effective_token_permissions %q: %w", a.Repo, a.EffectiveTokenPerms, ErrInvalidTokenPermissions)
	}
	if err := validateIssueCommentWorkflows(a.IssueCommentWorkflows); err != nil {
		return fmt.Errorf("workflow audit %s: %w", a.Repo, err)
	}
	if err := validateIssueWorkflows(a.IssueWorkflows); err != nil {
		return fmt.Errorf("workflow audit %s: %w", a.Repo, err)
	}
	for _, source := range a.PrivilegeSources {
		if !source.Axis.valid() {
			return fmt.Errorf("workflow audit %s privilege source axis %q: %w", a.Repo, source.Axis, ErrInvalidPrivilegeAxis)
		}
	}
	return nil
}

type TrustDriftError struct {
	AuditedCommitSHA string
	Axis             string
	Approved         string
	Observed         string
	Workflow         string
	Job              string
	Setting          string
	Commit           string
}

func (e *TrustDriftError) Error() string {
	var source strings.Builder
	if e.Workflow != "" {
		fmt.Fprintf(&source, " in workflow %q", e.Workflow)
	}
	if e.Job != "" {
		fmt.Fprintf(&source, " job %q", e.Job)
	}
	if e.Setting != "" {
		fmt.Fprintf(&source, " from setting %s", e.Setting)
	}
	if e.Commit != "" {
		fmt.Fprintf(&source, ", workflow last changed in commit %s", e.Commit)
	}
	return fmt.Sprintf("automation authority drifted on %s%s: approved %q, observed %q: %v",
		e.Axis, source.String(), e.Approved, e.Observed, ErrTrustProfileDrift)
}

func (e *TrustDriftError) Is(target error) bool { return target == ErrTrustProfileDrift }

func limitCrossing(audit WorkflowAudit, axis PrivilegeAxis, approved, observed string) *TrustDriftError {
	source := audit.privilegeSource(axis)
	return &TrustDriftError{
		AuditedCommitSHA: audit.AuditedCommitSHA,
		Axis:             string(axis), Approved: approved, Observed: observed,
		Workflow: source.Workflow, Job: source.Job, Setting: source.Setting,
	}
}

func EvaluateTrustLimits(profile AutomationTrustProfile, audit WorkflowAudit) error {
	if audit.Repo != profile.Repo {
		return &TrustDriftError{Axis: "repo", Approved: profile.Repo, Observed: audit.Repo}
	}
	if audit.EffectiveTokenPerms == TokenPermissionsReadWrite && profile.PRGitHubTokenPermissions == TokenPermissionsReadOnly {
		return limitCrossing(audit, PrivilegeAxisTokenPermissions,
			string(profile.PRGitHubTokenPermissions), string(audit.EffectiveTokenPerms))
	}
	for _, ax := range []struct {
		name     PrivilegeAxis
		observed bool
		allowed  bool
	}{
		{PrivilegeAxisOIDC, audit.OIDCAvailable, profile.AllowOIDC},
		{PrivilegeAxisEnvironmentSecrets, audit.EnvironmentSecrets, profile.AllowEnvironmentSecrets},
		{PrivilegeAxisSecretBearingPRJobs, audit.SecretBearingPRJobs, profile.AllowSecretBearingPRJobs},
		{PrivilegeAxisSelfHostedRunners, audit.SelfHostedRunners, profile.AllowSelfHostedCI},
		{PrivilegeAxisPullRequestTarget, audit.PullRequestTarget, profile.AllowPullRequestTarget},
		{PrivilegeAxisReusableWorkflows, audit.ReusableWorkflows, profile.AllowReusableWorkflows},
		{PrivilegeAxisPackagePublishing, audit.PackagePublishing, profile.AllowPackagePublishing},
		{PrivilegeAxisArtifactConsumers, audit.ArtifactConsumers, profile.AllowArtifactConsumers},
	} {
		if ax.observed && !ax.allowed {
			return limitCrossing(audit, ax.name, "false", "true")
		}
	}
	return nil
}

type PrivilegeAxis string

const (
	PrivilegeAxisTokenPermissions    PrivilegeAxis = "token_permissions"
	PrivilegeAxisOIDC                PrivilegeAxis = "oidc"
	PrivilegeAxisEnvironmentSecrets  PrivilegeAxis = "environment_secrets"
	PrivilegeAxisSecretBearingPRJobs PrivilegeAxis = "secret_bearing_pr_jobs"
	PrivilegeAxisSelfHostedRunners   PrivilegeAxis = "self_hosted_runners"
	PrivilegeAxisPullRequestTarget   PrivilegeAxis = "pull_request_target"
	PrivilegeAxisReusableWorkflows   PrivilegeAxis = "reusable_workflows"
	PrivilegeAxisPackagePublishing   PrivilegeAxis = "package_publishing"
	PrivilegeAxisArtifactConsumers   PrivilegeAxis = "artifact_consumers"
)

var AllPrivilegeAxes = []PrivilegeAxis{
	PrivilegeAxisTokenPermissions,
	PrivilegeAxisOIDC,
	PrivilegeAxisEnvironmentSecrets,
	PrivilegeAxisSecretBearingPRJobs,
	PrivilegeAxisSelfHostedRunners,
	PrivilegeAxisPullRequestTarget,
	PrivilegeAxisReusableWorkflows,
	PrivilegeAxisPackagePublishing,
	PrivilegeAxisArtifactConsumers,
}

func (a PrivilegeAxis) valid() bool {
	switch a {
	case PrivilegeAxisTokenPermissions, PrivilegeAxisOIDC, PrivilegeAxisEnvironmentSecrets,
		PrivilegeAxisSecretBearingPRJobs, PrivilegeAxisSelfHostedRunners,
		PrivilegeAxisPullRequestTarget, PrivilegeAxisReusableWorkflows,
		PrivilegeAxisPackagePublishing, PrivilegeAxisArtifactConsumers:
		return true
	default:
		return false
	}
}

type IssueCommentWorkflowDriftError struct {
	Path   string
	Change IssueCommentWorkflowChange
}

func (e *IssueCommentWorkflowDriftError) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("issue_comment workflows %s: %v", e.Change, ErrIssueCommentWorkflowsNotApproved)
	}
	return fmt.Sprintf("issue_comment workflow %s %s: %v", e.Path, e.Change, ErrIssueCommentWorkflowsNotApproved)
}

func (e *IssueCommentWorkflowDriftError) Is(target error) bool {
	return target == ErrIssueCommentWorkflowsNotApproved
}

func EvaluateIssueCommentWorkflowDrift(profile AutomationTrustProfile, observed []IssueCommentWorkflow) error {
	if p, change, drifted := evaluateWorkflowSetDrift(profile.AllowIssueCommentWorkflows, profile.IssueCommentWorkflows, observed); drifted {
		return &IssueCommentWorkflowDriftError{Path: p, Change: change}
	}
	return nil
}

type IssueWorkflowDriftError struct {
	Path   string
	Change IssueCommentWorkflowChange
}

func (e *IssueWorkflowDriftError) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("issues workflows %s: %v", e.Change, ErrIssueWorkflowsNotApproved)
	}
	return fmt.Sprintf("issues workflow %s %s: %v", e.Path, e.Change, ErrIssueWorkflowsNotApproved)
}

func (e *IssueWorkflowDriftError) Is(target error) bool {
	return target == ErrIssueWorkflowsNotApproved
}

func EvaluateIssueWorkflowDrift(profile AutomationTrustProfile, observed []IssueCommentWorkflow) error {
	if p, change, drifted := evaluateWorkflowSetDrift(profile.AllowIssueWorkflows, profile.IssueWorkflows, observed); drifted {
		return &IssueWorkflowDriftError{Path: p, Change: change}
	}
	return nil
}

func evaluateWorkflowSetDrift(allowed bool, approved, observed []IssueCommentWorkflow) (string, IssueCommentWorkflowChange, bool) {
	if !allowed {
		if len(observed) > 0 {
			return observed[0].Path, IssueCommentWorkflowUnaccepted, true
		}
		return "", IssueCommentWorkflowUnaccepted, true
	}
	i, j := 0, 0
	for i < len(approved) || j < len(observed) {
		switch {
		case j == len(observed) || i < len(approved) && approved[i].Path < observed[j].Path:
			return approved[i].Path, IssueCommentWorkflowRemoved, true
		case i == len(approved) || observed[j].Path < approved[i].Path:
			return observed[j].Path, IssueCommentWorkflowAdded, true
		case approved[i].Digest != observed[j].Digest:
			return observed[j].Path, IssueCommentWorkflowChanged, true
		}
		i++
		j++
	}
	return "", "", false
}
