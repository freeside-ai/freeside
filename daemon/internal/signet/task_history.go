package signet

import (
	"cmp"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func taskHistoryEvents(
	task domain.Task, lines []domain.TaskLine, triage *domain.TaskTriage,
	inputs []taskTimelineInput, sections []TaskTimelineSection,
) ([]domain.TaskEvent, error) {
	events := []domain.TaskEvent{{Kind: domain.TaskEventCreated, RecordedAt: task.CreatedAt}}
	for i, line := range lines {
		detail := domain.TaskEventTaskLine{
			LineID: line.ID, Role: line.Role, Version: line.Version,
			Source: line.Source, Provenance: line.Provenance,
		}
		detail.Agent, detail.Selection = choiceEncoding(line.Choice())
		if line.Version > 1 {
			detail.SupersededAgent, detail.SupersededSelection = choiceEncoding(lines[i-1].Choice())
		}
		events = append(events, domain.TaskEvent{Kind: domain.TaskEventTaskLineSet, RecordedAt: line.SetAt, Line: &detail})
	}
	if triage != nil {
		events = append(events, domain.TaskEvent{
			Kind: domain.TaskEventSpecifierTriaged, RecordedAt: triage.RecordedAt,
			Triage: &domain.TaskEventTriage{
				Outcome: triage.Outcome, Tier: triage.Tier, Reason: triage.Reason, Escalated: triage.Escalated,
			},
		})
	}
	for _, fact := range task.LifecycleFacts {
		var kind domain.TaskEventKind
		switch fact.Kind {
		case domain.TaskLifecycleStarted:
			kind = domain.TaskEventStarted
		case domain.TaskLifecycleCompleted:
			kind = domain.TaskEventCompleted
		case domain.TaskLifecycleAbandoned:
			kind = domain.TaskEventAbandoned
		case domain.TaskLifecycleOperatorCompleted:
			kind = domain.TaskEventOperatorCompleted
		}
		events = append(events, domain.TaskEvent{Kind: kind, RecordedAt: fact.RecordedAt, RunID: &fact.RunID, CampaignID: fact.CampaignID})
	}
	if cancellation := task.Cancellation; cancellation != nil {
		events = append(events, domain.TaskEvent{Kind: domain.TaskEventStopRequested, RecordedAt: cancellation.RequestedAt})
		if ack := cancellation.Acknowledgement; ack != nil {
			var kind domain.TaskEventKind
			switch ack.State {
			case domain.TaskCancellationConfirmed:
				kind = domain.TaskEventStopped
			case domain.TaskCancellationFailed:
				kind = domain.TaskEventStopFailed
			case domain.TaskCancellationRequested:
				return nil, ErrRunObservationIntegrity
			}
			events = append(events, domain.TaskEvent{Kind: kind, RecordedAt: ack.RecordedAt})
		}
	}
	for _, section := range sections {
		events = append(events, section.Events...)
		for _, run := range section.Runs {
			events = append(events, run.Events...)
		}
	}
	for _, input := range inputs {
		for _, milestone := range input.observation.Milestones {
			switch milestone.Kind {
			case domain.MilestoneRunSubmitted, domain.MilestoneInvocationStarted, domain.MilestoneTerminalRecorded,
				domain.MilestonePublicationReady, domain.MilestonePublicationBlocked,
				domain.MilestoneExecutionExportRecorded, domain.MilestoneVerificationStarted,
				domain.MilestoneVerificationPassed, domain.MilestoneVerificationFailed:
				events = append(events, domain.TaskEvent{Kind: domain.TaskEventRunMilestone, RecordedAt: milestone.RecordedAt, RunID: &input.run.ID, Milestone: &milestone})
			case domain.MilestoneInvocationAdmitted, domain.MilestoneExecutionOutcomeRecorded, domain.MilestoneWorkUnitCompleted:
			}
		}
		if review := input.facts.review; review != nil {
			for _, round := range review.Rounds {
				detail := domain.TaskEventReview{InvocationID: round.InvocationID, Round: round.Round, HeadSHA: round.HeadSHA, BaseSHA: round.BaseSHA}
				if round.RequestedAt != nil {
					events = append(events, domain.TaskEvent{Kind: domain.TaskEventReviewRequested, RecordedAt: *round.RequestedAt, RunID: &input.run.ID, Review: &detail})
				}
				if round.CompletedAt != nil {
					terminal := detail
					kind := domain.TaskEventReviewCompleted
					terminal.Outcome = round.Outcome
					if round.Failure != nil {
						kind, terminal.Failure = domain.TaskEventReviewFailed, &round.Failure.Class
					}
					events = append(events, domain.TaskEvent{Kind: kind, RecordedAt: *round.CompletedAt, RunID: &input.run.ID, Review: &terminal})
				}
			}
		}
		for _, item := range input.readiness {
			if item.CreatedAt == nil || item.ReadinessDetail == nil || item.Readiness == nil {
				continue
			}
			events = append(events, domain.TaskEvent{
				Kind: domain.TaskEventVerificationRecorded, RecordedAt: *item.CreatedAt, RunID: &input.run.ID,
				Verification: &domain.TaskEventVerification{ItemID: item.ID, Class: item.Readiness.Class, HeadSHA: item.ReadinessDetail.CandidateHead, BaseSHA: item.ReadinessDetail.Base.BaseSHA},
			})
		}
		for _, reentry := range input.externalReentries {
			events = append(events, domain.TaskEvent{
				Kind: domain.TaskEventExternalReviewReentered, RecordedAt: reentry.predecessor.Conclusion.ConcludedAt,
				RunID: &input.run.ID, PRNumber: &reentry.pr.Number, PRReference: &reentry.pr,
				ExternalReview: &domain.TaskEventExternalReview{
					ItemID: reentry.predecessor.ID, FindingID: reentry.finding.ID,
					ReviewerLogin: reentry.finding.External.ReviewerLogin,
					Round:         reentry.successor.ReviewRound, HeadSHA: reentry.finding.External.HeadSHA,
				},
			})
		}
	}
	if err := orderTaskEvents(events); err != nil {
		return nil, err
	}
	slices.SortStableFunc(events, func(a, b domain.TaskEvent) int {
		return cmp.Or(b.RecordedAt.Compare(a.RecordedAt), cmp.Compare(a.Kind, b.Kind),
			compareTiedLines(b, a), cmp.Compare(historyEventSource(a), historyEventSource(b)))
	})
	return events, nil
}

func compareTiedLines(a, b domain.TaskEvent) int {
	if a.Line == nil || b.Line == nil {
		return 0
	}
	return cmp.Or(
		cmp.Compare(slices.Index(domain.AllRoleNames, a.Line.Role), slices.Index(domain.AllRoleNames, b.Line.Role)),
		cmp.Compare(a.Line.Version, b.Line.Version))
}

func historyEventSource(event domain.TaskEvent) string {
	source := ""
	if event.CampaignID != nil {
		source += string(*event.CampaignID)
	}
	if event.RunID != nil {
		source += ":" + string(*event.RunID)
	}
	if event.Milestone != nil && event.Milestone.InvocationID != nil {
		source += ":" + string(*event.Milestone.InvocationID) + ":" + string(event.Milestone.Kind)
	}
	if event.Review != nil {
		source += ":" + string(event.Review.InvocationID)
	}
	if event.Verification != nil {
		source += ":" + string(event.Verification.ItemID)
	}
	if event.ExternalReview != nil {
		source += ":" + string(event.ExternalReview.ItemID) + ":" + string(event.ExternalReview.FindingID)
	}
	if event.Line != nil {
		source += ":" + string(event.Line.LineID)
	}
	return source
}
