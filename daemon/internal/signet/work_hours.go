package signet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
	_ "time/tzdata"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrWorkHoursProjectNotFound = errors.New("work hours project not found")

type WorkHoursRequest struct {
	Period    domain.WorkHoursPeriod
	ProjectID *domain.ProjectID
}

func (s *Service) WorkHours(ctx context.Context, request WorkHoursRequest) (domain.WorkHours, error) {
	var out domain.WorkHours
	var excluded []excludedRun
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		out, excluded, err = readWorkHours(ctx, tx, request, s.now)
		return err
	})
	if err != nil {
		return domain.WorkHours{}, fmt.Errorf("work hours: %w", err)
	}
	s.logExcludedRuns(excluded)
	return out, nil
}

func readWorkHours(
	ctx context.Context, tx *store.ReadTx, request WorkHoursRequest, now func() time.Time,
) (domain.WorkHours, []excludedRun, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return domain.WorkHours{}, nil, err
	}
	if err := validateServerState(state); err != nil {
		return domain.WorkHours{}, nil, err
	}
	if request.ProjectID != nil {
		if _, err := tx.GetProject(ctx, *request.ProjectID); errors.Is(err, store.ErrNotFound) {
			return domain.WorkHours{}, nil, fmt.Errorf("project %q: %w", *request.ProjectID, ErrWorkHoursProjectNotFound)
		} else if err != nil {
			return domain.WorkHours{}, nil, err
		}
	}
	holdsSince, err := tx.HoldsRecordedSince(ctx)
	if err != nil {
		return domain.WorkHours{}, nil, err
	}
	values, err := tx.ListRuns(ctx)
	if err != nil {
		return domain.WorkHours{}, nil, err
	}
	items, err := tx.ListAttentionItems(ctx)
	if err != nil {
		return domain.WorkHours{}, nil, err
	}
	var runs []domain.WorkHoursRun
	var excluded []excludedRun
	for _, value := range values {
		if request.ProjectID != nil && value.Value.ProjectID != *request.ProjectID {
			continue
		}
		if err := validateSnapshot(state, value.Snapshot); err != nil {
			return domain.WorkHours{}, nil, fmt.Errorf("run %q: %w", value.Value.ID, err)
		}
		run, _, err := workHoursRun(ctx, tx, state, value.Value, items)
		if errors.Is(err, ErrRunObservationIntegrity) {
			excluded = append(excluded, excludedRun{id: value.Value.ID, projectID: value.Value.ProjectID, err: err})
			continue
		}
		if err != nil {
			return domain.WorkHours{}, nil, fmt.Errorf("run %q: %w", value.Value.ID, err)
		}
		runs = append(runs, run)
	}
	plain := make([]domain.AttentionItem, 0, len(items))
	for _, item := range items {
		plain = append(plain, item.Value)
	}
	hours, err := domain.WorkHoursOf(domain.WorkHoursInput{
		Period: request.Period, AsOf: now().UTC(), ProjectID: request.ProjectID,
		HoldHistorySince: holdsSince, SkippedRunCount: len(excluded),
		Runs: runs, Items: plain,
	})
	if err != nil {
		return domain.WorkHours{}, nil, err
	}
	return hours, excluded, nil
}

func workHoursRun(
	ctx context.Context, tx *store.ReadTx, state store.ServerState, run domain.Run,
	items []store.Snapshotted[domain.AttentionItem],
) (domain.WorkHoursRun, *domain.CostSoFar, error) {
	observation, err := observeAuthenticatedRun(ctx, tx, state, run, items)
	if err != nil {
		return domain.WorkHoursRun{}, nil, err
	}
	facts, err := runProjectionFactsFor(ctx, tx, run, observation)
	if err != nil {
		return domain.WorkHoursRun{}, nil, asRunObservationIntegrityError(err)
	}
	if err := readTimelineTimeFacts(ctx, tx, run, observation, &facts); err != nil {
		return domain.WorkHoursRun{}, nil, err
	}
	return domain.WorkHoursRun{
		RunID: run.ID, TaskID: run.TaskID, Milestones: observation.Milestones,
		Finished: facts.finished, Holds: facts.holdHistory,
	}, facts.cost, nil
}

type RunBreakdownSelection struct {
	RunID  *domain.RunID
	TaskID *domain.TaskID
	Limit  int
}

type RunBreakdownData struct {
	AsOfRevision     int64
	AsOf             time.Time
	HoldHistorySince time.Time
	SkippedRunCount  int
	Runs             []RunBreakdownRunData
}

type RunBreakdownRunData struct {
	Run        domain.WorkHoursRun
	ProjectID  domain.ProjectID
	Items      []domain.AttentionItem
	Admissions []domain.InvocationAdmissionFacts
	Cost       *domain.CostSoFar
}

