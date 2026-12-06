package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxProposalInstanceBytes = domain.MaxEffectProposalBytes + 16<<10

const allocateProposalInstanceSQL = `
INSERT INTO effect_proposal_instances
    (instance_id, admission_key, proposal_batch_id, effect_kind, content_digest,
     resolved_policy_run_id, resolved_policy_digest, subject_handle, created_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (admission_key) DO UPDATE SET admission_key = excluded.admission_key
RETURNING instance_id, admission_key, proposal_batch_id, effect_kind,
          content_digest, resolved_policy_run_id, resolved_policy_digest,
          subject_handle, created_at, body`

func gateAdmissionSource(admission domain.ProposalAdmissionKey, proposal domain.EffectProposal) error {
	adoption := proposal.Kind == domain.EffectImagePolicyAdoption
	if adoption != (admission.Source == domain.ProposalSourceUpkeepRefusal) {
		return fmt.Errorf("%s card under admission source %s: %w",
			proposal.Kind, admission.Source, domain.ErrEffectProposalInconsistent)
	}
	if adoption && admission.RefusalRecordID != proposal.AdoptionProposal.RefusalRecordID {
		return fmt.Errorf("adoption card admitted under another refusal: %w", domain.ErrEffectProposalInconsistent)
	}
	return nil
}

func (tx *WriteTx) AllocateProposalInstance(
	ctx context.Context,
	admission domain.ProposalAdmissionKey,
	batchID domain.ProposalBatchID,
	proposal domain.EffectProposal,
	createdAt time.Time,
) (domain.ProposalInstance, bool, error) {
	if batchID == "" {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance batch: %w", domain.ErrEmptyID)
	}
	if err := proposal.Validate(); err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance: %w", err)
	}
	if err := gateAdmissionSource(admission, proposal); err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance admission: %w", err)
	}
	subjectHandle, err := ProposalSubjectHandle(proposal)
	if err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance: %w", err)
	}
	subject, err := tx.gateProposalSubject(ctx, proposal)
	if err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance gate: %w", err)
	}
	if subject.declaration != nil {
		if err := tx.RequireRunWorkflowOpen(ctx, subject.declaration.RunID); err != nil {
			return domain.ProposalInstance{}, false, err
		}
	}
	if proposal.Kind == domain.EffectFollowUpFiling {
		if err := tx.gateFollowUpFilingSourceCurrent(ctx, *subject.declaration, proposal.FilingProposal.Source); err != nil {
			return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance gate: %w", err)
		}
	}
	if proposal.Kind == domain.EffectIssueComment {
		if err := tx.gateIssueCommentSourceCurrent(ctx, *subject.declaration, proposal.CommentProposal.Source); err != nil {
			return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance gate: %w", err)
		}
	}
	admissionKey, err := admission.String()
	if err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance admission: %w", err)
	}
	instanceID, err := randomProposalInstanceID()
	if err != nil {
		return domain.ProposalInstance{}, false, err
	}
	want := domain.ProposalInstance{
		ID: instanceID, Admission: admission, ProposalBatchID: batchID,
		Proposal: proposal, CreatedAt: createdAt.UTC(),
	}
	body, err := encode(want)
	if err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance: %w", err)
	}
	returned, returnedKey, err := scanProposalInstance(tx.tx.QueryRowContext(ctx,
		allocateProposalInstanceSQL,
		want.ID, admissionKey, batchID, proposal.Kind, proposal.Digest,
		nullableString(string(proposal.ResolvedPolicyRunID)), nullableString(string(proposal.ResolvedPolicyDigest)),
		subjectHandle,
		formatTime(want.CreatedAt), body,
	))
	if err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance: %w", err)
	}
	inserted := returned.ID == want.ID
	if returnedKey != admissionKey || returned.Admission != admission ||
		returned.ProposalBatchID != batchID || returned.Proposal.Digest != proposal.Digest {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance %q: %w", admissionKey, ErrImmutableConflict)
	}
	if _, err := tx.gateProposalSubject(ctx, returned.Proposal); err != nil {
		return domain.ProposalInstance{}, false, fmt.Errorf("allocate proposal instance stored gate: %w", err)
	}
	return returned, inserted, nil
}

func randomProposalInstanceID() (domain.ProposalInstanceID, error) {
	var body [16]byte
	if _, err := rand.Read(body[:]); err != nil {
		return "", fmt.Errorf("generate proposal instance id: %w", err)
	}
	return domain.ProposalInstanceID("proposal-" + hex.EncodeToString(body[:])), nil
}

func (tx *ReadTx) gateEffectProposalArtifact(ctx context.Context, artifact domain.Artifact) error {
	if artifact.Provenance.VerificationRecipeDigest == nil ||
		*artifact.Provenance.VerificationRecipeDigest != domain.EffectProposalRecipeDigest {
		return nil
	}
	const invocationPrefix = "effect-proposal/"
	invocationID := string(artifact.Provenance.ProducerInvocationID)
	if !strings.HasPrefix(invocationID, invocationPrefix) {
		return domain.ErrEffectProposalInconsistent
	}
	instanceID := domain.ProposalInstanceID(strings.TrimPrefix(invocationID, invocationPrefix))
	if instanceID == "" {
		return domain.ErrEffectProposalInconsistent
	}
	row := tx.tx.QueryRowContext(ctx, `SELECT instance_id, admission_key,
		proposal_batch_id, effect_kind, content_digest, resolved_policy_run_id,
		resolved_policy_digest, subject_handle, created_at, body
		FROM effect_proposal_instances WHERE instance_id = ?`, instanceID)
	instance, _, err := scanProposalInstance(row)
	if err != nil {
		return fmt.Errorf("proposal artifact instance %q: %w", instanceID, notFoundOr(err))
	}
	if artifact.Digest != instance.Proposal.Digest {
		proposal, _, err := tx.authenticatedProposalRevision(ctx, instance, artifact.Digest)
		if err != nil {
			return fmt.Errorf("proposal artifact revision %q/%q: %w", instanceID, artifact.Digest, err)
		}
		instance.Proposal = proposal
	}
	if _, err := tx.gateProposalSubject(ctx, instance.Proposal); err != nil {
		return fmt.Errorf("proposal artifact %q gate: %w", artifact.Digest, err)
	}
	expected, err := instance.EvidenceArtifact()
	if err != nil {
		return err
	}
	if !sameProposalArtifact(artifact, expected) {
		return domain.ErrEffectProposalInconsistent
	}
	return nil
}

func sameProposalArtifact(got, want domain.Artifact) bool {
	if got.ID != want.ID || got.Type != want.Type || got.Digest != want.Digest ||
		got.PublishEligible != want.PublishEligible ||
		got.Provenance.ProducerClass != want.Provenance.ProducerClass ||
		got.Provenance.ProducerInvocationID != want.Provenance.ProducerInvocationID ||
		got.Provenance.HeadBinding != want.Provenance.HeadBinding ||
		got.Provenance.SourceHeadSHA != want.Provenance.SourceHeadSHA ||
		got.Provenance.SensitivityClass != want.Provenance.SensitivityClass {
		return false
	}
	return got.Provenance.VerificationRecipeDigest != nil &&
		want.Provenance.VerificationRecipeDigest != nil &&
		*got.Provenance.VerificationRecipeDigest == *want.Provenance.VerificationRecipeDigest
}

func scanProposalInstance(sc scanner) (domain.ProposalInstance, string, error) {
	var (
		instanceID, admissionKey, batchID, effectKind, contentDigest string
		subjectHandle, createdAt, body                               string
		policyRunID, policyDigest                                    sql.NullString
	)
	if err := sc.Scan(&instanceID, &admissionKey, &batchID, &effectKind,
		&contentDigest, &policyRunID, &policyDigest, &subjectHandle, &createdAt, &body); err != nil {
		return domain.ProposalInstance{}, "", err
	}
	var instance domain.ProposalInstance
	if err := strictjson.Decode([]byte(body), &instance, strictjson.RejectInvalidUTF8, maxProposalInstanceBytes); err != nil {
		return domain.ProposalInstance{}, "", err
	}
	if err := instance.Validate(); err != nil {
		return domain.ProposalInstance{}, "", fmt.Errorf("stored proposal instance invalid: %w", err)
	}
	derivedKey, err := instance.Admission.String()
	if err != nil {
		return domain.ProposalInstance{}, "", err
	}
	storedCreatedAt, err := parseTime(createdAt)
	if err != nil {
		return domain.ProposalInstance{}, "", err
	}
	handle, err := ProposalSubjectHandle(instance.Proposal)
	if err != nil {
		return domain.ProposalInstance{}, "", errRowInconsistent
	}
	if string(instance.ID) != instanceID || derivedKey != admissionKey ||
		string(instance.ProposalBatchID) != batchID || string(instance.Proposal.Kind) != effectKind ||
		string(instance.Proposal.Digest) != contentDigest ||
		!optionalStringEqual(policyRunID, string(instance.Proposal.ResolvedPolicyRunID)) ||
		!optionalStringEqual(policyDigest, string(instance.Proposal.ResolvedPolicyDigest)) ||
		string(handle) != subjectHandle ||
		!instance.CreatedAt.Equal(storedCreatedAt) {
		return domain.ProposalInstance{}, "", errRowInconsistent
	}
	return instance, admissionKey, nil
}

func ProposalSubjectHandle(proposal domain.EffectProposal) (domain.OpaqueSubjectHandle, error) {
	switch proposal.Kind {
	case domain.EffectTaskProposal:
		if proposal.TaskProposal == nil {
			return "", domain.ErrEffectProposalInconsistent
		}
		return proposal.TaskProposal.SubjectHandle, nil
	case domain.EffectSourceIssueClosure:
		if proposal.ClosureProposal == nil {
			return "", domain.ErrEffectProposalInconsistent
		}
		return proposal.ClosureProposal.SubjectHandle, nil
	case domain.EffectFollowUpFiling:
		if proposal.FilingProposal == nil {
			return "", domain.ErrEffectProposalInconsistent
		}
		return proposal.FilingProposal.SubjectHandle, nil
	case domain.EffectIssueComment:
		if proposal.CommentProposal == nil {
			return "", domain.ErrEffectProposalInconsistent
		}
		return proposal.CommentProposal.SubjectHandle, nil
	case domain.EffectImagePolicyAdoption:
		if proposal.AdoptionProposal == nil {
			return "", domain.ErrEffectProposalInconsistent
		}
		return domain.OpaqueSubjectHandle(proposal.AdoptionProposal.ProjectID), nil
	}
	return "", domain.ErrInvalidEffectKind
}

