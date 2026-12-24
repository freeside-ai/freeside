package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/observe/availability"
	"github.com/freeside-ai/freeside/daemon/internal/observe/causecount"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	availabilityVersion       = "freeside-availability-v1"
	defaultAvailabilityPeriod = 168 * time.Hour
	hostTroubleItemPrefix     = "execution-host-trouble-"
	hostTroubleCodePrefix     = "execution_host_"
	operatorSettingsPrefix    = "cli:"
	executionPauseCodePrefix  = "execution_pause"
)

type availabilityOutput struct {
	Version      string    `json:"version"`
	AsOfRevision int64     `json:"as_of_revision"`
	AsOf         time.Time `json:"as_of"`
	availability.Report
}

type availabilitySelection struct {
	Period time.Duration
	End    *time.Time
}

func buildAvailabilitySelection(period time.Duration, end string, endSet bool) (availabilitySelection, error) {
	if period <= 0 {
		return availabilitySelection{}, fmt.Errorf("%w: -period must be positive", observe.ErrUsage)
	}
	selection := availabilitySelection{Period: period}
	if endSet {
		parsed, err := time.Parse(time.RFC3339, end)
		if err != nil {
			return availabilitySelection{}, fmt.Errorf("%w: -end must be an RFC 3339 time: %w", observe.ErrUsage, err)
		}
		selection.End = new(parsed.UTC())
	}
	return selection, nil
}

func availabilityQuery(selection availabilitySelection) url.Values {
	query := url.Values{"period": {selection.Period.String()}}
	if selection.End != nil {
		query.Set("end", selection.End.Format(time.RFC3339Nano))
	}
	return query
}

func parseAvailabilityQuery(query url.Values) (availabilitySelection, error) {
	rawPeriod, periodSet, err := optionalQueryParam(query, "period")
	if err != nil {
		return availabilitySelection{}, err
	}
	period := defaultAvailabilityPeriod
	if periodSet {
		if period, err = time.ParseDuration(rawPeriod); err != nil {
			return availabilitySelection{}, fmt.Errorf("%w: period must be a duration: %w", observe.ErrUsage, err)
		}
	}
	end, endSet, err := optionalQueryParam(query, "end")
	if err != nil {
		return availabilitySelection{}, err
	}
	return buildAvailabilitySelection(period, end, endSet)
}

func readAvailabilityFrom(
	ctx context.Context, st *store.Store, selection availabilitySelection,
) (availabilityOutput, error) {
	var out availabilityOutput
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		out, err = readAvailability(ctx, tx, selection, time.Now().UTC())
		return err
	})
	return out, err
}

func readAvailability(
	ctx context.Context, tx *store.ReadTx, selection availabilitySelection, asOf time.Time,
) (availabilityOutput, error) {
	end := asOf
	if selection.End != nil {
		end = *selection.End
	}
	window := causecount.Window{Start: end.Add(-selection.Period), End: end}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return availabilityOutput{}, err
	}
	in := availability.Input{Window: window, AsOf: asOf}
	if in.HoldHistorySince, err = tx.HoldsRecordedSince(ctx); err != nil {
		return availabilityOutput{}, err
	}
	readyAt, health, unplaced, err := readAvailabilityItems(ctx, tx)
	if err != nil {
		return availabilityOutput{}, err
	}
	in.Health, in.UnplacedItems = health, unplaced
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return availabilityOutput{}, fmt.Errorf("list tasks: %w", err)
	}
	runs, err := readAvailabilityRuns(ctx, tx, window, tasks)
	if err != nil {
		return availabilityOutput{}, err
	}
	in.CapacityHolds, in.OtherHolds = runs.capacity, runs.other
	if in.Tasks, err = readAvailabilityTasks(ctx, tx, tasks, readyAt, runs.admissions); err != nil {
		return availabilityOutput{}, err
	}
	if in.Stops, in.Drains, err = readAvailabilityTransitions(ctx, tx); err != nil {
		return availabilityOutput{}, err
	}
	if in.Settings, err = readAvailabilitySettings(ctx, tx); err != nil {
		return availabilityOutput{}, err
	}
	if in.OperatorActions, err = tx.OperatorConfigurationTimes(ctx); err != nil {
		return availabilityOutput{}, err
	}
	return availabilityOutput{
		Version: availabilityVersion, AsOfRevision: state.Revision, AsOf: asOf,
		Report: availability.Compute(in),
	}, nil
}

