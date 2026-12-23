package signet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrImagePolicyAdoptionStale = errors.New("image policy adoption card no longer matches the repository")

type proposalSnoozeReader interface {
	ProposalSnoozed(context.Context, domain.ItemID, time.Time) (bool, error)
}

func proposalSnoozed(
	ctx context.Context,
	tx proposalSnoozeReader,
	item domain.AttentionItem,
	now time.Time,
) (bool, error) {
	if item.Type != domain.AttentionTaskProposal && item.Type != domain.AttentionEffectProposal {
		return false, nil
	}
	return tx.ProposalSnoozed(ctx, item.ID, now)
}

func (s *Service) currentProposal(
	ctx context.Context,
	tx *store.WriteTx,
	itemID domain.ItemID,
) (domain.ProposalInstance, domain.EffectProposal, error) {
	instance, proposal, err := tx.ProposalForItem(ctx, itemID)
	return instance, proposal, err
}

const UnattendedInitiatorDeviceID = domain.DeviceID("daemon-label-intake")

const unattendedInitiatorDisplayName = "Label intake"

func (s *Service) StartTaskProposalUnattended(
	ctx context.Context, itemID domain.ItemID, commandID string,
) (started bool, err error) {
	if commandID == "" {
		return false, fmt.Errorf("start task proposal unattended: %w", domain.ErrEmptyID)
	}
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return fmt.Errorf("start task proposal unattended: %w", err)
		}
		if item.Type != domain.AttentionTaskProposal {
			return fmt.Errorf("start task proposal unattended: item %q is a %q, not a task proposal: %w",
				itemID, item.Type, domain.ErrParentKeyMismatch)
		}
		if item.Status != domain.StatusOpen {
			return nil
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: commandID, DeviceID: UnattendedInitiatorDeviceID, ItemID: itemID,
			ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionStart,
		})
		if err != nil {
			return fmt.Errorf("start task proposal unattended: %w", err)
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return fmt.Errorf("start task proposal unattended: %w", err)
		}
		if _, err := s.applyStartProposal(ctx, tx, command, item, nil, s.now().UTC()); err != nil {
			return err
		}
		started = true
		return nil
	})
	return started, err
}

func (s *Service) applyStartProposal(
	ctx context.Context,
	tx *store.WriteTx,
	command domain.Command,
	item domain.AttentionItem,
	lines []domain.TaskLineChoice,
	now time.Time,
) (domain.EffectKind, error) {
	instance, proposal, err := s.currentProposal(ctx, tx, item.ID)
	if err != nil {
		return "", err
	}
	if proposal.Kind == domain.EffectImagePolicyAdoption {
		return "", fmt.Errorf("approve %q: Freeside no longer builds project images, so decline this card: %w",
			item.ID, ErrImagePolicyAdoptionStale)
	}
	digest := proposal.Digest
	if err := tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, command.Action, &digest, now); err != nil {
		return "", err
	}
	if err := recordProposalTaskLines(ctx, tx, command, lines, now); err != nil {
		return "", err
	}
	return proposal.Kind, concludeItem(ctx, tx, command, item, domain.StatusResolved, now)
}

func (s *Service) applyDeclineProposal(
	ctx context.Context,
	tx *store.WriteTx,
	command domain.Command,
	item domain.AttentionItem,
	now time.Time,
) error {
	instance, _, err := s.currentProposal(ctx, tx, item.ID)
	if err != nil {
		return err
	}
	if err := tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, command.Action, nil, now); err != nil {
		return err
	}
	return concludeItem(ctx, tx, command, item, domain.StatusDismissed, now)
}

func (s *Service) applySnoozeProposal(
	ctx context.Context,
	tx *store.WriteTx,
	command domain.Command,
	item domain.AttentionItem,
	now time.Time,
) error {
	instance, _, err := s.currentProposal(ctx, tx, item.ID)
	if err != nil {
		return err
	}
	until, err := time.Parse(time.RFC3339Nano, command.Message)
	if err != nil || until.Location() != time.UTC || until.Format(time.RFC3339Nano) != command.Message || !until.After(now) {
		return ErrInvalidProposalDecisionPayload
	}
	if err := tx.RecordProposalSnooze(ctx, instance.ID, command.CommandID, until, now); err != nil {
		return err
	}
	next := item
	next.ItemVersion++
	return tx.PutAttentionItem(ctx, next)
}

