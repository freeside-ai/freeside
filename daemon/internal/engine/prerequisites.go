package engine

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

func (r specificationRequest) prerequisites() []int {
	if r.Prefetched || r.WorkUnit == nil {
		return nil
	}
	return r.WorkUnit.DependsOnIssues
}

func refuseUnusablePrerequisites(ctx context.Context, tx *store.ReadTx, spec SpecificationRunSpec) error {
	if spec.WorkUnit == nil || len(spec.WorkUnit.DependsOnIssues) == 0 {
		return nil
	}
	issues := spec.WorkUnit.DependsOnIssues
	scope, err := researchScope(ctx, tx, spec.ProjectID)
	if err != nil {
		return err
	}
	if scope.RepositoryID <= 0 {
		return fmt.Errorf("project %q: %w", spec.ProjectID, domain.ErrPrerequisiteRepositoryUnbound)
	}
	source, err := managedSourceIssue(ctx, tx, spec.ProjectID, spec.SourceBytes)
	if err != nil {
		return err
	}
	if source != nil && slices.Contains(issues, source.IssueNumber) {
		return fmt.Errorf("issue #%d: %w", source.IssueNumber, domain.ErrPrerequisiteOwnIssue)
	}
	if bound := spec.WorkUnit.BoundIssue; bound != nil && slices.Contains(issues, *bound) {
		return fmt.Errorf("issue #%d: %w", *bound, domain.ErrPrerequisiteOwnIssue)
	}
	return nil
}

func (e *Engine) holdForPrerequisites(
	ctx context.Context, entry store.QueueEntry, run domain.Run, request specificationRequest,
) (bool, error) {
	if len(request.prerequisites()) == 0 {
		return false, nil
	}
	var stopped bool
	var unmerged []domain.UnmergedPrerequisite
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if stopped, err = runTaskHasStop(ctx, tx, run.ID); err != nil || stopped {
			return err
		}
		if launched, err := taskLaunched(ctx, tx, run); err != nil || launched {
			return err
		}
		project, err := prerequisiteProject(ctx, tx, run)
		if err != nil {
			return err
		}
		unmerged, err = tx.UnmergedPrerequisites(ctx, project.RepositoryID, request.prerequisites(), entry.CreatedAt)
		return err
	}); err != nil {
		return false, err
	}
	if stopped {
		return true, nil
	}
	if len(unmerged) == 0 {
		return false, e.endPrerequisiteHold(ctx, run.ID)
	}
	return true, e.observeRefusalHold(ctx, run.ID, request.InvocationID,
		&domain.PrerequisitesUnmergedError{Hold: domain.PrerequisiteHold{Issues: unmerged}})
}

func (e *Engine) endPrerequisiteHold(ctx context.Context, runID domain.RunID) error {
	var held bool
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		hold, ok, err := tx.GetRunHold(ctx, runID)
		held = ok && hold.Reason == domain.HoldPrerequisitesUnmerged
		return err
	}); err != nil || !held {
		return err
	}
	e.pace.forget("hold:" + string(runID))
	return e.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ClearRunHoldCause(ctx, runID, domain.HoldPrerequisitesUnmerged)
	})
}

func prerequisiteProject(ctx context.Context, tx *store.ReadTx, run domain.Run) (domain.Project, error) {
	project, err := tx.GetProject(ctx, run.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Project{}, nil
	}
	return project, err
}

func taskLaunched(ctx context.Context, tx *store.ReadTx, run domain.Run) (bool, error) {
	runIDs := []domain.RunID{run.ID}
	if run.TaskID != "" {
		var err error
		if runIDs, err = tx.TaskRunIDs(ctx, run.TaskID); err != nil {
			return false, err
		}
	}
	for _, id := range runIDs {
		taskRun, err := tx.GetRun(ctx, id)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(taskRun.Stages, func(stage domain.Stage) bool { return len(stage.Attempts) != 0 }) {
			return true, nil
		}
	}
	return false, nil
}

type PrerequisiteWatch struct {
	Repo          string
	RepositoryID  int64
	IssueNumber   int
	ObservedSince time.Time
}

func (e *Engine) PrerequisiteWatches(ctx context.Context) ([]PrerequisiteWatch, error) {
	var pending []store.QueueEntry
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.ListPendingOutbox(ctx, KindSpecificationInvocationRequested)
		return err
	}); err != nil {
		return nil, err
	}
	var watches []PrerequisiteWatch
	for _, entry := range pending {
		request, binding, err := e.loadSpecificationBinding(ctx, entry)
		if err != nil {
			e.logger.Warn("a pending specification's prerequisites are unread",
				"invocation", entry.IdempotencyKey, "error", err)
			continue
		}
		if len(request.prerequisites()) == 0 {
			continue
		}
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			if stopped, err := runTaskHasStop(ctx, tx, binding.run.ID); err != nil || stopped {
				return err
			}
			if launched, err := taskLaunched(ctx, tx, binding.run); err != nil || launched {
				return err
			}
			project, err := prerequisiteProject(ctx, tx, binding.run)
			if err != nil || project.RepositoryID <= 0 {
				return err
			}
			for _, issue := range request.prerequisites() {
				watches = append(watches, PrerequisiteWatch{
					Repo: project.Repo, RepositoryID: project.RepositoryID, IssueNumber: issue,
					ObservedSince: entry.CreatedAt,
				})
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(watches, func(a, b PrerequisiteWatch) int {
		return cmp.Or(cmp.Compare(a.RepositoryID, b.RepositoryID), cmp.Compare(a.Repo, b.Repo),
			cmp.Compare(a.IssueNumber, b.IssueNumber), b.ObservedSince.Compare(a.ObservedSince))
	})
	return slices.CompactFunc(watches, func(a, b PrerequisiteWatch) bool {
		return a.RepositoryID == b.RepositoryID && a.Repo == b.Repo && a.IssueNumber == b.IssueNumber
	}), nil
}
