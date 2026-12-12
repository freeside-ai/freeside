package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrIntakeAdmissionInconsistent = errors.New("intake occurrence admission binding is inconsistent with its parents")

var ErrIntakeProjectRepositoryMismatch = errors.New(
	"intake run project belongs to a different repository than the occurrence")

const intakeOccurrenceColumns = `repository_id, issue_number, label, ordinal, repo, state,
	admission_key, proposal_instance_id, work_unit_id, policy_artifact_id,
	refusal_reason, supersession_reason, body`

const selectIntakeOccurrenceSQL = `SELECT ` + intakeOccurrenceColumns + `
	FROM intake_occurrences
	WHERE repository_id = ? AND issue_number = ? AND label = ? AND ordinal = ?`

const selectLatestIntakeOccurrenceSQL = `SELECT ` + intakeOccurrenceColumns + `
	FROM intake_occurrences
	WHERE repository_id = ? AND issue_number = ? AND label = ?
	ORDER BY ordinal DESC LIMIT 1`

const upsertIntakeOccurrenceSQL = `
INSERT INTO intake_occurrences
	(repository_id, issue_number, label, ordinal, repo, state,
	 admission_key, proposal_instance_id, work_unit_id, policy_artifact_id,
	 refusal_reason, supersession_reason, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (repository_id, issue_number, label, ordinal) DO UPDATE SET
	repo                 = excluded.repo,
	state                = excluded.state,
	admission_key        = excluded.admission_key,
	proposal_instance_id = excluded.proposal_instance_id,
	work_unit_id         = excluded.work_unit_id,
	policy_artifact_id   = excluded.policy_artifact_id,
	refusal_reason       = excluded.refusal_reason,
	supersession_reason  = excluded.supersession_reason,
	body                 = excluded.body`

func (tx *WriteTx) putIntakeOccurrence(ctx context.Context, o domain.IntakeOccurrence) error {
	body, err := encode(o)
	if err != nil {
		return fmt.Errorf("put intake occurrence: %w", err)
	}
	var admissionKey, proposalInstanceID, workUnitID, policyArtifactID, refusalReason, supersessionReason any
	if o.Admission != nil {
		key, err := o.Admission.AdmissionKey.String()
		if err != nil {
			return fmt.Errorf("put intake occurrence admission key: %w", err)
		}
		admissionKey = key
		proposalInstanceID = string(o.Admission.ProposalInstanceID)
		workUnitID = string(o.Admission.Subject.WorkUnitID)
		policyArtifactID = string(o.Admission.Subject.PolicyArtifactID)
	}
	if o.Refusal != nil {
		refusalReason = string(o.Refusal.Reason)
	}
	if o.Supersession != nil {
		supersessionReason = string(o.Supersession.Reason)
	}
	if _, err := tx.tx.ExecContext(ctx, upsertIntakeOccurrenceSQL,
		o.RepositoryID, o.IssueNumber, o.Label, o.Ordinal, o.Repo, o.State,
		admissionKey, proposalInstanceID, workUnitID, policyArtifactID, refusalReason, supersessionReason, body,
	); err != nil {
		return fmt.Errorf("put intake occurrence: %w", err)
	}
	return nil
}

func (tx *ReadTx) scanIntakeOccurrence(ctx context.Context, sc scanner) (domain.IntakeOccurrence, error) {
	o, err := tx.scanIntakeOccurrenceCoordinates(sc)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if o.Admission != nil {
		if err := tx.verifyIntakeAdmission(ctx, o); err != nil {
			return domain.IntakeOccurrence{}, err
		}
	}
	return o, nil
}