func (s *Service) applyStartProposalWithChanges(
	ctx context.Context,
	tx *store.WriteTx,
	command domain.Command,
	item domain.AttentionItem,
	lines []domain.TaskLineChoice,
	now time.Time,
) error {
	instance, prior, err := s.currentProposal(ctx, tx, item.ID)
	if err != nil {
		return err
	}
	var revised domain.EffectProposal
	var merge *domain.ProspectiveMerge
	switch prior.Kind {
	case domain.EffectTaskProposal:
		revised, err = s.reviseTaskProposal(ctx, tx, command, prior, item)
	case domain.EffectSourceIssueClosure:
		revised, err = tx.ReviseClosureProposal(ctx, prior, command.Message)
		if err == nil {
			merge, err = tx.ProspectiveMergeForItem(ctx, item.ID)
			if err == nil && merge == nil {
				err = fmt.Errorf("%w: closure item lacks a merge", ErrInvalidProposalDecisionPayload)
			}
		}
	default:
		return ErrInvalidProposalDecisionPayload
	}
	if err != nil {
		return err
	}
	if revised.Digest == prior.Digest {
		return ErrInvalidProposalDecisionPayload
	}
	if err := tx.PutProposalRevision(ctx, instance, prior, revised, command.CommandID, now); err != nil {
		return err
	}
	revisedInstance := instance
	revisedInstance.Proposal = revised
	artifact, err := PutProposalEvidence(ctx, tx, s.evidenceBlobs(), revisedInstance)
	if err != nil {
		return err
	}

	replacement, err := proposalReplacementItem(item, instance, revised, artifact, command.CommandID, merge, now)
	if err != nil {
		return err
	}
	decision, err := commandDecision(ctx, tx, command)
	if err != nil {
		return err
	}
	conclusion, err := domain.NewDecisionConclusion(now, decision)
	if err != nil {
		return err
	}
	if replacement, err = replacement.WithConclusion(conclusion); err != nil {
		return err
	}
	superseded := item
	superseded.ItemVersion++
	superseded, err = superseded.ConcludeByDaemon(domain.ConcludedBySupersession, now,
		"Superseded by the revised proposal this decision made.", &replacement.ID)
	if err != nil {
		return err
	}
	if err := tx.PutAttentionItem(ctx, superseded); err != nil {
		return err
	}
	if err := tx.PutAttentionItem(ctx, replacement); err != nil {
		return err
	}
	if err := tx.BindProposalItem(ctx, replacement.ID, instance.ID, revised.Digest, merge); err != nil {
		return err
	}
	digest := revised.Digest
	if err := tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, command.Action, &digest, now); err != nil {
		return err
	}
	return recordProposalTaskLines(ctx, tx, command, lines, now)
}

func recordProposalTaskLines(ctx context.Context, tx *store.WriteTx, command domain.Command, lines []domain.TaskLineChoice, now time.Time) error {
	if len(lines) == 0 {
		return nil
	}
	taskID, err := tx.ProposalTask(ctx, command.ItemID)
	if err != nil {
		return err
	}
	for _, choice := range lines {
		if _, err := tx.AppendTaskLine(ctx, domain.TaskLineInput{
			TaskID: taskID, Role: choice.Role, Selection: choice.Selection,
			Source: domain.TaskLineSourceProposalStart, SetBy: command.CommandID,
		}, now); err != nil {
			return err
		}
	}
	return nil
}

func replayProposalTaskLines(
	ctx context.Context, tx *store.WriteTx, command domain.Command, lines []domain.TaskLineChoice,
) error {
	taskID, err := tx.ProposalTask(ctx, command.ItemID)
	if err != nil {
		return err
	}
	stored, err := tx.TaskLines(ctx, taskID)
	if err != nil {
		return err
	}
	var recorded []domain.TaskLineChoice
	for _, line := range stored {
		if line.Source == domain.TaskLineSourceProposalStart && line.SetBy == command.CommandID {
			recorded = append(recorded, line.Choice())
		}
	}
	recorded, err = domain.CanonicalTaskLineChoices(recorded)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(recorded, lines, domain.TaskLineChoice.Same) {
		return fmt.Errorf("proposal start command %q task lines: %w", command.CommandID, store.ErrImmutableConflict)
	}
	return nil
}

