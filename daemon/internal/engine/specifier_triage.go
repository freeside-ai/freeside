package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const triageSourceUnavailable = "source_unavailable"

func (e *Engine) triageSpecifier(
	ctx context.Context, selection AgentSelection, runID domain.RunID, now func() time.Time,
) error {
	var run domain.Run
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, runID)
		return err
	}); err != nil {
		return err
	}
	if run.TaskID == "" {
		return nil
	}
	lineup, err := selection.Tree.ResolveLineup()
	if err != nil {
		return nil
	}
	line, ok := lineup.Line(domain.RoleSpecifier)
	if !ok {
		return nil
	}
	counterpart, ok := lineup.EscalatedCounterpart(domain.RoleSpecifier, line.Names.Enrollment)
	if !ok {
		return nil
	}
	if needed, err := e.specifierTriageNeeded(ctx, run.TaskID); err != nil || !needed {
		return err
	}
	counterpartSelection := counterpart.TaskLineSelection()
	e.wake.afterDone(&e.offPassWakes, e.triages.Go(run.TaskID, func() {
		needed, err := e.specifierTriageNeeded(ctx, run.TaskID)
		if err == nil && needed {
			err = e.recordSpecifierTriage(ctx, run, lineup, counterpartSelection, now)
		}
		if err != nil && ctx.Err() == nil {
			e.triageOutcomes.record(false, fmt.Errorf("specifier triage for task %s: %w", run.TaskID, err))
		}
	}))
	return errSpecifierTriagePending
}

var errSpecifierTriagePending = errors.New("specifier triage in progress")

func (e *Engine) recordSpecifierTriage(
	ctx context.Context, run domain.Run, lineup domain.Lineup,
	counterpartSelection domain.TaskLineSelection, now func() time.Time,
) error {
	record, err := e.callTriager(ctx, run, lineup)
	if err != nil {
		return err
	}
	record.RecordedAt = now()
	var escalateTo *domain.TaskLineSelection
	if record.Escalated {
		escalateTo = &counterpartSelection
	}
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.RecordSpecifierTriage(ctx, record, escalateTo)
		return err
	})
	if errors.Is(err, domain.ErrDuplicate) || errors.Is(err, domain.ErrTaskLineInconsistent) {
		return nil
	}
	if err != nil {
		return err
	}
	e.logger.Info("specifier triaged", "task_id", record.TaskID, "run_id", run.ID,
		"outcome", record.Outcome, "escalated", record.Escalated)
	return nil
}

func (e *Engine) specifierTriageNeeded(ctx context.Context, taskID domain.TaskID) (bool, error) {
	needed := false
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, found, err := tx.GetTaskTriage(ctx, taskID); err != nil || found {
			return err
		}
		lines, err := tx.TaskLines(ctx, taskID)
		if err != nil {
			return err
		}
		for _, line := range lines {
			if line.Role == domain.RoleSpecifier {
				return nil
			}
		}
		admitted, err := specifierAdmitted(ctx, tx, taskID)
		if err != nil || admitted {
			return err
		}
		needed = true
		return nil
	})
	return needed, err
}

func specifierAdmitted(ctx context.Context, tx *store.ReadTx, taskID domain.TaskID) (bool, error) {
	runIDs, err := tx.TaskRunIDs(ctx, taskID)
	if err != nil {
		return false, err
	}
	for _, runID := range runIDs {
		admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, runID)
		if err != nil {
			return false, err
		}
		for _, admission := range admissions {
			if admission.StageID == specificationStageID(runID) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (e *Engine) callTriager(ctx context.Context, run domain.Run, lineup domain.Lineup) (domain.TaskTriage, error) {
	failed := func(outcome domain.TriageOutcome, reason string) domain.TaskTriage {
		return domain.TaskTriage{
			TaskID: run.TaskID, Outcome: outcome, Reason: &reason,
			Escalated: domain.TriageEscalates(outcome, nil),
		}
	}
	if _, ok := lineup.Line(domain.RoleTriager); !ok {
		return domain.TaskTriage{
			TaskID: run.TaskID, Outcome: domain.TriageOutcomeNoTriagerLine,
			Escalated: domain.TriageEscalates(domain.TriageOutcomeNoTriagerLine, nil),
		}, nil
	}
	if !e.inference.SupportsSite(inference.TriagerSiteID) {
		return failed(domain.TriageOutcomeNoTriagerLine, string(inference.FallbackRoleSourceAbsent)), nil
	}
	var (
		task    domain.Task
		project domain.Project
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if task, err = tx.GetTask(ctx, run.TaskID); err != nil {
			return err
		}
		project, err = tx.GetProject(ctx, run.ProjectID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return domain.TaskTriage{}, err
	}
	var source taskSource
	if e.specification != nil {
		var err error
		source, err = e.readTriageSource(ctx, run, task, domain.InvocationID("task-triager-"+string(task.ID)),
			"Choose the specifier's tier from the issue's requested outcome")
		if errors.Is(err, errTaskSourceUnavailable) {
			e.logger.Warn("specifier triage source unavailable", "task_id", task.ID, "error", err)
			return failed(domain.TriageOutcomeCallFailed, triageSourceUnavailable), nil
		}
		if err != nil {
			return domain.TaskTriage{}, err
		}
	}
	input := inference.TriagerInput{
		Project: string(run.ProjectID), RootLineage: string(run.ID), ProjectName: project.Repo,
		IssueTitle: source.IssueTitle, IssueBody: source.IssueBody,
		IssueLabels: strings.Join(source.IssueLabels, "\n"), SourceText: source.Text,
	}
	truncateForSite(inference.TriagerSite(inference.Budget{}).MaxInputBytes,
		&input.IssueTitle, &input.IssueLabels, &input.SourceText, &input.IssueBody)
	answer, reason, err := e.inference.TriageSpecifier(ctx, input)
	if err != nil {
		return domain.TaskTriage{}, err
	}
	if reason != "" {
		return failed(inference.TriageFallbackOutcome(reason), string(reason)), nil
	}
	return domain.TaskTriage{
		TaskID: run.TaskID, Outcome: domain.TriageOutcomeAnswered, Tier: &answer.Tier, Reason: &answer.Reason,
		Escalated: domain.TriageEscalates(domain.TriageOutcomeAnswered, &answer.Tier),
	}, nil
}

func (e *Engine) readTriageSource(
	ctx context.Context, run domain.Run, task domain.Task, invocation domain.InvocationID, purpose string,
) (taskSource, error) {
	source, err := e.readTaskSource(ctx, run, task, invocation, purpose)
	if err != nil || task.Source == nil || task.Source.Kind != domain.SpecificationSourceWorkItemArtifact {
		return source, err
	}
	var issue *domain.IssueSubjectRef
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		issue, err = managedSourceIssue(ctx, tx, run.ProjectID, []byte(source.Text))
		return err
	}); err != nil {
		return taskSource{}, err
	}
	if issue == nil {
		return source, nil
	}
	return e.readIssueSource(ctx, run, *issue, invocation, purpose)
}
