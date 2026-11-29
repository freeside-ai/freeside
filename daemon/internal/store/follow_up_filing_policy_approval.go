package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// Policy approval of a follow-up filing (issue #3198, plan §5.17). When
// gates.follow_up_filing resolves off in a run's resolved policy and the
// repository's trust profile accepts its issues workflows, the engine inserts
// the follow_up_filing instance without a card, and the follow-up filer records
// this approval after its first recheck of the issues set at the default-branch
// tip passes. It is the policy actor's counterpart of a human decision, so an
// instance carries one recorder or the other, never both.
//
// What it re-checks: the writer re-gates the instance and its source as a
// human approve does (gateFollowUpFilingSourceCurrent), reads
// gates.follow_up_filing from the run's pinned resolved policy, and refuses
// when the gate is on, when a decision exists, when the instance has a card, or
// when the instance is not a follow-up filing. The reader
// (followUpFilingPolicyApproval) re-derives the proposal digest and the policy
// digest from the instance and the run, re-reads the gate from that pinned
// policy, and checks that no card is bound. Every row it reads is write-once
// (the instance, the run's pinned policy, the card binding), so a filed issue
// stays readable for intake's origin check after the trust profile or Workflow
// layers change; it never reads the trust profile or Workflow layers. The
// follow-up filer rechecks the profile's issues set at the default-branch tip
// before recording this row and again immediately before each create.

// ErrFollowUpFilingApprovalActorConflict is returned when a follow-up filing
// instance would carry both a human card/decision and a policy approval.
var ErrFollowUpFilingApprovalActorConflict = errors.New("follow-up filing approval already recorded by the other actor")

// ErrFollowUpFilingGateOn is returned when a policy approval is asked for a
// filing whose run's resolved policy turns gates.follow_up_filing on, or does
// not parse it: a person must decide that filing's card.
var ErrFollowUpFilingGateOn = errors.New("follow-up filing gate is on in the run's resolved policy")

// RecordPolicyFollowUpFilingApproval records the policy actor's approval of a
// follow-up filing instance. It re-gates the instance and refuses when its
// source no longer backs it, the run's resolved policy turns the gate on, a
// decision is recorded, the instance has a card, or the instance is not a
// filing. A repeat for an instance already approved this way writes nothing.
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
	// As a human approve does (gateFollowUpFilingApproval): a filing whose
	// source stopped backing it gains no authority.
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

// followUpFilingPolicyBinding reads what a filing's policy approval binds: the
// instance, through the registry gate, and the work unit and resolved policy
// of the run its subject names.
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

// followUpFilingPolicyApproval checks a stored policy approval against the
// instance and the run's resolved policy it was read with: the digests must
// be the ones they derive, the gate must be off, and the instance must have
// no card. The writer refuses each of these, so a row that fails one is
// corruption, not a stale approval. It reads only write-once rows and never
// reads the trust profile or Workflow layers.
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

// PolicyApprovedFollowUpFiling locates one policy-approved filing for the
// filer's discovery. It is a pre-filter, not an authority: the filer reads the
// approval through ApprovedFollowUpFiling before it opens an intent or files.
// ProjectID and ProposalBatchID are where the filing's notices go, the project
// and subject its card would have had. Err is set when the row's creation time,
// subject, or project does not read.
type PolicyApprovedFollowUpFiling struct {
	InstanceID      domain.ProposalInstanceID
	ProposalBatchID domain.ProposalBatchID
	ProjectID       domain.ProjectID
	Handle          domain.OpaqueSubjectHandle
	RepositoryID    int64
	CreatedAt       time.Time
	Err             error
}

// ListPolicyApprovedFollowUpFilings lists every filing instance with a policy
// approval, oldest instance first. A row that does not read is listed with
// its Err, so one bad row cannot hide the others.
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

// PendingFollowUpFiling locates one filing instance waiting for the filer's
// first issues-workflow recheck: no card, no decision, and no policy approval,
// under a run whose pinned policy has gates.follow_up_filing off. It is a
// pre-filter, not an authority: the filer rechecks the issues set and records
// the policy approval (or opens the card on refusal) through the store's gates.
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

// RequireFollowUpFilingSourceCurrent checks that the stored follow-up filing
// instance's source still backs it (gateFollowUpFilingSourceCurrent). The
// follow-up filer calls it under the write lock before opening a card on an
// autonomy refusal, so a filing whose source went stale during the audit
// never gets a card nobody can approve.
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

// ListPendingFollowUpFilings lists every follow-up filing instance with no
// card, no decision, and no policy approval whose run's pinned policy turns
// gates.follow_up_filing off and whose source is still current, oldest
// instance first. A filing whose source went stale (ErrFollowUpFilingSourceStale)
// is skipped; if its source becomes current again, it is listed again. A row
// whose creation time, subject, project, instance, or source check fails for
// any other reason is listed with its Err so one bad row cannot hide the others.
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
