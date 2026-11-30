package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// admissionConfigurationChangedPrefix names the notice of an attempt the
// driver started under a backend configuration this daemon no longer yields,
// and can't recover under the one it does (refuseHeldReplay).
const admissionConfigurationChangedPrefix = "admission-configuration-changed-"

// readmitStaleAdmission gives a recorded, never-started unattended attempt a
// fresh admission when the daemon or its backend changed since the attempt
// was admitted (issue #3433), or when the named host it was admitted to can't
// take it now (#3784). The start authority refuses an admission bound
// to a configuration the running process does not yield, and a recorded
// attempt replays only its stored admission, so without this the attempt
// would hold on every pass, for ever, or until its host came back.
//
// It acts only when this engine admits unattended work and the stored
// admission is unattended, and either it binds another configuration than the
// one this process yields for its image on its recorded host, or it is under
// the cordon on a named host closed to it (awayConditions). Then the driver decides: an invocation it has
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
// A closed host is left out of the offers the fresh admission is placed
// among, so the attempt moves only to another host and one that comes back
// meanwhile changes nothing. With no offer left it waits for its hosts
// (errHostsClosed) and keeps its stored admission, so it starts on its own
// host when that one is the first back. A lost host's attempt waits for that
// host alone, even when its configuration changed.
//
// An invocation the driver knows did start, and its writer may have run, so
// it is never admitted again: its stored admission still binds it, and the
// stage driver's own recovery owns it. held reports such an attempt, whose
// configuration moved, for the caller to replay. The driver answers the replay
// from its intent: exec.ErrDuplicateStart for one it still owns, which settles
// the dispatch, and a refusal otherwise (refuseHeldReplay). Inspect can't
// decide between the two (#3893). It answers running both for an attempt the
// driver is collecting and for one it has quarantined, and for one the driver
// refuses it answers running and the refusal in turn. So its refusal for the
// moved configuration is replayed too. An attempt under the cordon whose named
// host hasn't named its configuration is held here instead
// (hostConfigurationUnknown). One whose configuration stands, and whose host is
// only closed, stays the driver's with nothing recorded. Any other Inspect
// error fails closed: nothing is superseded, and the dispatch reservation stays
// with an attempt that may be running.
//
// reserved reports, with a refusal, whether the stored admission carries a
// dispatch reservation for the caller to release (Engine.refuseStart).
func (e *Engine) readmitStaleAdmission(
	ctx context.Context, binding invocationBinding, stage domain.Stage, invocationID domain.InvocationID,
) (reserved, held bool, err error) {
	if e.admission == nil || e.admission.environment.OperatingMode != domain.ModeUnattended {
		return false, false, nil
	}
	var (
		stale domain.ExecutionAdmission
		found bool
		away  []domain.ExecutionHostCondition
		lost  bool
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
		if err != nil {
			return err
		}
		found = true
		away, lost, err = awayConditions(ctx, tx, stale)
		return err
	}); err != nil {
		return false, false, fmt.Errorf("read admission of invocation %q: %w", invocationID, err)
	}
	// An attempt with no admission is recordAttempt's to refuse.
	if !found || stale.OperatingMode != domain.ModeUnattended {
		return false, false, nil
	}
	running := e.admission.runningConfigurationDigest(stale.Host(), stale.Backend, stale.ImageRef)
	moved := running != stale.BackendConfigurationDigest
	if !moved && len(away) == 0 {
		return false, false, nil
	}
	reserved = stale.AuthIdentityID != nil
	if _, err := e.driver.Inspect(ctx, invocationID); err == nil ||
		moved && errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
		if !moved {
			return false, false, nil
		}
		if err := hostConfigurationUnknown(stale, running); err != nil {
			return false, false, fmt.Errorf("invocation %q started: %w", invocationID, err)
		}
		return false, true, nil
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		return false, false, fmt.Errorf("inspect invocation %q before re-admission: %w", invocationID, err)
	}
	if lost {
		return reserved, false, fmt.Errorf("invocation %q keeps its lost host: %w", invocationID,
			closedHosts(stale.Host(), domain.ExecutionHostLost))
	}
	// A project that is not ready holds the re-admission before it is
	// derived, as a new attempt's is, and again in the superseding write
	// (#3212).
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		return requireProjectReady(ctx, e.readinessGate, tx, binding.run.ProjectID)
	}); err != nil {
		return reserved, false, err
	}
	fresh, _, _, err := e.admitAttemptOffers(ctx, binding, stage, invocationID)
	if err != nil {
		return reserved, false, err
	}
	if len(away) > 0 {
		if fresh, err = leaveHost(fresh, stale.Host(), away); err != nil {
			return reserved, false, fmt.Errorf("re-admit invocation %q: %w", invocationID, err)
		}
	}
	// A host names its configuration while the daemon runs, so it
	// may have named the stored admission's since running was read. That
	// admission is current again, and the replay starts under it.
	if slices.ContainsFunc(fresh.Admissions, func(offer domain.ExecutionAdmission) bool {
		return offer.Host() == stale.Host() && offer.BackendConfigurationDigest == stale.BackendConfigurationDigest
	}) {
		return false, false, nil
	}
	// A host's recheck can begin between the read that offered it and this
	// write, and the stored admission may name another host to classify by.
	return reserved, false, e.holdOffers(ctx, e.store.Write(ctx, func(tx *store.WriteTx) error {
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

// awayConditions returns, in domain.AllExecutionHostConditions order, the
// recorded conditions of a launch's named host under which it is placed
// again: the host is unreachable, or its launcher is another build, and
// neither says when it ends. A host that is full, pressured, or unproven
// keeps its launches, because each of those ends while the host serves. lost
// reports a host declared lost, which keeps them too, whatever else is recorded
// on it (devlog/2026-11-29-1430-named-host-offers.md). It returns neither for a
// launch on the daemon's host or outside the cordon, and for a host whose
// record is gone.
func awayConditions(
	ctx context.Context, tx *store.ReadTx, admission domain.ExecutionAdmission,
) (away []domain.ExecutionHostCondition, lost bool, err error) {
	if admission.Host() == domain.DaemonHostID || !domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
		return nil, false, nil
	}
	host, err := tx.ExecutionHost(ctx, admission.Host())
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	recorded := func(condition domain.ExecutionHostCondition) bool {
		return slices.ContainsFunc(host.Conditions, func(observed domain.HostObservedCondition) bool {
			return observed.Condition == condition
		})
	}
	if recorded(domain.ExecutionHostLost) {
		return nil, true, nil
	}
	for _, condition := range []domain.ExecutionHostCondition{
		domain.ExecutionHostUnreachable, domain.ExecutionHostOtherBuild,
	} {
		if recorded(condition) {
			away = append(away, condition)
		}
	}
	return away, false, nil
}

// leaveHost takes host's offer out of offers and closes host by away, unless
// the offers already close it. With no offer left it refuses, naming every
// closed host.
func leaveHost(
	offers store.AdmissionOffers, host domain.ExecutionHostID, away []domain.ExecutionHostCondition,
) (store.AdmissionOffers, error) {
	closed := maps.Clone(offers.Closed)
	if closed == nil {
		closed = make(map[domain.ExecutionHostID][]domain.ExecutionHostCondition)
	}
	if _, ok := closed[host]; !ok {
		closed[host] = away
	}
	left := store.AdmissionOffers{Closed: closed}
	for _, offer := range offers.Admissions {
		if offer.Host() != host {
			left.Admissions = append(left.Admissions, offer)
		}
	}
	if len(left.Admissions) > 0 {
		return left, nil
	}
	var hold domain.CordonedLaunchHold
	for _, id := range slices.Sorted(maps.Keys(closed)) {
		hold.Hosts = append(hold.Hosts, domain.CordonedLaunchHost{HostID: id, Conditions: closed[id]})
	}
	return store.AdmissionOffers{}, fmt.Errorf("host %q is closed by %v and no other host is offered: %w",
		host, away, errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: hold}))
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

// refuseHeldReplay answers a refused replay of an attempt the driver holds
// whose configuration moved (readmitStaleAdmission). It keeps the dispatch
// reservation, because the attempt may be running.
//
// A driver that refuses for the moved configuration can't recover the attempt
// under the one this daemon yields. The run keeps the backend_not_conformant
// hold the refusal records, and one execution_failure notice tells the
// operator why it waits. Later passes converge on the open notice, starting
// the invocation releases it, and closing the task's workflow expires it. A
// retryable check, such as one that couldn't reach its authority, waits as a
// pending one does, because the restart that replaced the build emptied the
// authority's cache. Any other refusal stands as it is.
func (e *Engine) refuseHeldReplay(
	ctx context.Context, entry store.QueueEntry, binding invocationBinding,
	invocationID domain.InvocationID, refusal error,
) error {
	if errors.Is(refusal, domain.ErrAdmissionConfigurationMismatch) {
		if err := recordProductionQuarantine(ctx, e.store, e.signet, admissionConfigurationChangedPrefix,
			binding.run.ID, binding.run.ProjectID, admissionConfigurationChangedReason(invocationID),
		); err != nil {
			// Without the refusal, whose hold would hide this failure.
			return fmt.Errorf("intent %q: notice of a refused replay: %w", entry.IdempotencyKey, err)
		}
	} else if errors.Is(refusal, stage.ErrRecoveryRetryable) {
		refusal = errors.Join(errStartAuthorityPending, refusal)
	}
	return e.refuseStart(ctx, entry, invocationID, false, refusal)
}

// admissionConfigurationChangedReason is the notice's operator-facing reason.
func admissionConfigurationChangedReason(invocationID domain.InvocationID) string {
	return fmt.Sprintf("Invocation %s started before the daemon or its runner backend changed, "+
		"so this daemon cannot run or recover it, and it waits under backend_not_conformant. "+
		"Restarting the daemon on the configuration it started under lets it continue; "+
		"otherwise stop the task.", invocationID)
}
