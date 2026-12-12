package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type TaskCancellationRuntime struct {
	StopRun    func(context.Context, domain.Run, []domain.ReviewRequestRecord) (unprovable []string, err error)
	Timeout    time.Duration
	Unprovable func(context.Context, domain.TaskID) (reason string, err error)
}

func WithTaskCancellationRuntime(runtime TaskCancellationRuntime) Option {
	return func(e *Engine) error {
		if runtime.StopRun == nil || runtime.Timeout <= 0 {
			return errors.New("task cancellation needs a runtime proof adapter and positive timeout")
		}
		e.cancellation.runtime = runtime
		return nil
	}
}

type taskCancellationCoordinator struct {
	mu       sync.Mutex
	runtime  TaskCancellationRuntime
	attempts map[string]*taskStopAttempt
	retries  map[string]*taskStopRetry
}

type taskStopRetry struct {
	failures  int
	notBefore time.Time
	logged    string
	settled   bool
}

func taskStopRetryDelay(failures int) time.Duration {
	return time.Second << min(failures-1, 8)
}

func taskStopFailureKey(failure error) string {
	lines := strings.Split(failure.Error(), "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

type taskStopAttempt struct {
	done       chan struct{}
	deadline   time.Time
	unprovable []string
	err        error
}

func (a *taskStopAttempt) record(unprovable []string, err error) {
	a.unprovable = append(a.unprovable, unprovable...)
	a.err = errors.Join(a.err, err)
}

func (a *taskStopAttempt) reasons() string {
	reasons := slices.Clone(a.unprovable)
	slices.Sort(reasons)
	return strings.Join(slices.Compact(reasons), "; ")
}

type cancellationRun struct {
	run     domain.Run
	reviews []domain.ReviewRequestRecord
}

func StopTaskReviews(ctx context.Context, st *store.Store, review domain.ReviewRequestRecord, primary, shadow exec.ReviewSource) error {
	var children sync.WaitGroup
	var outcomes sync.Mutex
	var result error
	for _, child := range []struct {
		id     domain.InvocationID
		source exec.ReviewSource
	}{
		{review.InvocationID, primary},
		{ProductionShadowReviewInvocationID(review.RunID, review.Round), shadow},
	} {
		children.Go(func() {
			err := stopTaskReview(ctx, st, child.id, child.source)
			outcomes.Lock()
			result = errors.Join(result, err)
			outcomes.Unlock()
		})
	}
	children.Wait()
	return result
}

func stopTaskReview(ctx context.Context, st *store.Store, id domain.InvocationID, source exec.ReviewSource) error {
	if source == nil {
		return st.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.GetCodexReviewRequest(ctx, string(id))
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return errors.Join(err, fmt.Errorf("review %s has no owned cancellation adapter", id))
		})
	}
	adapter, ok := source.(interface {
		CancelReview(context.Context, domain.InvocationID) error
	})
	if !ok {
		return errors.New("review source has no owned cancellation adapter")
	}
	err := adapter.CancelReview(ctx, id)
	if errors.Is(err, exec.ErrUnknownInvocation) {
		return nil
	}
	return err
}

func requireTaskExecutionOpen(ctx context.Context, tx *store.ReadTx, runID domain.RunID) error {
	if err := requireTaskNotCancelled(ctx, tx, runID); err != nil {
		return err
	}
	return tx.RequireRunWorkflowOpen(ctx, runID)
}

func requireTaskNotCancelled(ctx context.Context, tx *store.ReadTx, runID domain.RunID) error {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if task.Cancellation != nil {
		return store.ErrTaskCancellationFenced
	}
	return nil
}

func runTaskHasStop(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (bool, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return false, err
	}
	if run.TaskID == "" {
		return false, nil
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return false, err
	}
	return task.Cancellation != nil, nil
}

func workflowAdvancementFenced(err error) bool {
	return errors.Is(err, store.ErrTaskCancellationFenced) || errors.Is(err, store.ErrTaskWorkflowClosed)
}