func (tx *ReadTx) GetProposalInstance(
	ctx context.Context,
	id domain.ProposalInstanceID,
) (domain.ProposalInstance, error) {
	row := tx.tx.QueryRowContext(ctx, `SELECT instance_id, admission_key,
		proposal_batch_id, effect_kind, content_digest, resolved_policy_run_id, resolved_policy_digest,
		subject_handle, created_at, body FROM effect_proposal_instances WHERE instance_id = ?`, id)
	instance, _, err := scanProposalInstance(row)
	if err != nil {
		return domain.ProposalInstance{}, fmt.Errorf("get proposal instance %q: %w", id, notFoundOr(err))
	}
	if _, err := tx.gateProposalSubject(ctx, instance.Proposal); err != nil {
		return domain.ProposalInstance{}, fmt.Errorf("get proposal instance %q gate: %w", id, err)
	}
	return instance, nil
}

func (tx *WriteTx) BindProposalItem(
	ctx context.Context,
	itemID domain.ItemID,
	instanceID domain.ProposalInstanceID,
	digest domain.Digest,
	merge *domain.ProspectiveMerge,
) error {
	item, err := tx.GetAttentionItem(ctx, itemID)
	if err != nil {
		return fmt.Errorf("bind proposal item %q: %w", itemID, err)
	}
	if len(item.ArtifactDigests) != 1 || item.ArtifactDigests[0] != digest {
		return fmt.Errorf("bind proposal item %q: %w", itemID, errRowInconsistent)
	}
	switch item.Type {
	case domain.AttentionTaskProposal:
		if merge != nil {
			return fmt.Errorf("bind proposal item %q: task proposal carries a merge: %w", itemID, errRowInconsistent)
		}
	case domain.AttentionEffectProposal:
		kind, err := tx.proposalInstanceKind(ctx, instanceID)
		if err != nil {
			return fmt.Errorf("bind proposal item %q instance %q: %w", itemID, instanceID, err)
		}
		if err := gateEffectProposalItemMerge(kind, item, merge); err != nil {
			return fmt.Errorf("bind proposal item %q: %w", itemID, err)
		}
		if kind == domain.EffectFollowUpFiling {
			policies, err := tx.countFollowUpFilingPolicyApprovals(ctx, instanceID)
			if err != nil {
				return fmt.Errorf("bind proposal item %q policy approvals: %w", itemID, err)
			}
			if policies > 0 {
				return fmt.Errorf("bind proposal item %q: %w", itemID, ErrFollowUpFilingApprovalActorConflict)
			}
		}
	default:
		return fmt.Errorf("bind proposal item %q: type %q: %w", itemID, item.Type, errRowInconsistent)
	}
	var publicationIdentity, candidateHeadSHA, baseRef, baseSHA any
	if merge != nil {
		publicationIdentity, candidateHeadSHA = string(merge.PublicationIdentity), merge.CandidateHeadSHA
		baseRef, baseSHA = merge.BaseRef, merge.BaseSHA
	}
	res, err := tx.tx.ExecContext(ctx, `INSERT INTO effect_proposal_items
		(item_id, instance_id, content_digest,
		 publication_identity, candidate_head_sha, base_ref, base_sha)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (item_id) DO NOTHING`,
		itemID, instanceID, digest, publicationIdentity, candidateHeadSHA, baseRef, baseSHA)
	if err != nil {
		return fmt.Errorf("bind proposal item %q: %w", itemID, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if inserted == 0 {
		storedInstance, storedDigest, storedMerge, err := tx.proposalItemBinding(ctx, itemID)
		if err != nil {
			return err
		}
		if storedInstance != instanceID || storedDigest != digest || !sameProspectiveMerge(storedMerge, merge) {
			return fmt.Errorf("bind proposal item %q: %w", itemID, ErrImmutableConflict)
		}
	}
	return tx.RequireItemWorkflowOpen(ctx, item)
}

func gateEffectProposalItemMerge(
	kind domain.EffectKind, item domain.AttentionItem, merge *domain.ProspectiveMerge,
) error {
	switch kind {
	case domain.EffectTaskProposal:
		return fmt.Errorf("task proposal on an effect proposal item: %w", errRowInconsistent)
	case domain.EffectSourceIssueClosure:
		if merge == nil {
			return fmt.Errorf("effect proposal lacks a merge: %w", errRowInconsistent)
		}
		if err := merge.Validate(); err != nil {
			return fmt.Errorf("merge: %w", errRowInconsistent)
		}
		if item.PRHeadSHA != merge.CandidateHeadSHA {
			return fmt.Errorf("candidate head differs from item head: %w", errRowInconsistent)
		}
		return nil
	case domain.EffectFollowUpFiling:
		if merge != nil {
			return fmt.Errorf("follow-up filing carries a merge: %w", errRowInconsistent)
		}
		return nil
	case domain.EffectIssueComment:
		if merge != nil {
			return fmt.Errorf("issue comment carries a merge: %w", errRowInconsistent)
		}
		return nil
	case domain.EffectImagePolicyAdoption:
		if merge != nil {
			return fmt.Errorf("image policy adoption carries a merge: %w", errRowInconsistent)
		}
		return nil
	}
	return domain.ErrInvalidEffectKind
}

func sameProspectiveMerge(a, b *domain.ProspectiveMerge) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (tx *ReadTx) ProposalForItem(
	ctx context.Context,
	itemID domain.ItemID,
) (domain.ProposalInstance, domain.EffectProposal, error) {
	instanceID, renderedDigest, _, err := tx.proposalItemBinding(ctx, itemID)
	if err != nil {
		return domain.ProposalInstance{}, domain.EffectProposal{}, err
	}
	row := tx.tx.QueryRowContext(ctx, `SELECT instance_id, admission_key,
		proposal_batch_id, effect_kind, content_digest, resolved_policy_run_id,
		resolved_policy_digest, subject_handle, created_at, body
		FROM effect_proposal_instances WHERE instance_id = ?`, instanceID)
	instance, _, err := scanProposalInstance(row)
	if err != nil {
		return domain.ProposalInstance{}, domain.EffectProposal{}, fmt.Errorf("proposal for item %q: %w", itemID, err)
	}
	proposal := instance.Proposal
	if renderedDigest != proposal.Digest {
		var body []byte
		if err := tx.tx.QueryRowContext(ctx, `SELECT body FROM effect_proposal_revisions
			WHERE instance_id = ? AND content_digest = ?`, instanceID, renderedDigest).Scan(&body); err != nil {
			return domain.ProposalInstance{}, domain.EffectProposal{}, fmt.Errorf("proposal for item %q revision: %w", itemID, notFoundOr(err))
		}
		proposal, err = domain.DecodeEffectProposal(body)
		if err != nil {
			return domain.ProposalInstance{}, domain.EffectProposal{}, fmt.Errorf("proposal for item %q revision: %w", itemID, err)
		}
	}
	subject, err := tx.gateProposalSubject(ctx, proposal)
	if err != nil {
		return domain.ProposalInstance{}, domain.EffectProposal{}, fmt.Errorf("proposal for item %q gate: %w", itemID, err)
	}
	item, err := tx.GetAttentionItem(ctx, itemID)
	if err != nil {
		return domain.ProposalInstance{}, domain.EffectProposal{}, err
	}
	if item.ProjectID != subject.projectID || len(item.ArtifactDigests) != 1 || item.ArtifactDigests[0] != proposal.Digest ||
		item.Subject.ID != domain.SubjectID(instance.ProposalBatchID) {
		return domain.ProposalInstance{}, domain.EffectProposal{}, errRowInconsistent
	}
	return instance, proposal, nil
}

func (tx *ReadTx) ProposalTask(ctx context.Context, itemID domain.ItemID) (domain.TaskID, error) {
	_, proposal, err := tx.ProposalForItem(ctx, itemID)
	if err != nil {
		return "", err
	}
	if proposal.Kind != domain.EffectTaskProposal {
		return "", fmt.Errorf("proposal task for item %q: a %q proposal starts no task: %w",
			itemID, proposal.Kind, domain.ErrParentKeyMismatch)
	}
	handle, err := ProposalSubjectHandle(proposal)
	if err != nil {
		return "", fmt.Errorf("proposal task for item %q: %w", itemID, err)
	}
	declaration, _, err := tx.ResolveProposalSubject(ctx, handle)
	if err != nil {
		return "", fmt.Errorf("proposal task for item %q: %w", itemID, err)
	}
	run, err := tx.GetRun(ctx, declaration.RunID)
	if err != nil {
		return "", fmt.Errorf("proposal task for item %q: %w", itemID, err)
	}
	if run.TaskID == "" {
		return "", fmt.Errorf("proposal task for item %q: run %q names no task: %w", itemID, run.ID, errRowInconsistent)
	}
	return run.TaskID, nil
}

func (tx *ReadTx) ProposalForItemWithRevisionContext(
	ctx context.Context,
	itemID domain.ItemID,
) (domain.ProposalInstance, domain.EffectProposal, *domain.EffectProposal, error) {
	instance, proposal, err := tx.ProposalForItem(ctx, itemID)
	if err != nil {
		return domain.ProposalInstance{}, domain.EffectProposal{}, nil, err
	}
	if proposal.Digest == instance.Proposal.Digest {
		return instance, proposal, nil, nil
	}
	authenticated, prior, err := tx.authenticatedProposalRevision(ctx, instance, proposal.Digest)
	if err != nil {
		return domain.ProposalInstance{}, domain.EffectProposal{}, nil,
			fmt.Errorf("proposal revision context for item %q: %w", itemID, err)
	}
	if authenticated.Digest != proposal.Digest {
		return domain.ProposalInstance{}, domain.EffectProposal{}, nil,
			fmt.Errorf("proposal revision context for item %q: %w", itemID, errRowInconsistent)
	}
	return instance, proposal, &prior, nil
}

func (tx *ReadTx) authenticatedProposalRevision(
	ctx context.Context,
	instance domain.ProposalInstance,
	digest domain.Digest,
) (domain.EffectProposal, domain.EffectProposal, error) {
	var body []byte
	var supersedesValue, commandID string
	if err := tx.tx.QueryRowContext(ctx, `SELECT body, supersedes_digest, command_id
		FROM effect_proposal_revisions WHERE instance_id = ? AND content_digest = ?`,
		instance.ID, digest).Scan(&body, &supersedesValue, &commandID); err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, notFoundOr(err)
	}
	proposal, err := domain.DecodeEffectProposal(body)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	prior := instance.Proposal
	if proposal.Digest != digest || proposal.Kind != prior.Kind {
		return domain.EffectProposal{}, domain.EffectProposal{}, errRowInconsistent
	}
	expectedAction, err := revisionActionForKind(prior.Kind)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	boundInstance, boundDigest, _, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	supersedes := domain.Digest(supersedesValue)
	if command.Action != expectedAction || boundInstance != instance.ID ||
		boundDigest != supersedes || supersedes != prior.Digest ||
		!slices.Equal(command.ArtifactDigests, []domain.Digest{supersedes}) {
		return domain.EffectProposal{}, domain.EffectProposal{}, errRowInconsistent
	}
	handle, err := ProposalSubjectHandle(prior)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	declaration, policy, err := tx.ResolveProposalSubject(ctx, handle)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	item, err := tx.GetAttentionItemRecord(ctx, command.ItemID)
	if err != nil {
		return domain.EffectProposal{}, domain.EffectProposal{}, err
	}
	itemTransitionValid := item.Status == domain.StatusOpen && item.ItemVersion == command.ItemVersion ||
		item.Status == domain.StatusSuperseded && item.ItemVersion > command.ItemVersion
	if declaration.ProjectID != item.ProjectID || !itemTransitionValid || item.PRHeadSHA != command.PRHeadSHA ||
		!slices.Equal(item.ArtifactDigests, command.ArtifactDigests) {
		return domain.EffectProposal{}, domain.EffectProposal{}, errRowInconsistent
	}
	expected, err := tx.expectedRevision(ctx, prior, declaration, policy, command.Message)
	if err != nil || expected.Digest != proposal.Digest {
		return domain.EffectProposal{}, domain.EffectProposal{}, errRowInconsistent
	}
	return proposal, prior, nil
}

func (tx *ReadTx) expectedRevision(
	ctx context.Context,
	prior domain.EffectProposal,
	declaration domain.WorkUnitDeclaration,
	policy domain.ResolvedPolicy,
	message string,
) (domain.EffectProposal, error) {
	switch prior.Kind {
	case domain.EffectTaskProposal:
		var revision struct {
			Intent            domain.TaskProposalIntent `json:"intent"`
			ExpectedCostUnits int                       `json:"expected_cost_units"`
			Scope             domain.TaskProposalScope  `json:"scope"`
		}
		if err := decodeCanonicalRevision(message, &revision); err != nil {
			return domain.EffectProposal{}, err
		}
		if err := domain.GateTaskProposalScope(revision.Scope, declaration); err != nil {
			return domain.EffectProposal{}, errRowInconsistent
		}
		return domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
			SubjectHandle: prior.TaskProposal.SubjectHandle, Intent: revision.Intent,
			ExpectedCostUnits: revision.ExpectedCostUnits, Scope: revision.Scope,
		}, policy)
	case domain.EffectSourceIssueClosure:
		var revision struct {
			Resolves bool `json:"resolves"`
		}
		if err := decodeCanonicalRevision(message, &revision); err != nil {
			return domain.EffectProposal{}, err
		}
		closable, err := tx.closableSource(ctx, declaration)
		if err != nil {
			return domain.EffectProposal{}, err
		}
		return domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
			SubjectHandle:  prior.ClosureProposal.SubjectHandle,
			Source:         closable,
			ProposedTarget: prior.ClosureProposal.Target,
			Origin:         prior.ClosureProposal.Origin,
			Resolves:       revision.Resolves,
		}, policy)
	case domain.EffectFollowUpFiling:
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	case domain.EffectIssueComment:
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	case domain.EffectImagePolicyAdoption:
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	}
	return domain.EffectProposal{}, domain.ErrInvalidEffectKind
}