func (tx *ReadTx) scanIntakeOccurrenceCoordinates(sc scanner) (domain.IntakeOccurrence, error) {
	var (
		repositoryID       int64
		issueNumber        int
		label              string
		ordinal            int
		repo               string
		state              string
		admissionKey       sql.NullString
		proposalInstanceID sql.NullString
		workUnitID         sql.NullString
		policyArtifactID   sql.NullString
		refusalReason      sql.NullString
		supersessionReason sql.NullString
		body               []byte
	)
	if err := sc.Scan(&repositoryID, &issueNumber, &label, &ordinal, &repo, &state,
		&admissionKey, &proposalInstanceID, &workUnitID, &policyArtifactID,
		&refusalReason, &supersessionReason, &body); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	o, err := decode[domain.IntakeOccurrence](body)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if o.RepositoryID != repositoryID || o.IssueNumber != issueNumber || o.Label != label ||
		o.Ordinal != ordinal || o.Repo != repo || string(o.State) != state {
		return domain.IntakeOccurrence{}, errRowInconsistent
	}
	if err := tx.regateIntakeAdmissionColumns(o, admissionKey, proposalInstanceID, workUnitID, policyArtifactID); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	var refusalCause, supersessionCause string
	if o.Refusal != nil {
		refusalCause = string(o.Refusal.Reason)
	}
	if o.Supersession != nil {
		supersessionCause = string(o.Supersession.Reason)
	}
	if err := regateIntakeReasonColumn(o.Refusal != nil, refusalCause, refusalReason); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if err := regateIntakeReasonColumn(o.Supersession != nil, supersessionCause, supersessionReason); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	return o, nil
}

func regateIntakeReasonColumn(present bool, cause string, column sql.NullString) error {
	if !present {
		if column.Valid {
			return errRowInconsistent
		}
		return nil
	}
	if !column.Valid || column.String != cause {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) verifyIntakeAdmission(ctx context.Context, o domain.IntakeOccurrence) error {
	expected, err := tx.deriveIntakeAdmission(ctx, o, o.Admission.ProposalInstanceID, o.Admission.Subject.PolicyArtifactID)
	if err != nil {
		return err
	}
	if !intakeAdmissionEqual(*o.Admission, expected) {
		return fmt.Errorf("intake admission binding is not authentic for its occurrence: %w", ErrIntakeAdmissionInconsistent)
	}
	if o.Supersession != nil {
		item, err := tx.authenticatedProposalItem(ctx, o.Admission.ProposalInstanceID, o.Admission.ProposalDigest)
		if err != nil {
			return err
		}
		if item.Status != domain.StatusSuperseded {
			return fmt.Errorf(
				"intake supersession fact contradicts the proposal item status %s: %w", item.Status, ErrIntakeAdmissionInconsistent)
		}
		decided, err := tx.proposalInstanceDecided(ctx, o.Admission.ProposalInstanceID)
		if err != nil {
			return err
		}
		if decided {
			return fmt.Errorf(
				"intake supersession fact contradicts a recorded proposal decision: %w", ErrIntakeAdmissionInconsistent)
		}
		if o.Supersession.Reason == domain.IntakeSupersededIssueClosed && o.State != domain.IntakeOccurrenceClosed {
			return fmt.Errorf(
				"intake issue_closed supersession on a %s occurrence: %w", o.State, ErrIntakeAdmissionInconsistent)
		}
		if o.Supersession.Reason == domain.IntakeSupersededTaskDeleted && o.State != domain.IntakeOccurrenceReleased {
			return fmt.Errorf(
				"intake task_deleted supersession on a %s occurrence: %w", o.State, ErrIntakeAdmissionInconsistent)
		}
	}
	return nil
}

func (tx *ReadTx) AuthenticateStartDecision(
	ctx context.Context, instanceID domain.ProposalInstanceID, admittedDigest domain.Digest,
) (bool, error) {
	var count int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_decisions
			WHERE instance_id = ? AND action = ? AND selected_digest = ?`,
		instanceID, domain.ActionStart, admittedDigest).Scan(&count); err != nil {
		return false, fmt.Errorf("authenticate start decision: %w", err)
	}
	return count > 0, nil
}

func (tx *ReadTx) proposalInstanceDecided(ctx context.Context, instanceID domain.ProposalInstanceID) (bool, error) {
	var count int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_decisions WHERE instance_id = ?`, instanceID).Scan(&count); err != nil {
		return false, fmt.Errorf("intake supersession decision ledger: %w", err)
	}
	return count > 0, nil
}

