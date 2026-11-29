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

// gateAdmissionSource ties the upkeep_refusal source to the adoption card a
// refusal raises: that source admits only an adoption card, keyed by the
// refusal the card answers, and an adoption card is admitted under no other
// source, so one refusal admits at most one card.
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

// AllocateProposalInstance atomically chooses the daemon-generated effect
// identity under the typed occurrence key. A retry returns the surviving row;
// changed content under one occurrence key is an immutable conflict.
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
	// An adoption card has no run, so no run workflow fences it.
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

// gateEffectProposalArtifact prevents the registry's compiled metadata recipe
// from becoming generic publish authority. A carrier using that recipe must
// reproduce exactly what EvidenceArtifact derives from a durable instance or
// revision; every other artifact continues through the ordinary recipe gate.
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
		// NULL for a kind that binds no resolved policy.
		policyRunID, policyDigest sql.NullString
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

// ProposalSubjectHandle returns the opaque subject handle for any registry
// kind: the work unit for a run-bound kind, and the project for an adoption
// card. The switch dispatches behaviour and so omits default; the trailing
// return guards an unregistered kind.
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
		// An adoption card is about a project's image policy, not a work unit.
		if proposal.AdoptionProposal == nil {
			return "", domain.ErrEffectProposalInconsistent
		}
		return domain.OpaqueSubjectHandle(proposal.AdoptionProposal.ProjectID), nil
	}
	return "", domain.ErrInvalidEffectKind
}

// GetProposalInstance reconstructs one instance and re-runs the registry gate
// against the policy independently resolved from its opaque work-unit handle.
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

// BindProposalItem writes the immutable anchor from an attention item to its
// proposal instance and rendered digest. A task_proposal item carries no
// prospective merge (merge must be nil). An effect_proposal item's merge
// follows its instance's effect kind, read from the durable row: a closure
// requires one, and its candidate head must equal the item's PRHeadSHA so the
// approval binding and the command binding check judge the same head; a
// follow-up filing files an issue and merges nothing, so it carries none. The
// bind is idempotent: a repeat with the same instance, digest, and merge is a
// no-op, and any divergence is an immutable conflict.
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
			// A policy-approved filing carries no card; refuse binding one so
			// a card cannot open beside a policy approval.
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

// gateEffectProposalItemMerge checks an effect_proposal item's prospective
// merge against its instance's effect kind. The switch dispatches behaviour
// and so omits default, forcing a new registry member to say whether its card
// binds a merge; the trailing return guards an unregistered kind.
func gateEffectProposalItemMerge(
	kind domain.EffectKind, item domain.AttentionItem, merge *domain.ProspectiveMerge,
) error {
	switch kind {
	case domain.EffectTaskProposal:
		// A task proposal is decided on its own task_proposal item.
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
		// An adoption card is decided before any pull request exists.
		if merge != nil {
			return fmt.Errorf("image policy adoption carries a merge: %w", errRowInconsistent)
		}
		return nil
	}
	return domain.ErrInvalidEffectKind
}

// sameProspectiveMerge reports whether two optional merges are equal, treating
// two absent merges as equal (both task proposals).
func sameProspectiveMerge(a, b *domain.ProspectiveMerge) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// ProposalForItem returns the instance and exact rendered proposal revision,
// re-gated against the declaration and policy resolved from its opaque handle.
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

// ProposalTask returns the task a task_proposal card would start: the task
// of the run its work-unit subject declares. Label intake creates that task
// before it admits the card, so a start decision adds to an existing task.
// The proposal decision writer and the task-line anchor both resolve the
// task here, so the two cannot disagree on which task a start names.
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

// ProposalForItemWithRevisionContext returns the authenticated rendered
// proposal plus the exact digest it supersedes. The extra context is a read
// projection for operator review; it is reconstructed from the append-only
// revision row and its durable start_with_changes command, never trusted from
// the attention item or a client.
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

