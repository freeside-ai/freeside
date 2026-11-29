package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// CordonedCheckPort runs a verification's recipe commands as check launches
// on one host (docs/plan.md §5.7, Cordoned Verification): one command per
// run, in a fresh copy of the verifier's workspace, under the rule file of
// the check's class, with no agent and no credential. The composition
// implements it over each host's cordon.
//
// Errors follow the stage cordon port's: stage.ErrCordonNoRun for a run the
// cordon never claimed, stage.ErrCordonEndUnproven for a run whose end it
// could not prove, stage.ErrCordonHostLost for a call a host declared lost
// was not sent, and stage.ErrCordonDetached once the daemon is shutting down
// or the host is declared lost during the wait. None of them is a command's
// outcome, and only ErrCordonNoRun says that a check isn't running.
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
	// Class is the admission's class, which the check runs as.
	Class domain.RunnerBackendClass
	// OperatingMode is the mode the verification's admission was granted
	// under; under unattended the check runs only under the class's recorded
	// proof.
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

// CordonedCheckPorts are the hosts checks can run on, each with its port. A
// port offers its host nothing: admission picks the host, and an admission's
// checks run, are recovered, and are released through that host's port alone.
type CordonedCheckPorts map[domain.ExecutionHostID]CordonedCheckPort

// errNoCheckPort is a check admission whose host has no port in this process,
// so nothing can say whether its checks ended. It is never read as a run that
// never started (stage.ErrCordonNoRun), so the admission keeps its place.
var errNoCheckPort = errors.New("no check port is composed for the admission's host")

// on is the port of admission's own host.
func (p CordonedCheckPorts) on(admission domain.CordonedCheckAdmission) (CordonedCheckPort, error) {
	port := p[admission.ExecutionHostID]
	if port == nil {
		return nil, fmt.Errorf("check admission %s on host %q: %w",
			admission.InvocationID, admission.ExecutionHostID, errNoCheckPort)
	}
	return port, nil
}

// WithCordonedChecks gives the engine the ports its checks run through. It
// applies after WithCordonedWriters, whose daemon-host backend is the one a
// cordoned check's admission reads its declaration and configuration from.
// Without a port for the host it needs, a verification the selection rule
// sends to check launches holds.
func WithCordonedChecks(ports CordonedCheckPorts) Option {
	return func(e *Engine) error {
		if len(ports) == 0 {
			return errors.New("with cordoned checks: no ports")
		}
		for host, port := range ports {
			if host == "" || port == nil {
				return fmt.Errorf("with cordoned checks: host %q has no port", host)
			}
		}
		e.cordonedChecks = maps.Clone(ports)
		return nil
	}
}

// errCordonedCheckUnavailable holds a verification the selection rule sends
// to check launches while this daemon can't admit its checks: no check port
// or no cordon on the daemon's host is composed, the cordon declares less
// than the class's floor, the host's proof isn't current, the project's
// settings don't allow an uncordoned candidate's class
// (uncordonedCheckRefused), or the checks an earlier pass admitted under
// another class have no proven end. It also holds one whose candidate a
// writer of a class the rule names no room for wrote
// (candidateRoute). It is retryable and records backend_not_conformant
// under the verification invocation (recordRetryableHold). The commands
// never move to another room on it.
var errCordonedCheckUnavailable = errors.New("the verification's checks can't be admitted")

// admitCordonedCheck is the Tier A gate that admits task's verification,
// whose recipe has commands commands, to run them as check launches on the
// daemon's host, holding one place
// in that host's cordoned count until releaseCordonedChecks proves every
// check ended. What it re-checks, on every call:
//
//   - the daemon host's check port and cordon are composed;
//   - the job is the task's own verification invocation, never one a ward
//     role runs under, and the operating mode is attended_dev or unattended
//     (checkJob);
//   - the cordon's live declaration clears the class's minimum for the mode
//     (domain.RequiredCapabilities for cordoned_host_process);
//   - in one write transaction: the task's execution is open, and
//     store.AdmitCheckOffers re-checks the host's durable proof under
//     unattended operation and the host's count and launch order for a new
//     place, or keeps the place an open admission already holds.
//
// A full host or an older launch waiting ahead returns the store's
// *domain.CordonedLaunchCapError. Every other refusal unwraps to
// errCordonedCheckUnavailable. A grant clears the cordoned_launch_cap or
// backend_not_conformant hold it recorded under the invocation.
func (e *Engine) admitCordonedCheck(
	ctx context.Context, task productionPublicationTask, commands int,
) (domain.CordonedCheckAdmission, error) {
	invocationID := task.verificationInvocationID()
	if e.cordonedChecks[domain.DaemonHostID] == nil {
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "no check port is composed", nil)
	}
	mode, err := e.checkJob(task)
	if err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	cordon, ok := e.admission.cordons[domain.DaemonHostID]
	if !ok {
		return domain.CordonedCheckAdmission{}, checkUnavailable(
			invocationID, "no cordon is composed on the daemon's host", nil)
	}
	floor, err := domain.RequiredCapabilities(mode, domain.BackendCordonedHostProcess, nil)
	if err != nil {
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the mode has no cordoned minimum", err)
	}
	declared, err := exec.CheckCapabilities(cordon.backend, floor)
	if err != nil {
		return domain.CordonedCheckAdmission{}, checkUnavailable(
			invocationID, "the cordon's declaration is below the minimum", err)
	}
	return e.admitCheckOffers(ctx, task, store.CordonedCheckOffers{Offers: []store.CordonedCheckOffer{{
		Admission: domain.CordonedCheckAdmission{
			InvocationID: invocationID, RunID: task.RunID,
			IsolationClass:             domain.BackendCordonedHostProcess,
			ExecutionHostID:            domain.DaemonHostID,
			BackendConfigurationDigest: cordon.configurationDigest,
			OperatingMode:              mode,
			Commands:                   commands,
			AdmittedAt:                 e.admission.now().UTC(),
		},
		Capabilities: declared.Declared.Snapshot(),
	}}})
}

