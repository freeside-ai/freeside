package publish

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// RecheckIssueCommentWorkflows takes a fresh workflow audit of the profile's
// repository at baseRef and reports whether its issue_comment workflows are
// exactly the set the profile approved (plan §5.5). It is the precondition an
// operation that posts as the Freeside App checks before posting: the
// specification comment (#1437), the issue_comment effect kind (#3147), and
// dispatch without a card (#3150). It records nothing.
//
// The caller passes the repository's active profile (the store's latest
// approved one) and its default branch: Validate proves the profile's content
// matches its digest, not that the owner activated it, and the plan requires
// the recheck at the current default-branch tip.
//
// The profile is re-validated first, because a decoded profile's approval is a
// stored authority bit whose digest must still match its content. An audit or
// validation failure returns an error, never approval; a set that differs
// returns an error matching domain.ErrIssueCommentWorkflowsNotApproved.
func RecheckIssueCommentWorkflows(ctx context.Context, auditor WorkflowAuditor, profile domain.AutomationTrustProfile, baseRef string) error {
	audit, err := recheckWorkflowAudit(ctx, "issue_comment", auditor, profile, baseRef)
	if err != nil {
		return err
	}
	return domain.EvaluateIssueCommentWorkflowDrift(profile, audit.IssueCommentWorkflows)
}

// RecheckIssueWorkflows takes a fresh workflow audit of the profile's
// repository at baseRef and reports whether its issues workflows are exactly
// the set the profile approved (plan §5.5, §5.17). It is the precondition the
// follow-up filer checks before recording a policy approval and again
// immediately before each autonomous create. It records nothing.
//
// What it re-checks: the profile's digest and structure via profile.Validate,
// the fresh audit's validity via audit.Validate, that the audit covers
// profile.Repo, and domain.EvaluateIssueWorkflowDrift over the audited issues
// set. The caller passes the repository's active profile and its default
// branch. An audit or validation failure returns an error, never approval; a
// set that differs returns an error matching
// domain.ErrIssueWorkflowsNotApproved.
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