// authenticatedProposalRevision reconstructs one revision through the full
// append-only authority chain: row body, superseded digest, authoring command,
// original item binding, opaque subject, current policy, and command-authored
// bounded delta. Carrier and facts reads share this path so neither can treat
// a self-consistent revision body as its own authority.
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
	// The authoring item is historical authentication input, not evidence to
	// present as currently trusted. Re-entering its evidence gate here would
	// recurse if corruption rebound that item to this revision carrier.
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
	// Rebuild the expected revised proposal from the command-authored bounded
	// delta and current durable inputs, then require the stored revision body to
	// reproduce it exactly. A closure revision's rebuild draws its target,
	// provenance, and origin from the daemon's current closable-source
	// determination, so a decoded resolves flag is the only client-authored bit.
	expected, err := tx.expectedRevision(ctx, prior, declaration, policy, command.Message)
	if err != nil || expected.Digest != proposal.Digest {
		return domain.EffectProposal{}, domain.EffectProposal{}, errRowInconsistent
	}
	return proposal, prior, nil
}

// expectedRevision recomputes the revised proposal one revise command should
// produce, from the command's canonical bounded delta and current durable
// state. The switch dispatches on the prior kind and so omits default; the
// trailing return guards an unregistered kind.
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
		// A filing has no parameter an operator may change, so no command
		// authors a revision of one and a stored revision row is not authority.
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	case domain.EffectIssueComment:
		// A comment has no parameter an operator may change either.
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	case domain.EffectImagePolicyAdoption:
		// No revise command is defined for an adoption card.
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	}
	return domain.EffectProposal{}, domain.ErrInvalidEffectKind
}

// ReviseClosureProposal rebuilds the revised source-issue-closure proposal a
// approve_with_changes command produces, from the prior proposal and the
// command's canonical {resolves} delta, drawing target, provenance, and origin
// from the daemon's current closable-source determination. It is the closure
// counterpart of the task path's inline revise construction; the caller checks
// that the digest actually changed (an unchanged resolves is rejected there).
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

// ProspectiveMergeForItem returns the stored prospective merge of an effect
// proposal (closure) item, or nil for a task-proposal item. It fails closed on
// a partial merge (via proposalItemBinding).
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

// decodeCanonicalRevision strictly decodes a revise command's message into the
// kind's bounded delta and rejects any message that is not the delta's exact
// canonical JSON, so a self-consistent but non-canonical body is not authority.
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

// scanProspectiveMerge reconstructs the closure item's prospective merge from
// its four nullable columns. All four are set together for a closure item and
// all null for a task-proposal item; a partially populated row is a corrupt
// binding and fails closed. The reconstructed merge is validated so a blank
// column that slipped past the CHECK cannot become a trusted binding value.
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

// ResolveProposalSubject resolves an opaque handle through the daemon-owned
// work-unit registry. Policy comes from the resolved declaration rather than
// the proposal's claimed run binding, so decision-time re-gating is not
// tautological.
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

// proposalSubject is what gateProposalSubject resolved a proposal's opaque
// handle to: the project the proposal belongs to and, for a run-bound kind,
// its work unit. An adoption card has no run, so its declaration is nil.
type proposalSubject struct {
	projectID   domain.ProjectID
	declaration *domain.WorkUnitDeclaration
}

func workUnitSubject(declaration domain.WorkUnitDeclaration) proposalSubject {
	return proposalSubject{projectID: declaration.ProjectID, declaration: &declaration}
}

// gateProposalSubject is the single store boundary for a proposal's opaque
// handle: resolve the durable subject (and, for a run-bound kind, its current
// policy) independently, then run each kind's gate against state the store
// derives from current rows, never from the proposal body. The switch
// dispatches behaviour and so omits default; the trailing return guards an
// unregistered kind.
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
		// Gated above: the card's handle names a project, not a work unit.
		return proposalSubject{}, domain.ErrEffectProposalInconsistent
	}
	return proposalSubject{}, domain.ErrInvalidEffectKind
}

// gateImagePolicyAdoptionCard re-gates an adoption card against the project
// it names and the refusal record it answers, read from current rows. A
// missing project or refusal refuses the card.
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

