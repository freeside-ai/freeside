package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (s AgentSelection) AcceptAlternateAgentRetryTx(
	ctx context.Context, tx *store.WriteTx, command domain.Command, item domain.AttentionItem, now time.Time,
) (domain.AlternateAgentRetry, error) {
	failure := item.ExecutionFailure
	if failure == nil || item.Subject.RunID == nil {
		return domain.AlternateAgentRetry{}, signet.ErrInvalidAlternateAgentDecisionPayload
	}
	choice, err := domain.ParseAlternateAgentChoice(command.Message)
	if err != nil {
		return domain.AlternateAgentRetry{}, fmt.Errorf("%w: %w", signet.ErrInvalidAlternateAgentDecisionPayload, err)
	}
	offer, ok := domain.OfferedEnrollment(item.AlternateAgents, choice.EnrollmentID)
	if !ok {
		return domain.AlternateAgentRetry{}, signet.ErrAlternateAgentNotOffered
	}
	run, err := tx.GetRun(ctx, *item.Subject.RunID)
	if err != nil {
		return domain.AlternateAgentRetry{}, err
	}
	if err := s.requalifyAlternate(ctx, &tx.ReadTx, alternateAgentFailure{
		taskID: run.TaskID, role: domain.RoleImplementer, cause: failure.Cause, invocationID: failure.InvocationID,
	}, offer, now); err != nil {
		return domain.AlternateAgentRetry{}, err
	}
	selection, err := s.chosenSelection(ctx, &tx.ReadTx, domain.RoleImplementer, choice)
	if err != nil {
		return domain.AlternateAgentRetry{}, err
	}
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: run.TaskID, Role: domain.RoleImplementer, FailedInvocationID: failure.InvocationID,
		ItemID: item.ID, CommandID: command.CommandID, Selection: &selection, Pool: offer.Pool,
		Qualification: offer.Qualification, RecordedAt: now,
	})
	if err != nil {
		return domain.AlternateAgentRetry{}, err
	}
	if err := tx.RecordAlternateAgentRetry(ctx, record); err != nil {
		return domain.AlternateAgentRetry{}, err
	}
	return record, nil
}

func (e *Engine) reconcileAlternateAgentRetries(ctx context.Context) (int, error) {
	var selected []domain.Command
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		selected, err = tx.ListCommandsForActions(ctx, domain.ActionRetryWithAlternateAgent)
		return err
	}); err != nil {
		return 0, err
	}
	created := 0
	seen := make(map[domain.ItemID]struct{}, len(selected))
	var joined error
	for _, candidate := range selected {
		if _, duplicate := seen[candidate.ItemID]; duplicate {
			continue
		}
		seen[candidate.ItemID] = struct{}{}
		made, err := e.reconcileAlternateAgentRetry(ctx, candidate)
		if errors.Is(err, store.ErrTaskWorkflowClosed) || errors.Is(err, store.ErrTaskCancellationFenced) {
			continue
		}
		if err != nil {
			joined = errors.Join(joined, fmt.Errorf("command %q: %w", candidate.CommandID, err))
			continue
		}
		created += boolCount(made)
	}
	return created, joined
}

func (e *Engine) reconcileAlternateAgentRetry(ctx context.Context, candidate domain.Command) (bool, error) {
	var (
		item     domain.AttentionItem
		commands []domain.Command
		record   domain.AlternateAgentRetry
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(ctx, candidate.ItemID)
		if err != nil {
			return err
		}
		commands, err = tx.ListCommandsForItem(ctx, item.ID)
		if err != nil {
			return err
		}
		commands = slices.DeleteFunc(commands, func(command domain.Command) bool {
			return command.Action != domain.ActionRetryWithAlternateAgent ||
				!operatorFeedbackCommandMatchesItem(command, item)
		})
		if len(commands) != 1 {
			return nil
		}
		record, err = tx.GetAlternateAgentRetryByCommand(ctx, commands[0].CommandID)
		return err
	}); err != nil {
		return false, err
	}
	if len(commands) == 0 {
		return false, nil
	}
	if len(commands) != 1 || item.Type != domain.AttentionExecutionFailure || item.ExecutionFailure == nil ||
		item.ExecutionFailure.Stage != domain.StageNameImplementation || item.Subject.RunID == nil ||
		record.ItemID != item.ID {
		return false, domain.ErrParentKeyMismatch
	}
	command := commands[0]
	retry, err := ReattemptProductionRun(ctx, e.store, ProductionReattemptSpec{
		ParentRunID:           *item.Subject.RunID,
		Reason:                "operator alternate agent retry " + command.CommandID,
		OperatorCommandID:     command.CommandID,
		RetryOfInvocationID:   item.ExecutionFailure.InvocationID,
		AlternateAgentRetryID: record.ID,
	})
	if err != nil {
		return false, err
	}
	return retry.Created, nil
}

