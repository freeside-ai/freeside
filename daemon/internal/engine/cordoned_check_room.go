package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func cordonedCheckRunID(invocation domain.InvocationID, ordinal int) string {
	sum := sha256.Sum256([]byte(invocation))
	return "check-" + hex.EncodeToString(sum[:12]) + "-" + strconv.Itoa(ordinal)
}

func cordonedBaseCheckRunID(invocation domain.InvocationID, ordinal int) string {
	return cordonedCheckRunID(invocation, ordinal) + "-base"
}

func CordonedCheckRunIDs(invocation domain.InvocationID, commands int) []string {
	ids := make([]string, 0, 2*commands)
	for ordinal := range commands {
		ids = append(ids, cordonedCheckRunID(invocation, ordinal), cordonedBaseCheckRunID(invocation, ordinal))
	}
	return ids
}

type cordonedCheckRoom struct {
	port         CordonedCheckPort
	admission    domain.CordonedCheckAdmission
	repository   string
	baseRef      string
	workspaceSHA string
	interruptSig <-chan struct{}

	mu         sync.Mutex
	unstarted  map[int]bool
	comparable map[int]bool
	settled    bool
}

var (
	_ verify.LanedRoom = (*cordonedCheckRoom)(nil)
	_ verify.BaseRoom  = (*cordonedCheckRoom)(nil)
)

func newCordonedCheckRoom(
	ports CordonedCheckPorts, admission domain.CordonedCheckAdmission, binding productionBinding,
	workspaceSHA string, recipe verify.Recipe, changes []importer.Change, routed ...verify.ExecutionClass,
) (*cordonedCheckRoom, error) {
	port, err := ports.on(admission)
	if err != nil {
		return nil, err
	}
	skips := recipe.Skips(changes)
	unstarted := make(map[int]bool, len(recipe.Commands))
	for i, command := range recipe.Commands {
		if skips[i] == nil && slices.Contains(routed, command.Class) {
			unstarted[i] = true
		}
	}
	return &cordonedCheckRoom{
		port: port, admission: admission,
		repository: binding.admission.Base.Repo, baseRef: binding.admission.Base.BaseRef,
		workspaceSHA: workspaceSHA, unstarted: unstarted, comparable: map[int]bool{},
	}, nil
}

func (r *cordonedCheckRoom) Placement() verify.Placement {
	return verify.Placement{IsolationClass: r.admission.IsolationClass, ExecutionHostID: r.admission.ExecutionHostID}
}

func (r *cordonedCheckRoom) Lanes() int { return r.admission.Places }

func (r *cordonedCheckRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, fmt.Errorf("a cordoned check room runs a command only by its ordinal: %w",
		verify.ErrInvalidOptions)
}

func (r *cordonedCheckRoom) RunCommand(
	ctx context.Context, ordinal int, workdir string, argv []string,
) (verify.StepResult, error) {
	if err := r.claim(ordinal); err != nil {
		return verify.StepResult{}, err
	}
	runID := cordonedCheckRunID(r.admission.InvocationID, ordinal)
	end, err := r.runCheck(ctx, runID, r.workspaceSHA, workdir, argv)
	if err != nil {
		return verify.StepResult{}, err
	}
	r.mu.Lock()
	r.comparable[ordinal] = true
	r.mu.Unlock()
	return checkStepResult(ctx, runID, end)
}

func (r *cordonedCheckRoom) RunBaseCommand(
	ctx context.Context, ordinal int, baseSHA, workdir string, argv []string,
) (verify.StepResult, error) {
	if err := r.claimBase(ordinal); err != nil {
		return verify.StepResult{}, err
	}
	runID := cordonedBaseCheckRunID(r.admission.InvocationID, ordinal)
	end, err := r.runCheck(ctx, runID, baseSHA, workdir, argv)
	if err != nil {
		return verify.StepResult{}, err
	}
	result, err := checkStepResult(ctx, runID, end)
	if err == nil && result.ExitCode < 0 {
		switch end.EndedBy {
		case stage.CordonEndedByStalled:
			err = fmt.Errorf("check %s stalled", runID)
		case stage.CordonEndedByCanceled:
			err = fmt.Errorf("check %s ran past the command timeout", runID)
		case stage.CordonEndedByExited, stage.CordonEndedByLost:
		}
	}
	return result, err
}