func (tx *ReadTx) regateIntakeAdmissionColumns(
	o domain.IntakeOccurrence, admissionKey, proposalInstanceID, workUnitID, policyArtifactID sql.NullString,
) error {
	if o.Admission == nil {
		if admissionKey.Valid || proposalInstanceID.Valid || workUnitID.Valid || policyArtifactID.Valid {
			return errRowInconsistent
		}
		return nil
	}
	if !admissionKey.Valid || !proposalInstanceID.Valid || !workUnitID.Valid || !policyArtifactID.Valid {
		return errRowInconsistent
	}
	key, err := o.Admission.AdmissionKey.String()
	if err != nil {
		return err
	}
	if admissionKey.String != key ||
		proposalInstanceID.String != string(o.Admission.ProposalInstanceID) ||
		workUnitID.String != string(o.Admission.Subject.WorkUnitID) ||
		policyArtifactID.String != string(o.Admission.Subject.PolicyArtifactID) {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) authenticatedIntakeProposal(
	ctx context.Context, o domain.IntakeOccurrence, instanceID domain.ProposalInstanceID,
) (domain.ProposalInstance, error) {
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return domain.ProposalInstance{}, fmt.Errorf("intake admission proposal: %w", err)
	}
	instanceKey, err := instance.Admission.String()
	if err != nil {
		return domain.ProposalInstance{}, err
	}
	occurrenceKey, err := o.ProposalAdmissionKey().String()
	if err != nil {
		return domain.ProposalInstance{}, err
	}
	if instanceKey != occurrenceKey {
		return domain.ProposalInstance{}, fmt.Errorf(
			"intake admission binds a foreign proposal: %w", ErrIntakeAdmissionInconsistent)
	}
	if instance.Proposal.TaskProposal == nil {
		return domain.ProposalInstance{}, fmt.Errorf(
			"intake admission proposal is not a task proposal: %w", ErrIntakeAdmissionInconsistent)
	}
	if domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(instance.Proposal.ResolvedPolicyRunID)) != instance.Proposal.TaskProposal.SubjectHandle {
		return domain.ProposalInstance{}, fmt.Errorf(
			"intake admission proposal subject handle and resolved-policy run disagree: %w", ErrIntakeAdmissionInconsistent)
	}
	return instance, nil
}

func (tx *ReadTx) deriveIntakeAdmission(
	ctx context.Context, o domain.IntakeOccurrence,
	instanceID domain.ProposalInstanceID, policyArtifactID domain.ArtifactID,
) (domain.IntakeAdmission, error) {
	instance, err := tx.authenticatedIntakeProposal(ctx, o, instanceID)
	if err != nil {
		return domain.IntakeAdmission{}, err
	}
	handle := instance.Proposal.TaskProposal.SubjectHandle
	declaration, policy, err := tx.ResolveProposalSubject(ctx, handle)
	if err != nil {
		return domain.IntakeAdmission{}, fmt.Errorf("intake admission subject: %w", err)
	}
	if declaration.BoundIssue == nil || *declaration.BoundIssue != o.IssueNumber {
		return domain.IntakeAdmission{}, fmt.Errorf(
			"intake admission work unit is not bound to the occurrence's issue %d: %w", o.IssueNumber, ErrIntakeAdmissionInconsistent)
	}
	project, err := tx.GetProject(ctx, declaration.ProjectID)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, errRowInconsistent) {
			return domain.IntakeAdmission{}, fmt.Errorf(
				"intake admission project %q authority is unresolvable: %w: %w",
				declaration.ProjectID, ErrIntakeAdmissionInconsistent, err)
		}
		return domain.IntakeAdmission{}, fmt.Errorf("intake admission project: %w", err)
	}
	if project.RepositoryID != o.RepositoryID {
		return domain.IntakeAdmission{}, fmt.Errorf(
			"intake admission run project %q belongs to repository %d, not the occurrence's %d: %w: %w",
			declaration.ProjectID, project.RepositoryID, o.RepositoryID,
			ErrIntakeAdmissionInconsistent, ErrIntakeProjectRepositoryMismatch)
	}
	return domain.IntakeAdmission{
		AdmissionKey:       o.ProposalAdmissionKey(),
		ProposalInstanceID: instanceID,
		ProposalDigest:     instance.Proposal.Digest,
		Subject: domain.IntakeSubjectBinding{
			ProjectID:            declaration.ProjectID,
			WorkUnitID:           declaration.ID,
			SpecificationRunID:   declaration.RunID,
			PolicyArtifactID:     policyArtifactID,
			PolicyArtifactDigest: policy.Digest,
			ResolvedPolicyDigest: policy.Digest,
			Source:               intakeIssueSubjectSource(o),
		},
	}, nil
}