func (s *Service) reviseTaskProposal(
	ctx context.Context,
	tx *store.WriteTx,
	command domain.Command,
	prior domain.EffectProposal,
	item domain.AttentionItem,
) (domain.EffectProposal, error) {
	var revision TaskProposalRevisionInput
	if err := strictjson.Decode(
		[]byte(command.Message), &revision, strictjson.RejectInvalidUTF8, domain.MaxEffectProposalBytes,
	); err != nil {
		return domain.EffectProposal{}, fmt.Errorf("%w: %w", ErrInvalidProposalDecisionPayload, err)
	}
	if err := revision.validate(); err != nil {
		return domain.EffectProposal{}, fmt.Errorf("%w: %w", ErrInvalidProposalDecisionPayload, err)
	}
	parameters := domain.TaskProposalParameters{
		SubjectHandle: prior.TaskProposal.SubjectHandle, Intent: revision.Intent,
		ExpectedCostUnits: revision.ExpectedCostUnits, Scope: revision.Scope,
	}
	declaration, policy, err := tx.ResolveProposalSubject(ctx, parameters.SubjectHandle)
	if err != nil {
		return domain.EffectProposal{}, err
	}
	if declaration.ProjectID != item.ProjectID {
		return domain.EffectProposal{}, domain.ErrTransitionCommandMismatch
	}
	if err := domain.GateTaskProposalScope(parameters.Scope, declaration); err != nil {
		return domain.EffectProposal{}, fmt.Errorf("%w: proposal scope differs from durable declaration: %w",
			ErrInvalidProposalDecisionPayload, err)
	}
	revised, err := domain.NewEffectProposal(domain.EffectTaskProposal, parameters, policy)
	if err != nil {
		return domain.EffectProposal{}, fmt.Errorf("%w: %w", ErrInvalidProposalDecisionPayload, err)
	}
	return revised, nil
}

func proposalReplacementItem(
	priorItem domain.AttentionItem,
	instance domain.ProposalInstance,
	revised domain.EffectProposal,
	artifact domain.Artifact,
	commandID string,
	merge *domain.ProspectiveMerge,
	now time.Time,
) (domain.AttentionItem, error) {
	if commandID == "" {
		return domain.AttentionItem{}, errors.New("revised proposal is incomplete")
	}
	input := domain.AttentionItemInput{
		ID:                domain.ItemID(string(instance.ID) + "/revision/" + commandID),
		ProjectID:         priorItem.ProjectID,
		Subject:           priorItem.Subject,
		Priority:          priorItem.Priority,
		EvidenceSnapshot:  []domain.Artifact{artifact},
		ItemVersion:       priorItem.ItemVersion + 1,
		DisplayNames:      priorItem.DisplayNames,
		InterruptionClass: priorItem.InterruptionClass,
		Status:            domain.StatusResolved,
		PRHeadSHA:         priorItem.PRHeadSHA,
		CreatedAt:         &now,
	}
	switch revised.Kind {
	case domain.EffectTaskProposal:
		if revised.TaskProposal == nil || merge != nil {
			return domain.AttentionItem{}, errors.New("revised task proposal is incomplete")
		}
		input.Type = domain.AttentionTaskProposal
		input.Reason = "Start the revised daemon-enumerated work subject"
		input.RequestedDecision = []domain.Action{
			domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze,
		}
	case domain.EffectSourceIssueClosure:
		if revised.ClosureProposal == nil || merge == nil {
			return domain.AttentionItem{}, errors.New("revised closure proposal is incomplete")
		}
		input.Type = domain.AttentionEffectProposal
		input.Reason = "Decide the revised proposed effect on the source issue"
		input.RequestedDecision = []domain.Action{
			domain.ActionApprove, domain.ActionApproveWithChanges, domain.ActionDecline, domain.ActionSnooze,
		}
	default:
		return domain.AttentionItem{}, errors.New("revised proposal has an unregistered kind")
	}
	replacement, err := domain.NewAttentionItem(input, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return replacement.WithDecidedAt(now)
}
