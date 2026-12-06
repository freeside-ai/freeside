package signet

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func stoppedNoticeID(commandID string) domain.ItemID {
	return domain.ItemID("system-health-unattended-stopped-" + commandID)
}

const stoppedNoticeDiagnostic = "unattended_operation_stopped"

func unattendedOperationSnapshot(
	gate domain.UnattendedOperationGate, drain *domain.UpdateDrainTransition,
) UnattendedOperationSnapshot {
	out := UnattendedOperationSnapshot{
		Admission: domain.UnattendedAdmissionOpen,
		Stops:     []UnattendedStop{},
	}
	var notice *domain.ItemID
	if stop := gate.OperatorStop; stop != nil {
		for _, blocking := range gate.Blocking {
			if isStoppedNotice(blocking.Item) {
				notice = &blocking.Item.ID
				break
			}
		}
		out.Stops = append(out.Stops, UnattendedStop{
			Kind:      domain.UnattendedStopOperator,
			ItemID:    notice,
			CommandID: stop.CommandID,
			Since:     &stop.OccurredAt,
		})
	}
	for _, blocking := range gate.Blocking {
		if notice != nil && blocking.Item.ID == *notice {
			continue
		}
		out.Stops = append(out.Stops, UnattendedStop{
			Kind:   domain.UnattendedStopBlockingSystemHealth,
			ItemID: &blocking.Item.ID,
			Since:  blocking.Item.CreatedAt,
		})
	}
	if drain != nil {
		out.Stops = append(out.Stops, UnattendedStop{
			Kind: domain.UnattendedStopUpdateDrain, Since: &drain.OccurredAt,
		})
	}
	if len(out.Stops) > 0 {
		out.Admission = domain.UnattendedAdmissionStopped
	}
	return out
}

func isStoppedNotice(item domain.AttentionItem) bool {
	return item.HealthDiagnostic != nil &&
		item.HealthDiagnostic.Code == stoppedNoticeDiagnostic &&
		item.Offers(domain.ActionResumeUnattended)
}

func (s *Service) applyStopUnattended(
	ctx context.Context, tx *store.WriteTx,
	command domain.Command, item domain.AttentionItem, status domain.ItemStatus,
) error {
	now := s.now().UTC()
	if err := concludeItem(ctx, tx, command, item, status, now); err != nil {
		return err
	}
	commandID := command.CommandID
	if err := tx.RecordUnattendedOperationTransition(ctx, domain.UnattendedOperationTransition{
		State:     domain.UnattendedStopped,
		CommandID: &commandID,
		Reason: fmt.Sprintf("stop_unattended accepted on item %s from device %s",
			item.ID, command.DeviceID),
		OccurredAt: now,
	}); err != nil {
		return err
	}
	open, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return err
	}
	for _, existing := range open {
		if existing.Offers(domain.ActionResumeUnattended) {
			return nil
		}
	}
	posture := domain.HealthPostureBlocking
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	displayNames, err := tx.DisplayNamesFor(ctx, item.ProjectID, subject)
	if err != nil {
		return err
	}
	notice, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        stoppedNoticeID(command.CommandID),
		ProjectID: item.ProjectID,
		Subject:   subject,
		Type:      domain.AttentionSystemHealth,
		Priority:  domain.PriorityHigh,
		Reason: fmt.Sprintf(
			"Unattended operation is stopped by operator decision (item %s). "+
				"No new unattended work is admitted until resume_unattended is accepted.",
			item.ID),
		RequestedDecision: []domain.Action{domain.ActionResumeUnattended, domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: stoppedNoticeDiagnostic, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames:      displayNames,
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &now,
		Posture:           &posture,
		Status:            domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, notice)
}

func (s *Service) applyResumeUnattended(
	ctx context.Context, tx *store.WriteTx,
	command domain.Command, item domain.AttentionItem, status domain.ItemStatus,
) error {
	now := s.now().UTC()
	if err := concludeItem(ctx, tx, command, item, status, now); err != nil {
		return err
	}
	commandID := command.CommandID
	return tx.RecordUnattendedOperationTransition(ctx, domain.UnattendedOperationTransition{
		State:     domain.UnattendedResumed,
		CommandID: &commandID,
		Reason: fmt.Sprintf("resume_unattended accepted on item %s from device %s",
			item.ID, command.DeviceID),
		OccurredAt: now,
	})
}

func concludeItem(
	ctx context.Context, tx *store.WriteTx, command domain.Command,
	item domain.AttentionItem, status domain.ItemStatus, decidedAt time.Time,
) error {
	decision, err := commandDecision(ctx, tx, command)
	if err != nil {
		return err
	}
	next, err := item.ConcludeByCommand(status, decidedAt, decision)
	if err != nil {
		return err
	}
	next.ItemVersion++
	return tx.PutAttentionItem(ctx, next)
}

func commandDecision(
	ctx context.Context, tx *store.WriteTx, command domain.Command,
) (domain.ConclusionDecision, error) {
	name := unattendedInitiatorDisplayName
	if command.DeviceID != UnattendedInitiatorDeviceID {
		device, err := tx.GetDevice(ctx, command.DeviceID)
		if err != nil {
			return domain.ConclusionDecision{}, fmt.Errorf("conclude by command %q: device %q: %w",
				command.CommandID, command.DeviceID, err)
		}
		name = device.DisplayName
	}
	decision := domain.ConclusionDecision{
		CommandID:         command.CommandID,
		Action:            command.Action,
		DeviceID:          command.DeviceID,
		DeviceDisplayName: name,
		AnswerRoute:       command.AnswerRoute,
	}
	if command.Action == domain.ActionAdjudicateFindings || command.Action == domain.ActionChooseAlternativeRoute {
		routes, err := concludedRoutes(command)
		if err != nil {
			return domain.ConclusionDecision{}, fmt.Errorf("conclude by command %q: %w", command.CommandID, err)
		}
		decision.FindingRoutes = routes
	}
	return decision, nil
}

func concludedRoutes(command domain.Command) ([]domain.ConcludedRoute, error) {
	if command.Action == domain.ActionAdjudicateFindings {
		choices, err := decodeFindingRoutes(command.Message)
		if err != nil {
			return nil, err
		}
		routes := make([]domain.ConcludedRoute, len(choices))
		for index, choice := range choices {
			routes[index] = domain.ConcludedRoute{FindingID: choice.FindingID, Route: choice.Route}
		}
		return routes, nil
	}
	choices, err := decodeAlternativeChoices(command.Message)
	if err != nil {
		return nil, err
	}
	routes := make([]domain.ConcludedRoute, len(choices))
	for index, choice := range choices {
		routes[index] = domain.ConcludedRoute{FindingID: choice.FindingID, Route: choice.Route}
	}
	return routes, nil
}