// checkUnavailable is a check gate's refusal of invocation's checks, which
// unwraps to errCordonedCheckUnavailable and cause, if any.
func checkUnavailable(invocation domain.InvocationID, reason string, cause error) error {
	return fmt.Errorf("check admission %s: %s: %w",
		invocation, reason, errors.Join(errCordonedCheckUnavailable, cause))
}

// checkJob is the part of the two check gates that judges the job. It
// requires admission to be configured, task's verification to be its own
// verification invocation (ownVerificationInvocation) and never one a ward
// role runs under, and the operating mode, which it returns, to be
// attended_dev or unattended.
func (e *Engine) checkJob(task productionPublicationTask) (domain.OperatingMode, error) {
	invocationID := task.verificationInvocationID()
	if e.admission == nil {
		return "", checkUnavailable(invocationID, "admission is not configured", nil)
	}
	if role, ok := wardInvocationRole(task.RunID, invocationID); ok {
		return "", fmt.Errorf("check admission %s runs the ward role %s: %w",
			invocationID, role, domain.ErrParentKeyMismatch)
	}
	if !ownVerificationInvocation(task) {
		return "", fmt.Errorf("check admission %s is not one of run %s's verifications: %w",
			invocationID, task.RunID, domain.ErrParentKeyMismatch)
	}
	mode := e.admission.environment.OperatingMode
	switch mode {
	case domain.ModeAttendedDev, domain.ModeUnattended:
		return mode, nil
	}
	return "", fmt.Errorf("check admission %s under mode %q: %w",
		invocationID, mode, domain.ErrInvalidOperatingMode)
}

// admitCheckOffers is the write both check gates end in: in one transaction
// the task's execution is open, store.AdmitCheckOffers grants one of offers
// or the place the verification already holds, and the grant clears the
// cordoned_launch_cap or backend_not_conformant hold recorded under the
// invocation. A refused proof or run account, and a place held under another
// class, unwrap to errCordonedCheckUnavailable.
func (e *Engine) admitCheckOffers(
	ctx context.Context, task productionPublicationTask, offers store.CordonedCheckOffers,
) (domain.CordonedCheckAdmission, error) {
	invocationID := task.verificationInvocationID()
	var admitted domain.CordonedCheckAdmission
	err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, task.RunID); err != nil {
			return err
		}
		var err error
		if admitted, err = tx.AdmitCheckOffers(ctx, offers); err != nil {
			return err
		}
		return clearCheckHold(ctx, tx, task.RunID, invocationID)
	})
	switch {
	case err == nil:
		return admitted, nil
	case errors.Is(err, domain.ErrCordonedLaunchCap):
		return domain.CordonedCheckAdmission{}, err
	case store.ConformanceRefusal(err):
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the host's proof doesn't admit it", err)
	case errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost):
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the host's run account doesn't admit it", err)
	case errors.Is(err, store.ErrCordonedCheckClassChanged):
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "it holds its place under another class", err)
	}
	return domain.CordonedCheckAdmission{}, err
}

// checkHoldRecorded reports whether the run holds under the
// cordoned_launch_cap or backend_not_conformant invocation, a verification,
// recorded.
func checkHoldRecorded(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, invocation domain.InvocationID,
) (bool, error) {
	hold, present, err := tx.GetRunHold(ctx, runID)
	if err != nil || !present || hold.InvocationID == nil || *hold.InvocationID != invocation {
		return false, err
	}
	return hold.Reason == domain.HoldCordonedLaunchCap || hold.Reason == domain.HoldBackendNotConformant, nil
}

// clearCheckHold clears that hold.
func clearCheckHold(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID, invocation domain.InvocationID,
) error {
	recorded, err := checkHoldRecorded(ctx, &tx.ReadTx, runID, invocation)
	if err != nil || !recorded {
		return err
	}
	for _, reason := range []domain.RunHoldReason{domain.HoldCordonedLaunchCap, domain.HoldBackendNotConformant} {
		if err := tx.ClearRunHoldCause(ctx, runID, reason); err != nil {
			return err
		}
	}
	return nil
}
