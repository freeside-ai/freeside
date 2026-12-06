package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	issueCommentLead        = "A review finding on a Freeside work unit matches this issue."
	issueCommentReasonLimit = 1000

	issueCommentFallbackBody = "A review finding on a Freeside work unit matches this issue. " +
		"Its text did not pass the issue-text screen, so it is not copied here. " +
		"Read the finding%s and its adjudication in the run's review record."
	externalIssueCommentFallbackBody = "A finding a reviewer outside Freeside left on a Freeside work unit's " +
		"pull request matches this issue. Its text did not pass the issue-text screen, so it is not copied here. " +
		"Read the finding%s in its review thread on the pull request."

	issueCommentRefusedCode = "issue_comment_refused"
)

func issueCommentRefusedItemID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("issue-comment-refused-" + string(runID))
}

func issueCommentText(
	finding domain.Finding, entry domain.FindingAdjudicationEntry, search domain.DuplicateSearch,
) domain.ScreenedIssueText {
	header := issueCommentLead
	if reason := strings.TrimSpace(boundValidText(search.Reason, issueCommentReasonLimit)); reason != "" {
		header += "\n\nWhy it matches: " + reason
	}
	var body string
	fallback := issueCommentFallbackBody
	if finding.External != nil {
		fallback = externalIssueCommentFallbackBody
		if _, draft := externalFollowUpFilingDraft(finding, entry); draft != "" {
			body = header + "\n\n" + draft
		}
	} else if _, draft := followUpFilingDraft(finding, entry); draft != "" {
		body = strings.TrimSpace(boundValidText(header+"\n\n"+draft, domain.MaxFollowUpFilingBodyBytes))
	}
	if !issueCommentBodyPasses(body) {
		body = fmt.Sprintf(fallback, " ("+string(finding.ID)+")")
	}
	if !issueCommentBodyPasses(body) {
		body = fmt.Sprintf(fallback, "")
	}
	return domain.ScreenedIssueText{
		Text: body, Ruleset: domain.IssueTextRulesetGitHubIssue1, Verdict: domain.ScreeningVerdictPassed,
	}
}

func issueCommentBodyPasses(body string) bool {
	return body != "" && publicationtext.ScreenIssueBody(
		domain.IssueTextRulesetGitHubIssue1, body, domain.MaxFollowUpFilingBodyBytes) == nil
}

func issueCommentsAccepted(ctx context.Context, tx *store.ReadTx, target domain.FollowUpFilingTarget) (bool, error) {
	profile, err := tx.LatestTrustProfile(ctx, target.Repo)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, nil
	}
	return profile.Validate() == nil && profile.RepositoryID == target.RepositoryID &&
		profile.AllowIssueCommentWorkflows, nil
}

func (w *productionPublicationWorkflow) proposeIssueComments(
	ctx context.Context,
	tx *store.WriteTx,
	projectID domain.ProjectID,
	artifact domain.FindingAdjudication,
	plan followUpFilingPlan,
	duplicates []duplicateFollowUpEntry,
) error {
	if len(duplicates) == 0 {
		return nil
	}
	accepted, err := issueCommentsAccepted(ctx, &tx.ReadTx, plan.target)
	if err != nil {
		return err
	}
	if !accepted {
		return w.recordRunProposalNotice(ctx, tx, projectID, artifact.RunID,
			issueCommentRefusedItemID(artifact.RunID), issueCommentRefusedCode, fmt.Sprintf(
				"Issue comments cannot be proposed for run %s: the trust profile for %s does not accept its issue_comment workflows, which a comment from Freeside would start. Its findings that match an open issue have no comment proposal.",
				artifact.RunID, plan.target.Repo))
	}
	batchID := followUpFilingBatchID(artifact.Digest)
	now := w.attentionCreatedAt()
	repository := domain.FollowUpFilingRepository{Repo: plan.target.Repo, RepositoryID: plan.target.RepositoryID}
	gated := domain.EffectGateOn(plan.policy, domain.WorkflowGateIssueComment)
	for _, duplicate := range duplicates {
		finding, err := tx.GetFinding(ctx, duplicate.entry.FindingID)
		if err != nil {
			return err
		}
		proposal, err := domain.NewEffectProposal(domain.EffectIssueComment, domain.IssueCommentInput{
			SubjectHandle: plan.handle, Repository: repository, Search: duplicate.search,
			Body: issueCommentText(finding, duplicate.entry, duplicate.search),
		}, plan.policy)
		if err != nil {
			return err
		}
		instance, inserted, err := tx.AllocateProposalInstance(ctx, domain.ProposalAdmissionKey{
			Source: domain.ProposalSourceRunEmission, ExportIdentity: artifact.Digest,
			EmissionOrdinal: duplicate.ordinal,
		}, batchID, proposal, now)
		if errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
			continue
		}
		if err != nil {
			return err
		}
		if !inserted {
			continue
		}
		if !gated {
			if err := tx.RecordPolicyIssueCommentApproval(ctx, instance.ID, now); err != nil {
				return err
			}
			continue
		}
		if _, err := signet.OpenIssueCommentItem(ctx, tx, w.artifacts, instance.ID, now); err != nil {
			return err
		}
	}
	return nil
}

func issueCommentsSettled(
	ctx context.Context, tx *store.ReadTx, artifact domain.FindingAdjudication,
	plan followUpFilingPlan, duplicates []duplicateFollowUpEntry,
) (bool, error) {
	if len(duplicates) == 0 {
		return true, nil
	}
	accepted, err := issueCommentsAccepted(ctx, tx, plan.target)
	if err != nil || accepted {
		return false, err
	}
	_, err = tx.GetAttentionItem(ctx, issueCommentRefusedItemID(artifact.RunID))
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