func (r *cordonedCheckRoom) interrupted() bool {
	select {
	case <-r.interruptSig:
		return true
	default:
		return false
	}
}

func (r *cordonedCheckRoom) runCheck(
	ctx context.Context, runID, workspaceSHA, workdir string, argv []string,
) (CordonedCheckEnd, error) {
	type checkOutcome struct {
		end CordonedCheckEnd
		err error
	}
	done := make(chan checkOutcome, 1)
	go func() {
		end, err := r.port.Check(ctx, CordonedCheck{
			Class: r.admission.IsolationClass, RunID: runID, Workspace: workdir,
			Repository: r.repository, BaseRef: r.baseRef, BaseSHA: workspaceSHA,
			Argv: argv, OperatingMode: r.admission.OperatingMode,
		})
		if err == nil && !errors.Is(context.Cause(ctx), ErrWorkInterrupted) && !r.interrupted() {
			r.port.ReleaseFinished(context.WithoutCancel(ctx), []string{runID})
		}
		done <- checkOutcome{end: end, err: err}
	}()
	select {
	case out := <-done:
		if out.err != nil {
			return CordonedCheckEnd{}, fmt.Errorf("check %s: %w", runID, out.err)
		}
		return out.end, nil
	case <-r.interruptSig:
		return CordonedCheckEnd{}, fmt.Errorf("check %s: %w", runID, ErrWorkInterrupted)
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), ErrWorkInterrupted) {
			return CordonedCheckEnd{}, fmt.Errorf("check %s: %w", runID, ErrWorkInterrupted)
		}
		select {
		case out := <-done:
			if out.err != nil {
				return CordonedCheckEnd{}, fmt.Errorf("check %s: %w", runID, out.err)
			}
			return out.end, nil
		case <-r.interruptSig:
			return CordonedCheckEnd{}, fmt.Errorf("check %s: %w", runID, ErrWorkInterrupted)
		}
	}
}

func (r *cordonedCheckRoom) claim(ordinal int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.settled {
		return fmt.Errorf("cordoned check room runs command %d before its earlier runs are settled: %w",
			ordinal, verify.ErrInvalidOptions)
	}
	if !r.unstarted[ordinal] {
		return fmt.Errorf("cordoned check room has no command %d left to run: %w", ordinal, verify.ErrInvalidOptions)
	}
	delete(r.unstarted, ordinal)
	return nil
}

func (r *cordonedCheckRoom) claimBase(ordinal int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.comparable[ordinal] {
		return fmt.Errorf("cordoned check room has no ended command %d left to run on the base: %w",
			ordinal, verify.ErrInvalidOptions)
	}
	delete(r.comparable, ordinal)
	return nil
}

func (r *cordonedCheckRoom) Settle(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.settled {
		return nil
	}
	for _, runID := range CordonedCheckRunIDs(r.admission.InvocationID, r.admission.Commands) {
		if err := r.settleRun(ctx, runID); err != nil {
			return err
		}
	}
	r.settled = true
	return nil
}

func (r *cordonedCheckRoom) settleRun(ctx context.Context, runID string) error {
	_, err := r.port.RecoverCheck(ctx, runID)
	if errors.Is(err, stage.ErrCordonNoRun) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("recover check %s: %w", runID, err)
	}
	r.port.ReleaseFinished(context.WithoutCancel(ctx), []string{runID})
	return nil
}

