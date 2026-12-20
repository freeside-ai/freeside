package signet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type (
	TaskTimeline        = taskTimelineData[domain.RunHoldObservation]
	TaskTimelineSection = taskSection[domain.RunHoldObservation]
	TaskTimelineRun     = taskRun[domain.RunHoldObservation]
	ClientTaskTimeline  = taskTimelineData[RunHold]
)

type taskTimelineData[H any] struct {
	AsOfRevision int64              `json:"as_of_revision"`
	AsOf         time.Time          `json:"as_of"`
	TaskID       domain.TaskID      `json:"task_id"`
	ProjectID    domain.ProjectID   `json:"project_id"`
	Name         domain.DisplayName `json:"name"`
	Events       []domain.TaskEvent `json:"events"`
	Sections     []taskSection[H]   `json:"sections"`
}

type taskSection[H any] struct {
	CampaignID *domain.CampaignID `json:"campaign_id"`
	Events     []domain.TaskEvent `json:"events"`
	Runs       []taskRun[H]       `json:"runs"`
}

type taskRun[H any] struct {
	RunID         domain.RunID          `json:"run_id"`
	Role          *domain.TaskRunRole   `json:"role"`
	AttemptNumber *int                  `json:"attempt_number"`
	AttemptReason *string               `json:"attempt_reason"`
	ParentRunID   *domain.RunID         `json:"parent_run_id"`
	SupersededBy  *domain.RunID         `json:"superseded_by"`
	Milestones    []domain.RunMilestone `json:"milestones"`
	Hold          *H                    `json:"hold"`
	Events        []domain.TaskEvent    `json:"events"`
	HoldHistory   []domain.RunHoldSpan  `json:"hold_history"`
	Clocks        *domain.RunClocks     `json:"clocks"`
}

type taskTimelineInput struct {
	run               domain.Run
	observation       domain.RunObservation
	attempt           *domain.ProductionAttempt
	facts             runProjectionFacts
	readiness         []domain.AttentionItem
	externalReentries []taskTimelineExternalReentry
	prBinding         *domain.WorkUnitPRBinding
}

type taskTimelineExternalReentry struct {
	successor   domain.PublicationSuccessor
	predecessor domain.AttentionItem
	pr          domain.PRReference
	finding     domain.Finding
}

func clientTaskTimeline(timeline TaskTimeline) ClientTaskTimeline {
	out := ClientTaskTimeline{
		AsOfRevision: timeline.AsOfRevision, AsOf: timeline.AsOf,
		TaskID: timeline.TaskID, ProjectID: timeline.ProjectID, Name: timeline.Name,
		Events: timeline.Events, Sections: make([]taskSection[RunHold], len(timeline.Sections)),
	}
	for i, section := range timeline.Sections {
		runs := make([]taskRun[RunHold], len(section.Runs))
		for j, run := range section.Runs {
			runs[j] = taskRun[RunHold]{
				RunID: run.RunID, Role: run.Role, AttemptNumber: run.AttemptNumber,
				AttemptReason: run.AttemptReason, ParentRunID: run.ParentRunID, SupersededBy: run.SupersededBy,
				Milestones: run.Milestones, Hold: runHold(run.Hold), Events: run.Events,
				HoldHistory: run.HoldHistory, Clocks: run.Clocks,
			}
		}
		out.Sections[i] = taskSection[RunHold]{CampaignID: section.CampaignID, Events: section.Events, Runs: runs}
	}
	return out
}

func (s *Service) GetTaskTimeline(ctx context.Context, id domain.TaskID) (ClientTaskTimeline, error) {
	var out TaskTimeline
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := requireVisibleTask(ctx, tx, id); err != nil {
			return err
		}
		var err error
		out, err = ReadTaskTimeline(ctx, tx, id, time.Now().UTC())
		return err
	})
	if err != nil {
		return ClientTaskTimeline{}, fmt.Errorf("get task %q timeline: %w", id, err)
	}
	return clientTaskTimeline(out), nil
}

func ReadTaskTimeline(
	ctx context.Context, tx *store.ReadTx, id domain.TaskID, asOf time.Time,
) (TaskTimeline, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return TaskTimeline{}, err
	}
	if err := validateServerState(state); err != nil {
		return TaskTimeline{}, err
	}
	snapshot, err := tx.GetTaskSnapshot(ctx, id)
	if err != nil {
		return TaskTimeline{}, err
	}
	out, err := loadedTaskTimeline(ctx, tx, state, snapshot, asOf)
	if err != nil {
		if !errors.Is(err, ErrRunObservationIntegrity) && store.IsRowVerdict(err) {
			err = fmt.Errorf("task history: %w: %w", ErrRunObservationIntegrity, err)
		}
		return TaskTimeline{}, err
	}
	return out, nil
}