func (s AgentSelection) MoveParkedTaskTx(
	ctx context.Context, tx *store.WriteTx, request domain.ParkedTaskMoveRequest, now time.Time,
) (domain.ParkedTaskMoveReceipt, error) {
	if request.Choice == nil {
		return domain.ParkedTaskMoveReceipt{}, signet.ErrInvalidOperatorCommandPayload
	}
	parked, refused, found, err := parkedRun(ctx, &tx.ReadTx, request.TaskID)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	if !found {
		return domain.ParkedTaskMoveReceipt{}, fmt.Errorf("task %s: %w", request.TaskID, signet.ErrTaskNotParked)
	}
	offers, err := parkedTaskOffers(ctx, &tx.ReadTx, &s, request.TaskID, refused, now)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	offer, ok := domain.OfferedEnrollment(offers, request.Choice.EnrollmentID)
	if !ok {
		return domain.ParkedTaskMoveReceipt{}, signet.ErrAlternateAgentNotQualified
	}
	selection, err := s.chosenSelection(ctx, &tx.ReadTx, domain.RoleImplementer, *request.Choice)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	policy, found, err := policyInEffect(ctx, &tx.ReadTx, now)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	if !found {
		return domain.ParkedTaskMoveReceipt{}, signet.ErrAlternateAgentNotQualified
	}
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: request.TaskID, Role: domain.RoleImplementer, FailedInvocationID: refused,
		CommandID: request.CommandID, Selection: &selection, Pool: offer.Pool,
		Qualification: offer.Qualification, RecordedAt: now,
	})
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	if err := tx.RecordAlternateAgentRetry(ctx, record); err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	passedOver, err := s.movedPastMark(ctx, &tx.ReadTx, policy, parked.ID, refused)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	inputs, err := s.moveLines(ctx, &tx.ReadTx, policy, record, passedOver)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	lines, err := tx.RecordAlternateAgentMoveLines(ctx, record, inputs)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	if err := tx.ClearRunHoldCause(ctx, parked.ID, domain.HoldQuotaWindowExhausted); err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	return domain.ParkedTaskMoveReceipt{ParkedTaskMoveRequest: request, Retry: record, Lines: lines}, nil
}

func (s AgentSelection) movedPastMark(
	ctx context.Context, tx *store.ReadTx, policy domain.RoutingPolicy, runID domain.RunID,
	refused domain.InvocationID,
) (*domain.TaskLinePassedOverMark, error) {
	hold, held, err := tx.GetRunHold(ctx, runID)
	if err != nil || !held || hold.QuotaWindow == nil {
		return nil, err
	}
	binding, found, err := failedBinding(ctx, tx, refused)
	if err != nil || !found {
		return nil, err
	}
	if !slices.ContainsFunc(policy.Roles, func(role domain.RoutingPolicyRole) bool {
		return slices.Contains(roleOrder(policy, role.Role), binding.EnrollmentID)
	}) {
		return nil, nil
	}
	mark := hold.QuotaWindow
	return &domain.TaskLinePassedOverMark{
		Enrollment: binding.EnrollmentID, Pool: mark.Pool, Window: mark.Window, Source: mark.Source,
		MarkedAt: mark.SetAt.UTC(), ResetsAt: utcPtr(mark.ResetsAt),
	}, nil
}

func (s AgentSelection) moveLines(
	ctx context.Context, tx *store.ReadTx, policy domain.RoutingPolicy, record domain.AlternateAgentRetry,
	passedOver *domain.TaskLinePassedOverMark,
) ([]domain.TaskLineInput, error) {
	heads, err := tx.TaskLineHeads(ctx, record.TaskID)
	if err != nil {
		return nil, err
	}
	choices := []domain.TaskLineChoice{{Role: record.Role, Selection: record.Selection}}
	others, err := s.movedRoleLines(ctx, tx, policy, record, heads)
	if err != nil {
		return nil, err
	}
	choices = append(choices, others...)
	provenance := &domain.TaskLineProvenance{
		PolicyRevision: policy.Revision, Tier: domain.TaskLineSelectionPolicyOrder, Pool: record.Pool,
		RankedBy: []domain.TaskLineRankingReading{}, PassedOver: passedOver,
	}
	inputs := make([]domain.TaskLineInput, 0, len(choices))
	for _, choice := range choices {
		inputs = append(inputs, domain.TaskLineInput{
			TaskID: record.TaskID, Role: choice.Role, Selection: choice.Selection,
			Source: domain.TaskLineSourceAlternateAgentMove, SetBy: string(record.ID), Provenance: provenance,
		})
	}
	return inputs, nil
}

