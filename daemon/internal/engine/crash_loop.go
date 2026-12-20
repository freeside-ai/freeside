package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type DaemonStart struct {
	Store          *store.Store
	Build          domain.Digest
	StartedAt      time.Time
	Now            func() time.Time
	TransitionHook DurableTransitionHook
}

func (e *Engine) RunCrashLoopRecovery(ctx context.Context, cadence LoopCadence) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		e.waitOffPass()
	}()
	return runReconcileLoop(ctx, e.logger, "recover existing work", cadence, e.loopSignals,
		func(ctx context.Context) (bool, error) {
			if w := e.productionPublication; w != nil {
				if err := w.recoverHeldPublications(ctx); err != nil {
					return false, err
				}
			}
			e.reconcileMu.Lock()
			defer e.reconcileMu.Unlock()
			if err := e.retireStoppedInvocations(ctx); err != nil {
				return false, err
			}
			ended, err := e.dispatchOrHoldPending(ctx, true)
			if err != nil {
				return false, err
			}
			accepted, err := e.acceptCompletedInvocations(ctx)
			return ended+accepted > 0, err
		})
}

func (w *productionPublicationWorkflow) recoverHeldPublications(ctx context.Context) error {
	w.passMu.Lock()
	defer w.passMu.Unlock()
	if err := w.recoverReviewsLocked(ctx); err != nil {
		return err
	}
	return w.recordPendingPublicationHolds(ctx, domain.HoldBlockingSystemHealth)
}

func (s DaemonStart) Record(ctx context.Context) error {
	if err := runDurableTransitionHook(s.TransitionHook, DurableTransitionDaemonStart, DurableTransitionBefore); err != nil {
		return err
	}
	if err := s.Store.Write(ctx, func(tx *store.WriteTx) error {
		id, fresh, err := tx.RecordDaemonStart(ctx, s.StartedAt, s.Build)
		if err != nil || !fresh {
			return err
		}
		starts, err := tx.RecentDaemonStarts(ctx)
		if err != nil || !domain.CrashLoop(starts) {
			return err
		}
		held, err := tx.CrashLoopHoldInForce(ctx)
		if err != nil || held {
			return err
		}
		return s.fileHold(ctx, tx, id, starts)
	}); err != nil {
		return fmt.Errorf("record daemon start: %w", err)
	}
	return runDurableTransitionHook(s.TransitionHook, DurableTransitionDaemonStart, DurableTransitionAfter)
}

func (s DaemonStart) fileHold(ctx context.Context, tx *store.WriteTx, id int64, starts []domain.DaemonStart) error {
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return err
	}
	now := s.Now().UTC()
	posture := domain.HealthPostureBlocking
	reason := fmt.Sprintf("The daemon started at %s, %s, and %s without a clean stop. Current build %s. "+
		"All launches are on hold. Choose Resume Unattended to release them. Acknowledge leaves the hold in place.",
		starts[2].StartedAt.Format(time.RFC3339Nano), starts[1].StartedAt.Format(time.RFC3339Nano),
		starts[0].StartedAt.Format(time.RFC3339Nano), s.Build)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("system-health-daemon-crash-loop-%d", id)),
		ProjectID: "project-system", Subject: subject, DisplayNames: names,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh, Reason: reason,
		RequestedDecision: []domain.Action{domain.ActionResumeUnattended, domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: domain.CrashLoopCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &now, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}