// followUpFilingTarget derives, from current durable rows, where a work
// unit's follow-up issues are filed and what they carry: the project's own
// repository, and the labels and milestone of the run's resolved policy. The
// derived target, not the decoded proposal body, is the authority the filing
// gate re-checks against, and the run-to-project join is verified so a
// tampered declaration cannot redirect a filing to another project's
// repository.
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

// subjectProject reads the project a work unit's run belongs to, verifying
// the run-to-project join so a tampered declaration cannot name another
// project.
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

// gateIssueComment re-gates a comment proposal against current rows on every
// admission and reconstruction: the repository is the subject's project's,
// the source's duplicate search record is re-read by its key, must belong to
// the subject's run, and must be the record the source's digest names and
// answer a duplicate that is the proposal's issue (domain.GateIssueComment);
// the finding must still have the adjudication link that search was made
// for (gateFollowUpFilingSource); and the body passes its recorded ruleset
// again. Every row read here is append-only, so a proposal that passed once
// keeps passing on reads; whether the source still backs the comment is
// gateIssueCommentSourceCurrent, run at admission and approval.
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

// issueCommentSearch re-reads the duplicate search a comment's source names
// and checks it belongs to the subject's run. A missing record refuses.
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

// issueCommentFilingSource is the filing-shaped view of the finding a comment
// answers: the duplicate search was made for a deferred or separate-work
// finding, and the record carries which.
func issueCommentFilingSource(search domain.DuplicateSearch) domain.FollowUpFilingSource {
	return domain.FollowUpFilingSource{
		FindingID: search.FindingID, AdjudicationDigest: search.AdjudicationDigest, Kind: search.Kind,
	}
}

// gateIssueCommentSourceCurrent refuses a comment whose finding no longer
// concludes the way its search was made for: a deferred disposition that is
// no longer effective, or a separate-work verdict whose adjudication was
// revised. It runs where a comment gains authority, at admission and at
// approval, never on a read. It assumes gateIssueComment already passed.
func (tx *ReadTx) gateIssueCommentSourceCurrent(
	ctx context.Context, declaration domain.WorkUnitDeclaration, source domain.IssueCommentSource,
) error {
	search, err := tx.issueCommentSearch(ctx, declaration, source)
	if err != nil {
		return err
	}
	return tx.gateFollowUpFilingSourceBacked(ctx, declaration, issueCommentFilingSource(search))
}

// gateFollowUpFilingSource re-reads a filing proposal's source link from
// durable rows on every admission and reconstruction. The named adjudication
// artifact must exist, belong to the subject's run, and route the finding the
// way the source kind says: defer for a deferred disposition,
// park_separate_work for a separate-work verdict. A deferred source must also
// have its disposition row, recorded as deferred under that artifact; a
// separate-work verdict writes no disposition, so its entry is the whole
// link. Every mismatch fails closed.
//
// The stored finding row, never the proposal, says which disposition record
// a deferred source re-checks: an external finding's outcome is an
// ExternalFindingDisposition (issue #1787), any other finding's is a review
// disposition. An external finding the source's cycle does not admit is
// refused by the entry check, because reading the adjudication re-proves that
// its cycle admits every external finding it names, and reading the external
// dispositions re-proves the same for each of their rows.
//
// Every row read here is append-only, so a proposal that passed once keeps
// passing: this gate runs inside every attention-item reconstruction, and a
// check on state that ordinary work moves would turn a fixed finding into an
// unreadable inbox. External admission keeps that true: it reads the trust
// profile the cycle's sealed authority names, not the active one. Whether the
// source still backs the filing is the separate question
// gateFollowUpFilingSourceCurrent answers.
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

// gateFollowUpFilingSourceCurrent refuses a filing whose source no longer
// backs it. A deferred disposition must still be the finding's effective one,
// so a finding a later round fixed or re-routed is not filed. No disposition
// row pins which revision carried a separate-work verdict, so its artifact
// must still be its round's head: a later revision is the amended
// adjudication, and a verdict it replaced backs nothing.
//
// An external finding's deferred source is current while that deferred row
// is the finding's latest external disposition. External dispositions have
// no drift reversals, so the latest row is the effective one.
//
// The source must also have been searched for a duplicate, and the search
// must have answered "new" (gateFollowUpFilingSearched).
//
// It runs where a filing gains authority, at admission and at approval, and
// never on a read: the state it checks moves with ordinary review work. It
// assumes gateFollowUpFilingSource already passed for the same source.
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