func (e *Engine) ReconcileTaskCancellations(ctx context.Context) error {
	e.cancellation.mu.Lock()
	defer e.cancellation.mu.Unlock()
	var tasks []store.Snapshotted[domain.Task]
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		tasks, err = tx.ListTasks(ctx)
		return err
	}); err != nil {
		return err
	}
	if e.cancellation.attempts == nil {
		e.cancellation.attempts = make(map[string]*taskStopAttempt)
	}
	if e.cancellation.retries == nil {
		e.cancellation.retries = make(map[string]*taskStopRetry)
	}
	open := make(map[string]struct{}, len(e.cancellation.retries))
	for _, snapshot := range tasks {
		c := snapshot.Value.Cancellation
		if c == nil || c.State == domain.TaskCancellationConfirmed {
			continue
		}
		e.taskExecution(c.Target.TaskID).cancel()
		open[c.RequestID] = struct{}{}
		retry := e.cancellation.retries[c.RequestID]
		if retry == nil {
			retry = &taskStopRetry{}
			e.cancellation.retries[c.RequestID] = retry
		}
		attempt := e.cancellation.attempts[c.RequestID]
		if attempt == nil {
			if retry.settled || time.Now().Before(retry.notBefore) {
				continue
			}
			runtime := e.cancellation.runtime
			if c.State == domain.TaskCancellationFailed && runtime.Unprovable != nil {
				if reason, err := runtime.Unprovable(ctx, c.Target.TaskID); err == nil && reason != "" {
					e.settleTaskStop(retry, "task stop cannot be proven; not retrying",
						"request", c.RequestID, "reason", reason)
					continue
				}
			}
			runs, err := e.cancellationRuns(ctx, *c)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				if err := e.acknowledgeTaskStop(ctx, retry, *c, true); err != nil {
					return err
				}
				continue
			}
			if runtime.StopRun == nil {
				if err := e.acknowledgeTaskStop(ctx, retry, *c, false); err != nil {
					return err
				}
				continue
			}
			attempt = &taskStopAttempt{done: make(chan struct{}), deadline: time.Now().Add(runtime.Timeout)}
			e.cancellation.attempts[c.RequestID] = attempt
			stopCtx, cancel := context.WithTimeout(ctx, runtime.Timeout)
			go func() {
				defer e.wake.notify()
				defer close(attempt.done)
				defer cancel()
				var children sync.WaitGroup
				var outcomes sync.Mutex
				children.Go(func() {
					err := e.stopTaskWork(stopCtx, c.Target.TaskID)
					outcomes.Lock()
					attempt.record(nil, err)
					outcomes.Unlock()
				})
				for _, owned := range runs {
					children.Go(func() {
						unprovable, err := runtime.StopRun(stopCtx, owned.run, owned.reviews)
						outcomes.Lock()
						attempt.record(unprovable, err)
						outcomes.Unlock()
					})
				}
				children.Wait()
				if attempt.err == nil {
					attempt.unprovable = nil
					for _, owned := range runs {
						attempt.record(runtime.StopRun(stopCtx, owned.run, owned.reviews))
					}
				}
			}()
		}
		select {
		case <-attempt.done:
			delete(e.cancellation.attempts, c.RequestID)
			reasons := attempt.reasons()
			if err := e.acknowledgeTaskStop(ctx, retry, *c, attempt.err == nil && reasons == ""); err != nil {
				return err
			}
			switch {
			case retry.settled:
			case attempt.err != nil:
				failure := attempt.err
				if reasons != "" {
					failure = errors.Join(failure, errors.New(reasons))
				}
				e.deferTaskStop(ctx, retry, *c, failure)
			case reasons != "":
				e.settleTaskStop(retry, "task stop cannot be proven; not retrying",
					"request", c.RequestID, "reason", reasons)
			}
		default:
			if !retry.settled && !time.Now().Before(attempt.deadline) {
				if err := e.acknowledgeTaskStop(ctx, retry, *c, false); err != nil {
					return err
				}
			}
		}
	}
	maps.DeleteFunc(e.cancellation.retries, func(id string, _ *taskStopRetry) bool {
		_, ok := open[id]
		return !ok
	})
	return nil
}