type taskTimelineContext struct {
	runsByID   map[domain.RunID]store.Snapshotted[domain.Run]
	loadedRuns map[domain.RunID]loadedRun
	itemsByRun map[domain.RunID][]store.Snapshotted[domain.AttentionItem]
}

func loadedTaskTimeline(
	ctx context.Context, tx *store.ReadTx, state store.ServerState,
	snapshot store.Snapshotted[domain.Task], asOf time.Time,
) (TaskTimeline, error) {
	id := snapshot.Value.ID
	if err := validateSnapshot(state, snapshot.Snapshot); err != nil {
		return TaskTimeline{}, err
	}
	task := snapshot.Value
	names, err := tx.DisplayNamesFor(ctx, task.ProjectID, domain.Subject{Type: domain.SubjectTask, ID: domain.SubjectID(id), TaskID: &id})
	if err != nil {
		return TaskTimeline{}, err
	}
	task.Name = names.Task
	ids, err := tx.TaskRunIDs(ctx, id)
	if err != nil {
		return TaskTimeline{}, err
	}
	runsByID := make(map[domain.RunID]store.Snapshotted[domain.Run], len(ids))
	for _, runID := range ids {
		run, err := tx.GetRunSnapshot(ctx, runID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return TaskTimeline{}, fmt.Errorf("task run %s is unavailable: %w: %w", runID, ErrRunObservationIntegrity, err)
			}
			return TaskTimeline{}, err
		}
		if run.Value.TaskID != id {
			return TaskTimeline{}, fmt.Errorf("task run membership: %w", ErrRunObservationIntegrity)
		}
		runsByID[runID] = run
	}
	if len(runsByID) != len(ids) {
		return TaskTimeline{}, fmt.Errorf("task run membership: %w", ErrRunObservationIntegrity)
	}
	itemsByRun := make(map[domain.RunID][]store.Snapshotted[domain.AttentionItem], len(ids))
	loadedRuns := make(map[domain.RunID]loadedRun, len(ids))
	for _, runID := range ids {
		run := runsByID[runID]
		if err := validateSnapshot(state, run.Snapshot); err != nil {
			return TaskTimeline{}, err
		}
		items, err := tx.ListAttentionItemsForRun(ctx, runID)
		if err != nil {
			return TaskTimeline{}, err
		}
		loaded, err := loadRun(ctx, tx, state, run, items, nil)
		if err != nil {
			return TaskTimeline{}, err
		}
		itemsByRun[runID] = items
		loadedRuns[runID] = loaded
	}
	return taskTimelineFor(ctx, tx, state, task, ids, taskTimelineContext{
		runsByID:   runsByID,
		loadedRuns: loadedRuns,
		itemsByRun: itemsByRun,
	}, asOf)
}

func taskTimelineFor(
	ctx context.Context, tx *store.ReadTx, state store.ServerState,
	task domain.Task, ids []domain.RunID, timelineCtx taskTimelineContext, asOf time.Time,
) (TaskTimeline, error) {
	out, err := buildTaskTimelineFor(ctx, tx, state, task, ids, timelineCtx, asOf)
	if err != nil {
		if !errors.Is(err, ErrRunObservationIntegrity) && store.IsRowVerdict(err) {
			err = fmt.Errorf("task history: %w: %w", ErrRunObservationIntegrity, err)
		}
		return TaskTimeline{}, err
	}
	return out, nil
}