func intakeIssueSubjectSource(o domain.IntakeOccurrence) domain.SpecificationSource {
	return domain.SpecificationSource{
		Kind: domain.SpecificationSourceIssueSubject,
		IssueSubject: &domain.IssueSubjectRef{
			Repo: o.Repo, RepositoryID: o.RepositoryID, IssueNumber: o.IssueNumber,
		},
	}
}

func (tx *ReadTx) GetIntakeOccurrence(
	ctx context.Context, repositoryID int64, issueNumber int, label string, ordinal int,
) (domain.IntakeOccurrence, error) {
	o, err := tx.scanIntakeOccurrence(ctx, tx.tx.QueryRowContext(ctx,
		selectIntakeOccurrenceSQL, repositoryID, issueNumber, label, ordinal))
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"get intake occurrence %d/%d/%s/%d: %w", repositoryID, issueNumber, label, ordinal, notFoundOr(err))
	}
	return o, nil
}

func (tx *ReadTx) LatestIntakeOccurrence(
	ctx context.Context, repositoryID int64, issueNumber int, label string,
) (domain.IntakeOccurrence, bool, error) {
	o, err := tx.scanIntakeOccurrence(ctx, tx.tx.QueryRowContext(ctx,
		selectLatestIntakeOccurrenceSQL, repositoryID, issueNumber, label))
	if errors.Is(notFoundOr(err), ErrNotFound) {
		return domain.IntakeOccurrence{}, false, nil
	}
	if err != nil {
		return domain.IntakeOccurrence{}, false, fmt.Errorf(
			"latest intake occurrence %d/%d/%s: %w", repositoryID, issueNumber, label, err)
	}
	return o, true, nil
}

func (tx *ReadTx) ListPresentIntakeOccurrences(
	ctx context.Context, repositoryID int64, label string,
) ([]domain.IntakeOccurrence, error) {
	return tx.presentIntakeOccurrences(ctx, repositoryID,
		`SELECT issue_number, label, ordinal FROM intake_occurrences
			WHERE repository_id = ? AND label = ? AND state = ?
			ORDER BY issue_number, ordinal`,
		repositoryID, label, string(domain.IntakeOccurrencePresent))
}

func (tx *ReadTx) listPresentIntakeOccurrencesForIssue(
	ctx context.Context, repositoryID int64, issueNumber int,
) ([]domain.IntakeOccurrence, error) {
	return tx.presentIntakeOccurrences(ctx, repositoryID,
		`SELECT issue_number, label, ordinal FROM intake_occurrences
			WHERE repository_id = ? AND issue_number = ? AND state = ?
			ORDER BY label, ordinal`,
		repositoryID, issueNumber, string(domain.IntakeOccurrencePresent))
}

func (tx *ReadTx) presentIntakeOccurrences(
	ctx context.Context, repositoryID int64, query string, args ...any,
) ([]domain.IntakeOccurrence, error) {
	type occurrenceKey struct {
		issue   int
		label   string
		ordinal int
	}
	keys, err := queryAll(ctx, tx.tx, func(sc scanner) (occurrenceKey, error) {
		var k occurrenceKey
		err := sc.Scan(&k.issue, &k.label, &k.ordinal)
		return k, err
	}, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list present intake occurrences: %w", err)
	}
	occurrences := make([]domain.IntakeOccurrence, 0, len(keys))
	for _, k := range keys {
		o, err := tx.GetIntakeOccurrence(ctx, repositoryID, k.issue, k.label, k.ordinal)
		if err != nil {
			return nil, fmt.Errorf("list present intake occurrences: %w", err)
		}
		occurrences = append(occurrences, o)
	}
	return occurrences, nil
}