func (tx *ReadTx) ReviseClosureProposal(
	ctx context.Context,
	prior domain.EffectProposal,
	message string,
) (domain.EffectProposal, error) {
	if prior.Kind != domain.EffectSourceIssueClosure || prior.ClosureProposal == nil {
		return domain.EffectProposal{}, domain.ErrEffectProposalInconsistent
	}
	declaration, policy, err := tx.ResolveProposalSubject(ctx, prior.ClosureProposal.SubjectHandle)
	if err != nil {
		return domain.EffectProposal{}, err
	}
	return tx.expectedRevision(ctx, prior, declaration, policy, message)
}

func (tx *ReadTx) ProspectiveMergeForItem(
	ctx context.Context,
	itemID domain.ItemID,
) (*domain.ProspectiveMerge, error) {
	_, _, merge, err := tx.proposalItemBinding(ctx, itemID)
	if err != nil {
		return nil, err
	}
	return merge, nil
}

func decodeCanonicalRevision(message string, into any) error {
	if err := strictjson.Decode(
		[]byte(message), into, strictjson.RejectInvalidUTF8, domain.MaxEffectProposalBytes,
	); err != nil {
		return errRowInconsistent
	}
	canonical, err := json.Marshal(into)
	if err != nil || string(canonical) != message {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) proposalItemBinding(
	ctx context.Context,
	itemID domain.ItemID,
) (domain.ProposalInstanceID, domain.Digest, *domain.ProspectiveMerge, error) {
	var instanceID, renderedDigest string
	var publicationIdentity, candidateHeadSHA, baseRef, baseSHA sql.NullString
	if err := tx.tx.QueryRowContext(ctx, `SELECT instance_id, content_digest,
		publication_identity, candidate_head_sha, base_ref, base_sha
		FROM effect_proposal_items WHERE item_id = ?`, itemID).Scan(
		&instanceID, &renderedDigest,
		&publicationIdentity, &candidateHeadSHA, &baseRef, &baseSHA); err != nil {
		return "", "", nil, fmt.Errorf("proposal for item %q: %w", itemID, notFoundOr(err))
	}
	if instanceID == "" || renderedDigest == "" {
		return "", "", nil, fmt.Errorf("proposal for item %q: %w", itemID, errRowInconsistent)
	}
	merge, err := scanProspectiveMerge(publicationIdentity, candidateHeadSHA, baseRef, baseSHA)
	if err != nil {
		return "", "", nil, fmt.Errorf("proposal for item %q: %w", itemID, err)
	}
	return domain.ProposalInstanceID(instanceID), domain.Digest(renderedDigest), merge, nil
}

func scanProspectiveMerge(
	publicationIdentity, candidateHeadSHA, baseRef, baseSHA sql.NullString,
) (*domain.ProspectiveMerge, error) {
	set := 0
	for _, v := range []sql.NullString{publicationIdentity, candidateHeadSHA, baseRef, baseSHA} {
		if v.Valid {
			set++
		}
	}
	switch set {
	case 0:
		return nil, nil
	case 4:
		merge := domain.ProspectiveMerge{
			PublicationIdentity: domain.Digest(publicationIdentity.String),
			CandidateHeadSHA:    candidateHeadSHA.String,
			BaseRef:             baseRef.String,
			BaseSHA:             baseSHA.String,
		}
		if err := merge.Validate(); err != nil {
			return nil, fmt.Errorf("%w: %w", errRowInconsistent, err)
		}
		return &merge, nil
	default:
		return nil, errRowInconsistent
	}
}

func (tx *ReadTx) ResolveProposalSubject(
	ctx context.Context,
	handle domain.OpaqueSubjectHandle,
) (domain.WorkUnitDeclaration, domain.ResolvedPolicy, error) {
	declaration, err := tx.GetWorkUnitDeclaration(ctx, domain.WorkUnitID(handle))
	if err != nil {
		return domain.WorkUnitDeclaration{}, domain.ResolvedPolicy{}, err
	}
	if domain.OpaqueSubjectHandle(declaration.ID) != handle {
		return domain.WorkUnitDeclaration{}, domain.ResolvedPolicy{}, errRowInconsistent
	}
	policy, err := tx.GetResolvedPolicy(ctx, declaration.RunID)
	if err != nil {
		return domain.WorkUnitDeclaration{}, domain.ResolvedPolicy{}, err
	}
	return declaration, policy, nil
}

type proposalSubject struct {
	projectID   domain.ProjectID
	declaration *domain.WorkUnitDeclaration
}

func workUnitSubject(declaration domain.WorkUnitDeclaration) proposalSubject {
	return proposalSubject{projectID: declaration.ProjectID, declaration: &declaration}
}

func (tx *ReadTx) gateProposalSubject(
	ctx context.Context,
	proposal domain.EffectProposal,
) (proposalSubject, error) {
	handle, err := ProposalSubjectHandle(proposal)
	if err != nil {
		return proposalSubject{}, err
	}
	if proposal.Kind == domain.EffectImagePolicyAdoption {
		return tx.gateImagePolicyAdoptionCard(ctx, proposal)
	}
	declaration, policy, err := tx.ResolveProposalSubject(ctx, handle)
	if err != nil {
		return proposalSubject{}, err
	}
	switch proposal.Kind {
	case domain.EffectTaskProposal:
		if err := domain.GateTaskProposalScope(proposal.TaskProposal.Scope, declaration); err != nil {
			return proposalSubject{}, err
		}
		if err := domain.GateEffectProposal(proposal, policy); err != nil {
			return proposalSubject{}, err
		}
		return workUnitSubject(declaration), nil
	case domain.EffectSourceIssueClosure:
		if err := domain.GateEffectProposal(proposal, policy); err != nil {
			return proposalSubject{}, err
		}
		closable, err := tx.closableSource(ctx, declaration)
		if err != nil {
			return proposalSubject{}, err
		}
		if err := domain.GateSourceIssueClosure(proposal, closable); err != nil {
			return proposalSubject{}, err
		}
		return workUnitSubject(declaration), nil
	case domain.EffectFollowUpFiling:
		if err := domain.GateEffectProposal(proposal, policy); err != nil {
			return proposalSubject{}, err
		}
		target, err := tx.followUpFilingTarget(ctx, declaration, policy)
		if err != nil {
			return proposalSubject{}, err
		}
		if err := domain.GateFollowUpFiling(proposal, target); err != nil {
			return proposalSubject{}, err
		}
		if err := tx.gateFollowUpFilingSource(ctx, declaration, proposal.FilingProposal.Source); err != nil {
			return proposalSubject{}, err
		}
		if err := screenFollowUpFilingText(*proposal.FilingProposal); err != nil {
			return proposalSubject{}, err
		}
		return workUnitSubject(declaration), nil
	case domain.EffectIssueComment:
		if err := domain.GateEffectProposal(proposal, policy); err != nil {
			return proposalSubject{}, err
		}
		if err := tx.gateIssueComment(ctx, declaration, proposal); err != nil {
			return proposalSubject{}, err
		}
		return workUnitSubject(declaration), nil
	case domain.EffectImagePolicyAdoption:
		return proposalSubject{}, domain.ErrEffectProposalInconsistent
	}
	return proposalSubject{}, domain.ErrInvalidEffectKind
}

func (tx *ReadTx) gateImagePolicyAdoptionCard(
	ctx context.Context, proposal domain.EffectProposal,
) (proposalSubject, error) {
	params := proposal.AdoptionProposal
	project, err := tx.GetProject(ctx, params.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return proposalSubject{}, fmt.Errorf("image policy adoption project %q: %w",
			params.ProjectID, errors.Join(err, domain.ErrImagePolicyAdoptionUnbacked))
	}
	if err != nil {
		return proposalSubject{}, err
	}
	refusal, err := tx.GetImageUpkeepRefusal(ctx, params.RefusalRecordID)
	if errors.Is(err, ErrNotFound) {
		return proposalSubject{}, fmt.Errorf("image policy adoption refusal %s: %w",
			params.RefusalRecordID, errors.Join(err, domain.ErrImagePolicyAdoptionUnbacked))
	}
	if err != nil {
		return proposalSubject{}, err
	}
	if err := domain.GateImagePolicyAdoption(proposal, project, refusal); err != nil {
		return proposalSubject{}, err
	}
	return proposalSubject{projectID: project.ID}, nil
}

func (tx *ReadTx) followUpFilingTarget(
	ctx context.Context,
	declaration domain.WorkUnitDeclaration,
	policy domain.ResolvedPolicy,
) (domain.FollowUpFilingTarget, error) {
	project, err := tx.subjectProject(ctx, declaration)
	if err != nil {
		return domain.FollowUpFilingTarget{}, fmt.Errorf("follow-up filing target: %w", err)
	}
	return domain.DeriveFollowUpFilingTarget(project, policy)
}

func (tx *ReadTx) subjectProject(ctx context.Context, declaration domain.WorkUnitDeclaration) (domain.Project, error) {
	project, err := tx.GetProject(ctx, declaration.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return domain.Project{}, fmt.Errorf("project %q: %w", declaration.ProjectID, ErrProjectAuthorityMissing)
	}
	if err != nil {
		return domain.Project{}, err
	}
	run, err := tx.GetRun(ctx, declaration.RunID)
	if err != nil {
		return domain.Project{}, err
	}
	if run.ProjectID != project.ID {
		return domain.Project{}, errRowInconsistent
	}
	return project, nil
}

func (tx *ReadTx) gateIssueComment(
	ctx context.Context, declaration domain.WorkUnitDeclaration, proposal domain.EffectProposal,
) error {
	comment := proposal.CommentProposal
	project, err := tx.subjectProject(ctx, declaration)
	if err != nil {
		return fmt.Errorf("issue comment target: %w", err)
	}
	search, err := tx.issueCommentSearch(ctx, declaration, comment.Source)
	if err != nil {
		return err
	}
	repository := domain.FollowUpFilingRepository{Repo: project.Repo, RepositoryID: project.RepositoryID}
	if err := domain.GateIssueComment(proposal, repository, search); err != nil {
		return err
	}
	if err := tx.gateFollowUpFilingSource(ctx, declaration, issueCommentFilingSource(search)); err != nil {
		return err
	}
	if err := publicationtext.ScreenIssueBody(
		comment.Body.Ruleset, comment.Body.Text, domain.MaxFollowUpFilingBodyBytes,
	); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrIssueCommentTextRejected, err)
	}
	return nil
}

