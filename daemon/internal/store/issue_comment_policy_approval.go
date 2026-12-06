package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrIssueCommentApprovalActorConflict = errors.New("issue comment approval already recorded by the other actor")

var ErrIssueCommentGateOn = errors.New("issue comment gate is on in the run's resolved policy")

func (tx *WriteTx) RecordPolicyIssueCommentApproval(
	ctx context.Context, instanceID domain.ProposalInstanceID, approvedAt time.Time,
) error {
	fail := func(err error) error {
		return fmt.Errorf("record policy issue comment approval %q: %w", instanceID, err)
	}
	if err := tx.RequireProposalWorkflowOpen(ctx, instanceID); err != nil {
		return fail(err)
	}
	if approvedAt.IsZero() {
		return fail(domain.ErrEmptyField)
	}
	instance, declaration, policy, err := tx.issueCommentPolicyBinding(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	if err := tx.gateIssueCommentSourceCurrent(ctx, declaration, instance.Proposal.CommentProposal.Source); err != nil {
		return fail(err)
	}
	if domain.EffectGateOn(policy, domain.WorkflowGateIssueComment) {
		return fail(ErrIssueCommentGateOn)
	}
	decisions, err := tx.countProposalDecisions(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	cards, err := tx.countProposalItems(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	if decisions > 0 || cards > 0 {
		return fail(ErrIssueCommentApprovalActorConflict)
	}
	stored, found, err := tx.storedIssueCommentPolicyApproval(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	if found {
		if stored.proposalDigest != instance.Proposal.Digest || stored.policyDigest != policy.Digest {
			return fail(fmt.Errorf("a different binding is recorded: %w", errRowInconsistent))
		}
		return nil
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO issue_comment_policy_approvals
		(instance_id, proposal_digest, policy_digest, approved_at) VALUES (?, ?, ?, ?)`,
		instanceID, instance.Proposal.Digest, policy.Digest, formatTime(approvedAt.UTC())); err != nil {
		return fail(err)
	}
	return nil
}

func (tx *ReadTx) issueCommentPolicyBinding(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) (domain.ProposalInstance, domain.WorkUnitDeclaration, domain.ResolvedPolicy, error) {
	fail := func(err error) (domain.ProposalInstance, domain.WorkUnitDeclaration, domain.ResolvedPolicy, error) {
		return domain.ProposalInstance{}, domain.WorkUnitDeclaration{}, domain.ResolvedPolicy{}, err
	}
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	comment := instance.Proposal.CommentProposal
	if instance.Proposal.Kind != domain.EffectIssueComment || comment == nil {
		return fail(fmt.Errorf("not an issue comment proposal: %w", domain.ErrEffectProposalInconsistent))
	}
	declaration, policy, err := tx.ResolveProposalSubject(ctx, comment.SubjectHandle)
	if err != nil {
		return fail(err)
	}
	return instance, declaration, policy, nil
}

type issueCommentPolicyRow struct {
	proposalDigest domain.Digest
	policyDigest   domain.Digest
}

func (tx *ReadTx) storedIssueCommentPolicyApproval(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) (issueCommentPolicyRow, bool, error) {
	var row issueCommentPolicyRow
	err := tx.tx.QueryRowContext(ctx, `SELECT proposal_digest, policy_digest
		FROM issue_comment_policy_approvals WHERE instance_id = ?`,
		instanceID).Scan(&row.proposalDigest, &row.policyDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return issueCommentPolicyRow{}, false, nil
	}
	if err != nil {
		return issueCommentPolicyRow{}, false, err
	}
	return row, true, nil
}

func (tx *ReadTx) issueCommentPolicyApproval(
	ctx context.Context, instance domain.ProposalInstance, policy domain.ResolvedPolicy,
) error {
	stored, found, err := tx.storedIssueCommentPolicyApproval(ctx, instance.ID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("policy approval row: %w", ErrNotFound)
	}
	if stored.proposalDigest != instance.Proposal.Digest {
		return fmt.Errorf("%w: policy approval digest disagrees with the current proposal", errRowInconsistent)
	}
	if stored.policyDigest != policy.Digest {
		return fmt.Errorf("%w: policy approval names another resolved policy", errRowInconsistent)
	}
	if domain.EffectGateOn(policy, domain.WorkflowGateIssueComment) {
		return fmt.Errorf("%w: policy approval under a resolved policy that turns the gate on", errRowInconsistent)
	}
	cards, err := tx.countProposalItems(ctx, instance.ID)
	if err != nil {
		return err
	}
	if cards > 0 {
		return fmt.Errorf("%w: policy approval on an instance with a card", errRowInconsistent)
	}
	return nil
}

func (tx *ReadTx) countIssueCommentPolicyApprovals(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM issue_comment_policy_approvals WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (tx *ReadTx) countProposalItems(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_items WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

type PolicyApprovedIssueComment struct {
	InstanceID      domain.ProposalInstanceID
	ProposalBatchID domain.ProposalBatchID
	ProjectID       domain.ProjectID
	CreatedAt       time.Time
	Err             error
}

func (tx *ReadTx) ListPolicyApprovedIssueComments(ctx context.Context) ([]PolicyApprovedIssueComment, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT a.instance_id, i.proposal_batch_id, i.subject_handle, i.created_at
FROM issue_comment_policy_approvals a
JOIN effect_proposal_instances i ON i.instance_id = a.instance_id
ORDER BY i.created_at, a.instance_id`)
	if err != nil {
		return nil, err
	}
	type listed struct {
		comment   PolicyApprovedIssueComment
		handle    domain.OpaqueSubjectHandle
		createdAt string
	}
	var found []listed
	for rows.Next() {
		var l listed
		if err := rows.Scan(&l.comment.InstanceID, &l.comment.ProposalBatchID, &l.handle, &l.createdAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		found = append(found, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	comments := make([]PolicyApprovedIssueComment, 0, len(found))
	for _, l := range found {
		createdAt, err := parseTime(l.createdAt)
		if err != nil {
			l.comment.Err = fmt.Errorf("%w: created_at: %w", errRowInconsistent, err)
			comments = append(comments, l.comment)
			continue
		}
		declaration, _, err := tx.ResolveProposalSubject(ctx, l.handle)
		if err != nil {
			l.comment.Err = fmt.Errorf("subject: %w", err)
			comments = append(comments, l.comment)
			continue
		}
		l.comment.CreatedAt, l.comment.ProjectID = createdAt, declaration.ProjectID
		comments = append(comments, l.comment)
	}
	return comments, nil
}
