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

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func cordonedCheckRunID(invocation domain.InvocationID, ordinal int) string {
	sum := sha256.Sum256([]byte(invocation))
	return "check-" + hex.EncodeToString(sum[:12]) + "-" + strconv.Itoa(ordinal)
}

func CordonedCheckRunIDs(invocation domain.InvocationID, commands int) []string {
	ids := make([]string, commands)
	for ordinal := range commands {
		ids[ordinal] = cordonedCheckRunID(invocation, ordinal)
	}
	return ids
}

type cordonedCheckRoom struct {
	port         CordonedCheckPort
	admission    domain.CordonedCheckAdmission
	repository   string
	baseRef      string
	workspaceSHA string
	ordinals     []int
	next         int
	settled      bool
}

var _ verify.PlacedRoom = (*cordonedCheckRoom)(nil)

func newCordonedCheckRoom(
	ports CordonedCheckPorts, admission domain.CordonedCheckAdmission, binding productionBinding,
	workspaceSHA string, recipe verify.Recipe, changes []importer.Change, routed ...verify.ExecutionClass,
) (*cordonedCheckRoom, error) {
	port, err := ports.on(admission)
	if err != nil {
		return nil, err
	}
	skips := recipe.Skips(changes)
	var ordinals []int
	for i, command := range recipe.Commands {
		if skips[i] == nil && slices.Contains(routed, command.Class) {
			ordinals = append(ordinals, i)
		}
	}
	return &cordonedCheckRoom{
		port: port, admission: admission,
		repository: binding.admission.Base.Repo, baseRef: binding.admission.Base.BaseRef,
		workspaceSHA: workspaceSHA, ordinals: ordinals,
	}, nil
}

func (r *cordonedCheckRoom) Placement() verify.Placement {
	return verify.Placement{IsolationClass: r.admission.IsolationClass, ExecutionHostID: r.admission.ExecutionHostID}
}

func (r *cordonedCheckRoom) Run(ctx context.Context, workdir string, argv []string) (verify.StepResult, error) {
	if r.next >= len(r.ordinals) {
		return verify.StepResult{}, fmt.Errorf("cordoned check room ran %d commands, its recipe routes %d to it: %w",
			r.next+1, len(r.ordinals), verify.ErrInvalidOptions)
	}
	if !r.settled {
		for _, runID := range CordonedCheckRunIDs(r.admission.InvocationID, r.admission.Commands) {
			if err := r.settle(ctx, runID); err != nil {
				return verify.StepResult{}, err
			}
		}
		r.settled = true
	}
	runID := cordonedCheckRunID(r.admission.InvocationID, r.ordinals[r.next])
	r.next++
	end, err := r.port.Check(ctx, CordonedCheck{
		Class: r.admission.IsolationClass, RunID: runID, Workspace: workdir,
		Repository: r.repository, BaseRef: r.baseRef, BaseSHA: r.workspaceSHA,
		Argv: argv, OperatingMode: r.admission.OperatingMode,
	})
	if err != nil {
		return verify.StepResult{}, fmt.Errorf("check %s: %w", runID, err)
	}
	r.port.ReleaseFinished(context.WithoutCancel(ctx), []string{runID})
	return checkStepResult(ctx, runID, end)
}

func (r *cordonedCheckRoom) settle(ctx context.Context, runID string) error {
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

func (w *productionPublicationWorkflow) releaseCordonedChecks(
	ctx context.Context, admission domain.CordonedCheckAdmission,
) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ward.VerificationCleanupTimeout)
	defer cancel()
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
		_, err := port.RecoverCheck(ctx, runID)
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
	if len(ended) != 0 {
		port.ReleaseFinished(ctx, ended)
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.EndCordonedCheck(ctx, admission.InvocationID, w.now().UTC())
	})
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
	if len(w.cordonedChecks) == 0 || !pendingKnown {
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
	for _, part := range keyedrun.Partition(ended, func(a domain.CordonedCheckAdmission) domain.RunID { return a.RunID }) {
		endRunning := w.running.Begin(domain.RestartBlockerPublication)
		done := w.runs.Go(part.Key, func() {
			defer endRunning()
			for _, admission := range part.Items {
				if ctx.Err() != nil {
					return
				}
				if err := w.releaseCordonedChecks(ctx, admission); err != nil {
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
