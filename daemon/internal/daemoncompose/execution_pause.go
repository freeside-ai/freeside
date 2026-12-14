package daemoncompose

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	executionPauseItemPrefix       = "system-health-execution-pause-"
	executionPauseCode             = "execution_pause"
	unusedExecutionPauseItemPrefix = "system-health-unused-execution-pause-"
	unusedExecutionPauseCode       = "execution_pause_unused"
	executionPauseUnusedAfter      = time.Hour
	executionPauseSetBy            = "daemon:execution-pause"
	executionPauseInterval         = 5 * time.Second
)

func ReadExecutionPause(ctx context.Context, st *store.Store) (*domain.ExecutionPauseSettings, error) {
	var pause *domain.ExecutionPauseSettings
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pause, err = tx.ExecutionPause(ctx)
		return err
	})
	return pause, err
}

func RequestExecutionPause(ctx context.Context, st *store.Store, setBy string, at time.Time) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		pause, err := tx.ExecutionPause(ctx)
		if err != nil || pause != nil {
			return err
		}
		if err := appendExecutionPause(ctx, tx, domain.ExecutionPauseRequested, setBy, at); err != nil {
			return err
		}
		open, err := openPauseCards(ctx, &tx.ReadTx, executionPauseItemPrefix)
		if err != nil || len(open) != 0 {
			return err
		}
		return putPauseCard(ctx, tx, executionPauseItemPrefix, executionPauseCode,
			"Agent execution is pausing: an operator ran freesided execution pause. This daemon "+
				"starts no new work and waits for its running work to finish, then restarts without "+
				"execution so a deputy run can use the App authority. Run freesided execution resume "+
				"to cancel the pause, or to restart this daemon with execution once the deputy run ends.", at)
	})
}

func ResumeExecution(ctx context.Context, st *store.Store, setBy string, at time.Time) (bool, error) {
	at = at.UTC()
	var cleared bool
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		pause, err := tx.ExecutionPause(ctx)
		if err != nil {
			return err
		}
		if pause != nil {
			if err := appendExecutionPause(ctx, tx, "", setBy, at); err != nil {
				return err
			}
			cleared = true
		}
		for _, prefix := range []string{executionPauseItemPrefix, unusedExecutionPauseItemPrefix} {
			if err := concludePauseCards(ctx, tx, prefix, at,
				"Resolved when the operator resumed execution."); err != nil {
				return err
			}
		}
		return nil
	})
	return cleared, err
}

func concludePauseCards(ctx context.Context, tx *store.WriteTx, prefix string, at time.Time, reason string) error {
	open, err := openPauseCards(ctx, &tx.ReadTx, prefix)
	if err != nil {
		return err
	}
	for _, item := range open {
		item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, at, reason, nil)
		if err != nil {
			return err
		}
		item.ItemVersion++
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}

func releaseExecutionPause(ctx context.Context, st *store.Store, at time.Time) (bool, error) {
	var released bool
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		pause, err := tx.ExecutionPause(ctx)
		if err != nil || pause == nil || pause.State != domain.ExecutionPauseRequested {
			return err
		}
		released = true
		return appendExecutionPause(ctx, tx, domain.ExecutionPauseReleased, executionPauseSetBy, at)
	})
	return released, err
}

func appendExecutionPause(
	ctx context.Context, tx *store.WriteTx, state domain.ExecutionPauseState, setBy string, at time.Time,
) error {
	var value json.RawMessage
	if state != "" {
		encoded, err := json.Marshal(domain.ExecutionPauseSettings{State: state})
		if err != nil {
			return err
		}
		value = encoded
	}
	_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
		Section: domain.InstanceSectionExecutionPause, Value: value, SetBy: setBy,
	}, at.UTC())
	return err
}

func openPauseCards(ctx context.Context, tx *store.ReadTx, prefix string) ([]domain.AttentionItem, error) {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return nil, err
	}
	var open []domain.AttentionItem
	for _, item := range items {
		if strings.HasPrefix(string(item.ID), prefix) {
			open = append(open, item)
		}
	}
	return open, nil
}

func putPauseCard(ctx context.Context, tx *store.WriteTx, prefix, code, reason string, at time.Time) error {
	serverState, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return err
	}
	at = at.UTC()
	posture := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%d", prefix, serverState.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: code, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &at, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}

type executionPauseWaiter struct {
	store         *store.Store
	readiness     func(context.Context) (signet.RestartReadinessResponse, error)
	restart       func()
	leaseRoot     string
	stateDir      string
	retryStateDir string
	now           func() time.Time
	logger        *slog.Logger
}