func buildTaskTimelineFor(
	ctx context.Context, tx *store.ReadTx, state store.ServerState,
	task domain.Task, ids []domain.RunID, timelineCtx taskTimelineContext, asOf time.Time,
) (TaskTimeline, error) {
	id := task.ID
	lines, err := tx.TaskLines(ctx, id)
	if err != nil {
		return TaskTimeline{}, asRunObservationIntegrityError(err)
	}
	var triage *domain.TaskTriage
	if record, found, err := tx.GetTaskTriage(ctx, id); err != nil {
		return TaskTimeline{}, asRunObservationIntegrityError(err)
	} else if found {
		triage = &record
	}
	runsByID := timelineCtx.runsByID
	if len(runsByID) != len(ids) {
		return TaskTimeline{}, fmt.Errorf("task run membership: %w", ErrRunObservationIntegrity)
	}
	inputs := make([]taskTimelineInput, 0, len(ids))
	for _, runID := range ids {
		run, ok := runsByID[runID]
		if !ok {
			return TaskTimeline{}, fmt.Errorf("task run %s is unavailable: %w", runID, ErrRunObservationIntegrity)
		}
		loaded, ok := timelineCtx.loadedRuns[runID]
		if !ok {
			return TaskTimeline{}, fmt.Errorf("task run %s is unavailable: %w", runID, ErrRunObservationIntegrity)
		}
		if loaded.reviewErr != nil {
			return TaskTimeline{}, loaded.reviewErr
		}
		if loaded.holdErr != nil {
			return TaskTimeline{}, loaded.holdErr
		}
		items := timelineCtx.itemsByRun[runID]
		input := taskTimelineInput{run: loaded.run, observation: loaded.observation, facts: loaded.facts}
		for _, storedItem := range items {
			item := storedItem.Value
			if item.Type != domain.AttentionReadyForFinalReview || item.Subject.RunID == nil || *item.Subject.RunID != runID {
				continue
			}
			if item.ProjectID != task.ProjectID || (item.Subject.TaskID != nil && *item.Subject.TaskID != task.ID) {
				return TaskTimeline{}, ErrRunObservationIntegrity
			}
			if item.CreatedAt == nil || item.ReadinessDetail == nil || item.Readiness == nil {
				continue
			}
			authenticated, err := taskTimelineReadinessBinding(ctx, tx, runID, item.ID)
			if err != nil {
				return TaskTimeline{}, asRunObservationIntegrityError(err)
			}
			if !authenticated {
				continue
			}
			input.readiness = append(input.readiness, item)
		}
		input.externalReentries, err = taskTimelineExternalReentries(ctx, tx, runID, items)
		if err != nil {
			return TaskTimeline{}, asRunObservationIntegrityError(err)
		}
		if run.Value.CampaignID != "" {
			attempt, err := tx.GetProductionAttempt(ctx, run.Value.CampaignID, run.Value.AttemptNumber)
			if err != nil {
				return TaskTimeline{}, err
			}
			if attempt.AttemptNumber == 1 && attempt.ApprovedSpecDigest != "" {
				if _, ok := runsByID[attempt.ImplementationRunID]; !ok {
					return TaskTimeline{}, fmt.Errorf("approved campaign %s lacks implementation run %s: %w",
						attempt.CampaignID, attempt.ImplementationRunID, ErrRunObservationIntegrity)
				}
			}
			input.attempt = &attempt
		}
		input.prBinding, err = taskTimelinePRBinding(ctx, tx, runID)
		if err != nil {
			return TaskTimeline{}, err
		}
		inputs = append(inputs, input)
	}
	return taskTimeline(task, lines, triage, inputs, state.Revision, asOf)
}

func taskTimelineReadinessBinding(ctx context.Context, tx *store.ReadTx, runID domain.RunID, itemID domain.ItemID) (bool, error) {
	binding, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if binding.RunID != runID {
		return false, domain.ErrParentKeyMismatch
	}
	if itemID == domain.ProductionReadyItemID(runID) && binding.PublicationInvocationID == domain.ProductionPublicationInvocationID(runID) {
		return true, nil
	}
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil {
		return false, err
	}
	for _, successor := range chain {
		if successor.ReadyItemID() == itemID && successor.PublicationID() == binding.PublicationInvocationID {
			return true, nil
		}
	}
	return false, domain.ErrParentKeyMismatch
}