func (tx *WriteTx) AllocateNextIntakeOccurrence(
	ctx context.Context, repo string, repositoryID int64, issueNumber int, label string, now time.Time,
) (domain.IntakeOccurrence, bool, error) {
	latest, found, err := tx.LatestIntakeOccurrence(ctx, repositoryID, issueNumber, label)
	if err != nil {
		return domain.IntakeOccurrence{}, false, err
	}
	if found && latest.State == domain.IntakeOccurrencePresent {
		return latest, false, nil
	}
	ordinal := 1
	if found {
		if latest.Admission != nil {
			open, err := tx.proposalItemOpen(ctx, latest.Admission.ProposalInstanceID, latest.Admission.ProposalDigest)
			if err != nil {
				return domain.IntakeOccurrence{}, false, err
			}
			if open {
				return domain.IntakeOccurrence{}, false, fmt.Errorf(
					"intake latch: %s occurrence %d still has an open admitted proposal: %w",
					latest.State, latest.Ordinal, ErrIntakeAdmissionInconsistent)
			}
		}
		ordinal = latest.Ordinal + 1
	}
	occurrence, err := domain.NewIntakeOccurrence(repo, repositoryID, issueNumber, label, ordinal, now)
	if err != nil {
		return domain.IntakeOccurrence{}, false, fmt.Errorf("allocate intake occurrence: %w", err)
	}
	if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
		return domain.IntakeOccurrence{}, false, err
	}
	return occurrence, true, nil
}

func (tx *WriteTx) RecordIntakeObservation(
	ctx context.Context, repositoryID int64, issueNumber int, label string, ordinal int,
	newState domain.IntakeOccurrenceState, now time.Time,
) (domain.IntakeOccurrence, error) {
	occurrence, err := tx.GetIntakeOccurrence(ctx, repositoryID, issueNumber, label, ordinal)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if occurrence.State == newState {
		return occurrence, nil
	}
	if !occurrence.State.CanTransitionTo(newState) {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake observation %s -> %s: %w", occurrence.State, newState, ErrImmutableConflict)
	}
	if newState != domain.IntakeOccurrencePresent && occurrence.Admission != nil {
		open, err := tx.proposalItemOpen(ctx, occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
		if err != nil {
			return domain.IntakeOccurrence{}, err
		}
		if open {
			return domain.IntakeOccurrence{}, fmt.Errorf(
				"intake observation leaving present with an open admitted proposal must supersede it: %w",
				ErrImmutableConflict)
		}
	}
	occurrence.State = newState
	occurrence.RecordedAt = now.UTC()
	if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	return occurrence, nil
}

func (tx *WriteTx) MintIntakeDeclaration(
	ctx context.Context, repositoryID int64, issueNumber int, label string, ordinal int,
	runID domain.RunID,
) (domain.WorkUnitDeclaration, error) {
	occurrence, err := tx.GetIntakeOccurrence(ctx, repositoryID, issueNumber, label, ordinal)
	if err != nil {
		return domain.WorkUnitDeclaration{}, err
	}
	if occurrence.State != domain.IntakeOccurrencePresent {
		return domain.WorkUnitDeclaration{}, fmt.Errorf(
			"intake declaration for a %s occurrence: %w", occurrence.State, ErrImmutableConflict)
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("intake declaration run: %w", err)
	}
	project, err := tx.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("intake declaration project: %w", err)
	}
	if project.RepositoryID != occurrence.RepositoryID {
		return domain.WorkUnitDeclaration{}, fmt.Errorf(
			"intake declaration run project %q belongs to repository %d, not the occurrence's %d: %w",
			run.ProjectID, project.RepositoryID, occurrence.RepositoryID, ErrIntakeProjectRepositoryMismatch)
	}
	policy, err := tx.GetResolvedPolicy(ctx, runID)
	if err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("intake declaration resolved policy: %w", err)
	}
	issue := occurrence.IssueNumber
	declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged,
		BoundIssue:          &issue,
		DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
	}, runID, run.ProjectID, occurrence.RecordedAt)
	if err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("intake declaration: %w", err)
	}
	if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("intake declaration: %w", err)
	}
	return declaration, nil
}

