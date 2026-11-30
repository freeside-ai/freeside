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
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// cordonedCheckRunID names the check run of a verification's recipe command
// at ordinal: the same name on every pass, so a later pass and the
// end-of-task release find a run an earlier pass left. The invocation is
// hashed because it can be longer than a run directory's name allows.
func cordonedCheckRunID(invocation domain.InvocationID, ordinal int) string {
	sum := sha256.Sum256([]byte(invocation))
	return "check-" + hex.EncodeToString(sum[:12]) + "-" + strconv.Itoa(ordinal)
}

// CordonedCheckRunIDs names every check run a verification whose recipe has
// commands commands can have started.
func CordonedCheckRunIDs(invocation domain.InvocationID, commands int) []string {
	ids := make([]string, commands)
	for ordinal := range commands {
		ids[ordinal] = cordonedCheckRunID(invocation, ordinal)
	}
	return ids
}

// cordonedCheckRoom is the Tier A room that runs a verification's commands
// as check launches under its admission (admitCordonedCheck). Its placement
// is the admission's class and host, and port is that host's. What it decides
// for each command:
//
//   - the run is named by the command's recipe ordinal, so the k-th Run is
//     the k-th command routed to it that the change set doesn't skip, the
//     order verify runs them in;
//   - before the first check starts, every run an earlier pass of the
//     admission left is waited for and released, since a check's supervisor
//     outlives a daemon restart, and no result of one is reused;
//   - an exit gives its exit code, and a stall or the verifier's step
//     timeout gives -1 with a line naming why, so either fails the step;
//   - a lost run, a cancellation that isn't the step timeout, or any port
//     error is the room's error, which the pass retries: never a failed
//     step and never a pass.
//
// A check carries no token, and its run never exports.
type cordonedCheckRoom struct {
	port       CordonedCheckPort
	admission  domain.CordonedCheckAdmission
	repository string
	baseRef    string
	// workspaceSHA is the commit the workspace holds, for the run's record.
	workspaceSHA string
	// ordinals are the recipe ordinals of the commands this room runs, in
	// run order; next is the index of the next one.
	ordinals []int
	next     int
	// settled is set once the runs an earlier pass left are settled.
	settled bool
}

var _ verify.PlacedRoom = (*cordonedCheckRoom)(nil)

// newCordonedCheckRoom builds the room for recipe's commands of the classes
// routed, skipping the ones the change set skips, as verify does. The checks
// run through the port of the admission's own host.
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
		// Every name, not only the next one: a later check an earlier pass
		// started may still run, and the admission holds one place.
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

// settle waits for the end of a run an earlier pass left under runID and
// releases it, so the name is free for this pass's check.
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

// checkStepResult maps a check's end to the step's result. ctx is the step's
// context: a canceled end whose context hit its deadline is the verifier's
// per-command timeout, which fails the step as a timeout kill does in a ward.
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

// releaseCordonedChecks ends a verification's check admission once every
// check run it can have started has a proven end: none left under its name,
// or one RecoverCheck returns an end for, which is then released. Its callers
// are the verification's end (releaseRoomChecks, releaseEndedCordonedChecks),
// a move to another class (settleOtherChecks), and a refused uncordoned check
// or a place whose configuration lost its proof (admitChecks). It asks the
// admission's own host alone, since no other host knows the run. A host with
// no port, one that doesn't answer, a run whose end isn't proven, or a store
// failure keeps the admission and its place, the safe direction: an unproven
// check may still run. The next pass tries again: the verification's own, or
// the release of ended admissions. It runs detached from the pass and bounded
// like a room's cleanup, so a pass canceled at shutdown doesn't turn a
// provable end into a held place.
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

// placedRoom stamps a fixed placement on a room that records none of its
// own: the ward's room and the host executor's.
type placedRoom struct {
	verify.Room
	placement verify.Placement
}

func (r placedRoom) Placement() verify.Placement { return r.placement }

// placedEnvRoom keeps an EnvRoom's RunEnv, so a history command still
// reaches the ward room it needs.
type placedEnvRoom struct {
	placedRoom
	env verify.EnvRoom
}

func (r placedEnvRoom) RunEnv(ctx context.Context, workdir string, argv, env []string) (verify.StepResult, error) {
	return r.env.RunEnv(ctx, workdir, argv, env)
}

// placedCacheRoom keeps a BuildCacheRoom's RunWithBuildCache, so a command
// in the ward room can still start warm.
type placedCacheRoom struct {
	placedEnvRoom
	cache verify.BuildCacheRoom
}

func (r placedCacheRoom) RunWithBuildCache(
	ctx context.Context, workdir, cacheDir string, argv, env []string,
) (verify.StepResult, error) {
	return r.cache.RunWithBuildCache(ctx, workdir, cacheDir, argv, env)
}

// wardPlacement is where the ward's verification room runs: the class ward
// declares (ward.BackendName) on the daemon's host.
var wardPlacement = verify.Placement{
	IsolationClass:  domain.RunnerBackendClass(ward.BackendName),
	ExecutionHostID: domain.DaemonHostID,
}

// placeRoom wraps room with placement, keeping RunEnv and RunWithBuildCache
// when room has them.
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

// verificationCommands derives where each command of a verification ran
// from its report, the evidence whose type is the verifier's report. A
// verification with no report, such as a refusal before any command ran,
// records none.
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

// releaseEndedCordonedChecks is the end-of-task release of check
// admissions. A pass calls it beside the memory proof
// (reproveEndedVerificationReservations), with the run of every pending task
// it read; pendingKnown is false when a pending task could not be read, and
// then nothing counts as ended. An open admission is ended when its run has
// no pending task, or when its verification stored its report, whose
// recorded commands are final for the invocation. Either way no pass will
// run its checks again: the task ended, or the verification did, before
// every check's end was proven (a crash between a check and its release,
// or an end that stayed unproven). Nothing else would release it, so its
// place would stay held for good. An admission whose verification hasn't
// stored a report keeps its place for that verification's next pass, which
// settles what an earlier pass left or, refused, may release it
// (admitChecks). Each such admission's release runs in a
// goroutine that holds its run, so it never races a verification under the
// same invocation, and runs again on a later pass while its end stays
// unproven. It returns the channels of the goroutines it started.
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
