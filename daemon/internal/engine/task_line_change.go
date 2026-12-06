package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errTaskLineUnchanged = errors.New("the role already has the requested line")

type ChangeTaskLineRequest struct {
	TaskID    domain.TaskID
	Role      domain.RoleName
	Selection *domain.TaskLineSelection
	Clear     bool
	Source    domain.TaskLineSource
}

func (r ChangeTaskLineRequest) validate() error {
	if !r.Source.IsLineChange() {
		return fmt.Errorf("task line change source %q: %w", r.Source, domain.ErrInvalidTaskLineSource)
	}
	if !r.Clear {
		if r.Selection == nil {
			return fmt.Errorf("task line %s: a change selects or clears: %w", r.Role, domain.ErrInvalidTaskLineSelection)
		}
		return domain.ValidateTaskLineChoices([]domain.TaskLineChoice{{Role: r.Role, Selection: r.Selection}})
	}
	if !r.Role.TaskLineEligible() {
		return fmt.Errorf("task line role: %w", domain.ErrTaskLineRoleIneligible)
	}
	if r.Selection != nil {
		return fmt.Errorf("task line %s: a clear names no agent: %w", r.Role, domain.ErrTaskLineInconsistent)
	}
	return nil
}

func (r ChangeTaskLineRequest) sameLine(head *domain.TaskLine) bool {
	if r.Clear {
		return head == nil || head.Cleared
	}
	return head != nil && !head.Cleared && head.Selection != nil && *head.Selection == *r.Selection
}

type TaskLineChangeResult struct {
	Recorded bool
	Line     *domain.TaskLine
}

func ChangeTaskLine(
	ctx context.Context, st *store.Store, req ChangeTaskLineRequest, now time.Time,
) (TaskLineChangeResult, error) {
	if err := req.validate(); err != nil {
		return TaskLineChangeResult{}, err
	}
	var result TaskLineChangeResult
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		result, err = ChangeTaskLineTx(ctx, tx, req, now)
		if err == nil && !result.Recorded {
			return errTaskLineUnchanged
		}
		return err
	})
	if errors.Is(err, errTaskLineUnchanged) {
		return result, nil
	}
	if err != nil {
		return TaskLineChangeResult{}, err
	}
	return result, nil
}

func ChangeTaskLineTx(
	ctx context.Context, tx *store.WriteTx, req ChangeTaskLineRequest, now time.Time,
) (TaskLineChangeResult, error) {
	if err := req.validate(); err != nil {
		return TaskLineChangeResult{}, err
	}
	if _, err := tx.GetTask(ctx, req.TaskID); err != nil {
		return TaskLineChangeResult{}, err
	}
	heads, err := tx.TaskLineHeads(ctx, req.TaskID)
	if err != nil {
		return TaskLineChangeResult{}, err
	}
	var (
		current  *domain.TaskLine
		replaces *domain.Digest
	)
	if head, ok := heads[req.Role]; ok {
		current, replaces = &head, &head.ID
	}
	if req.sameLine(current) && (replaces == nil || anchorTaskLine(ctx, &tx.ReadTx, agenttree.Tree{}, *current) == nil) {
		return TaskLineChangeResult{Line: current}, nil
	}
	running, err := taskRoleAttemptRunning(ctx, &tx.ReadTx, req.TaskID, req.Role)
	if err != nil {
		return TaskLineChangeResult{}, err
	}
	if running {
		return TaskLineChangeResult{}, fmt.Errorf("task %s role %s: %w", req.TaskID, req.Role, domain.ErrTaskLineRoleRunning)
	}
	change, err := domain.NewTaskLineChange(req.TaskID, req.Role, req.Selection, replaces, now)
	if err != nil {
		return TaskLineChangeResult{}, err
	}
	line, err := tx.RecordTaskLineChange(ctx, change, req.Source)
	if err != nil {
		return TaskLineChangeResult{}, err
	}
	return TaskLineChangeResult{Recorded: true, Line: &line}, nil
}

func taskRoleAttemptRunning(
	ctx context.Context, tx *store.ReadTx, taskID domain.TaskID, role domain.RoleName,
) (bool, error) {
	runIDs, err := tx.TaskRunIDs(ctx, taskID)
	if err != nil {
		return false, err
	}
	for _, runID := range runIDs {
		if err := tx.RequireRunWorkflowOpen(ctx, runID); errors.Is(err, store.ErrTaskWorkflowClosed) {
			continue
		} else if err != nil {
			return false, err
		}
		running, err := runRoleAttemptRunning(ctx, tx, runID, role)
		if err != nil || running {
			return running, err
		}
	}
	return false, nil
}

func runRoleAttemptRunning(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, role domain.RoleName,
) (bool, error) {
	if role == domain.RoleReviewer {
		return runReviewOpen(ctx, tx, runID)
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return false, err
	}
	attempts, err := tx.OpenRunExecutionAttempts(ctx, runID)
	if err != nil {
		return false, err
	}
	for _, attempt := range attempts {
		index := slices.IndexFunc(run.Stages, func(stage domain.Stage) bool { return stage.ID == attempt.StageID })
		if index < 0 {
			return false, fmt.Errorf("attempt %s names stage %s, which run %s lacks: %w",
				attempt.InvocationID, attempt.StageID, runID, domain.ErrParentKeyMismatch)
		}
		if attemptRole, ok := wardRole(run, run.Stages[index], attempt.InvocationID); ok && attemptRole == role {
			return true, nil
		}
	}
	return false, nil
}

func runReviewOpen(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (bool, error) {
	requests, err := tx.ListReviewRequests(ctx, runID)
	if err != nil {
		return false, err
	}
	for _, request := range requests {
		_, err := tx.GetReviewRecord(ctx, request.InvocationID)
		if err == nil {
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if _, err := tx.GetReviewFailure(ctx, request.InvocationID); errors.Is(err, store.ErrNotFound) {
			return true, nil
		} else if err != nil {
			return false, err
		}
	}
	return false, nil
}
