package publish

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func RecheckIssueCommentWorkflows(ctx context.Context, auditor WorkflowAuditor, profile domain.AutomationTrustProfile, baseRef string) error {
	audit, err := recheckWorkflowAudit(ctx, "issue_comment", auditor, profile, baseRef)
	if err != nil {
		return err
	}
	return domain.EvaluateIssueCommentWorkflowDrift(profile, audit.IssueCommentWorkflows)
}

func RecheckIssueWorkflows(ctx context.Context, auditor WorkflowAuditor, profile domain.AutomationTrustProfile, baseRef string) error {
	audit, err := recheckWorkflowAudit(ctx, "issues", auditor, profile, baseRef)
	if err != nil {
		return err
	}
	return domain.EvaluateIssueWorkflowDrift(profile, audit.IssueWorkflows)
}

func recheckWorkflowAudit(ctx context.Context, event string, auditor WorkflowAuditor, profile domain.AutomationTrustProfile, baseRef string) (domain.WorkflowAudit, error) {
	if err := profile.Validate(); err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("recheck %s workflows: %w", event, err)
	}
	audit, err := auditor.Audit(ctx, profile.Repo, baseRef)
	if err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("recheck %s workflows: %w", event, err)
	}
	if err := audit.Validate(); err != nil {
		return domain.WorkflowAudit{}, fmt.Errorf("recheck %s workflows: %w", event, err)
	}
	if audit.Repo != profile.Repo {
		return domain.WorkflowAudit{}, fmt.Errorf("recheck %s workflows: audit covers %s, not %s", event, audit.Repo, profile.Repo)
	}
	return audit, nil
}