func taskTimelineExternalReentries(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, items []store.Snapshotted[domain.AttentionItem],
) ([]taskTimelineExternalReentry, error) {
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil {
		return nil, err
	}
	var out []taskTimelineExternalReentry
	for _, successor := range chain {
		if successor.EffectiveOrigin() != domain.PublicationSuccessorExternalReview {
			continue
		}
		at := slices.IndexFunc(items, func(item store.Snapshotted[domain.AttentionItem]) bool {
			return item.Value.ID == successor.PredecessorItemID
		})
		if at < 0 {
			return nil, fmt.Errorf("external review re-entry withdrew missing item %s: %w", successor.PredecessorItemID, domain.ErrParentKeyMismatch)
		}
		predecessor := items[at].Value
		if predecessor.Type != domain.AttentionReadyForFinalReview || predecessor.Subject.RunID == nil || *predecessor.Subject.RunID != runID {
			return nil, fmt.Errorf("external review re-entry predecessor %s: %w", predecessor.ID, domain.ErrParentKeyMismatch)
		}
		if predecessor.Conclusion == nil {
			continue
		}
		if predecessor.Conclusion.Cause != domain.ConcludedBySupersession {
			return nil, fmt.Errorf("external review re-entry predecessor %s concluded by %s: %w",
				predecessor.ID, predecessor.Conclusion.Cause, domain.ErrParentKeyMismatch)
		}
		finding, err := tx.GetFinding(ctx, successor.ExternalFindingID)
		if err != nil {
			return nil, err
		}
		if finding.External == nil || finding.RunID != runID {
			return nil, fmt.Errorf("external review re-entry finding %s: %w", finding.ID, domain.ErrParentKeyMismatch)
		}
		binding, err := tx.GetReadyItemPRBinding(ctx, predecessor.ID)
		if err != nil {
			return nil, err
		}
		if binding.RunID != runID {
			return nil, fmt.Errorf("external review re-entry predecessor %s binding: %w", predecessor.ID, domain.ErrParentKeyMismatch)
		}
		out = append(out, taskTimelineExternalReentry{
			successor: successor, predecessor: predecessor, finding: finding,
			pr: domain.PRReference{Repo: binding.Repo, Number: binding.PRNumber},
		})
	}
	return out, nil
}

func taskTimelinePRBinding(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (*domain.WorkUnitPRBinding, error) {
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		if store.IsRowVerdict(err) {
			return nil, fmt.Errorf("task run %s declaration: %w: %w", runID, ErrRunObservationIntegrity, err)
		}
		return nil, err
	}
	binding, err := tx.GetWorkUnitPRBinding(ctx, declaration.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		if store.IsRowVerdict(err) {
			return nil, fmt.Errorf("task run %s PR binding: %w: %w", runID, ErrRunObservationIntegrity, err)
		}
		return nil, err
	}
	if _, err := authenticatedCompletionPRBinding(ctx, tx, runID, declaration.ID); err != nil {
		return nil, asRunObservationIntegrityError(err)
	}
	return &binding, nil
}