func (e *Engine) settleTaskStop(retry *taskStopRetry, msg string, args ...any) {
	if retry.settled {
		return
	}
	retry.settled = true
	if e.logger != nil {
		e.logger.Warn(msg, args...)
	}
}

func (e *Engine) deferTaskStop(ctx context.Context, retry *taskStopRetry, c domain.TaskCancellation, failure error) {
	if unprovable := e.cancellation.runtime.Unprovable; unprovable != nil {
		reason, err := unprovable(ctx, c.Target.TaskID)
		if err == nil && reason != "" {
			e.settleTaskStop(retry, "task stop cannot be proven; not retrying",
				"request", c.RequestID, "reason", reason, "error", failure)
			return
		}
		if err != nil {
			failure = errors.Join(failure, fmt.Errorf("unprovable check: %w", err))
		}
	}
	retry.failures++
	delay := taskStopRetryDelay(retry.failures)
	retry.notBefore = time.Now().Add(delay)
	if key := taskStopFailureKey(failure); key != retry.logged {
		retry.logged = key
		if e.logger != nil {
			e.logger.Warn("task stop proof failed", "request", c.RequestID, "error", failure, "retry_in", delay)
		}
	}
}

func (e *Engine) cancellationRuns(ctx context.Context, cancellation domain.TaskCancellation) ([]cancellationRun, error) {
	var runs []cancellationRun
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		current, err := tx.GetTaskCancellation(ctx, cancellation.RequestID)
		if err != nil {
			return err
		}
		if current.TargetDigest != cancellation.TargetDigest {
			return store.ErrCancellationBinding
		}
		for _, member := range current.Target.Runs {
			run, err := tx.GetRun(ctx, member.RunID)
			if err != nil {
				return err
			}
			if run.TaskID != current.Target.TaskID || run.ProjectID != current.Target.ProjectID {
				return domain.ErrParentKeyMismatch
			}
			reviews, err := tx.ListReviewRequests(ctx, run.ID)
			if err != nil {
				return err
			}
			runs = append(runs, cancellationRun{run: run, reviews: reviews})
		}
		return nil
	})
	return runs, err
}

func (e *Engine) retireStoppedInvocations(ctx context.Context) error {
	for _, kind := range invocationIntentKinds {
		var stopped []store.QueueEntry
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			pending, err := tx.ListPendingOutbox(ctx, kind)
			if err != nil {
				return err
			}
			for _, entry := range pending {
				_, ok, err := stoppedAdmission(ctx, tx, domain.InvocationID(entry.IdempotencyKey))
				if err != nil {
					return err
				}
				if ok {
					stopped = append(stopped, entry)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, entry := range stopped {
			id := domain.InvocationID(entry.IdempotencyKey)
			if _, err := e.driver.Inspect(ctx, id); !errors.Is(err, exec.ErrUnknownInvocation) {
				continue
			}
			binding, err := e.pendingIntentBinding(ctx, entry)
			if err != nil || binding.run.ID == "" {
				continue
			}
			err = e.store.Write(ctx, func(tx *store.WriteTx) error {
				admission, ok, err := stoppedAdmission(ctx, &tx.ReadTx, id)
				if err != nil {
					return err
				}
				if !ok || admission.RunID != binding.run.ID {
					return errReplay
				}
				if err := cancelUnlaunchedAttempt(ctx, tx, admission); err != nil {
					return err
				}
				return retireInvocationIntent(ctx, tx, entry, binding.run.ID, binding.invocation.ConversationID)
			})
			if err != nil && !errors.Is(err, errReplay) {
				return fmt.Errorf("retire stopped invocation %q: %w", id, err)
			}
		}
	}
	return nil
}

func stoppedAdmission(
	ctx context.Context, tx *store.ReadTx, id domain.InvocationID,
) (admission domain.ExecutionAdmission, ok bool, err error) {
	admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return admission, false, nil
	}
	if err != nil {
		return admission, false, err
	}
	if _, err := tx.GetExecutionExportRecord(ctx, id); !errors.Is(err, store.ErrNotFound) {
		return admission, false, err
	}
	run, err := tx.GetRun(ctx, admission.RunID)
	if err != nil || run.TaskID == "" {
		return admission, false, err
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return admission, false, err
	}
	c := task.Cancellation
	return admission, c != nil && c.State == domain.TaskCancellationConfirmed, nil
}

func cancelUnlaunchedAttempt(ctx context.Context, tx *store.WriteTx, admission domain.ExecutionAdmission) error {
	if _, err := tx.GetExecutionOutcomeRecord(ctx, admission.InvocationID); !errors.Is(err, store.ErrNotFound) {
		return err
	}
	at := time.Now().UTC()
	if at.Before(admission.AdmittedAt) {
		at = admission.AdmittedAt
	}
	return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		Status:  domain.ExecutionOutcomeCanceled,
		Summary: "Stopped before it launched.", RecordedAt: at,
	})
}