func readAvailabilityItems(
	ctx context.Context, tx *store.ReadTx,
) (map[domain.TaskID]time.Time, []availability.HealthItem, []domain.ItemID, error) {
	rows, err := tx.ListAttentionItemRows(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	readyAt := map[domain.TaskID]time.Time{}
	var health []availability.HealthItem
	unplaced := []domain.ItemID{}
	for _, row := range rows {
		if row.Err != nil {
			unplaced = append(unplaced, row.ID)
			continue
		}
		item := *row.Item
		if item.CreatedAt == nil {
			if item.Type == domain.AttentionSystemHealth || item.Type == domain.AttentionReadyForFinalReview {
				unplaced = append(unplaced, item.ID)
			}
			continue
		}
		switch {
		case item.Type == domain.AttentionReadyForFinalReview && item.Subject.TaskID != nil:
			task := *item.Subject.TaskID
			if first, seen := readyAt[task]; !seen || item.CreatedAt.Before(first) {
				readyAt[task] = *item.CreatedAt
			}
		case item.Type == domain.AttentionSystemHealth && item.Status != domain.StatusOpen && item.Conclusion == nil:
			unplaced = append(unplaced, item.ID)
		case item.Type == domain.AttentionSystemHealth:
			health = append(health, availabilityHealthItem(item))
		}
	}
	return readyAt, health, unplaced, nil
}

func availabilityHealthItem(item domain.AttentionItem) availability.HealthItem {
	out := availability.HealthItem{
		ItemID: item.ID, CreatedAt: *item.CreatedAt, Category: availabilityCategory(item),
		EndsOnlyAtStart: daemoncompose.IsExecutionConfigurationItem(item.ID),
	}
	if item.HealthDiagnostic != nil {
		out.Code = item.HealthDiagnostic.Code
		impairs := item.HealthDiagnostic.Impairs
		out.ImpairsAdmission = (impairs == domain.ImpairedCapabilityUnattendedAdmission ||
			impairs == domain.ImpairedCapabilityAgentCredential) &&
			!strings.HasPrefix(out.Code, executionPauseCodePrefix)
	}
	if out.Category == availability.CategoryAdvisory && strings.HasPrefix(out.Code, hostTroubleCodePrefix) {
		condition := strings.TrimPrefix(out.Code, hostTroubleCodePrefix)
		if rest, ok := strings.CutPrefix(string(item.ID), hostTroubleItemPrefix+condition+"-"); ok {
			if cut := strings.LastIndexByte(rest, '-'); cut > 0 && cut+1 < len(rest) && strings.Trim(rest[cut+1:], "0123456789") == "" {
				out.Host = rest[:cut]
			}
		}
	}
	if item.Conclusion != nil {
		out.Conclusion = &availability.Conclusion{
			Cause: item.Conclusion.Cause, At: item.Conclusion.ConcludedAt, Successor: item.Conclusion.SuccessorItemID,
		}
		if item.Conclusion.Decision != nil {
			out.Conclusion.Action = item.Conclusion.Decision.Action
		}
	}
	return out
}

const retiredRigLeasePresentCode = "rig_lease_present"

func availabilityCategory(item domain.AttentionItem) availability.Category {
	if item.Posture != nil && *item.Posture == domain.HealthPostureAdvisory {
		return availability.CategoryAdvisory
	}
	if item.BlockingSupersession != nil {
		return availability.CategoryConditional
	}
	if item.HealthDiagnostic == nil {
		return availability.CategoryInfrastructure
	}
	switch item.HealthDiagnostic.Code {
	case daemoncompose.StartChecksRunningCode:
		return availability.CategoryStartupChecks
	case string(daemoncompose.ExecutionPaused), string(daemoncompose.ExecutionAuthorityInUse),
		retiredRigLeasePresentCode, signet.UnattendedStoppedCode:
		return availability.CategoryIntentional
	case daemoncompose.ExecutionNotConfiguredCode, string(daemoncompose.ExecutionNoEnabledProject):
		return availability.CategoryDisabled
	}
	return availability.CategoryInfrastructure
}

type availabilityRuns struct {
	admissions map[domain.TaskID][]availability.Admission
	capacity   []availability.CapacityHold
	other      []availability.Hold
}

func readAvailabilityRuns(
	ctx context.Context, tx *store.ReadTx, window causecount.Window, tasks []store.Snapshotted[domain.Task],
) (availabilityRuns, error) {
	taskEnds := make(map[domain.TaskID][]time.Time, len(tasks))
	for _, task := range tasks {
		taskEnds[task.Value.ID] = taskWorkEnds(task.Value)
	}
	runEnds := map[domain.RunID][]time.Time{}
	runs, err := tx.ListRuns(ctx)
	if err != nil {
		return availabilityRuns{}, err
	}
	out := availabilityRuns{admissions: map[domain.TaskID][]availability.Admission{}}
	for _, snapshot := range runs {
		run := snapshot.Value
		runEnds[run.ID] = taskEnds[run.TaskID]
		executions, err := tx.ListRunExecutionAdmissionHistory(ctx, run.ID)
		if err != nil {
			return availabilityRuns{}, fmt.Errorf("run %q admissions: %w", run.ID, err)
		}
		reviews, err := tx.ListRunReviewAdmissions(ctx, run.ID)
		if err != nil {
			return availabilityRuns{}, fmt.Errorf("run %q review admissions: %w", run.ID, err)
		}
		if run.TaskID != "" {
			for _, admission := range executions {
				out.admissions[run.TaskID] = append(out.admissions[run.TaskID], availability.Admission{
					At: admission.AdmittedAt, Unattended: admission.OperatingMode == domain.ModeUnattended,
				})
			}
			for _, admission := range reviews {
				out.admissions[run.TaskID] = append(out.admissions[run.TaskID], availability.Admission{At: admission.AdmittedAt})
			}
		}
		hold, held, err := tx.GetRunHold(ctx, run.ID)
		if err != nil {
			return availabilityRuns{}, fmt.Errorf("run %q hold: %w", run.ID, err)
		}
		if held && hold.Reason == domain.HoldCordonedLaunchCap && hold.CordonedLaunch != nil {
			current := availability.CapacityHold{
				RunID: run.ID, Since: hold.FirstObservedAt, Until: waitEnd(hold.FirstObservedAt, nil, runEnds[run.ID]),
			}
			if everyHostClosed(*hold.CordonedLaunch) {
				current.LostObservedAt = &hold.LastObservedAt
			}
			out.capacity = append(out.capacity, current)
		}
	}
	spans, err := tx.ListRunHoldSpansBetween(ctx, window.Start, window.End)
	if err != nil {
		return availabilityRuns{}, err
	}
	for _, s := range spans {
		switch {
		case s.Reason != domain.HoldCordonedLaunchCap:
			out.other = append(out.other, availability.Hold{
				RunID: s.RunID, Reason: s.Reason, Since: s.FirstObservedAt,
				Until: waitEnd(s.FirstObservedAt, s.ClearedAt, runEnds[s.RunID]),
			})
		case s.ClearedAt != nil:
			out.capacity = append(out.capacity, availability.CapacityHold{
				RunID: s.RunID, Since: s.FirstObservedAt,
				Until: waitEnd(s.FirstObservedAt, s.ClearedAt, runEnds[s.RunID]),
			})
		}
	}
	return out, nil
}

func taskWorkEnds(task domain.Task) []time.Time {
	var out []time.Time
	if task.Cancellation != nil {
		out = append(out, task.Cancellation.RequestedAt)
	}
	for _, fact := range task.LifecycleFacts {
		if fact.Kind != domain.TaskLifecycleStarted {
			out = append(out, fact.RecordedAt)
		}
	}
	return out
}

func waitEnd(since time.Time, cleared *time.Time, workEnds []time.Time) *time.Time {
	end := cleared
	for _, at := range workEnds {
		if !at.Before(since) && (end == nil || at.Before(*end)) {
			end = &at
		}
	}
	return end
}

func everyHostClosed(hold domain.CordonedLaunchHold) bool {
	if len(hold.Hosts) == 0 {
		return false
	}
	for _, host := range hold.Hosts {
		if !slices.ContainsFunc(host.Conditions, domain.ExecutionHostCondition.ClosesEveryLaunch) {
			return false
		}
	}
	return true
}

func readAvailabilityTasks(
	ctx context.Context, tx *store.ReadTx, tasks []store.Snapshotted[domain.Task],
	readyAt map[domain.TaskID]time.Time, admissions map[domain.TaskID][]availability.Admission,
) ([]availability.Task, error) {
	submitted, err := tx.SubmittedTaskIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]availability.Task, 0, len(tasks))
	for _, snapshot := range tasks {
		task := snapshot.Value
		entry := availability.Task{
			TaskID: task.ID, CreatedAt: task.CreatedAt, Recorded: submitted[task.ID],
			Admissions: admissions[task.ID],
		}
		if task.Cancellation != nil {
			entry.CancelledAt = &task.Cancellation.RequestedAt
		}
		if at, ok := readyAt[task.ID]; ok {
			entry.ReadyAt = &at
		}
		out = append(out, entry)
	}
	return out, nil
}