func (s AgentSelection) movedRoleLines(
	ctx context.Context, tx *store.ReadTx, policy domain.RoutingPolicy, record domain.AlternateAgentRetry,
	heads map[domain.RoleName]domain.TaskLine,
) ([]domain.TaskLineChoice, error) {
	lineup, err := s.Tree.ResolveLineup()
	if err != nil {
		return nil, nil
	}
	enrollmentID := record.Selection.EnrollmentID
	enrollment, err := tx.GetClientEnrollment(ctx, enrollmentID)
	if err != nil {
		return nil, err
	}
	catalog, err := readCatalog(ctx, tx, enrollmentID)
	if err != nil {
		return nil, err
	}
	escalated := false
	if head, ok := heads[domain.RoleSpecifier]; ok && record.Role != domain.RoleSpecifier &&
		(head.Source == domain.TaskLineSourceTriage || head.Source.CarriesProvenance()) {
		if escalated, err = taskEscalated(ctx, tx, record.TaskID); err != nil {
			return nil, err
		}
	}
	var choices []domain.TaskLineChoice
	for _, role := range policy.Roles {
		head, held := heads[role.Role]
		if role.Role == record.Role || held && !head.Source.CarriesProvenance() && head.Source != domain.TaskLineSourceTriage ||
			!slices.Contains(roleOrder(policy, role.Role), enrollmentID) {
			continue
		}
		line, ok := lineup.Line(role.Role)
		if !ok {
			continue
		}
		if counterpart, ok := lineup.EscalatedCounterpart(role.Role, string(enrollmentID)); ok &&
			role.Role == domain.RoleSpecifier && escalated {
			line = counterpart
		}
		client, err := lineupClient(ctx, tx, line)
		if err != nil {
			return nil, err
		}
		if !lineupServes(enrollment, catalog, line, client) {
			continue
		}
		selection := domain.TaskLineSelection{
			EnrollmentID: enrollmentID, ModelID: line.Names.Model, Effort: line.Names.Effort,
		}
		choices = append(choices, domain.TaskLineChoice{Role: role.Role, Selection: &selection})
	}
	return choices, nil
}

func parkedRun(
	ctx context.Context, tx *store.ReadTx, taskID domain.TaskID,
) (domain.Run, domain.InvocationID, bool, error) {
	task, err := tx.GetTask(ctx, taskID)
	if err != nil || task.Cancellation != nil {
		return domain.Run{}, "", false, err
	}
	runIDs, err := tx.TaskRunIDs(ctx, taskID)
	if err != nil {
		return domain.Run{}, "", false, err
	}
	for _, runID := range runIDs {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return domain.Run{}, "", false, err
		}
		if run.AttemptReason != quotaParkReattemptReason || run.CampaignID == "" {
			continue
		}
		latest, err := tx.LatestProductionAttempt(ctx, run.CampaignID)
		if err != nil {
			return domain.Run{}, "", false, err
		}
		if latest.ImplementationRunID != run.ID {
			continue
		}
		if err := tx.RequireRunWorkflowOpen(ctx, run.ID); errors.Is(err, store.ErrTaskWorkflowClosed) {
			continue
		} else if err != nil {
			return domain.Run{}, "", false, err
		}
		if _, err := tx.GetExecutionAdmissionRecord(ctx, productionInvocationID(run.ID)); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return domain.Run{}, "", false, err
		}
		parent, err := tx.GetRun(ctx, run.ParentRunID)
		if err != nil {
			return domain.Run{}, "", false, err
		}
		refused := productionInvocationID(parent.ID)
		entry, err := tx.GetInbox(ctx, string(refused))
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return domain.Run{}, "", false, err
		}
		terminal, err := decodeProductionTerminal(entry, parent)
		if err != nil {
			return domain.Run{}, "", false, err
		}
		if terminal.QuotaRefusal == nil {
			continue
		}
		return run, refused, true, nil
	}
	return domain.Run{}, "", false, nil
}