func (tx *WriteTx) BindIntakeAdmission(
	ctx context.Context, repositoryID int64, issueNumber int, label string, ordinal int,
	proposalInstanceID domain.ProposalInstanceID, policyArtifactID domain.ArtifactID,
) (domain.IntakeOccurrence, error) {
	occurrence, err := tx.GetIntakeOccurrence(ctx, repositoryID, issueNumber, label, ordinal)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	admission, err := tx.deriveIntakeAdmission(ctx, occurrence, proposalInstanceID, policyArtifactID)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if occurrence.Admission != nil {
		if intakeAdmissionEqual(*occurrence.Admission, admission) {
			return occurrence, nil
		}
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake occurrence already admitted a different proposal: %w", ErrImmutableConflict)
	}
	if occurrence.State != domain.IntakeOccurrencePresent {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake admission on a %s occurrence: %w", occurrence.State, ErrImmutableConflict)
	}
	if err := tx.authenticateIntakePolicyArtifact(ctx, policyArtifactID, admission.Subject.ResolvedPolicyDigest); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	occurrence.Admission = &admission
	if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	return occurrence, nil
}

func (tx *ReadTx) authenticateIntakePolicyArtifact(
	ctx context.Context, policyArtifactID domain.ArtifactID, resolvedPolicyDigest domain.Digest,
) error {
	policyArtifact, err := tx.GetArtifact(ctx, policyArtifactID)
	if err != nil {
		return fmt.Errorf("intake admission policy artifact: %w", err)
	}
	if policyArtifact.Type != domain.ArtifactKindPolicy || policyArtifact.Digest != resolvedPolicyDigest {
		return fmt.Errorf("intake admission binds a foreign policy artifact: %w", ErrIntakeAdmissionInconsistent)
	}
	return nil
}

