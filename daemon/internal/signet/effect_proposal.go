package signet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (s *Service) OpenEffectProposalItem(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	merge domain.ProspectiveMerge,
) (domain.AttentionItem, error) {
	return s.openEffectProposalItem(ctx, instanceID, merge, false)
}

func (s *Service) OpenEffectProposalNotice(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	merge domain.ProspectiveMerge,
) (domain.AttentionItem, error) {
	return s.openEffectProposalItem(ctx, instanceID, merge, true)
}

func (s *Service) openEffectProposalItem(
	ctx context.Context,
	instanceID domain.ProposalInstanceID,
	merge domain.ProspectiveMerge,
	notice bool,
) (domain.AttentionItem, error) {
	if err := merge.Validate(); err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open effect proposal item %q: %w", instanceID, err)
	}
	class := domain.InterruptionPlannedGate
	reason := "Decide the proposed effect on the source issue"
	if notice {
		class = domain.InterruptionExceptional
		reason = "The source issue could not be closed automatically; decide the fallback. This notice does not hold the pull request."
	}
	var result domain.AttentionItem
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		instance, err := tx.GetProposalInstance(ctx, instanceID)
		if err != nil {
			return fmt.Errorf("open effect proposal item %q: %w", instanceID, err)
		}
		if instance.Proposal.Kind != domain.EffectSourceIssueClosure || instance.Proposal.ClosureProposal == nil {
			return fmt.Errorf("open effect proposal item %q: not a closure proposal: %w",
				instanceID, domain.ErrEffectProposalInconsistent)
		}
		if notice && instance.Proposal.ClosureProposal.Origin != domain.ClosureFlagOriginDaemonFallback {
			return fmt.Errorf("open effect proposal notice %q: not a daemon_fallback proposal: %w",
				instanceID, domain.ErrEffectProposalInconsistent)
		}
		decided, isDecided, err := tx.DecidedEffectItemForInstance(ctx, instanceID)
		if err != nil {
			return fmt.Errorf("open effect proposal item %q: %w", instanceID, err)
		}
		if isDecided {
			result = decided
			return nil
		}
		openItem, openMerge, found, err := tx.OpenEffectItemForInstance(ctx, instanceID)
		if err != nil {
			return fmt.Errorf("open effect proposal item %q: %w", instanceID, err)
		}
		if found && openMerge != nil && *openMerge == merge {
			result = openItem
			return nil
		}
		item, err := s.newEffectProposalItem(ctx, tx, instance, merge, class, reason)
		if err != nil {
			return fmt.Errorf("open effect proposal item %q: %w", instanceID, err)
		}
		if found {
			superseded := openItem
			superseded.ItemVersion++
			superseded, err = superseded.ConcludeByDaemon(domain.ConcludedBySupersession, s.now().UTC(),
				"Superseded by a proposal for the newer prospective merge.", &item.ID)
			if err != nil {
				return fmt.Errorf("open effect proposal item %q supersede: %w", instanceID, err)
			}
			if err := tx.PutAttentionItem(ctx, superseded); err != nil {
				return fmt.Errorf("open effect proposal item %q supersede: %w", instanceID, err)
			}
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return fmt.Errorf("open effect proposal item %q item: %w", instanceID, err)
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, &merge); err != nil {
			return fmt.Errorf("open effect proposal item %q bind: %w", instanceID, err)
		}
		result = item
		return nil
	})
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return result, nil
}

func (s *Service) newEffectProposalItem(
	ctx context.Context,
	tx *store.WriteTx,
	instance domain.ProposalInstance,
	merge domain.ProspectiveMerge,
	class domain.InterruptionClass,
	reason string,
) (domain.AttentionItem, error) {
	closure := instance.Proposal.ClosureProposal
	declaration, _, err := tx.ResolveProposalSubject(ctx, closure.SubjectHandle)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	subject := domain.Subject{
		Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID),
	}
	names, err := tx.DisplayNamesFor(ctx, declaration.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	artifact, err := PutProposalEvidence(ctx, tx, s.evidenceBlobs(), instance)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	actions := []domain.Action{
		domain.ActionApprove, domain.ActionApproveWithChanges,
		domain.ActionDecline, domain.ActionSnooze,
	}
	if closure.Origin == domain.ClosureFlagOriginDaemonFallback {
		actions = []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze}
	}
	suffix, err := randomItemSuffix()
	if err != nil {
		return domain.AttentionItem{}, err
	}
	now := s.now().UTC()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:                domain.ItemID(string(instance.ID) + "/effect/" + suffix),
		ProjectID:         declaration.ProjectID,
		Subject:           subject,
		Type:              domain.AttentionEffectProposal,
		Priority:          domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: actions,
		EvidenceSnapshot:  []domain.Artifact{artifact},
		ItemVersion:       1,
		DisplayNames:      names,
		InterruptionClass: class,
		Status:            domain.StatusOpen,
		PRHeadSHA:         merge.CandidateHeadSHA,
		CreatedAt:         &now,
	}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return item, nil
}

