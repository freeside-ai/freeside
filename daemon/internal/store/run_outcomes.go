package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type RunPostCandidate struct {
	InstanceID domain.ProposalInstanceID
	Kind       domain.EffectKind
}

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

func (tx *ReadTx) IssueCommentPolicyApproved(ctx context.Context, instanceID domain.ProposalInstanceID) (bool, error) {
	n, err := tx.countIssueCommentPolicyApprovals(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("policy approval for instance %q: %w", instanceID, err)
	}
	return n > 0, nil
}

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
