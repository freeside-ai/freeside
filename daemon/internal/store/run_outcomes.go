package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// RunPostCandidate names one follow-up filing or issue comment proposal
// instance whose subject is a run's work unit. It is a candidate only: the
// columns are copied keys, so a caller reads the instance and its ledger
// through the gated reads before showing anything about it.
type RunPostCandidate struct {
	InstanceID domain.ProposalInstanceID
	Kind       domain.EffectKind
}

// RunPostCandidates lists the follow-up filing and issue comment proposal
// instances whose subject is handle, in instance order. It reads the
// instance table directly rather than through cards, so a proposal that
// never had a card is listed too. It grants nothing; the run outcome list
// (issue #3149) is its only reader.
func (tx *ReadTx) RunPostCandidates(
	ctx context.Context, handle domain.OpaqueSubjectHandle,
) ([]RunPostCandidate, error) {
	fail := func(err error) ([]RunPostCandidate, error) {
		return nil, fmt.Errorf("run post candidates for subject %q: %w", handle, err)
	}
	rows, err := tx.tx.QueryContext(ctx, `
SELECT instance_id, effect_kind FROM effect_proposal_instances
WHERE subject_handle = ? AND effect_kind IN (?, ?)
ORDER BY instance_id`, handle, domain.EffectFollowUpFiling, domain.EffectIssueComment)
	if err != nil {
		return fail(err)
	}
	candidates := []RunPostCandidate{}
	for rows.Next() {
		var c RunPostCandidate
		if err := rows.Scan(&c.InstanceID, &c.Kind); err != nil {
			_ = rows.Close()
			return fail(err)
		}
		candidates = append(candidates, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fail(err)
	}
	return candidates, nil
}

// IssueCommentPolicyApproved reports whether an issue comment instance has a
// policy approval row, which stands in for its card when gates.issue_comment
// is off. It checks presence only and grants nothing: the run outcome list
// reads it to show an approved comment as waiting for its dispatcher, which
// re-gates the approval through ApprovedIssueComment before it posts.
func (tx *ReadTx) IssueCommentPolicyApproved(ctx context.Context, instanceID domain.ProposalInstanceID) (bool, error) {
	n, err := tx.countIssueCommentPolicyApprovals(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("policy approval for instance %q: %w", instanceID, err)
	}
	return n > 0, nil
}

// FollowUpFilingWaitingForFiler reports whether a follow-up filing instance
// with no intent is waiting for the follow-up filer rather than withdrawn:
// either it carries a policy approval row, or it has no card and no decision
// under a run whose pinned policy turns gates.follow_up_filing off and whose
// source is still current (waiting for the filer's first issues-workflow
// recheck). A pending filing whose source went stale returns false so the run
// outcome list shows it withdrawn. It grants nothing: the filer re-gates
// through ApprovedFollowUpFiling and RecordPolicyFollowUpFilingApproval.
func (tx *ReadTx) FollowUpFilingWaitingForFiler(ctx context.Context, instanceID domain.ProposalInstanceID) (bool, error) {
	policies, err := tx.countFollowUpFilingPolicyApprovals(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("policy approval for filing %q: %w", instanceID, err)
	}
	if policies > 0 {
		return true, nil
	}
	cards, err := tx.countProposalItems(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("cards for filing %q: %w", instanceID, err)
	}
	if cards > 0 {
		return false, nil
	}
	decisions, err := tx.countProposalDecisions(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("decisions for filing %q: %w", instanceID, err)
	}
	if decisions > 0 {
		return false, nil
	}
	instance, declaration, policy, err := tx.followUpFilingPolicyBinding(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("binding for filing %q: %w", instanceID, err)
	}
	if domain.EffectGateOn(policy, domain.WorkflowGateFollowUpFiling) {
		return false, nil
	}
	err = tx.gateFollowUpFilingSourceCurrent(ctx, declaration, instance.Proposal.FilingProposal.Source)
	if errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("source for filing %q: %w", instanceID, err)
	}
	return true, nil
}
