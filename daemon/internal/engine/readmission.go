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

const admissionConfigurationChangedPrefix = "admission-configuration-changed-"

func (e *Engine) readmitStaleAdmission(
	ctx context.Context, binding invocationBinding, stage domain.Stage, invocationID domain.InvocationID,
) (reserved, held bool, err error) {
	if e.admission == nil {
		return false, false, nil
	}
	var (
		stale     domain.ExecutionAdmission
		found     bool
		away      []domain.ExecutionHostCondition
		lost      bool
		signedOut bool
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stale, err = tx.GetExecutionAdmissionRecord(ctx, invocationID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if away, lost, err = awayConditions(ctx, tx, stale); err != nil {
			return err
		}
		err = tx.RequireHostSignIn(ctx, stale)
		if signedOut = errors.Is(err, domain.ErrNoAntigravitySignIn); signedOut {
			return nil
		}
		return err
	}); err != nil {
		return false, false, fmt.Errorf("read admission of invocation %q: %w", invocationID, err)
	}
	if !found {
		return false, false, nil
	}
	if e.admission.environment.OperatingMode != domain.ModeUnattended || stale.OperatingMode != domain.ModeUnattended {
		if !signedOut {
			return false, false, nil
		}
		reserved, err := e.refuseSignedOutReplay(ctx, stale)
		return reserved, false, err
	}
	running := e.admission.runningConfigurationDigest(stale.Host(), stale.Backend, stale.ImageRef)
	moved := running != stale.BackendConfigurationDigest
	if !moved && len(away) == 0 && !signedOut {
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
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		return requireProjectReady(ctx, e.readinessGate, tx, binding.run.ProjectID)
	}); err != nil {
		return reserved, false, err
	}
	fresh, _, _, err := e.admitAttemptOffers(ctx, binding, stage, invocationID)
	if err != nil {
		return reserved, false, err
	}
	if len(away) > 0 && domain.RunnerBackendClass(fresh.Admissions[0].Backend).RunsUnderCordon() {
		if fresh, err = leaveHost(fresh, stale.Host(), away); err != nil {
			return reserved, false, fmt.Errorf("re-admit invocation %q: %w", invocationID, err)
		}
	}
	if slices.ContainsFunc(fresh.Admissions, func(offer domain.ExecutionAdmission) bool {
		return !signedOut && offer.Host() == stale.Host() &&
			offer.BackendConfigurationDigest == stale.BackendConfigurationDigest
	}) {
		return false, false, nil
	}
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

func (e *Engine) refuseSignedOutReplay(
	ctx context.Context, stale domain.ExecutionAdmission,
) (reserved bool, err error) {
	if _, err := e.driver.Inspect(ctx, stale.InvocationID); err == nil {
		return false, nil
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		return false, fmt.Errorf("inspect invocation %q before its sign-in check: %w", stale.InvocationID, err)
	}
	return stale.AuthIdentityID != nil, fmt.Errorf("invocation %q never started and its sign-in ended: %w",
		stale.InvocationID, errors.Join(domain.ErrNoAntigravitySignIn,
			closedHosts(stale.Host(), domain.ExecutionHostNoAntigravitySignIn)))
}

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

func hostConfigurationUnknown(stale domain.ExecutionAdmission, running domain.Digest) error {
	class := domain.RunnerBackendClass(stale.Backend)
	if running != "" || stale.Host() == domain.DaemonHostID || !class.RunsUnderCordon() {
		return nil
	}
	return fmt.Errorf("host %q names no %s configuration: %w", stale.Host(), class,
		closedHosts(stale.Host(), domain.ExecutionHostProofNotCurrent))
}

func closedHosts(host domain.ExecutionHostID, condition domain.ExecutionHostCondition) error {
	return errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{{HostID: host, Conditions: []domain.ExecutionHostCondition{condition}}},
	}})
}

func (e *Engine) refuseHeldReplay(
	ctx context.Context, entry store.QueueEntry, binding invocationBinding,
	invocationID domain.InvocationID, refusal error,
) error {
	if errors.Is(refusal, domain.ErrAdmissionConfigurationMismatch) {
		if err := recordProductionQuarantine(ctx, e.store, e.signet, admissionConfigurationChangedPrefix,
			binding.run.ID, binding.run.ProjectID, admissionConfigurationChangedReason(invocationID),
		); err != nil {
			return fmt.Errorf("intent %q: notice of a refused replay: %w", entry.IdempotencyKey, err)
		}
	} else if errors.Is(refusal, stage.ErrRecoveryRetryable) {
		refusal = errors.Join(errStartAuthorityPending, refusal)
	}
	return e.refuseStart(ctx, entry, invocationID, false, refusal)
}

func admissionConfigurationChangedReason(invocationID domain.InvocationID) string {
	return fmt.Sprintf("Invocation %s started before the daemon or its runner backend changed, "+
		"so this daemon cannot run or recover it, and it waits under backend_not_conformant. "+
		"Restarting the daemon on the configuration it started under lets it continue; "+
		"otherwise stop the task.", invocationID)
}