func (tx *ReadTx) issueCommentSearch(
	ctx context.Context, declaration domain.WorkUnitDeclaration, source domain.IssueCommentSource,
) (domain.DuplicateSearch, error) {
	search, err := tx.GetDuplicateSearch(ctx, source.AdjudicationDigest, source.FindingID)
	if errors.Is(err, ErrNotFound) {
		return domain.DuplicateSearch{}, fmt.Errorf("issue comment source finding %q has no duplicate search under %q: %w",
			source.FindingID, source.AdjudicationDigest, errors.Join(err, domain.ErrIssueCommentSourceMismatch))
	}
	if err != nil {
		return domain.DuplicateSearch{}, err
	}
	if search.RunID != declaration.RunID {
		return domain.DuplicateSearch{}, fmt.Errorf("issue comment source search run %q: %w",
			search.RunID, domain.ErrIssueCommentSourceMismatch)
	}
	return search, nil
}

func issueCommentFilingSource(search domain.DuplicateSearch) domain.FollowUpFilingSource {
	return domain.FollowUpFilingSource{
		FindingID: search.FindingID, AdjudicationDigest: search.AdjudicationDigest, Kind: search.Kind,
	}
}

func (tx *ReadTx) gateIssueCommentSourceCurrent(
	ctx context.Context, declaration domain.WorkUnitDeclaration, source domain.IssueCommentSource,
) error {
	search, err := tx.issueCommentSearch(ctx, declaration, source)
	if err != nil {
		return err
	}
	return tx.gateFollowUpFilingSourceBacked(ctx, declaration, issueCommentFilingSource(search))
}

func (tx *ReadTx) gateFollowUpFilingSource(
	ctx context.Context,
	declaration domain.WorkUnitDeclaration,
	source domain.FollowUpFilingSource,
) error {
	artifact, err := tx.GetFindingAdjudication(ctx, source.AdjudicationDigest)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("follow-up filing source adjudication %q: %w",
			source.AdjudicationDigest, domain.ErrFollowUpFilingSourceMismatch)
	}
	if err != nil {
		return err
	}
	if artifact.RunID != declaration.RunID {
		return fmt.Errorf("follow-up filing source adjudication run %q: %w",
			artifact.RunID, domain.ErrFollowUpFilingSourceMismatch)
	}
	route, err := followUpSourceRoute(source.Kind)
	if err != nil {
		return err
	}
	routed := slices.ContainsFunc(artifact.Entries, func(entry domain.FindingAdjudicationEntry) bool {
		return entry.FindingID == source.FindingID && entry.Route == route
	})
	if !routed {
		return fmt.Errorf("follow-up filing source finding %q has no %s entry: %w",
			source.FindingID, route, domain.ErrFollowUpFilingSourceMismatch)
	}
	if source.Kind != domain.FollowUpSourceDeferredDisposition {
		return nil
	}
	external, err := tx.followUpSourceIsExternal(ctx, source.FindingID)
	if err != nil {
		return err
	}
	var recorded bool
	if external {
		dispositions, err := tx.ListExternalFindingDispositions(ctx, declaration.RunID)
		if err != nil {
			return err
		}
		recorded = slices.ContainsFunc(dispositions, func(disposition domain.ExternalFindingDisposition) bool {
			return disposition.FindingID == source.FindingID &&
				disposition.Disposition == domain.ReviewDispositionDeferred &&
				disposition.Adjudication() == source.AdjudicationDigest
		})
	} else {
		dispositions, err := tx.ListFindingDispositions(ctx, declaration.RunID)
		if err != nil {
			return err
		}
		recorded = slices.ContainsFunc(dispositions, func(disposition domain.ReviewDispositionRecord) bool {
			return disposition.FindingID == source.FindingID &&
				disposition.Disposition == domain.ReviewDispositionDeferred &&
				disposition.AdjudicationDigest == source.AdjudicationDigest
		})
	}
	if !recorded {
		return fmt.Errorf("follow-up filing source finding %q has no deferred disposition under %q: %w",
			source.FindingID, source.AdjudicationDigest, domain.ErrFollowUpFilingSourceMismatch)
	}
	return nil
}

func (tx *ReadTx) gateFollowUpFilingSourceCurrent(
	ctx context.Context,
	declaration domain.WorkUnitDeclaration,
	source domain.FollowUpFilingSource,
) error {
	if err := tx.gateFollowUpFilingSourceBacked(ctx, declaration, source); err != nil {
		return err
	}
	return tx.gateFollowUpFilingSearched(ctx, source)
}

func (tx *ReadTx) gateFollowUpFilingSearched(ctx context.Context, source domain.FollowUpFilingSource) error {
	search, err := tx.GetDuplicateSearch(ctx, source.AdjudicationDigest, source.FindingID)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("follow-up filing source finding %q has no duplicate search under %q: %w",
			source.FindingID, source.AdjudicationDigest, domain.ErrFollowUpFilingUnsearched)
	}
	if err != nil {
		return err
	}
	if !search.IsNew() {
		return fmt.Errorf("follow-up filing source finding %q duplicates an open issue: %w",
			source.FindingID, domain.ErrFollowUpFilingUnsearched)
	}
	return nil
}

func (tx *ReadTx) gateFollowUpFilingSourceBacked(
	ctx context.Context,
	declaration domain.WorkUnitDeclaration,
	source domain.FollowUpFilingSource,
) error {
	if source.Kind != domain.FollowUpSourceDeferredDisposition {
		artifact, err := tx.GetFindingAdjudication(ctx, source.AdjudicationDigest)
		if err != nil {
			return err
		}
		head, err := tx.GetFindingAdjudicationForRound(ctx, artifact.RunID, artifact.Round)
		if err != nil {
			return err
		}
		if head.Digest != artifact.Digest {
			return fmt.Errorf("follow-up filing source adjudication %q is superseded by revision %d: %w",
				source.AdjudicationDigest, head.Revision, domain.ErrFollowUpFilingSourceStale)
		}
		return nil
	}
	external, err := tx.followUpSourceIsExternal(ctx, source.FindingID)
	if err != nil {
		return err
	}
	if external {
		return tx.gateExternalFollowUpFilingSourceCurrent(ctx, declaration, source)
	}
	effective, err := tx.EffectiveFindingDispositions(ctx, declaration.RunID, math.MaxInt)
	if err != nil {
		return err
	}
	deferred := slices.ContainsFunc(effective, func(disposition EffectiveFindingDisposition) bool {
		return disposition.Stored.FindingID == source.FindingID &&
			disposition.Effective == domain.ReviewDispositionDeferred &&
			disposition.Stored.AdjudicationDigest == source.AdjudicationDigest
	})
	if !deferred {
		return fmt.Errorf("follow-up filing source finding %q is not effectively deferred under %q: %w",
			source.FindingID, source.AdjudicationDigest, domain.ErrFollowUpFilingSourceStale)
	}
	return nil
}