func ReadRunBreakdown(
	ctx context.Context, tx *store.ReadTx, selection RunBreakdownSelection, asOf time.Time,
) (RunBreakdownData, error) {
	if selection.RunID != nil && selection.TaskID != nil {
		return RunBreakdownData{}, errors.New("run breakdown selection cannot name both a run and a task")
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return RunBreakdownData{}, err
	}
	if err := validateServerState(state); err != nil {
		return RunBreakdownData{}, err
	}
	holdsSince, err := tx.HoldsRecordedSince(ctx)
	if err != nil {
		return RunBreakdownData{}, err
	}
	asOf = asOf.UTC()
	if selection.RunID != nil {
		return readSingleRunBreakdown(ctx, tx, state, *selection.RunID, holdsSince, asOf)
	}
	return readMultiRunBreakdown(ctx, tx, state, selection, holdsSince, asOf)
}

func readSingleRunBreakdown(
	ctx context.Context, tx *store.ReadTx, state store.ServerState,
	runID domain.RunID, holdsSince, asOf time.Time,
) (RunBreakdownData, error) {
	snapshot, err := tx.GetRunSnapshot(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return RunBreakdownData{}, fmt.Errorf("run %q: %w", runID, err)
	}
	if err != nil {
		return RunBreakdownData{}, err
	}
	if err := validateSnapshot(state, snapshot.Snapshot); err != nil {
		return RunBreakdownData{}, fmt.Errorf("run %q: %w", runID, err)
	}
	items, err := tx.ListAttentionItemsForRun(ctx, runID)
	if err != nil {
		return RunBreakdownData{}, err
	}
	whRun, cost, err := workHoursRun(ctx, tx, state, snapshot.Value, items)
	if err != nil {
		return RunBreakdownData{}, fmt.Errorf("run %q: %w", runID, err)
	}
	admissions, err := runAdmissionFacts(ctx, tx, runID)
	if err != nil {
		return RunBreakdownData{}, fmt.Errorf("run %q admissions: %w", runID, asRunObservationIntegrityError(err))
	}
	return RunBreakdownData{
		AsOfRevision:     state.Revision,
		AsOf:             asOf,
		HoldHistorySince: holdsSince,
		Runs: []RunBreakdownRunData{{
			Run:        whRun,
			ProjectID:  snapshot.Value.ProjectID,
			Items:      plainAttentionItems(items),
			Admissions: admissions,
			Cost:       cost,
		}},
	}, nil
}

type runBreakdownCandidate struct {
	run       domain.WorkHoursRun
	projectID domain.ProjectID
	items     []domain.AttentionItem
	cost      *domain.CostSoFar
	start     time.Time
}

func readMultiRunBreakdown(
	ctx context.Context, tx *store.ReadTx, state store.ServerState,
	selection RunBreakdownSelection, holdsSince, asOf time.Time,
) (RunBreakdownData, error) {
	var snapshots []store.Snapshotted[domain.Run]
	var itemsByRun map[domain.RunID][]store.Snapshotted[domain.AttentionItem]
	var skipped int

	if selection.TaskID != nil {
		taskID := *selection.TaskID
		taskSnapshot, err := tx.GetTaskSnapshot(ctx, taskID)
		if errors.Is(err, store.ErrNotFound) {
			return RunBreakdownData{}, fmt.Errorf("task %q: %w", taskID, err)
		}
		if err != nil {
			return RunBreakdownData{}, err
		}
		if err := validateSnapshot(state, taskSnapshot.Snapshot); err != nil {
			return RunBreakdownData{}, fmt.Errorf("task %q: %w", taskID, err)
		}
		runIDs, err := tx.TaskRunIDs(ctx, taskID)
		if err != nil {
			return RunBreakdownData{}, err
		}
		snapshots = make([]store.Snapshotted[domain.Run], 0, len(runIDs))
		itemsByRun = make(map[domain.RunID][]store.Snapshotted[domain.AttentionItem], len(runIDs))
		for _, runID := range runIDs {
			snap, err := tx.GetRunSnapshot(ctx, runID)
			if errors.Is(err, store.ErrNotFound) {
				return RunBreakdownData{}, fmt.Errorf("task run membership: %w", ErrRunObservationIntegrity)
			}
			if err != nil {
				return RunBreakdownData{}, err
			}
			if snap.Value.TaskID != taskID {
				return RunBreakdownData{}, fmt.Errorf("task run membership: %w", ErrRunObservationIntegrity)
			}
			runItems, err := tx.ListAttentionItemsForRun(ctx, runID)
			if err != nil {
				return RunBreakdownData{}, err
			}
			snapshots = append(snapshots, snap)
			itemsByRun[runID] = runItems
		}
	} else {
		var err error
		snapshots, err = tx.ListRuns(ctx)
		if err != nil {
			return RunBreakdownData{}, err
		}
		allItems, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return RunBreakdownData{}, err
		}
		itemsByRun = make(map[domain.RunID][]store.Snapshotted[domain.AttentionItem])
		for _, item := range allItems {
			if item.Value.Subject.RunID != nil {
				runID := *item.Value.Subject.RunID
				itemsByRun[runID] = append(itemsByRun[runID], item)
			}
		}
	}

	candidates := make([]runBreakdownCandidate, 0, len(snapshots))
	for _, snap := range snapshots {
		if err := validateSnapshot(state, snap.Snapshot); err != nil {
			return RunBreakdownData{}, fmt.Errorf("run %q: %w", snap.Value.ID, err)
		}
		runItems := itemsByRun[snap.Value.ID]
		whRun, cost, err := workHoursRun(ctx, tx, state, snap.Value, runItems)
		if errors.Is(err, ErrRunObservationIntegrity) {
			skipped++
			continue
		}
		if err != nil {
			return RunBreakdownData{}, fmt.Errorf("run %q: %w", snap.Value.ID, err)
		}
		candidates = append(candidates, runBreakdownCandidate{
			run:       whRun,
			projectID: snap.Value.ProjectID,
			items:     plainAttentionItems(runItems),
			cost:      cost,
			start:     runBreakdownStart(whRun, asOf),
		})
	}
	slices.SortFunc(candidates, func(a, b runBreakdownCandidate) int {
		return cmp.Or(b.start.Compare(a.start), cmp.Compare(a.run.RunID, b.run.RunID))
	})

	capHint := len(candidates)
	if selection.Limit > 0 && selection.Limit < capHint {
		capHint = selection.Limit
	}
	kept := make([]RunBreakdownRunData, 0, capHint)
	for _, c := range candidates {
		if selection.Limit > 0 && len(kept) >= selection.Limit {
			break
		}
		admissions, err := runAdmissionFacts(ctx, tx, c.run.RunID)
		if err != nil {
			err = asRunObservationIntegrityError(err)
			if errors.Is(err, ErrRunObservationIntegrity) {
				skipped++
				continue
			}
			return RunBreakdownData{}, fmt.Errorf("run %q admissions: %w", c.run.RunID, err)
		}
		kept = append(kept, RunBreakdownRunData{
			Run:        c.run,
			ProjectID:  c.projectID,
			Items:      c.items,
			Admissions: admissions,
			Cost:       c.cost,
		})
	}
	return RunBreakdownData{
		AsOfRevision:     state.Revision,
		AsOf:             asOf,
		HoldHistorySince: holdsSince,
		SkippedRunCount:  skipped,
		Runs:             kept,
	}, nil
}