func checkStepResult(ctx context.Context, runID string, end CordonedCheckEnd) (verify.StepResult, error) {
	result := verify.StepResult{ExitCode: end.ExitCode, Output: end.Output, Truncated: end.Truncated}
	switch end.EndedBy {
	case stage.CordonEndedByExited:
		return result, nil
	case stage.CordonEndedByStalled:
		result.ExitCode = -1
		result.Output = append(result.Output, "\nfreeside: the check stalled: it wrote no output for the cordon's stall limit and was stopped\n"...)
		return result, nil
	case stage.CordonEndedByCanceled:
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.ExitCode = -1
			result.Output = append(result.Output, "\nfreeside: the check ran past the command timeout and was stopped\n"...)
			return result, nil
		}
		return verify.StepResult{}, fmt.Errorf("check %s was canceled: %w", runID, cmp.Or(ctx.Err(), context.Canceled))
	case stage.CordonEndedByLost:
		return verify.StepResult{}, fmt.Errorf("check %s ended lost: %s", runID, end.Reason)
	}
	return verify.StepResult{}, fmt.Errorf("check %s ended by %q", runID, end.EndedBy)
}

func (w *productionPublicationWorkflow) checkCleanupInterrupted(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrWorkInterrupted) || w.running.Interrupted()
}

func (w *productionPublicationWorkflow) recoverCheckForCleanup(
	ctx context.Context, port CordonedCheckPort, runID string,
) (interrupted bool, err error) {
	if w.checkCleanupInterrupted(ctx) {
		return true, nil
	}
	done := make(chan error, 1)
	go func() {
		_, recoverErr := port.RecoverCheck(ctx, runID)
		done <- recoverErr
	}()
	sig := w.running.InterruptSignal()
	select {
	case err := <-done:
		return false, err
	case <-sig:
		return true, nil
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), ErrWorkInterrupted) {
			return true, nil
		}
		return false, <-done
	}
}

func (w *productionPublicationWorkflow) releaseCordonedChecks(
	ctx context.Context, admission domain.CordonedCheckAdmission,
) error {
	if w.checkCleanupInterrupted(ctx) {
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), verificationCleanupTimeout)
	defer cancel()
	stopInterrupt := context.AfterFunc(ctx, func() {
		if errors.Is(context.Cause(ctx), ErrWorkInterrupted) {
			cancel()
		}
	})
	defer stopInterrupt()
	port, err := w.cordonedChecks.on(admission)
	if err != nil {
		if w.logger != nil {
			w.logger.Warn("cordoned check place kept: its host can't be asked",
				"invocation", admission.InvocationID, "host", admission.ExecutionHostID, "error", err)
		}
		return nil
	}
	var ended []string
	for _, runID := range CordonedCheckRunIDs(admission.InvocationID, admission.Commands) {
		interrupted, err := w.recoverCheckForCleanup(cleanupCtx, port, runID)
		if interrupted {
			cancel()
			return nil
		}
		if errors.Is(err, stage.ErrCordonNoRun) {
			continue
		}
		if err != nil {
			if w.logger != nil {
				w.logger.Warn("cordoned check place kept: a check's end is not proven",
					"invocation", admission.InvocationID, "check", runID, "error", err)
			}
			return nil
		}
		ended = append(ended, runID)
	}
	if w.checkCleanupInterrupted(ctx) {
		return nil
	}
	if len(ended) != 0 {
		port.ReleaseFinished(cleanupCtx, ended)
	}
	if err := w.store.Write(cleanupCtx, func(tx *store.WriteTx) error {
		return tx.EndCordonedCheck(cleanupCtx, admission.InvocationID, w.now().UTC())
	}); err != nil {
		if w.checkCleanupInterrupted(ctx) {
			return nil
		}
		return err
	}
	return nil
}

type placedRoom struct {
	verify.Room
	placement verify.Placement
}

func (r placedRoom) Placement() verify.Placement { return r.placement }

type placedEnvRoom struct {
	placedRoom
	env verify.EnvRoom
}

func (r placedEnvRoom) RunEnv(ctx context.Context, workdir string, argv, env []string) (verify.StepResult, error) {
	return r.env.RunEnv(ctx, workdir, argv, env)
}

type placedCacheRoom struct {
	placedEnvRoom
	cache verify.BuildCacheRoom
}