func (tx *ReadTx) gateExternalFollowUpFilingSourceCurrent(
	ctx context.Context,
	declaration domain.WorkUnitDeclaration,
	source domain.FollowUpFilingSource,
) error {
	dispositions, err := tx.ListExternalFindingDispositions(ctx, declaration.RunID)
	if err != nil {
		return err
	}
	var latest *domain.ExternalFindingDisposition
	for index, disposition := range dispositions {
		if disposition.FindingID == source.FindingID && (latest == nil || disposition.Round > latest.Round) {
			latest = &dispositions[index]
		}
	}
	if latest == nil || latest.Disposition != domain.ReviewDispositionDeferred ||
		latest.Adjudication() != source.AdjudicationDigest {
		return fmt.Errorf("follow-up filing source external finding %q is not deferred under %q: %w",
			source.FindingID, source.AdjudicationDigest, domain.ErrFollowUpFilingSourceStale)
	}
	return nil
}

func (tx *ReadTx) followUpSourceIsExternal(ctx context.Context, id domain.FindingID) (bool, error) {
	finding, err := tx.GetFinding(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, fmt.Errorf("follow-up filing source finding %q: %w",
			id, domain.ErrFollowUpFilingSourceMismatch)
	}
	if err != nil {
		return false, err
	}
	return finding.External != nil, nil
}

func followUpSourceRoute(kind domain.FollowUpSourceKind) (domain.AdjudicationRoute, error) {
	switch kind {
	case domain.FollowUpSourceDeferredDisposition:
		return domain.RouteDefer, nil
	case domain.FollowUpSourceSeparateWorkVerdict:
		return domain.RouteParkSeparateWork, nil
	}
	return "", domain.ErrEffectProposalInconsistent
}

func screenFollowUpFilingText(filing domain.FollowUpFilingParameters) error {
	if err := publicationtext.ScreenIssueTitle(
		filing.Title.Ruleset, filing.Title.Text, domain.MaxFollowUpFilingTitleBytes,
	); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrFollowUpFilingTextRejected, err)
	}
	if err := publicationtext.ScreenIssueBody(
		filing.Body.Ruleset, filing.Body.Text, domain.MaxFollowUpFilingBodyBytes,
	); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrFollowUpFilingTextRejected, err)
	}
	return nil
}

func (tx *ReadTx) closableSource(
	ctx context.Context,
	declaration domain.WorkUnitDeclaration,
) (domain.ClosableSource, error) {
	project, err := tx.GetProject(ctx, declaration.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return domain.ClosableSource{}, fmt.Errorf("closable source: project %q: %w",
			declaration.ProjectID, ErrProjectAuthorityMissing)
	}
	if err != nil {
		return domain.ClosableSource{}, err
	}
	run, err := tx.GetRun(ctx, declaration.RunID)
	if err != nil {
		return domain.ClosableSource{}, err
	}
	if run.ProjectID != project.ID || run.TaskID == "" {
		return domain.ClosableSource{}, errRowInconsistent
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.ClosableSource{}, err
	}
	if task.ProjectID != project.ID {
		return domain.ClosableSource{}, errRowInconsistent
	}
	if task.Source != nil && task.Source.Kind == domain.SpecificationSourceIssueSubject && task.Source.IssueSubject != nil {
		subject := task.Source.IssueSubject
		if subject.RepositoryID != project.RepositoryID {
			return domain.ClosableSource{}, errRowInconsistent
		}
		return domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceVerified,
			Repo: project.Repo, RepositoryID: project.RepositoryID, IssueNumber: subject.IssueNumber,
		}, nil
	}
	return domain.ClosableSource{
		Present: true, Provenance: domain.ClosureProvenanceRecommended,
		Repo: project.Repo, RepositoryID: project.RepositoryID,
	}, nil
}

