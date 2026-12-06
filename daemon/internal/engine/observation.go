package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const observationRefreshInterval = 10 * time.Second

type observationStamp struct {
	state string
	at    time.Time
}

type observationPace struct {
	mu    sync.Mutex
	stamp map[string]observationStamp
}

const observationPaceSweepSize = 256

func (p *observationPace) due(key, state string, now time.Time) bool {
	due, _ := p.dueChanged(key, state, now)
	return due
}

func (p *observationPace) dueChanged(key, state string, now time.Time) (due, changed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stamp == nil {
		p.stamp = make(map[string]observationStamp)
	}
	last, ok := p.stamp[key]
	if ok && last.state == state {
		if age := now.Sub(last.at); age >= 0 && age < observationRefreshInterval {
			return false, false
		}
	}
	if len(p.stamp) >= observationPaceSweepSize {
		for staleKey, stamp := range p.stamp {
			if age := now.Sub(stamp.at); age >= observationRefreshInterval || age < 0 {
				delete(p.stamp, staleKey)
			}
		}
	}
	p.stamp[key] = observationStamp{state: state, at: now}
	return true, !ok || last.state != state
}

func (p *observationPace) forget(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.stamp, key)
}

func observedStatus(s exec.Status) (domain.ObservedInvocationStatus, bool) {
	switch s {
	case exec.StatusPending:
		return domain.ObservedStatusPending, true
	case exec.StatusRunning:
		return domain.ObservedStatusRunning, true
	case exec.StatusCompleted:
		return domain.ObservedStatusCompleted, true
	case exec.StatusFailed:
		return domain.ObservedStatusFailed, true
	case exec.StatusCanceled:
		return domain.ObservedStatusCanceled, true
	case exec.StatusBlocked:
		return domain.ObservedStatusBlocked, true
	case exec.StatusGone:
		return domain.ObservedStatusGone, true
	}
	return "", false
}

var ErrImageUpkeepPending = errors.New("image upkeep is pending for the run's base")

type ImageUpkeepPendingError struct {
	Hold domain.ImageUpkeepHold
}

func (e *ImageUpkeepPendingError) Error() string {
	return fmt.Sprintf("%s: waiting on %s", ErrImageUpkeepPending, e.Hold.Pending)
}

func (e *ImageUpkeepPendingError) Is(target error) bool { return target == ErrImageUpkeepPending }

var ErrQuotaWindowExhausted = errors.New("the refused quota window has not reset")

type QuotaWindowExhaustedError struct {
	Hold domain.QuotaWindowHold
}

func (e *QuotaWindowExhaustedError) Error() string {
	return fmt.Sprintf("%s: %s on %s resets at %s", ErrQuotaWindowExhausted,
		e.Hold.Window, e.Hold.Pool, e.Hold.ResetsAt.Format(time.RFC3339))
}

func (e *QuotaWindowExhaustedError) Is(target error) bool { return target == ErrQuotaWindowExhausted }

type holdDetail struct {
	refusal         *domain.AdmissionRefusal
	imageUpkeep     *domain.ImageUpkeepHold
	usagePool       *domain.UsagePoolID
	quotaWindow     *domain.QuotaWindowHold
	machineCapacity *domain.MachineCapacityHold
	cordonedLaunch  *domain.CordonedLaunchHold
}

func holdDetailFor(err error) holdDetail {
	detail := holdDetail{refusal: admissionRefusalDetail(err)}
	var pending *ImageUpkeepPendingError
	if errors.As(err, &pending) {
		hold := pending.Hold
		detail.imageUpkeep = &hold
	}
	var exhausted *domain.UsagePoolExhaustedError
	if errors.As(err, &exhausted) {
		pool := exhausted.Pool
		detail.usagePool = &pool
	}
	var quota *QuotaWindowExhaustedError
	if errors.As(err, &quota) {
		hold := quota.Hold
		detail.quotaWindow = &hold
	}
	var capacity *domain.MachineCapacityError
	if errors.As(err, &capacity) {
		hold := capacity.Hold
		detail.machineCapacity = &hold
	}
	var cordoned *domain.CordonedLaunchCapError
	if errors.As(err, &cordoned) {
		hold := cordoned.Hold
		detail.cordonedLaunch = &hold
	}
	return detail
}

func productionBlockReason(reason string) (domain.RunHoldReason, bool) {
	if mapped, ok := domain.DefinitivePublicationBlockReason(reason); ok {
		return mapped, true
	}
	if reason == productionBlockExternal {
		return domain.HoldExternalConflict, true
	}
	return "", false
}

func (e *Engine) observeInvocation(
	ctx context.Context, runID domain.RunID,
	invocationID domain.InvocationID, inspection exec.Inspection,
) error {
	status, ok := observedStatus(inspection.Status)
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	state := string(status)
	if inspection.Live {
		state += "+live"
	}
	key := "inv:" + string(invocationID)
	if !e.pace.due(key, state, now) {
		return nil
	}
	if err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordInvocationObservation(ctx, domain.InvocationObservation{
			InvocationID: invocationID, RunID: runID,
			Status: status, Live: inspection.Live, ObservedAt: now,
		})
	}); err != nil {
		e.pace.forget(key)
		return err
	}
	return nil
}