// gateFollowUpFilingSearched refuses a filing whose finding has no duplicate
// search under the source's adjudication, or whose search named an open issue
// that already tracks it (plan §7 Finding Adjudication). The daemon never
// files without having searched, and a duplicate is answered with a comment
// on that issue, never a new one. The record is re-read, which re-runs its
// handle rule and binding, so a stored answer outside its own candidates
// refuses here too.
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

// gateFollowUpFilingSourceBacked is the backing half of
// gateFollowUpFilingSourceCurrent: the source still concludes the finding.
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
	// Every recorded round counts: the effective disposition is the finding's
	// latest, with drift reversals applied.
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

// gateExternalFollowUpFilingSourceCurrent is gateFollowUpFilingSourceCurrent
// for a deferred source on an external finding: the finding's external
// disposition with the highest round must be deferred under the source's
// adjudication.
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

// followUpSourceIsExternal reads, from the stored finding row, whether a
// source names a finding from outside Freeside. A source naming no stored
// finding is a mismatch.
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

// followUpSourceRoute maps a source kind to the adjudication route that
// produces it (plan §7 routing table). The switch dispatches behaviour and so
// omits default; the trailing return guards an unregistered kind.
func followUpSourceRoute(kind domain.FollowUpSourceKind) (domain.AdjudicationRoute, error) {
	switch kind {
	case domain.FollowUpSourceDeferredDisposition:
		return domain.RouteDefer, nil
	case domain.FollowUpSourceSeparateWorkVerdict:
		return domain.RouteParkSeparateWork, nil
	}
	return "", domain.ErrEffectProposalInconsistent
}

// screenFollowUpFilingText screens the stored title and body again under the
// ruleset each records. The proposal's own verdict is a claim domain cannot
// check (the screen imports the github/1 rules, which domain cannot), so a
// row marked passed whose text fails, or whose ruleset the registry no longer
// holds, is refused here on every admission and reconstruction. The wrapped
// screen error names the failing check, never the text.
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

// closableSource derives, from current durable rows, whether the work unit
// behind a declaration has a closable source, which issue it is, and the
// provenance it earns. A daemon-bound issue subject is the verified target;
// any other task source leaves only a same-repository recommended target whose
// exact issue number the client chose and the daemon cannot re-derive (#1417).
// The derived fact, not the decoded proposal body, is the sole authority the
// closure gate re-checks against, and every cross-row identity is verified so
// a tampered join cannot redirect the target.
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
		// A daemon-bound issue subject is verified only when it names the
		// project's own repository. Label intake binds occurrences in that
		// repository, so a verified target is always same-repository, and a
		// cross-repository source yields no proposal (plan §5.13). Re-anchor the
		// verified target to project.RepositoryID here, alongside the run and
		// task ProjectID joins above, so a tampered task-source row cannot label
		// a foreign-repository close as verified and mislead an approver. The id
		// alone decides (#1537): a subject bound before a rename keeps the old
		// name, and the target reports the project's current one.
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

// PutProposalRevision records a command-authored revision under the same
// effect identity. The command and prior item must already be persisted in the
// enclosing decision transaction.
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
	// A revision keeps the effect kind; the authoring action is the kind's
	// revise action (start_with_changes for a task, approve_with_changes for a
	// closure).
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
	// gateProposalSubject re-derives the declaration and current policy and runs
	// the kind's full gate against live rows (task scope + effect gate, or the
	// closable-source re-gate for a closure), so the revised body is never its
	// own authority.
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

// proposalInstanceKind reads the effect kind of a stored instance. It is the
// authority for the action-family gate, taken from the durable row rather than
// any decoded proposal body.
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