func (tx *WriteTx) PutProposalRevision(
	ctx context.Context,
	instance domain.ProposalInstance,
	prior domain.EffectProposal,
	revised domain.EffectProposal,
	commandID string,
	createdAt time.Time,
) error {
	if commandID == "" || revised.Digest == prior.Digest {
		return fmt.Errorf("put proposal revision: %w", domain.ErrEffectProposalInconsistent)
	}
	if err := revised.Validate(); err != nil {
		return fmt.Errorf("put proposal revision: %w", err)
	}
	if prior.Kind != revised.Kind {
		return fmt.Errorf("put proposal revision command %q kind: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	expectedAction, err := revisionActionForKind(revised.Kind)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q: %w", commandID, err)
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q: %w", commandID, err)
	}
	boundInstance, boundDigest, _, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q: %w", commandID, err)
	}
	if command.Action != expectedAction || boundInstance != instance.ID || boundDigest != prior.Digest {
		return fmt.Errorf("put proposal revision command %q: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	_, storedPrior, err := tx.ProposalForItem(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q prior: %w", commandID, err)
	}
	priorHandle, err := ProposalSubjectHandle(storedPrior)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q prior subject: %w", commandID, err)
	}
	revisedHandle, err := ProposalSubjectHandle(revised)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q subject: %w", commandID, err)
	}
	if storedPrior.Digest != prior.Digest || storedPrior.Kind != revised.Kind || revisedHandle != priorHandle {
		return fmt.Errorf("put proposal revision command %q subject: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	item, err := tx.GetAttentionItem(ctx, command.ItemID)
	if err != nil {
		return err
	}
	subject, err := tx.gateProposalSubject(ctx, revised)
	if err != nil {
		return fmt.Errorf("put proposal revision command %q gate: %w", commandID, err)
	}
	if subject.projectID != item.ProjectID {
		return fmt.Errorf("put proposal revision command %q project: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	body, err := revised.Encode()
	if err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO effect_proposal_revisions
		(instance_id, content_digest, supersedes_digest, command_id, created_at, body)
		VALUES (?, ?, ?, ?, ?, ?)`, instance.ID, revised.Digest, prior.Digest,
		commandID, formatTime(createdAt.UTC()), string(body))
	if err != nil {
		return fmt.Errorf("put proposal revision %q: %w", revised.Digest, err)
	}
	return nil
}

func (tx *ReadTx) proposalInstanceKind(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (domain.EffectKind, error) {
	var kind string
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT effect_kind FROM effect_proposal_instances WHERE instance_id = ?`,
		instanceID).Scan(&kind); err != nil {
		return "", notFoundOr(err)
	}
	return domain.EffectKind(kind), nil
}

func gateDecisionActionKind(action domain.Action, kind domain.EffectKind) error {
	switch action {
	case domain.ActionStart, domain.ActionStartWithChanges:
		if kind != domain.EffectTaskProposal {
			return domain.ErrTransitionCommandMismatch
		}
		return nil
	case domain.ActionApprove:
		if kind != domain.EffectSourceIssueClosure && kind != domain.EffectFollowUpFiling &&
			kind != domain.EffectImagePolicyAdoption && kind != domain.EffectIssueComment {
			return domain.ErrTransitionCommandMismatch
		}
		return nil
	case domain.ActionApproveWithChanges:
		if kind != domain.EffectSourceIssueClosure {
			return domain.ErrTransitionCommandMismatch
		}
		return nil
	case domain.ActionDecline:
		return nil
	default:
		return domain.ErrTransitionCommandMismatch
	}
}

func revisionActionForKind(kind domain.EffectKind) (domain.Action, error) {
	switch kind {
	case domain.EffectTaskProposal:
		return domain.ActionStartWithChanges, nil
	case domain.EffectSourceIssueClosure:
		return domain.ActionApproveWithChanges, nil
	case domain.EffectFollowUpFiling, domain.EffectIssueComment:
		return "", domain.ErrTransitionCommandMismatch
	case domain.EffectImagePolicyAdoption:
		return "", domain.ErrTransitionCommandMismatch
	}
	return "", domain.ErrInvalidEffectKind
}

func (tx *WriteTx) RecordProposalDecision(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	commandID string,
	action domain.Action,
	selectedDigest *domain.Digest,
	decidedAt time.Time,
) error {
	if err := tx.RequireProposalWorkflowOpen(ctx, instanceID); err != nil {
		return err
	}
	if commandID == "" || decidedAt.IsZero() {
		return fmt.Errorf("record proposal decision: %w", domain.ErrEmptyField)
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return fmt.Errorf("record proposal decision command %q: %w", commandID, err)
	}
	boundInstance, boundDigest, _, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("record proposal decision command %q: %w", commandID, err)
	}
	if command.Action != action || boundInstance != instanceID {
		return fmt.Errorf("record proposal decision command %q: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	kind, err := tx.proposalInstanceKind(ctx, instanceID)
	if err != nil {
		return fmt.Errorf("record proposal decision command %q kind: %w", commandID, err)
	}
	if err := gateDecisionActionKind(action, kind); err != nil {
		return fmt.Errorf("record proposal decision command %q: %w", commandID, err)
	}
	if kind == domain.EffectFollowUpFiling {
		policies, err := tx.countFollowUpFilingPolicyApprovals(ctx, instanceID)
		if err != nil {
			return fmt.Errorf("record proposal decision command %q policy approvals: %w", commandID, err)
		}
		if policies > 0 {
			return fmt.Errorf("record proposal decision command %q: %w", commandID, ErrFollowUpFilingApprovalActorConflict)
		}
		if action == domain.ActionApprove {
			if err := tx.gateFollowUpFilingApproval(ctx, instanceID); err != nil {
				return fmt.Errorf("record proposal decision command %q: %w", commandID, err)
			}
		}
	}
	if kind == domain.EffectIssueComment {
		policies, err := tx.countIssueCommentPolicyApprovals(ctx, instanceID)
		if err != nil {
			return fmt.Errorf("record proposal decision command %q policy approvals: %w", commandID, err)
		}
		if policies > 0 {
			return fmt.Errorf("record proposal decision command %q: %w", commandID, ErrIssueCommentApprovalActorConflict)
		}
		if action == domain.ActionApprove {
			if err := tx.gateIssueCommentApproval(ctx, instanceID); err != nil {
				return fmt.Errorf("record proposal decision command %q: %w", commandID, err)
			}
		}
	}
	if err := tx.checkDecisionSelection(ctx, instanceID, commandID, action, selectedDigest, boundDigest); err != nil {
		return err
	}
	policies, err := tx.countPolicyClosureApprovals(ctx, instanceID)
	if err != nil {
		return fmt.Errorf("record proposal decision command %q policy approvals: %w", commandID, err)
	}
	if policies > 0 {
		return fmt.Errorf("record proposal decision command %q: %w", commandID, ErrClosureApprovalActorConflict)
	}
	var selected any
	if selectedDigest != nil {
		selected = *selectedDigest
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO effect_proposal_decisions
		(instance_id, command_id, action, selected_digest, decided_at)
		VALUES (?, ?, ?, ?, ?)`, instanceID, commandID, action, selected, formatTime(decidedAt.UTC()))
	if err != nil {
		return fmt.Errorf("record proposal decision %q: %w", instanceID, err)
	}
	return nil
}

func (tx *ReadTx) checkDecisionSelection(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	commandID string,
	action domain.Action,
	selectedDigest *domain.Digest,
	boundDigest domain.Digest,
) error {
	switch action {
	case domain.ActionStart, domain.ActionApprove:
		if selectedDigest == nil || *selectedDigest != boundDigest {
			return fmt.Errorf("record proposal decision command %q selected digest: %w", commandID, domain.ErrTransitionCommandMismatch)
		}
		return nil
	case domain.ActionStartWithChanges, domain.ActionApproveWithChanges:
		if selectedDigest == nil {
			return fmt.Errorf("record proposal decision command %q selected digest: %w", commandID, domain.ErrTransitionCommandMismatch)
		}
		var matched int
		if err := tx.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM effect_proposal_revisions
			WHERE instance_id = ? AND content_digest = ? AND supersedes_digest = ? AND command_id = ?`,
			instanceID, *selectedDigest, boundDigest, commandID).Scan(&matched); err != nil {
			return fmt.Errorf("record proposal decision command %q revision: %w", commandID, err)
		}
		if matched != 1 {
			return fmt.Errorf("record proposal decision command %q revision: %w", commandID, domain.ErrTransitionCommandMismatch)
		}
		return nil
	case domain.ActionDecline:
		if selectedDigest != nil {
			return fmt.Errorf("record proposal decision command %q selected digest: %w", commandID, domain.ErrTransitionCommandMismatch)
		}
		return nil
	default:
		return fmt.Errorf("record proposal decision command %q action %q: %w", commandID, action, domain.ErrTransitionCommandMismatch)
	}
}

func (tx *ReadTx) gateFollowUpFilingApproval(ctx context.Context, instanceID domain.ProposalInstanceID) error {
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	filing := instance.Proposal.FilingProposal
	if filing == nil {
		return domain.ErrEffectProposalInconsistent
	}
	declaration, _, err := tx.ResolveProposalSubject(ctx, filing.SubjectHandle)
	if err != nil {
		return err
	}
	return tx.gateFollowUpFilingSourceCurrent(ctx, declaration, filing.Source)
}

func (tx *ReadTx) gateIssueCommentApproval(ctx context.Context, instanceID domain.ProposalInstanceID) error {
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	comment := instance.Proposal.CommentProposal
	if comment == nil {
		return domain.ErrEffectProposalInconsistent
	}
	declaration, _, err := tx.ResolveProposalSubject(ctx, comment.SubjectHandle)
	if err != nil {
		return err
	}
	return tx.gateIssueCommentSourceCurrent(ctx, declaration, comment.Source)
}

func policyApprovableClosureOrigin(origin domain.ClosureFlagOrigin) bool {
	switch origin {
	case domain.ClosureFlagOriginProposeSite, domain.ClosureFlagOriginPolicyDefault:
		return true
	case domain.ClosureFlagOriginDaemonFallback:
		return false
	}
	return false
}

func (tx *WriteTx) RecordPolicyClosureApproval(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	merge domain.ProspectiveMerge,
	approvedAt time.Time,
) (domain.ClosureApproval, error) {
	if err := tx.RequireProposalWorkflowOpen(ctx, instanceID); err != nil {
		return domain.ClosureApproval{}, err
	}
	if approvedAt.IsZero() {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: %w", instanceID, domain.ErrEmptyField)
	}
	if err := merge.Validate(); err != nil {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q merge: %w", instanceID, err)
	}
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: %w", instanceID, err)
	}
	closure := instance.Proposal.ClosureProposal
	if instance.Proposal.Kind != domain.EffectSourceIssueClosure || closure == nil {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: not a closure proposal: %w",
			instanceID, domain.ErrEffectProposalInconsistent)
	}
	if !policyApprovableClosureOrigin(closure.Origin) {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: %s: %w",
			instanceID, closure.Origin, domain.ErrEffectProposalInconsistent)
	}
	decisions, err := tx.countProposalDecisions(ctx, instanceID)
	if err != nil {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q decisions: %w", instanceID, err)
	}
	if decisions > 0 {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: %w", instanceID, ErrClosureApprovalActorConflict)
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO effect_proposal_policy_approvals
		(instance_id, proposal_digest, publication_identity, candidate_head_sha, base_ref, base_sha, approved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (instance_id) DO UPDATE SET
			proposal_digest = excluded.proposal_digest,
			publication_identity = excluded.publication_identity,
			candidate_head_sha = excluded.candidate_head_sha,
			base_ref = excluded.base_ref,
			base_sha = excluded.base_sha,
			approved_at = excluded.approved_at`,
		instanceID, instance.Proposal.Digest, string(merge.PublicationIdentity),
		merge.CandidateHeadSHA, merge.BaseRef, merge.BaseSHA, formatTime(approvedAt.UTC())); err != nil {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: %w", instanceID, err)
	}
	approval := domain.ClosureApproval{
		ProposalDigest:      instance.Proposal.Digest,
		PublicationIdentity: merge.PublicationIdentity,
		CandidateHeadSHA:    merge.CandidateHeadSHA,
		BaseRef:             merge.BaseRef,
		BaseSHA:             merge.BaseSHA,
		Actor:               domain.ClosureApprovalActorPolicy,
	}
	if err := approval.Validate(); err != nil {
		return domain.ClosureApproval{}, fmt.Errorf("record policy closure approval %q: %w", instanceID, err)
	}
	return approval, nil
}

func (tx *ReadTx) countProposalDecisions(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_decisions WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (tx *ReadTx) countPolicyClosureApprovals(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_policy_approvals WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (tx *ReadTx) ClosureApprovalForInstance(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (*domain.ClosureApproval, error) {
	decisions, err := tx.countProposalDecisions(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q decisions: %w", instanceID, err)
	}
	policies, err := tx.countPolicyClosureApprovals(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q policy approvals: %w", instanceID, err)
	}
	switch {
	case decisions > 0 && policies > 0:
		return nil, fmt.Errorf("closure approval for instance %q: both actors recorded: %w", instanceID, errRowInconsistent)
	case policies > 0:
		return tx.policyClosureApproval(ctx, instanceID)
	case decisions > 0:
		return tx.humanClosureApproval(ctx, instanceID)
	default:
		return nil, nil
	}
}

func (tx *ReadTx) policyClosureApproval(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (*domain.ClosureApproval, error) {
	var proposalDigest, publicationIdentity, candidateHeadSHA, baseRef, baseSHA string
	if err := tx.tx.QueryRowContext(ctx, `SELECT proposal_digest, publication_identity,
		candidate_head_sha, base_ref, base_sha FROM effect_proposal_policy_approvals WHERE instance_id = ?`,
		instanceID).Scan(&proposalDigest, &publicationIdentity, &candidateHeadSHA, &baseRef, &baseSHA); err != nil {
		return nil, fmt.Errorf("closure approval for instance %q policy row: %w", instanceID, notFoundOr(err))
	}
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, err)
	}
	closure := instance.Proposal.ClosureProposal
	if instance.Proposal.Kind != domain.EffectSourceIssueClosure || closure == nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, errRowInconsistent)
	}
	if !policyApprovableClosureOrigin(closure.Origin) {
		return nil, fmt.Errorf("closure approval for instance %q: policy row on a %q closure: %w",
			instanceID, closure.Origin, errRowInconsistent)
	}
	if domain.Digest(proposalDigest) != instance.Proposal.Digest {
		return nil, fmt.Errorf("closure approval for instance %q: policy digest disagrees with current proposal: %w",
			instanceID, errRowInconsistent)
	}
	approval := domain.ClosureApproval{
		ProposalDigest:      instance.Proposal.Digest,
		PublicationIdentity: domain.Digest(publicationIdentity),
		CandidateHeadSHA:    candidateHeadSHA,
		BaseRef:             baseRef,
		BaseSHA:             baseSHA,
		Actor:               domain.ClosureApprovalActorPolicy,
	}
	if err := approval.Validate(); err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w: %w", instanceID, errRowInconsistent, err)
	}
	return &approval, nil
}

func (tx *ReadTx) humanClosureApproval(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (*domain.ClosureApproval, error) {
	var commandID, action string
	var selectedDigest sql.NullString
	err := tx.tx.QueryRowContext(ctx, `SELECT command_id, action, selected_digest
		FROM effect_proposal_decisions
		WHERE instance_id = ? AND action IN ('approve', 'approve_with_changes')`,
		instanceID).Scan(&commandID, &action, &selectedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, err)
	}
	if !selectedDigest.Valid || selectedDigest.String == "" {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, errRowInconsistent)
	}
	kind, err := tx.proposalInstanceKind(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, err)
	}
	if kind != domain.EffectSourceIssueClosure {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, errRowInconsistent)
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, err)
	}
	if command.Action != domain.Action(action) {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, errRowInconsistent)
	}
	boundInstance, boundDigest, merge, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, err)
	}
	if boundInstance != instanceID || merge == nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, errRowInconsistent)
	}
	approved := domain.Digest(selectedDigest.String)
	switch domain.Action(action) {
	case domain.ActionApprove:
		if approved != boundDigest {
			return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, errRowInconsistent)
		}
	case domain.ActionApproveWithChanges:
		var matched int
		if err := tx.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM effect_proposal_revisions
			WHERE instance_id = ? AND content_digest = ? AND supersedes_digest = ? AND command_id = ?`,
			instanceID, approved, boundDigest, commandID).Scan(&matched); err != nil {
			return nil, fmt.Errorf("closure approval for instance %q revision: %w", instanceID, err)
		}
		if matched != 1 {
			return nil, fmt.Errorf("closure approval for instance %q revision: %w", instanceID, errRowInconsistent)
		}
	default:
		return nil, fmt.Errorf("closure approval for instance %q action %q: %w", instanceID, action, errRowInconsistent)
	}
	item, err := tx.GetAttentionItem(ctx, command.ItemID)
	if err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w", instanceID, err)
	}
	if item.PRHeadSHA != merge.CandidateHeadSHA {
		return nil, fmt.Errorf("closure approval for instance %q: candidate head differs from item head: %w",
			instanceID, errRowInconsistent)
	}
	approval := domain.ClosureApproval{
		ProposalDigest:      approved,
		PublicationIdentity: merge.PublicationIdentity,
		CandidateHeadSHA:    merge.CandidateHeadSHA,
		BaseRef:             merge.BaseRef,
		BaseSHA:             merge.BaseSHA,
		Actor:               domain.ClosureApprovalActorHuman,
	}
	if err := approval.Validate(); err != nil {
		return nil, fmt.Errorf("closure approval for instance %q: %w: %w", instanceID, errRowInconsistent, err)
	}
	return &approval, nil
}

