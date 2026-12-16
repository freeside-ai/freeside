package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const heldWorkNoticeAfter = 15 * time.Minute

const (
	heldWorkNoticeItemPrefix = "work-held-"
	heldWorkDiagnosticCode   = "work_held"
)

func heldWorkNoticeID(runID domain.RunID, holdStart time.Time) domain.ItemID {
	return domain.ItemID(fmt.Sprintf("%s%s-%d", heldWorkNoticeItemPrefix, runID, holdStart.Unix()))
}

func parseHeldWorkNoticeID(id domain.ItemID) (domain.RunID, int64, bool) {
	rest, ok := strings.CutPrefix(string(id), heldWorkNoticeItemPrefix)
	if !ok {
		return "", 0, false
	}
	cut := strings.LastIndexByte(rest, '-')
	if cut <= 0 {
		return "", 0, false
	}
	suffix := rest[cut+1:]
	if suffix == "" || strings.Trim(suffix, "0123456789") != "" {
		return "", 0, false
	}
	holdStart, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil {
		return "", 0, false
	}
	return domain.RunID(rest[:cut]), holdStart, true
}

func raiseHeldWorkNotice(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID,
	reason domain.RunHoldReason, now time.Time,
) error {
	if err := tx.RequireRunWorkflowOpen(ctx, runID); err != nil {
		if errors.Is(err, store.ErrTaskWorkflowClosed) {
			return nil
		}
		return err
	}
	if !slices.Contains(refusalHoldReasons, reason) {
		return nil
	}
	hold, found, err := tx.GetRunHold(ctx, runID)
	if err != nil || !found {
		return err
	}
	if now.Sub(hold.FirstObservedAt) < heldWorkNoticeAfter {
		return nil
	}
	_, err = tx.GetAttentionItem(ctx, heldWorkNoticeID(runID, hold.FirstObservedAt))
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if stopped, err := heldWorkTaskStopped(ctx, &tx.ReadTx, runID); err != nil || stopped {
		return err
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	item, err := HeldWorkNoticeItem(ctx, tx, heldWorkNoticeID(runID, hold.FirstObservedAt), run, hold, now)
	if err != nil {
		return err
	}
	return tx.PutTaskAttentionItem(ctx, item, runID)
}

func HeldWorkNoticeItem(
	ctx context.Context, tx *store.WriteTx, id domain.ItemID, run domain.Run,
	hold domain.RunHoldObservation, createdAt time.Time,
) (domain.AttentionItem, error) {
	taskID := run.TaskID
	subject := domain.Subject{Type: domain.SubjectTask, ID: domain.SubjectID(taskID), TaskID: &taskID}
	names, err := tx.DisplayNamesFor(ctx, run.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	posture := domain.HealthPostureAdvisory
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        id,
		ProjectID: run.ProjectID, Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason: fmt.Sprintf(
			"Run %s has been held since %s with hold reason %s. %s"+
				"Freeside keeps retrying it. "+
				"This notice resolves itself when the hold clears, its cause changes, or the task is stopped.",
			run.ID, hold.FirstObservedAt.Format(time.RFC3339), hold.Reason, admissionRefusalSentence(hold.Detail)),
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: heldWorkDiagnosticCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
}

func admissionRefusalSentence(detail *domain.AdmissionRefusal) string {
	if detail == nil {
		return ""
	}
	sentence := "When this notice was raised, admission check " + string(detail.Check) + " refused"
	if detail.Agent != nil {
		sentence += " agent " + *detail.Agent
	} else {
		sentence += " the run"
	}
	if detail.LaunchStage != nil {
		sentence += fmt.Sprintf(" on the %s launch %s", *detail.LaunchStage, *detail.LaunchDigest)
	}
	if detail.Unserved != nil {
		sentence += unservedClause(*detail.Unserved)
	}
	return sentence + ". "
}

func unservedClause(u domain.AdmissionUnserved) string {
	switch u.Part {
	case domain.AgentSelectionPartEnrollment:
		return " because the daemon holds no such enrollment"
	case domain.AgentSelectionPartModel:
		return " because enrollment " + string(*u.EnrollmentID) + " does not serve its model"
	case domain.AgentSelectionPartEffort:
		return " because enrollment " + string(*u.EnrollmentID) + " does not serve its effort for that model"
	}
	return ""
}

func heldWorkTaskStopped(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (bool, error) {
	err := requireTaskExecutionOpen(ctx, tx, runID)
	if errors.Is(err, store.ErrTaskCancellationFenced) {
		return true, nil
	}
	return false, err
}

func (e *Engine) reconcileHeldWorkNotices(ctx context.Context) error {
	var stale []domain.AttentionItem
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stale, err = e.staleHeldWorkNotices(ctx, tx)
		return err
	}); err != nil || len(stale) == 0 {
		return err
	}
	err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		stale, err := e.staleHeldWorkNotices(ctx, &tx.ReadTx)
		if err != nil {
			return err
		}
		if len(stale) == 0 {
			return errReplay
		}
		now := time.Now().UTC()
		for _, item := range stale {
			item.ItemVersion++
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, now,
				"Resolved when the hold ended or its task was stopped.", nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errReplay) {
		return nil
	}
	return err
}

func (e *Engine) staleHeldWorkNotices(ctx context.Context, tx *store.ReadTx) ([]domain.AttentionItem, error) {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return nil, err
	}
	var stale []domain.AttentionItem
	for _, item := range items {
		runID, holdStart, ok := parseHeldWorkNoticeID(item.ID)
		if !ok {
			continue
		}
		if err := tx.RequireItemWorkflowOpen(ctx, item); err != nil {
			if errors.Is(err, store.ErrTaskWorkflowClosed) {
				continue
			}
			return nil, err
		}
		hold, found, err := tx.GetRunHold(ctx, runID)
		if err != nil {
			e.logger.Warn("held-work notice: run hold unreadable",
				"item", string(item.ID), "run", string(runID), "error", err)
			continue
		}
		if found && slices.Contains(refusalHoldReasons, hold.Reason) &&
			hold.FirstObservedAt.Unix() == holdStart {
			run, err := tx.GetRun(ctx, runID)
			if err != nil {
				return nil, err
			}
			task, err := tx.GetTask(ctx, run.TaskID)
			if err != nil {
				return nil, err
			}
			if task.Cancellation == nil || task.Cancellation.ClosedPRMerged != nil {
				continue
			}
		}
		stale = append(stale, item)
	}
	return stale, nil
}