func (tx *WriteTx) RecordIntakeRefusal(
	ctx context.Context, repositoryID int64, issueNumber int, label string, ordinal int,
	reason domain.IntakeStartRefusalReason, now time.Time,
) (domain.IntakeOccurrence, error) {
	occurrence, err := tx.GetIntakeOccurrence(ctx, repositoryID, issueNumber, label, ordinal)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if occurrence.Admission == nil {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake refusal on an unadmitted occurrence: %w", ErrImmutableConflict)
	}
	if occurrence.Refusal != nil {
		if occurrence.Refusal.Reason == reason {
			return occurrence, nil
		}
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake occurrence already refused for %s: %w", occurrence.Refusal.Reason, ErrImmutableConflict)
	}
	if occurrence.State != domain.IntakeOccurrencePresent {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake refusal on a %s occurrence: %w", occurrence.State, ErrImmutableConflict)
	}
	open, err := tx.proposalItemOpen(ctx, occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if !open {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake refusal on a non-open proposal: %w", ErrImmutableConflict)
	}
	occurrence.Refusal = &domain.IntakeStartRefusal{Reason: reason, RecordedAt: now.UTC()}
	if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	return occurrence, nil
}

func (tx *WriteTx) SupersedeIntakeProposal(
	ctx context.Context, repositoryID int64, issueNumber int, label string, ordinal int,
	reason domain.IntakeSupersessionReason, newState domain.IntakeOccurrenceState, now time.Time,
) (domain.IntakeOccurrence, error) {
	if newState == domain.IntakeOccurrencePresent {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake supersession must leave present: %w", ErrImmutableConflict)
	}
	if !intakeSupersessionReasonMatchesState(reason, newState) {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake supersession reason %s does not match state %s: %w", reason, newState, ErrImmutableConflict)
	}
	occurrence, err := tx.GetIntakeOccurrence(ctx, repositoryID, issueNumber, label, ordinal)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if occurrence.Admission == nil {
		return domain.IntakeOccurrence{}, fmt.Errorf(
			"intake supersession without an admitted proposal: %w", ErrImmutableConflict)
	}
	if occurrence.State != newState {
		if !occurrence.State.CanTransitionTo(newState) {
			return domain.IntakeOccurrence{}, fmt.Errorf(
				"intake supersession %s -> %s: %w", occurrence.State, newState, ErrImmutableConflict)
		}
		occurrence.State = newState
		occurrence.RecordedAt = now.UTC()
	}
	superseded, err := tx.supersedeOpenProposalItem(
		ctx, occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest, reason, now.UTC())
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	switch {
	case occurrence.Supersession != nil:
		if occurrence.Supersession.Reason != reason {
			return domain.IntakeOccurrence{}, fmt.Errorf(
				"intake occurrence already superseded for %s: %w", occurrence.Supersession.Reason, ErrImmutableConflict)
		}
	case superseded:
		occurrence.Supersession = &domain.IntakeSupersession{Reason: reason, RecordedAt: now.UTC()}
	}
	if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	return occurrence, nil
}

func (tx *WriteTx) supersedeOpenProposalItem(
	ctx context.Context, instanceID domain.ProposalInstanceID, admittedDigest domain.Digest,
	reason domain.IntakeSupersessionReason, now time.Time,
) (bool, error) {
	item, err := tx.authenticatedProposalItem(ctx, instanceID, admittedDigest)
	if err != nil {
		return false, err
	}
	if item.Status != domain.StatusOpen || item.DecidedAt != nil {
		return false, nil
	}
	superseded, err := item.ConcludeByDaemon(domain.ConcludedBySupersession, now,
		intakeSupersessionConclusion(reason), nil)
	if err != nil {
		return false, fmt.Errorf("intake supersession item: %w", err)
	}
	superseded.ItemVersion = item.ItemVersion + 1
	if err := tx.PutAttentionItem(ctx, superseded); err != nil {
		return false, fmt.Errorf("intake supersession item: %w", err)
	}
	return true, nil
}

func intakeSupersessionConclusion(reason domain.IntakeSupersessionReason) string {
	switch reason {
	case domain.IntakeSupersededLabelRemoved:
		return "Superseded because the intake label was removed from the issue."
	case domain.IntakeSupersededIssueClosed:
		return "Superseded because the issue was closed."
	case domain.IntakeSupersededTaskDeleted:
		return "Superseded because the task was deleted."
	}
	return "Superseded because intake withdrew the proposal."
}

func (tx *ReadTx) authenticatedProposalItem(
	ctx context.Context, instanceID domain.ProposalInstanceID, admittedDigest domain.Digest,
) (domain.AttentionItem, error) {
	itemID := domain.ItemID(instanceID)
	instance, proposal, err := tx.ProposalForItem(ctx, itemID)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("intake proposal item binding: %w", err)
	}
	if instance.ID != instanceID || proposal.Digest != admittedDigest {
		return domain.AttentionItem{}, fmt.Errorf(
			"intake proposal item %q does not render the admitted proposal: %w", itemID, ErrIntakeAdmissionInconsistent)
	}
	item, err := tx.GetAttentionItem(ctx, itemID)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("intake proposal item: %w", err)
	}
	if item.Type != domain.AttentionTaskProposal || item.Subject.Type != domain.SubjectProposalBatch {
		return domain.AttentionItem{}, fmt.Errorf(
			"intake proposal item %q is not a task proposal over a proposal batch: %w", itemID, ErrIntakeAdmissionInconsistent)
	}
	return item, nil
}

func (tx *WriteTx) proposalItemOpen(
	ctx context.Context, instanceID domain.ProposalInstanceID, admittedDigest domain.Digest,
) (bool, error) {
	item, err := tx.authenticatedProposalItem(ctx, instanceID, admittedDigest)
	if err != nil {
		return false, err
	}
	return item.Status == domain.StatusOpen && item.DecidedAt == nil, nil
}

func intakeSupersessionReasonMatchesState(
	reason domain.IntakeSupersessionReason, state domain.IntakeOccurrenceState,
) bool {
	switch reason {
	case domain.IntakeSupersededLabelRemoved:
		return state == domain.IntakeOccurrenceAbsent
	case domain.IntakeSupersededIssueClosed:
		return state == domain.IntakeOccurrenceClosed
	case domain.IntakeSupersededTaskDeleted:
		return state == domain.IntakeOccurrenceReleased
	}
	return false
}

func intakeAdmissionEqual(a, b domain.IntakeAdmission) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(left, right)
}