func endedUnderStop(ctx context.Context, tx *store.ReadTx, runID domain.RunID, id domain.InvocationID) (bool, error) {
	_, err := tx.GetExecutionOutcomeRecord(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return runTaskHasStop(ctx, tx, runID)
}

func (e *Engine) acknowledgeTaskStop(ctx context.Context, retry *taskStopRetry, c domain.TaskCancellation, stopped bool) error {
	state := domain.TaskCancellationFailed
	if stopped {
		state = domain.TaskCancellationConfirmed
	}
	if c.State == state {
		return nil
	}
	evidence, err := json.Marshal(struct {
		Version   string
		Request   string
		Target    domain.Digest
		State     domain.TaskCancellationState
		Inventory domain.TaskCancellationTarget
	}{"freeside.task-runtime-stop/v1", c.RequestID, c.TargetDigest, state, c.Target})
	if err != nil {
		return err
	}
	digest := domain.Digest(contentaddr.Sum(evidence))
	if e.artifacts != nil {
		if _, err := e.artifacts.Put(digest, bytes.NewReader(evidence)); err != nil {
			return err
		}
	}
	ack := domain.TaskCancellationAcknowledgement{
		ID: fmt.Sprintf("runtime-%s-%s", c.RequestID, state), RequestID: c.RequestID,
		TargetDigest: c.TargetDigest, State: state,
		EvidenceDigest: digest, RecordedAt: time.Now().UTC(),
	}
	retire := state == domain.TaskCancellationConfirmed
	acknowledge := func(tx *store.WriteTx) error {
		written, err := tx.AcknowledgeTaskCancellation(ctx, ack)
		if err != nil {
			return err
		}
		if !written {
			return errReplay
		}
		if retire {
			if _, err := RetireCompletedTaskItems(ctx, tx, c.Target.TaskID); err != nil {
				return fmt.Errorf("%w: %w", errStopItemRetirement, err)
			}
			if _, err := RetireStoppedTaskItems(ctx, tx, c.Target.TaskID); err != nil {
				return fmt.Errorf("%w: %w", errStopItemRetirement, err)
			}
		}
		return nil
	}
	err = e.store.Write(ctx, acknowledge)
	if errors.Is(err, errStopItemRetirement) {
		e.logger.Warn("stopped task item cleanup remains incomplete", "task", c.Target.TaskID, "error", err)
		retire = false
		err = e.store.Write(ctx, acknowledge)
	}
	if errors.Is(err, store.ErrTaskDeletionIncomplete) && ctx.Err() == nil {
		e.deferTaskStop(ctx, retry, c, err)
		return nil
	}
	if errors.Is(err, store.ErrCancellationBinding) {
		e.settleTaskStop(retry, "task stop acknowledgement refused; not retrying in this process",
			"request", c.RequestID, "state", state)
		return nil
	}
	if errors.Is(err, errReplay) {
		return nil
	}
	return err
}
