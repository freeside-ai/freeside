package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/observe/runbreakdown"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	runBreakdownVersion      = "freeside-run-breakdown-v1"
	defaultRunBreakdownLimit = 20
	maxRunBreakdownLimit     = 200
)

type runBreakdownOutput struct {
	Version      string    `json:"version"`
	AsOfRevision int64     `json:"as_of_revision"`
	AsOf         time.Time `json:"as_of"`
	runbreakdown.Report
}

func buildRunBreakdownSelection(
	runID string, runSet bool, taskID string, taskSet bool, limit int, limitSet bool,
) (signet.RunBreakdownSelection, error) {
	if runSet && runID == "" {
		return signet.RunBreakdownSelection{}, fmt.Errorf("%w: -run must not be empty", observe.ErrUsage)
	}
	if taskSet && taskID == "" {
		return signet.RunBreakdownSelection{}, fmt.Errorf("%w: -task must not be empty", observe.ErrUsage)
	}
	if runSet && taskSet {
		return signet.RunBreakdownSelection{}, fmt.Errorf("%w: -run and -task are mutually exclusive", observe.ErrUsage)
	}
	if runSet && limitSet {
		return signet.RunBreakdownSelection{}, fmt.Errorf("%w: -limit cannot be used with -run", observe.ErrUsage)
	}
	if runSet {
		return signet.RunBreakdownSelection{RunID: new(domain.RunID(runID))}, nil
	}
	effectiveLimit := defaultRunBreakdownLimit
	if limitSet {
		if limit < 1 || limit > maxRunBreakdownLimit {
			return signet.RunBreakdownSelection{}, fmt.Errorf(
				"%w: -limit must be between 1 and %d", observe.ErrUsage, maxRunBreakdownLimit,
			)
		}
		effectiveLimit = limit
	}
	selection := signet.RunBreakdownSelection{Limit: effectiveLimit}
	if taskSet {
		selection.TaskID = new(domain.TaskID(taskID))
	}
	return selection, nil
}

func runBreakdownQuery(selection signet.RunBreakdownSelection) url.Values {
	query := url.Values{}
	if selection.RunID != nil {
		query.Set("run_id", string(*selection.RunID))
		return query
	}
	if selection.TaskID != nil {
		query.Set("task_id", string(*selection.TaskID))
	}
	if selection.Limit > 0 {
		query.Set("limit", strconv.Itoa(selection.Limit))
	}
	return query
}

func parseRunBreakdownQuery(query url.Values) (signet.RunBreakdownSelection, error) {
	runID, runSet, err := optionalQueryParam(query, "run_id")
	if err != nil {
		return signet.RunBreakdownSelection{}, err
	}
	taskID, taskSet, err := optionalQueryParam(query, "task_id")
	if err != nil {
		return signet.RunBreakdownSelection{}, err
	}
	rawLimit, limitSet, err := optionalQueryParam(query, "limit")
	if err != nil {
		return signet.RunBreakdownSelection{}, err
	}
	var limit int
	if limitSet {
		limit, err = strconv.Atoi(rawLimit)
		if err != nil {
			return signet.RunBreakdownSelection{}, fmt.Errorf(
				"%w: limit must be an integer between 1 and %d", observe.ErrUsage, maxRunBreakdownLimit,
			)
		}
	}
	return buildRunBreakdownSelection(runID, runSet, taskID, taskSet, limit, limitSet)
}

func optionalQueryParam(query url.Values, name string) (string, bool, error) {
	values, present := query[name]
	if !present {
		return "", false, nil
	}
	if len(values) > 1 {
		return "", false, fmt.Errorf("%w: %s must be given once", observe.ErrUsage, name)
	}
	if values[0] == "" {
		return "", false, fmt.Errorf("%w: %s must not be empty", observe.ErrUsage, name)
	}
	return values[0], true, nil
}

func readRunBreakdownFrom(
	ctx context.Context, st *store.Store, selection signet.RunBreakdownSelection,
) (runBreakdownOutput, error) {
	var out runBreakdownOutput
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		out, err = readRunBreakdown(ctx, tx, selection, time.Now().UTC())
		return err
	})
	return out, err
}

func readRunBreakdown(
	ctx context.Context, tx *store.ReadTx, selection signet.RunBreakdownSelection, asOf time.Time,
) (runBreakdownOutput, error) {
	data, err := signet.ReadRunBreakdown(ctx, tx, selection, asOf)
	if err != nil {
		return runBreakdownOutput{}, err
	}
	runs := make([]runbreakdown.RunInput, len(data.Runs))
	for i, run := range data.Runs {
		runs[i] = runbreakdown.RunInput{
			Run:        run.Run,
			ProjectID:  run.ProjectID,
			Items:      run.Items,
			Admissions: run.Admissions,
			Cost:       run.Cost,
		}
	}
	report := runbreakdown.Compute(runbreakdown.Input{
		AsOf:             data.AsOf,
		HoldHistorySince: data.HoldHistorySince,
		SkippedRunCount:  data.SkippedRunCount,
		IncludeSegments:  selection.RunID != nil,
		Runs:             runs,
	})
	return runBreakdownOutput{
		Version:      runBreakdownVersion,
		AsOfRevision: data.AsOfRevision,
		AsOf:         data.AsOf,
		Report:       report,
	}, nil
}
