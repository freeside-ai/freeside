package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrFollowUpFilingApprovalActorConflict = errors.New("follow-up filing approval already recorded by the other actor")

var ErrFollowUpFilingGateOn = errors.New("follow-up filing gate is on in the run's resolved policy")

func (tx *WriteTx) RecordPolicyFollowUpFilingApproval(
	ctx context.Context, instanceID domain.ProposalInstanceID, approvedAt time.Time,
) error {
	fail := func(err error) error {
		return fmt.Errorf("record policy follow-up filing approval %q: %w", instanceID, err)
	}
	if err := tx.RequireProposalWorkflowOpen(ctx, instanceID); err != nil {
		return fail(err)
	}
	if approvedAt.IsZero() {
		return fail(domain.ErrEmptyField)
	}
	instance, declaration, policy, err := tx.followUpFilingPolicyBinding(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	if err := tx.gateFollowUpFilingSourceCurrent(ctx, declaration, instance.Proposal.FilingProposal.Source); err != nil {
		return fail(err)
	}
	if domain.EffectGateOn(policy, domain.WorkflowGateFollowUpFiling) {
		return fail(ErrFollowUpFilingGateOn)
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
		return fail(ErrFollowUpFilingApprovalActorConflict)
	}
	stored, found, err := tx.storedFollowUpFilingPolicyApproval(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	if found {
		if stored.proposalDigest != instance.Proposal.Digest || stored.policyDigest != policy.Digest {
			return fail(fmt.Errorf("a different binding is recorded: %w", errRowInconsistent))
		}
		return nil
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO follow_up_filing_policy_approvals
		(instance_id, proposal_digest, policy_digest, approved_at) VALUES (?, ?, ?, ?)`,
		instanceID, instance.Proposal.Digest, policy.Digest, formatTime(approvedAt.UTC())); err != nil {
		return fail(err)
	}
	return nil
}

func (tx *ReadTx) followUpFilingPolicyBinding(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) (domain.ProposalInstance, domain.WorkUnitDeclaration, domain.ResolvedPolicy, error) {
	fail := func(err error) (domain.ProposalInstance, domain.WorkUnitDeclaration, domain.ResolvedPolicy, error) {
		return domain.ProposalInstance{}, domain.WorkUnitDeclaration{}, domain.ResolvedPolicy{}, err
	}
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return fail(err)
	}
	filing := instance.Proposal.FilingProposal
	if instance.Proposal.Kind != domain.EffectFollowUpFiling || filing == nil {
		return fail(fmt.Errorf("not a follow-up filing proposal: %w", domain.ErrEffectProposalInconsistent))
	}
	declaration, policy, err := tx.ResolveProposalSubject(ctx, filing.SubjectHandle)
	if err != nil {
		return fail(err)
	}
	return instance, declaration, policy, nil
}

type followUpFilingPolicyRow struct {
	proposalDigest domain.Digest
	policyDigest   domain.Digest
}

func (tx *ReadTx) storedFollowUpFilingPolicyApproval(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) (followUpFilingPolicyRow, bool, error) {
	var row followUpFilingPolicyRow
	err := tx.tx.QueryRowContext(ctx, `SELECT proposal_digest, policy_digest
		FROM follow_up_filing_policy_approvals WHERE instance_id = ?`,
		instanceID).Scan(&row.proposalDigest, &row.policyDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return followUpFilingPolicyRow{}, false, nil
	}
	if err != nil {
		return followUpFilingPolicyRow{}, false, err
	}
	return row, true, nil
}

func (tx *ReadTx) followUpFilingPolicyApproval(
	ctx context.Context, instance domain.ProposalInstance, policy domain.ResolvedPolicy,
) error {
	stored, found, err := tx.storedFollowUpFilingPolicyApproval(ctx, instance.ID)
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
	if domain.EffectGateOn(policy, domain.WorkflowGateFollowUpFiling) {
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

func (tx *ReadTx) countFollowUpFilingPolicyApprovals(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM follow_up_filing_policy_approvals WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

type PolicyApprovedFollowUpFiling struct {
	InstanceID      domain.ProposalInstanceID
	ProposalBatchID domain.ProposalBatchID
	ProjectID       domain.ProjectID
	Handle          domain.OpaqueSubjectHandle
	RepositoryID    int64
	CreatedAt       time.Time
	Err             error
}

func (tx *ReadTx) ListPolicyApprovedFollowUpFilings(ctx context.Context) ([]PolicyApprovedFollowUpFiling, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT a.instance_id, i.proposal_batch_id, i.subject_handle, i.created_at
FROM follow_up_filing_policy_approvals a
JOIN effect_proposal_instances i ON i.instance_id = a.instance_id
ORDER BY i.created_at, a.instance_id`)
	if err != nil {
		return nil, err
	}
	type listed struct {
		filing    PolicyApprovedFollowUpFiling
		createdAt string
	}
	var found []listed
	for rows.Next() {
		var l listed
		if err := rows.Scan(&l.filing.InstanceID, &l.filing.ProposalBatchID, &l.filing.Handle, &l.createdAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		found = append(found, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	filings := make([]PolicyApprovedFollowUpFiling, 0, len(found))
	for _, l := range found {
		createdAt, err := parseTime(l.createdAt)
		if err != nil {
			l.filing.Err = fmt.Errorf("%w: created_at: %w", errRowInconsistent, err)
			filings = append(filings, l.filing)
			continue
		}
		declaration, _, err := tx.ResolveProposalSubject(ctx, l.filing.Handle)
		if err != nil {
			l.filing.Err = fmt.Errorf("subject: %w", err)
			filings = append(filings, l.filing)
			continue
		}
		project, err := tx.subjectProject(ctx, declaration)
		if err != nil {
			l.filing.Err = fmt.Errorf("project: %w", err)
			filings = append(filings, l.filing)
			continue
		}
		l.filing.CreatedAt = createdAt
		l.filing.ProjectID = declaration.ProjectID
		l.filing.RepositoryID = project.RepositoryID
		filings = append(filings, l.filing)
	}
	return filings, nil
}

type PendingFollowUpFiling struct {
	InstanceID      domain.ProposalInstanceID
	ProposalBatchID domain.ProposalBatchID
	ProjectID       domain.ProjectID
	RunID           domain.RunID
	Handle          domain.OpaqueSubjectHandle
	RepositoryID    int64
	Repo            string
	CreatedAt       time.Time
	Err             error
}

func (tx *ReadTx) RequireFollowUpFilingSourceCurrent(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) error {
	instance, declaration, _, err := tx.followUpFilingPolicyBinding(ctx, instanceID)
	if err != nil {
		return fmt.Errorf("check follow-up filing source %q: %w", instanceID, err)
	}
	if err := tx.gateFollowUpFilingSourceCurrent(ctx, declaration, instance.Proposal.FilingProposal.Source); err != nil {
		return fmt.Errorf("check follow-up filing source %q: %w", instanceID, err)
	}
	return nil
}

func (tx *ReadTx) ListPendingFollowUpFilings(ctx context.Context) ([]PendingFollowUpFiling, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT i.instance_id, i.proposal_batch_id, i.subject_handle, i.created_at
FROM effect_proposal_instances i
WHERE i.effect_kind = ?
  AND NOT EXISTS (SELECT 1 FROM effect_proposal_items it WHERE it.instance_id = i.instance_id)
  AND NOT EXISTS (SELECT 1 FROM effect_proposal_decisions d WHERE d.instance_id = i.instance_id)
  AND NOT EXISTS (SELECT 1 FROM follow_up_filing_policy_approvals a WHERE a.instance_id = i.instance_id)
ORDER BY i.created_at, i.instance_id`, domain.EffectFollowUpFiling)
	if err != nil {
		return nil, err
	}
	type listed struct {
		filing    PendingFollowUpFiling
		createdAt string
	}
	var found []listed
	for rows.Next() {
		var l listed
		if err := rows.Scan(&l.filing.InstanceID, &l.filing.ProposalBatchID, &l.filing.Handle, &l.createdAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		found = append(found, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	pending := make([]PendingFollowUpFiling, 0, len(found))
	for _, l := range found {
		createdAt, err := parseTime(l.createdAt)
		if err != nil {
			l.filing.Err = fmt.Errorf("%w: created_at: %w", errRowInconsistent, err)
			pending = append(pending, l.filing)
			continue
		}
		declaration, policy, err := tx.ResolveProposalSubject(ctx, l.filing.Handle)
		if err != nil {
			l.filing.Err = fmt.Errorf("subject: %w", err)
			pending = append(pending, l.filing)
			continue
		}
		if domain.EffectGateOn(policy, domain.WorkflowGateFollowUpFiling) {
			continue
		}
		l.filing.ProjectID = declaration.ProjectID
		project, err := tx.subjectProject(ctx, declaration)
		if err != nil {
			l.filing.Err = fmt.Errorf("project: %w", err)
			pending = append(pending, l.filing)
			continue
		}
		instance, err := tx.GetProposalInstance(ctx, l.filing.InstanceID)
		if err != nil {
			l.filing.Err = fmt.Errorf("instance: %w", err)
			pending = append(pending, l.filing)
			continue
		}
		if instance.Proposal.Kind != domain.EffectFollowUpFiling || instance.Proposal.FilingProposal == nil {
			l.filing.Err = fmt.Errorf("not a follow-up filing proposal: %w", domain.ErrEffectProposalInconsistent)
			pending = append(pending, l.filing)
			continue
		}
		if err := tx.gateFollowUpFilingSourceCurrent(ctx, declaration, instance.Proposal.FilingProposal.Source); err != nil {
			if errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
				continue
			}
			l.filing.Err = fmt.Errorf("source: %w", err)
			pending = append(pending, l.filing)
			continue
		}
		l.filing.CreatedAt = createdAt
		l.filing.RunID = declaration.RunID
		l.filing.RepositoryID = project.RepositoryID
		l.filing.Repo = project.Repo
		pending = append(pending, l.filing)
	}
	return pending, nil
}