func (tx *ReadTx) OpenEffectItemForInstance(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (domain.AttentionItem, *domain.ProspectiveMerge, bool, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT item_id FROM effect_proposal_items WHERE instance_id = ?`, instanceID)
	if err != nil {
		return domain.AttentionItem{}, nil, false, fmt.Errorf("open effect item for instance %q: %w", instanceID, err)
	}
	var itemIDs []domain.ItemID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return domain.AttentionItem{}, nil, false, err
		}
		itemIDs = append(itemIDs, domain.ItemID(id))
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return domain.AttentionItem{}, nil, false, err
	}
	if err := rows.Close(); err != nil {
		return domain.AttentionItem{}, nil, false, err
	}
	var open domain.AttentionItem
	found := false
	for _, id := range itemIDs {
		item, err := tx.GetAttentionItem(ctx, id)
		if err != nil {
			return domain.AttentionItem{}, nil, false, err
		}
		if item.Type != domain.AttentionEffectProposal || item.Status != domain.StatusOpen {
			continue
		}
		if found {
			return domain.AttentionItem{}, nil, false,
				fmt.Errorf("open effect item for instance %q: %w", instanceID, errRowInconsistent)
		}
		open = item
		found = true
	}
	if !found {
		return domain.AttentionItem{}, nil, false, nil
	}
	_, _, merge, err := tx.proposalItemBinding(ctx, open.ID)
	if err != nil {
		return domain.AttentionItem{}, nil, false, err
	}
	return open, merge, true, nil
}

func (tx *ReadTx) DecidedEffectItemForInstance(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (domain.AttentionItem, bool, error) {
	var commandID string
	err := tx.tx.QueryRowContext(ctx,
		`SELECT command_id FROM effect_proposal_decisions WHERE instance_id = ?`, instanceID).Scan(&commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AttentionItem{}, false, nil
	}
	if err != nil {
		return domain.AttentionItem{}, false, fmt.Errorf("decided effect item for instance %q: %w", instanceID, err)
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return domain.AttentionItem{}, false, fmt.Errorf("decided effect item for instance %q: %w", instanceID, err)
	}
	boundInstance, _, _, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return domain.AttentionItem{}, false, fmt.Errorf("decided effect item for instance %q: %w", instanceID, err)
	}
	if boundInstance != instanceID {
		return domain.AttentionItem{}, false,
			fmt.Errorf("decided effect item for instance %q: %w", instanceID, errRowInconsistent)
	}
	item, err := tx.GetAttentionItem(ctx, command.ItemID)
	if err != nil {
		return domain.AttentionItem{}, false, fmt.Errorf("decided effect item for instance %q: %w", instanceID, err)
	}
	return item, true, nil
}

type ProposalDecision struct {
	CommandID      string
	Action         domain.Action
	SelectedDigest *domain.Digest
	DecidedAt      time.Time
}

func (tx *ReadTx) ProposalDecisionForInstance(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (*ProposalDecision, error) {
	var commandID, action, decidedAt string
	var selected sql.NullString
	err := tx.tx.QueryRowContext(ctx, `SELECT command_id, action, selected_digest, decided_at
		FROM effect_proposal_decisions WHERE instance_id = ?`, instanceID).Scan(&commandID, &action, &selected, &decidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("proposal decision for instance %q: %w", instanceID, err)
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return nil, fmt.Errorf("proposal decision for instance %q: %w", instanceID, err)
	}
	boundInstance, boundDigest, _, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return nil, fmt.Errorf("proposal decision for instance %q: %w", instanceID, err)
	}
	at, err := parseTime(decidedAt)
	if err != nil || boundInstance != instanceID || string(command.Action) != action {
		return nil, fmt.Errorf("proposal decision for instance %q: %w", instanceID, errRowInconsistent)
	}
	decision := &ProposalDecision{CommandID: commandID, Action: command.Action, DecidedAt: at}
	if selected.Valid {
		digest := domain.Digest(selected.String)
		decision.SelectedDigest = &digest
	}
	err = tx.checkDecisionSelection(ctx, instanceID, commandID, command.Action, decision.SelectedDigest, boundDigest)
	if errors.Is(err, domain.ErrTransitionCommandMismatch) {
		return nil, fmt.Errorf("proposal decision for instance %q: %w", instanceID, errRowInconsistent)
	}
	if err != nil {
		return nil, fmt.Errorf("proposal decision for instance %q: %w", instanceID, err)
	}
	return decision, nil
}

func (tx *ReadTx) ProposalItemIDsForSubject(
	ctx context.Context,
	handle domain.OpaqueSubjectHandle,
	kind domain.EffectKind,
) ([]domain.ItemID, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT p.item_id FROM effect_proposal_items p
JOIN effect_proposal_instances i ON i.instance_id = p.instance_id
WHERE i.subject_handle = ? AND i.effect_kind = ?
ORDER BY p.item_id`, handle, kind)
	if err != nil {
		return nil, fmt.Errorf("proposal items for subject %q: %w", handle, err)
	}
	defer func() { _ = rows.Close() }()
	ids := []domain.ItemID{}
	for rows.Next() {
		var id domain.ItemID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("proposal items for subject %q: %w", handle, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("proposal items for subject %q: %w", handle, err)
	}
	return ids, nil
}

func (tx *ReadTx) ListOpenClosureProposalSubjects(ctx context.Context) ([]domain.OpaqueSubjectHandle, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT DISTINCT i.subject_handle FROM effect_proposal_instances i
JOIN effect_proposal_items p ON p.instance_id = i.instance_id
JOIN attention_items a ON a.id = p.item_id
WHERE i.effect_kind = ? AND a.status = 'open'
ORDER BY i.subject_handle`, domain.EffectSourceIssueClosure)
	if err != nil {
		return nil, fmt.Errorf("list open closure proposal subjects: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var handles []domain.OpaqueSubjectHandle
	for rows.Next() {
		var handle domain.OpaqueSubjectHandle
		if err := rows.Scan(&handle); err != nil {
			return nil, fmt.Errorf("list open closure proposal subjects: %w", err)
		}
		handles = append(handles, handle)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open closure proposal subjects: %w", err)
	}
	return handles, nil
}

func (tx *WriteTx) RetireOpenClosureProposals(
	ctx context.Context,
	runID domain.RunID,
	reason string,
	now time.Time,
) ([]domain.ItemID, error) {
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(runID))
	rows, err := tx.tx.QueryContext(ctx, `SELECT instance_id FROM effect_proposal_instances
		WHERE subject_handle = ? AND effect_kind = ? ORDER BY instance_id`,
		handle, domain.EffectSourceIssueClosure)
	if err != nil {
		return nil, fmt.Errorf("retire closure proposals for run %q: %w", runID, err)
	}
	var instanceIDs []domain.ProposalInstanceID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		instanceIDs = append(instanceIDs, domain.ProposalInstanceID(id))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("retire closure proposals for run %q: %w", runID, err)
	}
	var retired []domain.ItemID
	for _, instanceID := range instanceIDs {
		item, _, found, err := tx.OpenEffectItemForInstance(ctx, instanceID)
		if err != nil {
			return nil, fmt.Errorf("retire closure proposals for run %q: %w", runID, err)
		}
		if !found {
			continue
		}
		at := now.UTC()
		if item.CreatedAt != nil && item.CreatedAt.After(at) {
			at = *item.CreatedAt
		}
		superseded, err := item.ConcludeByDaemon(domain.ConcludedBySupersession, at, reason, nil)
		if err != nil {
			return nil, fmt.Errorf("retire closure proposal item %q: %w", item.ID, err)
		}
		superseded.ItemVersion = item.ItemVersion + 1
		if err := tx.PutAttentionItem(ctx, superseded); err != nil {
			return nil, fmt.Errorf("retire closure proposal item %q: %w", item.ID, err)
		}
		retired = append(retired, item.ID)
	}
	return retired, nil
}

func (tx *WriteTx) RecordProposalSnooze(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	commandID string,
	until, createdAt time.Time,
) error {
	if commandID == "" || !until.After(createdAt) || until.Location() != time.UTC || createdAt.Location() != time.UTC {
		return fmt.Errorf("record proposal snooze: invalid timing")
	}
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return fmt.Errorf("record proposal snooze command %q: %w", commandID, err)
	}
	boundInstance, boundDigest, _, err := tx.proposalItemBinding(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("record proposal snooze command %q: %w", commandID, err)
	}
	item, err := tx.GetAttentionItem(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("record proposal snooze command %q item: %w", commandID, err)
	}
	if command.Action != domain.ActionSnooze || boundInstance != instanceID ||
		item.Status != domain.StatusOpen || !command.BindsSameAs(item) ||
		len(command.ArtifactDigests) != 1 || command.ArtifactDigests[0] != boundDigest {
		return fmt.Errorf("record proposal snooze command %q: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	if command.Message != formatTime(until) {
		return fmt.Errorf("record proposal snooze command %q timing: %w", commandID, domain.ErrTransitionCommandMismatch)
	}
	snoozes, err := tx.proposalSnoozes(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("record proposal snooze %q prior: %w", instanceID, err)
	}
	if len(snoozes) > 0 && snoozes[len(snoozes)-1].releasedAt == nil {
		return fmt.Errorf("record proposal snooze %q: %w", instanceID, ErrImmutableConflict)
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO effect_proposal_snoozes
		(command_id, instance_id, snooze_until, created_at, released_at) VALUES (?, ?, ?, ?, NULL)`,
		commandID, instanceID, formatTime(until), formatTime(createdAt))
	if err != nil {
		return fmt.Errorf("record proposal snooze %q: %w", instanceID, err)
	}
	return nil
}

type proposalSnooze struct {
	command    domain.Command
	instanceID domain.ProposalInstanceID
	until      time.Time
	createdAt  time.Time
	releasedAt *time.Time
}