func plainAttentionItems(items []store.Snapshotted[domain.AttentionItem]) []domain.AttentionItem {
	out := make([]domain.AttentionItem, len(items))
	for i, item := range items {
		out[i] = item.Value
	}
	return out
}

func runBreakdownStart(run domain.WorkHoursRun, asOf time.Time) time.Time {
	clocks := domain.RunClocksOf(run.Milestones, run.Finished, asOf)
	if clocks == nil {
		return time.Time{}
	}
	return clocks.StartedAt
}

func (h httpHandler) getWorkHours(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	request, err := parseWorkHoursRequest(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: err.Error()})
		return
	}
	hours, err := h.service.WorkHours(r.Context(), request)
	if errors.Is(err, ErrWorkHoursProjectNotFound) {
		writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, hours)
}

func parseWorkHoursRequest(query url.Values) (WorkHoursRequest, error) {
	from, err := requiredQueryValue(query, "from")
	if err != nil {
		return WorkHoursRequest{}, err
	}
	fromDate, err := time.Parse(time.DateOnly, from)
	if err != nil || fromDate.Year() < 1 {
		return WorkHoursRequest{}, errors.New("from must be a calendar date, YYYY-MM-DD")
	}
	rawDays, err := requiredQueryValue(query, "days")
	if err != nil {
		return WorkHoursRequest{}, err
	}
	days, err := strconv.Atoi(rawDays)
	if err != nil || days < 1 || days > domain.MaxWorkHoursDays {
		return WorkHoursRequest{}, fmt.Errorf("days must be an integer from 1 to %d", domain.MaxWorkHoursDays)
	}
	if !domain.WorkHoursPeriodInRange(fromDate, days) {
		return WorkHoursRequest{}, errors.New("the period must end by 9999-12-30")
	}
	zone, err := requiredQueryValue(query, "time_zone")
	if err != nil {
		return WorkHoursRequest{}, err
	}
	location, err := time.LoadLocation(zone)
	if zone == "Local" || err != nil {
		return WorkHoursRequest{}, fmt.Errorf("time_zone %q is not a known IANA time zone", zone)
	}
	request := WorkHoursRequest{
		Period: domain.WorkHoursPeriod{From: fromDate, Days: days, Location: location},
	}
	if _, present := query["project_id"]; present {
		project, err := requiredQueryValue(query, "project_id")
		if err != nil {
			return WorkHoursRequest{}, err
		}
		request.ProjectID = new(domain.ProjectID(project))
	}
	return request, nil
}

func requiredQueryValue(query url.Values, name string) (string, error) {
	values := query[name]
	switch {
	case len(values) == 0:
		return "", fmt.Errorf("%s is required", name)
	case len(values) > 1:
		return "", fmt.Errorf("%s must be given once", name)
	case values[0] == "":
		return "", fmt.Errorf("%s must not be empty", name)
	}
	return values[0], nil
}