func readAvailabilityTransitions(
	ctx context.Context, tx *store.ReadTx,
) ([]availability.Transition, []availability.Transition, error) {
	operations, err := tx.ListUnattendedOperationTransitions(ctx)
	if err != nil {
		return nil, nil, err
	}
	stops := make([]availability.Transition, 0, len(operations))
	for _, t := range operations {
		stops = append(stops, availability.Transition{At: t.OccurredAt, On: t.State == domain.UnattendedStopped})
	}
	drainRows, err := tx.ListUpdateDrainTransitions(ctx)
	if err != nil {
		return nil, nil, err
	}
	drains := make([]availability.Transition, 0, len(drainRows))
	for _, t := range drainRows {
		drains = append(drains, availability.Transition{At: t.OccurredAt, On: t.State == domain.UpdateDrainDraining})
	}
	return stops, drains, nil
}

func readAvailabilitySettings(ctx context.Context, tx *store.ReadTx) ([]availability.SettingsChange, error) {
	revisions, err := tx.InstanceSettingsRevisions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]availability.SettingsChange, 0, len(revisions))
	for _, revision := range revisions {
		effect, err := settingsEffect(revision)
		if err != nil {
			return nil, fmt.Errorf("instance settings revision %d: %w", revision.Revision, err)
		}
		out = append(out, availability.SettingsChange{
			Revision: revision.Revision, Section: revision.Section, At: revision.SetAt, Effect: effect,
		})
	}
	return out, nil
}

func settingsEffect(revision domain.InstanceSettingsRevision) (availability.SettingsEffect, error) {
	if revision.Section == domain.InstanceSectionExecutionPause {
		if revision.Cleared() {
			return availability.EffectPauseEnded, nil
		}
		settings, _, err := domain.DecodeInstanceSection(revision.Section, revision.Value)
		if err != nil {
			return "", err
		}
		byOperator := strings.HasPrefix(revision.SetBy, operatorSettingsPrefix)
		if settings.ExecutionPause.State == domain.ExecutionPauseReleased && !byOperator {
			return availability.EffectPauseReleased, nil
		}
		return availability.EffectPauseRequested, nil
	}
	if revision.Section == domain.InstanceSectionExecution {
		if revision.Cleared() {
			return availability.EffectExecutionOff, nil
		}
		settings, _, err := domain.DecodeInstanceSection(revision.Section, revision.Value)
		if err != nil {
			return "", err
		}
		if settings.Execution.Enabled {
			return availability.EffectExecutionOn, nil
		}
		return availability.EffectExecutionOff, nil
	}
	if strings.HasPrefix(revision.SetBy, operatorSettingsPrefix) {
		return availability.EffectOperatorSettings, nil
	}
	return availability.EffectDaemonSettings, nil
}
