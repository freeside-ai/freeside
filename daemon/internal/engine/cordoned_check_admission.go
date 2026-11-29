package engine

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
)

// CordonedCheckPort runs a cordoned self-check's recipe commands as check
// launches on the daemon's host (docs/plan.md §5.7, Cordoned Verification):
// one command per run, in a fresh copy of the verifier's workspace, under
// the cordoned writer's rule file, with no agent and no credential. The
// composition implements it over the cordon it composes.
//
// Errors follow the stage cordon port's: stage.ErrCordonNoRun for a run the
// cordon never claimed, stage.ErrCordonEndUnproven for a run whose end it
// could not prove, and stage.ErrCordonDetached once the daemon is shutting
// down. None of them is a command's outcome.
type CordonedCheckPort interface {
	// Check runs check and returns once no process from it is alive.
	// Canceling ctx cancels the run and waits for its end, until the daemon
	// begins shutting down; from then on no cancellation reaches the run.
	Check(ctx context.Context, check CordonedCheck) (CordonedCheckEnd, error)
	// RecoverCheck waits for the end of a run an earlier pass started and
	// returns it. A run whose supervisor never started or died ends lost.
	// Canceling ctx stops the wait and leaves the run running.
	RecoverCheck(ctx context.Context, runID string) (CordonedCheckEnd, error)
	// ReleaseFinished removes the directories of the named runs that have
	// a proven end, and skips any other. A failed removal keeps the
	// directory, the safe direction, and is logged.
	ReleaseFinished(ctx context.Context, runIDs []string)
}

// CordonedCheck is one check launch.
type CordonedCheck struct {
	// RunID names the launch's run directory; the engine derives it from
	// the verification invocation and the command's ordinal.
	RunID string
	// Workspace is the verifier's materialized workspace for the command,
	// which the check's worktree is copied from.
	Workspace string
	// Repository, BaseRef, and BaseSHA name the candidate the workspace
	// holds, for the run's own record.
	Repository, BaseRef, BaseSHA string
	Argv                         []string
	// OperatingMode is the mode the verification's admission was granted
	// under; under unattended the check runs only under the cordoned class's
	// recorded proof.
	OperatingMode domain.OperatingMode
}

// CordonedCheckEnd is how a check ended, once no process from it is alive.
type CordonedCheckEnd struct {
	EndedBy stage.CordonEndedBy
	// ExitCode is the command's exit status, -1 when a signal ended it or
	// the run ended lost.
	ExitCode int
	// Output is the end of the command's stdout and stderr. The bytes are
	// the command's, so they are untrusted.
	Output    []byte
	Truncated bool
	// Reason says why a lost run is lost.
	Reason string
}

// WithCordonedChecks gives the engine the port its cordoned self-checks run
// through. It applies after WithCordonedWriters, whose daemon-host backend
// is the one a check's admission reads its declaration and configuration
// from. Without it a verification the selection rule sends to the
// self-check holds.
func WithCordonedChecks(port CordonedCheckPort) Option {
	return func(e *Engine) error {
		if port == nil {
			return errors.New("with cordoned checks: nil port")
		}
		e.cordonedChecks = port
		return nil
	}
}