func taskTimeline(
	task domain.Task, lines []domain.TaskLine, triage *domain.TaskTriage,
	inputs []taskTimelineInput, revision int64, asOf time.Time,
) (TaskTimeline, error) {
	out := TaskTimeline{
		AsOfRevision: revision, AsOf: asOf, TaskID: task.ID, ProjectID: task.ProjectID, Name: task.Name,
		Events:   []domain.TaskEvent{{Kind: domain.TaskEventCreated, RecordedAt: task.CreatedAt}},
		Sections: []TaskTimelineSection{},
	}
	if err := orderTaskEvents(out.Events); err != nil {
		return TaskTimeline{}, err
	}
	groups := make(map[domain.CampaignID]*TaskTimelineSection)
	allocated := make(map[domain.CampaignID]time.Time)
	submitted := make(map[domain.RunID]time.Time)
	campaigns := []domain.CampaignID{}
	for _, input := range inputs {
		run := input.run
		if run.TaskID != task.ID || run.ProjectID != task.ProjectID {
			return TaskTimeline{}, ErrRunObservationIntegrity
		}
		at, observed := input.observation.SubmittedAt()
		submitted[run.ID] = at
		section := groups[run.CampaignID]
		if section == nil {
			section = &TaskTimelineSection{Events: []domain.TaskEvent{}, Runs: []TaskTimelineRun{}}
			if run.CampaignID != "" {
				section.CampaignID = &run.CampaignID
				campaigns = append(campaigns, run.CampaignID)
			}
			groups[run.CampaignID] = section
		}
		entry := TaskTimelineRun{
			RunID: run.ID, SupersededBy: input.facts.supersededBy, Hold: input.observation.Hold,
			Milestones: append([]domain.RunMilestone{}, input.observation.Milestones...), Events: []domain.TaskEvent{},
			HoldHistory: nonNilSlice(input.facts.holdHistory),
			Clocks:      domain.RunClocksOf(input.observation.Milestones, input.facts.finished, asOf),
		}
		if run.CampaignID != "" {
			if !observed || input.attempt == nil {
				return TaskTimeline{}, fmt.Errorf("campaign run %s lacks submission or attempt: %w", run.ID, ErrRunObservationIntegrity)
			}
			role := domain.TaskRunImplementation
			if input.attempt.SpecificationRunID == run.ID {
				role = domain.TaskRunSpecification
			}
			entry.Role, entry.AttemptNumber = &role, &run.AttemptNumber
			if run.AttemptReason != "" {
				entry.AttemptReason = &run.AttemptReason
			}
			if run.ParentRunID != "" {
				entry.ParentRunID = &run.ParentRunID
			}
			if role == domain.TaskRunSpecification && run.AttemptNumber == 1 {
				allocated[run.CampaignID] = at
				section.Events = append(section.Events, domain.TaskEvent{
					Kind: domain.TaskEventCampaignAllocated, RecordedAt: at,
					CampaignID: &run.CampaignID, SpecificationRunID: &run.ID,
				})
			}
			if role == domain.TaskRunImplementation && run.AttemptNumber == 1 {
				section.Events = append(section.Events, domain.TaskEvent{
					Kind: domain.TaskEventSpecificationApproved, RecordedAt: at,
					CampaignID: &run.CampaignID, RunID: &run.ID,
					ApprovedSpecDigest: &input.attempt.ApprovedSpecDigest,
					SpecificationRunID: &input.attempt.SpecificationRunID,
				})
			}
		} else if at.After(allocated[""]) {
			allocated[""] = at
		}
		if binding := input.prBinding; binding != nil {
			entry.Events = append(entry.Events, domain.TaskEvent{
				Kind: domain.TaskEventPROpened, RecordedAt: binding.RecordedAt, RunID: &run.ID, PRNumber: &binding.PRNumber,
				PRReference: &domain.PRReference{Repo: binding.Repo, Number: binding.PRNumber},
			})
		}
		if completion := input.facts.completion; completion != nil {
			entry.Events = append(entry.Events, domain.TaskEvent{
				Kind: domain.TaskEventPRMerged, RecordedAt: completion.RecordedAt, RunID: &run.ID,
				PRNumber: &completion.PRNumber, PRReference: &completion.PRReference,
				MergeCommitSHA: &completion.MergeCommitSHA,
			})
		}
		slices.SortStableFunc(entry.Milestones, func(a, b domain.RunMilestone) int { return b.RecordedAt.Compare(a.RecordedAt) })
		if err := orderTaskEvents(entry.Events); err != nil {
			return TaskTimeline{}, err
		}
		section.Runs = append(section.Runs, entry)
	}
	if !slices.Equal(campaigns, task.CampaignIDs) {
		return TaskTimeline{}, fmt.Errorf("task campaign membership: %w", ErrRunObservationIntegrity)
	}
	for campaignID, section := range groups {
		if campaignID != "" && allocated[campaignID].IsZero() {
			return TaskTimeline{}, fmt.Errorf("campaign %s lacks allocation evidence: %w", campaignID, ErrRunObservationIntegrity)
		}
		if err := orderTaskEvents(section.Events); err != nil {
			return TaskTimeline{}, err
		}
		slices.SortFunc(section.Runs, func(a, b TaskTimelineRun) int {
			return cmp.Or(submitted[b.RunID].Compare(submitted[a.RunID]), cmp.Compare(b.RunID, a.RunID))
		})
		out.Sections = append(out.Sections, *section)
	}
	slices.SortFunc(out.Sections, func(a, b TaskTimelineSection) int {
		var aID, bID domain.CampaignID
		if a.CampaignID != nil {
			aID = *a.CampaignID
		}
		if b.CampaignID != nil {
			bID = *b.CampaignID
		}
		return cmp.Or(allocated[bID].Compare(allocated[aID]), cmp.Compare(bID, aID))
	})
	events, err := taskHistoryEvents(task, lines, triage, inputs, out.Sections)
	if err != nil {
		return TaskTimeline{}, err
	}
	out.Events = events
	return out, nil
}

func orderTaskEvents(events []domain.TaskEvent) error {
	for _, event := range events {
		if err := event.Validate(); err != nil {
			return fmt.Errorf("task event: %w: %w", ErrRunObservationIntegrity, err)
		}
	}
	slices.SortStableFunc(events, func(a, b domain.TaskEvent) int { return b.RecordedAt.Compare(a.RecordedAt) })
	return nil
}