func (w executionPauseWaiter) run(ctx context.Context) error {
	ticker := time.NewTicker(executionPauseInterval)
	defer ticker.Stop()
	leaseSeen := w.now()
	for {
		restartMessage, err := w.step(ctx, &leaseSeen)
		if err != nil {
			return err
		}
		if restartMessage != "" {
			w.logger.Info(restartMessage)
			w.restart()
			<-ctx.Done()
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (w executionPauseWaiter) step(ctx context.Context, leaseSeen *time.Time) (string, error) {
	pause, err := ReadExecutionPause(ctx, w.store)
	if err != nil {
		return "", err
	}
	if err := w.watchUnused(ctx, pause, leaseSeen); err != nil {
		return "", err
	}
	if pause == nil {
		if w.retryStateDir == "" {
			return "", nil
		}
		free, err := prodAuthorityFree(w.retryStateDir, w.leaseRoot)
		if err != nil {
			w.logger.Warn("app authority retry: cannot check whether the authority is free",
				"state_dir", w.retryStateDir, "lease_root", w.leaseRoot, "error", err)
			return "", nil
		}
		if free {
			return "app authority writer lock is free; restarting to retry execution", nil
		}
		return "", nil
	}
	if pause.State != domain.ExecutionPauseRequested {
		return "", nil
	}
	readiness, err := w.readiness(ctx)
	if err != nil || len(readiness.Blockers) != 0 {
		return "", err
	}
	released, err := releaseExecutionPause(ctx, w.store, w.now().UTC())
	if err != nil || !released {
		return "", err
	}
	return "execution pause released; restarting without execution", nil
}

func (w executionPauseWaiter) watchUnused(
	ctx context.Context, pause *domain.ExecutionPauseSettings, leaseSeen *time.Time,
) error {
	now := w.now()
	if pause == nil || pause.State != domain.ExecutionPauseReleased {
		*leaseSeen = now
		return syncUnusedPauseCard(ctx, w.store, false, "Resolved when the pause cleared.", now)
	}
	free, err := prodAuthorityFree(w.stateDir, w.leaseRoot)
	if err != nil {
		w.logger.Warn("execution pause: cannot check whether the App authority is in use",
			"state_dir", w.stateDir, "lease_root", w.leaseRoot, "error", err)
		return nil
	}
	if !free {
		*leaseSeen = now
		return syncUnusedPauseCard(ctx, w.store, false, "Resolved when another process took the App authority.", now)
	}
	return syncUnusedPauseCard(ctx, w.store, now.Sub(*leaseSeen) >= executionPauseUnusedAfter, "", now)
}

func syncUnusedPauseCard(ctx context.Context, st *store.Store, want bool, reason string, at time.Time) error {
	var open []domain.AttentionItem
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, err = openPauseCards(ctx, tx, unusedExecutionPauseItemPrefix)
		return err
	}); err != nil {
		return err
	}
	if want == (len(open) != 0) {
		return nil
	}
	at = at.UTC()
	return st.Write(ctx, func(tx *store.WriteTx) error {
		if !want {
			return concludePauseCards(ctx, tx, unusedExecutionPauseItemPrefix, at, reason)
		}
		pause, err := tx.ExecutionPause(ctx)
		if err != nil || pause == nil || pause.State != domain.ExecutionPauseReleased {
			return err
		}
		open, err := openPauseCards(ctx, &tx.ReadTx, unusedExecutionPauseItemPrefix)
		if err != nil || len(open) != 0 {
			return err
		}
		return putPauseCard(ctx, tx, unusedExecutionPauseItemPrefix, unusedExecutionPauseCode,
			"Agent execution has been paused for over an hour with no deputy run holding the App "+
				"authority. This daemon serves without execution until the pause clears. Run freesided "+
				"execution resume to restart it with execution.", at)
	})
}

type ExecutionPauseStatus struct {
	Pause      *domain.ExecutionPauseSettings  `json:"pause"`
	Readiness  signet.RestartReadinessResponse `json:"readiness"`
	Executes   bool                            `json:"executes"`
	Checking   bool                            `json:"checking"`
	Restarting bool                            `json:"restarting"`
}

type ExecutionPauseControl struct {
	store     *store.Store
	readiness func(context.Context) (signet.RestartReadinessResponse, error)
	restart   func()
	now       func() time.Time
	composes  bool
	checks    *startChecks
}

func (c *ExecutionPauseControl) Pause(ctx context.Context, setBy string) (ExecutionPauseStatus, error) {
	if err := c.checks.refuseWhileRunning(); err != nil {
		return ExecutionPauseStatus{}, fmt.Errorf("execution pause: %w", err)
	}
	if err := RequestExecutionPause(ctx, c.store, setBy, c.now().UTC()); err != nil {
		return ExecutionPauseStatus{}, fmt.Errorf("execution pause: %w", err)
	}
	return c.Status(ctx)
}

func (c *ExecutionPauseControl) Resume(ctx context.Context, setBy string) (ExecutionPauseStatus, error) {
	if err := c.checks.refuseWhileRunning(); err != nil {
		return ExecutionPauseStatus{}, fmt.Errorf("execution resume: %w", err)
	}
	if _, err := ResumeExecution(ctx, c.store, setBy, c.now().UTC()); err != nil {
		return ExecutionPauseStatus{}, fmt.Errorf("execution resume: %w", err)
	}
	status, err := c.Status(ctx)
	if err != nil {
		return ExecutionPauseStatus{}, err
	}
	if !c.composes {
		c.restart()
		status.Restarting = true
	}
	return status, nil
}

func (c *ExecutionPauseControl) Status(ctx context.Context) (ExecutionPauseStatus, error) {
	pause, err := ReadExecutionPause(ctx, c.store)
	if err != nil {
		return ExecutionPauseStatus{}, fmt.Errorf("execution pause: %w", err)
	}
	readiness, err := c.readiness(ctx)
	if err != nil {
		return ExecutionPauseStatus{}, fmt.Errorf("execution pause: %w", err)
	}
	checking := c.checks.running.Load()
	return ExecutionPauseStatus{
		Pause: pause, Readiness: readiness, Executes: c.composes && !checking, Checking: checking,
	}, nil
}

func nowOrWallClock(now func() time.Time) func() time.Time {
	if now != nil {
		return now
	}
	return time.Now
}