func (e *Engine) observeRunHold(
	ctx context.Context, runID domain.RunID,
	invocationID domain.InvocationID, reason domain.RunHoldReason, detail holdDetail,
) error {
	now := time.Now().UTC()
	key := "hold:" + string(runID)
	due, changed := e.pace.dueChanged(key, holdPaceState(reason, detail), now)
	if !due {
		return nil
	}
	if err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := recordRunHold(ctx, tx, runID, invocationID, reason, detail, now); err != nil {
			return err
		}
		return raiseHeldWorkNotice(ctx, tx, runID, reason, now)
	}); err != nil {
		e.pace.forget(key)
		return err
	}
	if changed {
		attrs := []any{"run", string(runID), "invocation", string(invocationID), "reason", string(reason)}
		if detail.refusal != nil {
			attrs = append(attrs, "check", string(detail.refusal.Check))
		}
		if detail.imageUpkeep != nil {
			attrs = append(attrs, "pending", string(detail.imageUpkeep.Pending))
		}
		if detail.usagePool != nil {
			attrs = append(attrs, "usage_pool", string(*detail.usagePool))
		}
		if quota := detail.quotaWindow; quota != nil {
			attrs = append(attrs, "usage_pool", string(quota.Pool), "window", quota.Window,
				"resets_at", quota.ResetsAt.Format(time.RFC3339))
		}
		if capacity := detail.machineCapacity; capacity != nil {
			attrs = append(attrs, "reservation_mib", capacity.ReservationMiB,
				"reserved_mib", capacity.ReservedMiB, "budget_mib", capacity.BudgetMiB, "ahead", capacity.Ahead)
		}
		if cordoned := detail.cordonedLaunch; cordoned != nil {
			attrs = append(attrs, "cordoned_launch", *cordoned)
		}
		e.logger.Info("run hold recorded", attrs...)
	}
	return nil
}

func holdPaceState(reason domain.RunHoldReason, detail holdDetail) string {
	state := string(reason)
	if refusal := detail.refusal; refusal != nil {
		state += "+" + string(refusal.Check)
		if refusal.Agent != nil {
			state += "+" + *refusal.Agent
		}
		if refusal.LaunchDigest != nil {
			state += "+" + string(*refusal.LaunchDigest)
		}
		if unserved := refusal.Unserved; unserved != nil {
			state += "+" + string(unserved.Part)
			if unserved.EnrollmentID != nil {
				state += "+" + string(*unserved.EnrollmentID)
			}
		}
	}
	if upkeep := detail.imageUpkeep; upkeep != nil {
		state += "+" + string(upkeep.Pending)
		if upkeep.RefusalRecordID != nil {
			state += "+" + string(*upkeep.RefusalRecordID)
		}
		if upkeep.ProposalItemID != nil {
			state += "+" + string(*upkeep.ProposalItemID)
		}
		if upkeep.MaintenanceTaskID != nil {
			state += "+" + string(*upkeep.MaintenanceTaskID)
		}
	}
	if pool := detail.usagePool; pool != nil {
		state += "+" + string(*pool)
	}
	if quota := detail.quotaWindow; quota != nil {
		state += "+" + string(quota.Pool) + "+" + quota.Window + "+" + quota.ResetsAt.Format(time.RFC3339Nano)
	}
	if capacity := detail.machineCapacity; capacity != nil {
		state += fmt.Sprintf("+%d+%d+%d+%d",
			capacity.ReservationMiB, capacity.ReservedMiB, capacity.BudgetMiB, capacity.Ahead)
	}
	if cordoned := detail.cordonedLaunch; cordoned != nil {
		body, _ := json.Marshal(cordoned)
		state += "+" + string(body)
	}
	return state
}

func recordRunHold(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID,
	invocationID domain.InvocationID, reason domain.RunHoldReason,
	detail holdDetail, now time.Time,
) error {
	hold := domain.RunHoldObservation{
		RunID: runID, Reason: reason, Detail: detail.refusal, ImageUpkeep: detail.imageUpkeep,
		UsagePool: detail.usagePool, QuotaWindow: detail.quotaWindow, MachineCapacity: detail.machineCapacity,
		CordonedLaunch: detail.cordonedLaunch, FirstObservedAt: now, LastObservedAt: now,
	}
	if invocationID != "" {
		hold.InvocationID = &invocationID
	}
	return tx.RecordRunHold(ctx, hold)
}

func (e *Engine) observeRefusalHold(
	ctx context.Context, runID domain.RunID, invocationID domain.InvocationID, err error,
) error {
	reason, ok := dispatchHoldReason(err)
	if !ok {
		return nil
	}
	return e.observeRunHold(ctx, runID, invocationID, reason, holdDetailFor(err))
}

const refusalRecoveredPaceState = "refusal-recovered"

func (e *Engine) clearRefusalHold(ctx context.Context, runID domain.RunID) error {
	key := "hold:" + string(runID)
	if !e.pace.due(key, refusalRecoveredPaceState, time.Now().UTC()) {
		return nil
	}
	if err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, reason := range refusalHoldReasons {
			if err := tx.ClearRunHoldCause(ctx, runID, reason); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		e.pace.forget(key)
		return err
	}
	return nil
}