func (tx *ReadTx) proposalSnoozes(ctx context.Context, itemID domain.ItemID) ([]proposalSnooze, error) {
	instanceID, _, _, err := tx.proposalItemBinding(ctx, itemID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT command_id, instance_id, snooze_until, created_at, released_at
		FROM effect_proposal_snoozes WHERE instance_id = ? ORDER BY rowid`, instanceID)
	if err != nil {
		return nil, fmt.Errorf("proposal snoozes for item %q: %w", itemID, err)
	}
	defer func() { _ = rows.Close() }()
	var snoozes []proposalSnooze
	for rows.Next() {
		var commandID, storedInstance, untilValue, createdValue string
		var releasedValue sql.NullString
		if err := rows.Scan(&commandID, &storedInstance, &untilValue, &createdValue, &releasedValue); err != nil {
			return nil, fmt.Errorf("proposal snooze for item %q: %w", itemID, err)
		}
		until, err := parseTime(untilValue)
		if err != nil || formatTime(until) != untilValue {
			return nil, fmt.Errorf("proposal snooze for item %q until: %w", itemID, errRowInconsistent)
		}
		createdAt, err := parseTime(createdValue)
		if err != nil || formatTime(createdAt) != createdValue || !until.After(createdAt) {
			return nil, fmt.Errorf("proposal snooze for item %q timing: %w", itemID, errRowInconsistent)
		}
		var releasedAt *time.Time
		if releasedValue.Valid {
			parsed, err := parseTime(releasedValue.String)
			if err != nil || formatTime(parsed) != releasedValue.String || parsed.Before(until) {
				return nil, fmt.Errorf("proposal snooze for item %q release: %w", itemID, errRowInconsistent)
			}
			releasedAt = &parsed
		}
		command, err := tx.GetCommand(ctx, commandID)
		if err != nil {
			return nil, fmt.Errorf("proposal snooze for item %q command %q: %w", itemID, commandID, err)
		}
		boundInstance, boundDigest, _, err := tx.proposalItemBinding(ctx, command.ItemID)
		if err != nil {
			return nil, fmt.Errorf("proposal snooze for item %q command %q: %w", itemID, commandID, err)
		}
		commandItem, err := tx.GetAttentionItem(ctx, command.ItemID)
		if err != nil {
			return nil, fmt.Errorf("proposal snooze for item %q command %q item: %w", itemID, commandID, err)
		}
		minimumVersion := command.ItemVersion + 1
		validPhase := commandItem.Status == domain.StatusOpen
		if releasedAt != nil {
			minimumVersion++
			validPhase = true
		}
		if command.Action != domain.ActionSnooze || command.CommandID != commandID ||
			storedInstance != string(instanceID) || boundInstance != instanceID ||
			len(command.ArtifactDigests) != 1 || command.ArtifactDigests[0] != boundDigest ||
			command.PRHeadSHA != commandItem.PRHeadSHA ||
			!slices.Equal(command.ArtifactDigests, commandItem.ArtifactDigests) ||
			commandItem.ItemVersion < minimumVersion || !validPhase ||
			command.Message != untilValue || (len(snoozes) > 0 && createdAt.Before(snoozes[len(snoozes)-1].until)) {
			return nil, fmt.Errorf("proposal snooze for item %q command %q: %w", itemID, commandID, errRowInconsistent)
		}
		snoozes = append(snoozes, proposalSnooze{
			command: command, instanceID: instanceID, until: until,
			createdAt: createdAt, releasedAt: releasedAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("proposal snoozes for item %q: %w", itemID, err)
	}
	return snoozes, nil
}

func (tx *ReadTx) ProposalSnoozeUntil(ctx context.Context, itemID domain.ItemID) (*time.Time, error) {
	snoozes, err := tx.proposalSnoozes(ctx, itemID)
	if err != nil || len(snoozes) == 0 {
		return nil, err
	}
	return &snoozes[len(snoozes)-1].until, nil
}

func (tx *ReadTx) ProposalSnoozed(
	ctx context.Context,
	itemID domain.ItemID,
	now time.Time,
) (bool, error) {
	snoozes, err := tx.proposalSnoozes(ctx, itemID)
	if err != nil || len(snoozes) == 0 {
		return false, err
	}
	latest := snoozes[len(snoozes)-1]
	return now.Before(latest.until), nil
}

func (tx *ReadTx) ProposalSnoozeReleasePending(ctx context.Context, now time.Time) (bool, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT c.item_id FROM effect_proposal_snoozes s
		JOIN commands c ON c.command_id = s.command_id
		WHERE s.rowid = (
			SELECT MAX(latest.rowid) FROM effect_proposal_snoozes latest WHERE latest.instance_id = s.instance_id)
		ORDER BY c.item_id`)
	if err != nil {
		return false, err
	}
	var itemIDs []domain.ItemID
	for rows.Next() {
		var itemID string
		if err := rows.Scan(&itemID); err != nil {
			_ = rows.Close()
			return false, err
		}
		itemIDs = append(itemIDs, domain.ItemID(itemID))
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	for _, itemID := range itemIDs {
		snoozes, err := tx.proposalSnoozes(ctx, itemID)
		if err != nil {
			return false, err
		}
		latest := snoozes[len(snoozes)-1]
		if latest.releasedAt != nil && latest.releasedAt.After(now) {
			return false, fmt.Errorf("proposal snooze for item %q future release: %w", itemID, errRowInconsistent)
		}
		if latest.releasedAt == nil && !now.Before(latest.until) {
			return true, nil
		}
	}
	return false, nil
}

func (tx *WriteTx) ReleaseExpiredProposalSnoozes(ctx context.Context, now time.Time) (bool, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT c.item_id FROM effect_proposal_snoozes s
		JOIN commands c ON c.command_id = s.command_id
		WHERE s.rowid = (
			SELECT MAX(latest.rowid) FROM effect_proposal_snoozes latest WHERE latest.instance_id = s.instance_id)
		ORDER BY c.item_id`)
	if err != nil {
		return false, err
	}
	var itemIDs []domain.ItemID
	for rows.Next() {
		var itemID string
		if err := rows.Scan(&itemID); err != nil {
			_ = rows.Close()
			return false, err
		}
		itemIDs = append(itemIDs, domain.ItemID(itemID))
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	released := false
	for _, itemID := range itemIDs {
		snoozes, err := tx.proposalSnoozes(ctx, itemID)
		if err != nil {
			return false, err
		}
		latest := snoozes[len(snoozes)-1]
		if latest.releasedAt != nil && latest.releasedAt.After(now) {
			return false, fmt.Errorf("proposal snooze for item %q future release: %w", itemID, errRowInconsistent)
		}
		if latest.releasedAt != nil || now.Before(latest.until) {
			continue
		}
		item, err := tx.GetAttentionItem(ctx, latest.command.ItemID)
		if err != nil {
			return false, err
		}
		if item.Status == domain.StatusOpen {
			if item.ItemVersion < latest.command.ItemVersion+1 {
				return false, fmt.Errorf("release proposal snooze for item %q version: %w", item.ID, errRowInconsistent)
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return false, err
			}
		}
		result, err := tx.tx.ExecContext(ctx, `UPDATE effect_proposal_snoozes SET released_at = ?
			WHERE command_id = ? AND released_at IS NULL`, formatTime(now), latest.command.CommandID)
		if err != nil {
			return false, err
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			return false, fmt.Errorf("release proposal snooze for item %q: %w", item.ID, errRowInconsistent)
		}
		released = true
	}
	return released, nil
}

func (tx *ReadTx) ListProposalBatch(
	ctx context.Context,
	batchID domain.ProposalBatchID,
) ([]domain.ProposalInstance, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT instance_id, admission_key,
		proposal_batch_id, effect_kind, content_digest, resolved_policy_run_id, resolved_policy_digest,
		subject_handle, created_at, body FROM effect_proposal_instances
		WHERE proposal_batch_id = ? ORDER BY instance_id`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list proposal batch %q: %w", batchID, err)
	}
	defer func() { _ = rows.Close() }()
	var instances []domain.ProposalInstance
	for rows.Next() {
		instance, _, err := scanProposalInstance(rows)
		if err != nil {
			return nil, fmt.Errorf("list proposal batch %q: %w", batchID, err)
		}
		if _, err := tx.gateProposalSubject(ctx, instance.Proposal); err != nil {
			return nil, fmt.Errorf("list proposal batch %q gate: %w", batchID, err)
		}
		instances = append(instances, instance)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list proposal batch %q: %w", batchID, err)
	}
	return slices.Clone(instances), nil
}

func (tx *ReadTx) ListProposalEvidence(ctx context.Context) ([]domain.ProposalInstance, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT instance_id, admission_key,
		proposal_batch_id, effect_kind, content_digest, resolved_policy_run_id, resolved_policy_digest,
		subject_handle, created_at, body FROM effect_proposal_instances ORDER BY instance_id`)
	if err != nil {
		return nil, fmt.Errorf("list proposal evidence: %w", err)
	}
	var instances []domain.ProposalInstance
	for rows.Next() {
		instance, _, err := scanProposalInstance(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list proposal evidence: %w", err)
		}
		instances = append(instances, instance)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list proposal evidence: %w", err)
	}
	byID := make(map[domain.ProposalInstanceID]domain.ProposalInstance, len(instances))
	for _, instance := range instances {
		if _, err := tx.gateProposalSubject(ctx, instance.Proposal); err != nil {
			return nil, fmt.Errorf("list proposal evidence %q gate: %w", instance.ID, err)
		}
		byID[instance.ID] = instance
	}

	type revisionKey struct {
		instanceID domain.ProposalInstanceID
		digest     domain.Digest
	}
	revisionRows, err := tx.tx.QueryContext(ctx, `SELECT instance_id, content_digest
		FROM effect_proposal_revisions ORDER BY instance_id, content_digest`)
	if err != nil {
		return nil, fmt.Errorf("list proposal evidence revisions: %w", err)
	}
	var revisionKeys []revisionKey
	for revisionRows.Next() {
		var key revisionKey
		if err := revisionRows.Scan(&key.instanceID, &key.digest); err != nil {
			_ = revisionRows.Close()
			return nil, fmt.Errorf("list proposal evidence revisions: %w", err)
		}
		revisionKeys = append(revisionKeys, key)
	}
	if err := errors.Join(revisionRows.Err(), revisionRows.Close()); err != nil {
		return nil, fmt.Errorf("list proposal evidence revisions: %w", err)
	}
	evidence := slices.Clone(instances)
	for _, key := range revisionKeys {
		instance, ok := byID[key.instanceID]
		if !ok {
			return nil, fmt.Errorf("list proposal evidence revision %q/%q: %w", key.instanceID, key.digest, errRowInconsistent)
		}
		proposal, _, err := tx.authenticatedProposalRevision(ctx, instance, key.digest)
		if err != nil {
			return nil, fmt.Errorf("list proposal evidence revision %q/%q: %w", key.instanceID, key.digest, err)
		}
		if _, err := tx.gateProposalSubject(ctx, proposal); err != nil {
			return nil, fmt.Errorf("list proposal evidence revision %q/%q gate: %w", key.instanceID, key.digest, err)
		}
		instance.Proposal = proposal
		evidence = append(evidence, instance)
	}
	return evidence, nil
}

func marshalProposalInstance(instance domain.ProposalInstance) ([]byte, error) {
	return json.Marshal(instance)
}