// gateDecisionActionKind rejects a decision action that does not belong to the
// instance's effect kind. start and start_with_changes decide task proposals;
// approve decides a closure, a follow-up filing, an adoption card, or an
// issue comment; approve_with_changes decides a closure only, because none of
// the others has a parameter an operator may change; decline
// terminates any kind. This is a predicate over the proposal-decision
// subset of the Action union, so it uses default rather than exhaustive
// dispatch.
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

// revisionActionForKind returns the decision action that authors a revision for
// the given effect kind. The switch dispatches behaviour and so omits default,
// forcing a new registry member to declare its revise action, or, as a
// follow-up filing does, that it has none.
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

// RecordProposalDecision appends the terminal ledger row for one effect
// identity. selectedDigest is required for start, start_with_changes, approve,
// and approve_with_changes, and absent for decline.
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
	// The action family must match the effect kind: start/start_with_changes
	// decide a task proposal, approve/approve_with_changes an effect (closure)
	// proposal. Enforcing it here keeps a start from landing on a closure
	// instance (or an approve on a task instance) even if a caller mis-routes.
	if err := gateDecisionActionKind(action, kind); err != nil {
		return fmt.Errorf("record proposal decision command %q: %w", commandID, err)
	}
	if kind == domain.EffectFollowUpFiling {
		// The second-actor rule for a filing: a policy approval
		// (RecordPolicyFollowUpFilingApproval) is the other recorder, so no
		// decision, a decline included, lands beside one.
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
		// The second-actor rule for a comment: a policy approval
		// (RecordPolicyIssueCommentApproval) is the other recorder, so no
		// decision, a decline included, lands beside one.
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
	// The second-actor rule: a policy approval and a human decision are the two
	// recorders of one closure, and the per-project gate mode admits exactly one.
	// Refuse a human decision once a policy approval exists (RecordPolicyClosure-
	// Approval refuses the mirror), so the two never coexist on one instance.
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

// checkDecisionSelection checks what a decision selects against the item it
// decides: a "digest" decision (start/approve) binds the item's rendered
// digest; a "revision" decision (start_with_changes/approve_with_changes)
// binds a revision row authored by this command; decline binds none. The
// writer runs it before recording a decision and the decision read re-runs it
// on the recorded row; no writer changes an item's rendered digest, so a row
// that passed once passes again.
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

// gateFollowUpFilingApproval refuses an approval of a filing whose source
// stopped backing it after the card opened. Reads stay open for a stale
// filing so it can still be shown and declined; approval is where it would
// gain authority to file.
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

// gateIssueCommentApproval is gateFollowUpFilingApproval for a comment: an
// approval is refused when the comment's source stopped backing it after the
// card opened.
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

// policyApprovableClosureOrigin says which closure origins may carry a policy
// approval, for both the recorder and the reader. It switches with no default
// arm so the exhaustive linter makes a new origin decide here instead of being
// honored silently. A daemon_fallback closure gets the non-holding notice item,
// never a policy approval: its resolves flag is always false, so an approval
// would authorize no close, and admitting one would blur the two recorders.
func policyApprovableClosureOrigin(origin domain.ClosureFlagOrigin) bool {
	switch origin {
	case domain.ClosureFlagOriginProposeSite, domain.ClosureFlagOriginPolicyDefault:
		return true
	case domain.ClosureFlagOriginDaemonFallback:
		return false
	}
	return false
}

// RecordPolicyClosureApproval records the project policy actor's approval of a
// source-issue closure at publication, bound to the merge the daemon observes
// now. It is the policy counterpart of a human decision: there is no attention
// item and no command, so the approval is its own durable row. It re-gates
// before writing exactly as AllocateProposalInstance does (GetProposalInstance
// re-runs the closable-source gate against current rows), refuses a proposal
// that is not a closure or is a daemon_fallback one (propose_site and
// policy_default are admitted), and refuses the second actor when a human
// decision already exists. One row per instance, upserted, so a moved merge
// replaces the prior binding (which AuthorizesClose would reject anyway). The
// returned ClosureApproval carries the policy actor and the instance's current
// proposal digest.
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
	// GetProposalInstance re-runs the closed effect-registry gate against current
	// rows, so a source that is no longer closable admits no approval.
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

// countProposalDecisions counts the terminal decision rows for an instance, over
// every action. It is the second-actor guard for the policy-approval write and
// the human-versus-policy branch selector in ClosureApprovalForInstance.
func (tx *ReadTx) countProposalDecisions(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_decisions WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// countPolicyClosureApprovals counts the policy-approval rows for an instance
// (zero or one, by the primary key). It is the mirror second-actor guard for the
// human decision write and the branch selector in ClosureApprovalForInstance.
func (tx *ReadTx) countPolicyClosureApprovals(ctx context.Context, instanceID domain.ProposalInstanceID) (int, error) {
	var n int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM effect_proposal_policy_approvals WHERE instance_id = ?`, instanceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// ClosureApprovalForInstance rebuilds the source-issue-closure approval binding
// for an instance, from whichever recorder established it: a human decision on
// the effect_proposal item, or the project policy actor at publication. It first
// counts both recorders. Both present is a corrupt state (the gate mode is per
// project, and both writes refuse the other actor) and fails closed; neither is
// nil (the caller reads "no approval" as no close). A policy-only instance is
// rebuilt from the policy row, a human-only instance from the decision row.
// Every arm fails closed: a non-closure instance, a source no longer closable, a
// digest that does not match the instance's current proposal, an absent or
// partial merge, a candidate head that disagrees with the item's PRHeadSHA, an
// approved digest no authenticated proposal or revision backs, or a malformed
// ClosureApproval all yield an error. #1419 passes the result to
// ClosureApproval.AuthorizesClose with the merge it observes now.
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

// policyClosureApproval rebuilds a policy-actor approval from its durable row. It
// re-reads the instance through GetProposalInstance, so a source that is no
// longer closable fails closed on read too, and requires a propose_site or
// policy_default closure whose current proposal digest equals the row's (the
// write refuses daemon_fallback, so a fallback or a stale digest here is
// corruption; propose_site stays admitted for rows stored before the default
// policy stopped asking the site, #3023). The merge
// columns are validated through ClosureApproval.Validate, so a blank column that
// slipped a CHECK cannot become a trusted binding value.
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

// humanClosureApproval rebuilds the source-issue-closure approval binding an
// approve or approve_with_changes decision established, from the durable decision
// row, its authoring command, the decided item, and that item's stored
// prospective merge. It returns nil for a declined instance (a decline is a
// decision row with no approve action), the caller reading "no approval" as no
// close.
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
	// Re-gate the authoring command's action against the ledger row, exactly as
	// the write path (RecordProposalDecision) does. A durable row whose action
	// was corrupted to approve (from a decline, say) still names its original
	// command; without this check that decline command would pass the remaining
	// binding checks and mint a closure-authorizing approval.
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
	// Re-tie the approved digest to an authenticated proposal: an approve binds
	// the item's rendered digest; an approve_with_changes binds a revision row
	// this command authored. A tampered selected_digest fails here.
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

// OpenEffectItemForInstance returns the single open effect_proposal item bound
// to an instance and its stored merge, for OpenEffectProposalItem's idempotency
// and supersession. found is false when the instance has no open effect item.
// More than one open item for one instance is a corrupt state and fails closed,
// because OpenEffectProposalItem supersedes the prior item before opening a new
// one.
func (tx *ReadTx) OpenEffectItemForInstance(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
) (domain.AttentionItem, *domain.ProspectiveMerge, bool, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT item_id FROM effect_proposal_items WHERE instance_id = ?`, instanceID)
	if err != nil {
		return domain.AttentionItem{}, nil, false, fmt.Errorf("open effect item for instance %q: %w", instanceID, err)
	}
	// Collect the ids and close the cursor before loading each item: the store
	// runs on one connection, so a per-row GetAttentionItem while rows is open
	// would contend with the cursor.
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

// DecidedEffectItemForInstance returns the item a recorded decision on an
// instance was made against, for OpenEffectProposalItem's refusal to reopen a
// decided instance. found is false when the instance has no decision row. The
// effect_proposal_decisions row is the authority, never an item's status: the
// item is the one the deciding command names, which for approve_with_changes is
// the original card, not the replacement that carries the conclusion. A
// command whose item is not bound to the instance is a corrupt state and fails
// closed.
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

// ProposalDecision is an instance's ledger decision as an operator read shows
// it. It grants nothing: a closure's authority is ClosureApprovalForInstance.
type ProposalDecision struct {
	CommandID string
	Action    domain.Action
	// SelectedDigest is nil for a decline.
	SelectedDigest *domain.Digest
	DecidedAt      time.Time
}

// ProposalDecisionForInstance returns the instance's recorded decision, or nil
// when it has none. The row must name a command whose item is bound to the
// instance and whose action it repeats, and select what that action binds, as
// RecordProposalDecision required when it wrote the row; a row that does not
// fails closed.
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

// ProposalItemIDsForSubject returns, in order, the id of every card, open or
// closed, bound to an instance of kind whose subject is handle. It selects
// candidates only: a caller re-reads each item through GetAttentionItem,
// which runs the item's integrity gates.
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

// ListOpenClosureProposalSubjects returns, in order, every subject handle
// whose source_issue_closure instances hold an open card. It selects sweep
// candidates only and grants nothing: the retirement re-reads each card
// through OpenEffectItemForInstance, which runs the item's integrity guards.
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

// RetireOpenClosureProposals concludes by supersession every open
// effect_proposal card bound to a source_issue_closure instance of the run's
// work unit, with reason as the closed card's sentence, and returns the
// concluded item ids. Each publication admits its own closure instance, so a
// replaced or refused publication would otherwise leave its card decidable
// beside its successor's. A decided card is already closed, so it, another
// effect kind's card, and another run's cards are untouched; a run with no
// open closure card is a no-op, so a repeated call retires nothing further.
// A card is concluded at now, or at its own creation when now is earlier.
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
	// Collect the ids and close the cursor before reading each instance's
	// card, as OpenEffectItemForInstance does on the store's one connection.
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
		// The settlement sweep passes the settling fact's observed_at, which
		// can predate a card bound after that observation; a conclusion
		// before the card existed would misstate its lifetime.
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

// RecordProposalSnooze appends a bounded deferral and leaves the proposal
// open. The item's version transition makes every pre-snooze command stale.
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

// proposalSnoozes reconstructs the complete deferral ledger for an instance.
// The row fragment is never authority on its own: every row must bind to a
// durable snooze command for that instance, preserve canonical daemon timing,
// and begin no earlier than the preceding deferral ends.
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

// ProposalSnoozeUntil returns the latest authenticated durable deferral for
// the proposal item. A missing row means the item has never been snoozed.
func (tx *ReadTx) ProposalSnoozeUntil(ctx context.Context, itemID domain.ItemID) (*time.Time, error) {
	snoozes, err := tx.proposalSnoozes(ctx, itemID)
	if err != nil || len(snoozes) == 0 {
		return nil, err
	}
	return &snoozes[len(snoozes)-1].until, nil
}

// ProposalSnoozed reports whether the latest durable deferral is still active
// at the daemon-owned instant.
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

// ProposalSnoozeReleasePending reports whether expiry has changed visibility
// without yet producing the synchronized item-version transition.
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

// ReleaseExpiredProposalSnoozes durably exposes each expired proposal. The
// item version is the sync-visible release marker; released_at authenticates
// that the same ledger row cannot advance it again.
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

// ListProposalBatch returns one batch in stable instance-id order, re-gating
// every row through the same reconstruction path as GetProposalInstance.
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

// ListProposalEvidence returns every durable proposal body an evidence
// artifact can name: each instance as admitted and, for each authenticated
// revision, a copy of its instance carrying that revision. Instances in
// instance-id order come first, then revisions in (instance id, digest) order.
// Rows reconstruct and re-gate through the paths the evidence artifact gate
// uses, so a row that gate refuses fails this read too.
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

// marshalProposalInstance is used only by adversarial internal tests to
// produce canonical seed bodies before tampering extracted columns.
func marshalProposalInstance(instance domain.ProposalInstance) ([]byte, error) {
	return json.Marshal(instance)
}