const (
	followUpFilingItemReason = "Decide whether to file the follow-up issue"
	issueCommentItemReason   = "Decide whether to comment on the matching issue"
)

func OpenFollowUpFilingItem(
	ctx context.Context,
	tx *store.WriteTx,
	blobs EvidenceBlobWriter,
	instanceID domain.ProposalInstanceID,
	now time.Time,
) (domain.AttentionItem, error) {
	item, err := openUnmergedProposalItem(ctx, tx, blobs, instanceID, domain.EffectFollowUpFiling,
		followUpFilingItemReason, now)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open follow-up filing item %q: %w", instanceID, err)
	}
	return item, nil
}

func OpenIssueCommentItem(
	ctx context.Context,
	tx *store.WriteTx,
	blobs EvidenceBlobWriter,
	instanceID domain.ProposalInstanceID,
	now time.Time,
) (domain.AttentionItem, error) {
	item, err := openUnmergedProposalItem(ctx, tx, blobs, instanceID, domain.EffectIssueComment,
		issueCommentItemReason, now)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open issue comment item %q: %w", instanceID, err)
	}
	return item, nil
}

func openUnmergedProposalItem(
	ctx context.Context,
	tx *store.WriteTx,
	blobs EvidenceBlobWriter,
	instanceID domain.ProposalInstanceID,
	kind domain.EffectKind,
	reason string,
	now time.Time,
) (domain.AttentionItem, error) {
	instance, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	var handle domain.OpaqueSubjectHandle
	switch {
	case kind == domain.EffectFollowUpFiling && instance.Proposal.Kind == kind && instance.Proposal.FilingProposal != nil:
		handle = instance.Proposal.FilingProposal.SubjectHandle
	case kind == domain.EffectIssueComment && instance.Proposal.Kind == kind && instance.Proposal.CommentProposal != nil:
		handle = instance.Proposal.CommentProposal.SubjectHandle
	default:
		return domain.AttentionItem{}, fmt.Errorf("not a %s proposal: %w", kind, domain.ErrEffectProposalInconsistent)
	}
	itemID := domain.ItemID(string(instance.ID) + "/effect")
	existing, err := tx.GetAttentionItem(ctx, itemID)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return domain.AttentionItem{}, err
	}
	declaration, _, err := tx.ResolveProposalSubject(ctx, handle)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	subject := domain.Subject{
		Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID),
	}
	names, err := tx.DisplayNamesFor(ctx, declaration.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	artifact, err := PutProposalEvidence(ctx, tx, blobs, instance)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("artifact: %w", err)
	}
	createdAt := now.UTC()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:                itemID,
		ProjectID:         declaration.ProjectID,
		Subject:           subject,
		Type:              domain.AttentionEffectProposal,
		Priority:          domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze},
		EvidenceSnapshot:  []domain.Artifact{artifact},
		ItemVersion:       1,
		DisplayNames:      names,
		InterruptionClass: domain.InterruptionPlannedGate,
		Status:            domain.StatusOpen,
		CreatedAt:         &createdAt,
	}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
	if err != nil {
		return domain.AttentionItem{}, err
	}
	if err := tx.PutAttentionItem(ctx, item); err != nil {
		return domain.AttentionItem{}, fmt.Errorf("item: %w", err)
	}
	if err := tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, nil); err != nil {
		return domain.AttentionItem{}, fmt.Errorf("bind: %w", err)
	}
	return item, nil
}

func randomItemSuffix() (string, error) {
	var body [8]byte
	if _, err := rand.Read(body[:]); err != nil {
		return "", fmt.Errorf("generate effect proposal item suffix: %w", err)
	}
	return hex.EncodeToString(body[:]), nil
}
