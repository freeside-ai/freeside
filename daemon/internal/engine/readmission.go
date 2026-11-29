package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// admissionConfigurationChangedPrefix names the notice of an attempt the
// driver started under a backend configuration this daemon no longer yields
// (readmitStaleAdmission).
const admissionConfigurationChangedPrefix = "admission-configuration-changed-"

// readmitStaleAdmission gives a recorded, never-started unattended attempt a
// fresh admission when the daemon or its backend changed since the attempt
// was admitted (issue #3433). The start authority refuses an admission bound
// to a configuration the running process does not yield, and a recorded
// attempt replays only its stored admission, so without this the attempt
// would hold on every pass, for ever.
//
// It acts only when this engine admits unattended work and the stored
// admission is unattended and binds another configuration than the one this
// process yields for its image on its recorded host. Then the driver decides: an invocation it has
// no intent for never started, because the driver commits its intent before
// any runtime object exists, and only this engine's pass calls Start. That
// attempt is admitted again under the running configuration and the stored
// admission is superseded in one write (store.SupersedeUnstartedExecutionAdmission),
// which places the fresh admission again, so a cordoned attempt whose host's
// configuration moved may move to another host.
// The fresh admission keeps the stale one's class, because a run's first
// writer admission fixes it (Engine.writerClass): a class change refuses
// instead, so a warded admission is never superseded by a cordoned one and
// never leaves its memory reservation behind.
// A refused fresh admission returns its refusal, so the attempt holds as a new
// admission would, keeps its stored admission, and a later pass retries.
//
// An invocation the driver knows did start, and its writer may have run, so
// it is never admitted again: its stored admission still binds it, and the
// stage driver's own recovery owns it. It keeps the backend_not_conformant
// hold its start refusal would record, and raises one execution_failure
// notice on the run so the operator learns why it waits; later passes
// converge on the open notice. Starting the invocation releases it, and
// closing the task's workflow expires it. An attempt under the cordon whose
// named host hasn't named its configuration is held without that notice
// (hostConfigurationUnknown). Any other Inspect error fails closed: nothing
// is superseded, and the dispatch reservation stays with an attempt that may
// be running.
//
// reserved reports, with a refusal, whether the stored admission carries a
// dispatch reservation for the caller to release (Engine.refuseStart).
func (e *Engine) readmitStaleAdmission(
	ctx context.Context, binding invocationBinding, stage domain.Stage, invocationID domain.InvocationID,
) (reserved bool, err error) {
	if e.admission == nil || e.admission.environment.OperatingMode != domain.ModeUnattended {
		return false, nil
	}
	var (
		stale domain.ExecutionAdmission
		found bool
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		// The authenticated record, not the current-policy read: whether to
		// supersede is a question about the record as it stands, and the
		// replay that follows re-gates whichever admission it finds.
		stale, err = tx.GetExecutionAdmissionRecord(ctx, invocationID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		found = err == nil
		return err
	}); err != nil {
		return false, fmt.Errorf("read admission of invocation %q: %w", invocationID, err)
	}
	// An attempt with no admission is recordAttempt's to refuse.
	if !found || stale.OperatingMode != domain.ModeUnattended {
		return false, nil
	}
	running := e.admission.runningConfigurationDigest(stale.Host(), stale.Backend, stale.ImageRef)
	if running == stale.BackendConfigurationDigest {
		return false, nil
	}
	reserved = stale.AuthIdentityID != nil
	if _, err := e.driver.Inspect(ctx, invocationID); err == nil {
		if err := hostConfigurationUnknown(stale, running); err != nil {
			return false, fmt.Errorf("invocation %q started: %w", invocationID, err)
		}
		if err := recordProductionQuarantine(ctx, e.store, e.signet, admissionConfigurationChangedPrefix,
			binding.run.ID, binding.run.ProjectID, admissionConfigurationChangedReason(invocationID),
		); err != nil {
			return reserved, err
		}
		return reserved, fmt.Errorf("invocation %q started under backend configuration %s, this daemon yields %s for image %s: %w",
			invocationID, stale.BackendConfigurationDigest, running, stale.ImageRef,
			domain.ErrAdmissionConfigurationMismatch)
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		// The driver's own re-check of a started attempt answers with the same
		// mismatch while its host names no configuration.
		unknown := hostConfigurationUnknown(stale, running)
		if unknown != nil && errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
			return false, fmt.Errorf("invocation %q started: %w", invocationID, unknown)
		}
		return false, fmt.Errorf("inspect invocation %q before re-admission: %w", invocationID, err)
	}
	// A project that is not ready holds the re-admission before it is
	// derived, as a new attempt's is, and again in the superseding write
	// (#3212).
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		return requireProjectReady(ctx, e.readinessGate, tx, binding.run.ProjectID)
	}); err != nil {
		return reserved, err
	}
	fresh, _, _, err := e.admitAttemptOffers(ctx, binding, stage, invocationID)
	if err != nil {
		return reserved, err
	}
	// A host names its configuration while the daemon runs, so it
	// may have named the stored admission's since running was read. That
	// admission is current again, and the replay starts under it.
	if slices.ContainsFunc(fresh.Admissions, func(offer domain.ExecutionAdmission) bool {
		return offer.Host() == stale.Host() && offer.BackendConfigurationDigest == stale.BackendConfigurationDigest
	}) {
		return false, nil
	}
	// A host's recheck can begin between the read that offered it and this
	// write, and the stored admission may name another host to classify by.
	return reserved, e.holdOffers(ctx, e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, binding.run.ID); err != nil {
			return err
		}
		if err := e.requireAdmissionProjectReady(ctx, &tx.ReadTx, fresh.Admissions[0], binding.run.ProjectID); err != nil {
			return err
		}
		if err := e.requireReviewConfigurationApproved(ctx, tx, fresh.Admissions[0]); err != nil {
			return err
		}
		run, err := tx.GetRun(ctx, binding.run.ID)
		if err != nil {
			return err
		}
		memory, err := e.executionMemory(ctx, &tx.ReadTx, run, fresh.Admissions[0])
		if err != nil {
			return err
		}
		_, err = tx.SupersedeUnstartedExecutionAdmission(ctx, stale, fresh, memory)
		return err
	}), fresh.Admissions...)
}

// hostConfigurationUnknown holds a started attempt under the cordon whose
// named host hasn't named the class's configuration to this process yet. That says
// nothing about what the attempt started under, so the attempt waits for the
// host as a new launch does, holds nothing else back, and raises no notice.
func hostConfigurationUnknown(stale domain.ExecutionAdmission, running domain.Digest) error {
	class := domain.RunnerBackendClass(stale.Backend)
	if running != "" || stale.Host() == domain.DaemonHostID || !class.RunsUnderCordon() {
		return nil
	}
	return fmt.Errorf("host %q names no %s configuration: %w", stale.Host(), class,
		closedHosts(stale.Host(), domain.ExecutionHostProofNotCurrent))
}

// closedHosts holds a launch that waits for host alone, closed by condition.
func closedHosts(host domain.ExecutionHostID, condition domain.ExecutionHostCondition) error {
	return errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{{HostID: host, Conditions: []domain.ExecutionHostCondition{condition}}},
	}})
}

// admissionConfigurationChangedReason is the notice's operator-facing reason.
func admissionConfigurationChangedReason(invocationID domain.InvocationID) string {
	return fmt.Sprintf("Invocation %s started before the daemon or its runner backend changed, "+
		"so this daemon cannot run or recover it, and it waits under backend_not_conformant. "+
		"Restarting the daemon on the configuration it started under lets it continue; "+
		"otherwise stop the task.", invocationID)
}