func (r placedCacheRoom) RunWithBuildCache(
	ctx context.Context, workdir, cacheDir string, argv, env []string,
) (verify.StepResult, error) {
	return r.cache.RunWithBuildCache(ctx, workdir, cacheDir, argv, env)
}

var wardPlacement = verify.Placement{
	IsolationClass:  domain.RunnerBackendClass(runnerio.BackendName),
	ExecutionHostID: domain.DaemonHostID,
}

func placeRoom(room verify.Room, placement verify.Placement) verify.Room {
	inner := placedRoom{Room: room, placement: placement}
	if cache, ok := room.(verify.BuildCacheRoom); ok {
		return placedCacheRoom{placedEnvRoom: placedEnvRoom{placedRoom: inner, env: cache}, cache: cache}
	}
	if env, ok := room.(verify.EnvRoom); ok {
		return placedEnvRoom{placedRoom: inner, env: env}
	}
	return inner
}

func verificationCommands(
	invocation domain.InvocationID, run domain.RunID, evidence []verify.Evidence,
) ([]domain.VerificationCommand, error) {
	for _, item := range evidence {
		if item.Artifact.Type != verify.ArtifactTypeVerificationReport {
			continue
		}
		report, err := verify.ParseReport(item.Content)
		if err != nil {
			return nil, fmt.Errorf("read the verification report's commands: %w", err)
		}
		commands := make([]domain.VerificationCommand, len(report.Steps))
		for ordinal, step := range report.Steps {
			command := domain.VerificationCommand{
				InvocationID: invocation, RunID: run, Ordinal: ordinal, Room: string(step.Room),
			}
			if step.IsolationClass != "" {
				class, host := step.IsolationClass, step.ExecutionHostID
				command.IsolationClass, command.ExecutionHostID = &class, &host
			}
			commands[ordinal] = command
		}
		return commands, nil
	}
	return nil, nil
}

func (w *productionPublicationWorkflow) releaseEndedCordonedChecks(
	ctx context.Context, pendingRuns map[domain.RunID]bool, pendingKnown bool,
) ([]<-chan struct{}, error) {
	if len(w.cordonedChecks) == 0 || w.running.Interrupted() {
		return nil, nil
	}
	var ended []domain.CordonedCheckAdmission
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		open, err := tx.ListOpenCordonedChecks(ctx)
		if err != nil {
			return err
		}
		reported := map[domain.InvocationID]bool{}
		read := map[domain.RunID]bool{}
		for _, admission := range open {
			if admission.HostCheck() {
				if !w.hostChecks.running(admission.InvocationID) {
					ended = append(ended, admission)
				}
				continue
			}
			if !pendingKnown {
				continue
			}
			if pendingRuns[admission.RunID] && !read[admission.RunID] {
				read[admission.RunID] = true
				commands, err := tx.ListRunVerificationCommands(ctx, admission.RunID)
				if err != nil {
					return err
				}
				for _, command := range commands {
					reported[command.InvocationID] = true
				}
			}
			if !pendingRuns[admission.RunID] || reported[admission.InvocationID] {
				ended = append(ended, admission)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var started []<-chan struct{}
	for _, part := range keyedrun.Partition(ended, func(a domain.CordonedCheckAdmission) domain.RunID {
		return cmp.Or(a.RunID, domain.RunID(a.InvocationID))
	}) {
		workCtx, endRunning := w.running.BeginInterruptible(ctx, domain.RestartBlockerPublication, RunWork(part.Key))
		if w.running.Interrupted() {
			endRunning()
			return started, nil
		}
		done := w.runs.Go(part.Key, func() {
			defer endRunning()
			for _, admission := range part.Items {
				if workCtx.Err() != nil || w.running.Interrupted() {
					return
				}
				if err := w.releaseCordonedChecks(workCtx, admission); err != nil {
					if w.checkCleanupInterrupted(workCtx) {
						return
					}
					w.outcomes.record(productionPublicationResult{},
						fmt.Errorf("release ended cordoned checks: %w", err))
					return
				}
			}
		})
		if done == nil {
			endRunning()
			continue
		}
		started = append(started, done)
	}
	return started, nil
}
