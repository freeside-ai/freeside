package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	verificationMemoryHeldItemPrefix = "verification-memory-held-"
	verificationMemoryHeldCode       = "verification_memory_held"
)

var ErrPublicationLaneBusy = errors.New("the publication lane is running work of this task; retry when it finishes")

func verificationMemoryHeldPrefix(id domain.InvocationID) string {
	return verificationMemoryHeldItemPrefix + string(id) + "-"
}

func verificationMemoryHeldInvocation(itemID domain.ItemID) (domain.InvocationID, bool) {
	rest, ok := strings.CutPrefix(string(itemID), verificationMemoryHeldItemPrefix)
	if !ok {
		return "", false
	}
	cut := strings.LastIndexByte(rest, '-')
	if cut <= 0 {
		return "", false
	}
	revision := rest[cut+1:]
	if revision == "" || strings.Trim(revision, "0123456789") != "" {
		return "", false
	}
	return domain.InvocationID(rest[:cut]), true
}

func (w *productionPublicationWorkflow) reproveEndedVerificationReservations(
	ctx context.Context, pendingRuns map[domain.RunID]bool, pendingKnown bool,
) ([]<-chan struct{}, error) {
	if w.proveVerificationAbsent == nil {
		return nil, nil
	}
	bound, err := currentLaunchBound(ctx, w.store, w.launchBound)
	if err != nil || !bound.Budgeted() {
		return nil, err
	}
	var open []domain.LaunchReservation
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenVerificationReservations(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	if err := w.concludeReleasedVerificationAlerts(ctx, open); err != nil {
		return nil, err
	}
	if !pendingKnown {
		return nil, nil
	}
	ended := make([]domain.LaunchReservation, 0, len(open))
	w.verificationMu.Lock()
	for _, reservation := range open {
		if !pendingRuns[reservation.RunID] && !w.verificationReproved[reservation.InvocationID] {
			ended = append(ended, reservation)
		}
	}
	w.verificationMu.Unlock()
	var started []<-chan struct{}
	for _, part := range keyedrun.Partition(ended, func(r domain.LaunchReservation) domain.RunID { return r.RunID }) {
		endRunning := w.running.Begin(domain.RestartBlockerPublication, RunWork(part.Key))
		done := w.runs.Go(part.Key, func() {
			defer endRunning()
			for _, reservation := range part.Items {
				if err := w.reproveEndedVerification(ctx, reservation); err != nil {
					w.outcomes.record(productionPublicationResult{},
						fmt.Errorf("re-prove ended verification reservations: %w", err))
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

func (w *productionPublicationWorkflow) reproveEndedVerification(
	ctx context.Context, reservation domain.LaunchReservation,
) error {
	if ctx.Err() != nil {
		return nil
	}
	w.verificationMu.Lock()
	if w.verificationReproved == nil {
		w.verificationReproved = make(map[domain.InvocationID]bool)
	}
	reproved := w.verificationReproved[reservation.InvocationID]
	w.verificationReproved[reservation.InvocationID] = true
	w.verificationMu.Unlock()
	if reproved {
		return nil
	}
	var stillOpen bool
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		open, err := tx.ListOpenVerificationReservations(ctx)
		stillOpen = slices.ContainsFunc(open, func(r domain.LaunchReservation) bool {
			return r.InvocationID == reservation.InvocationID
		})
		return err
	}); err != nil {
		return err
	}
	if !stillOpen {
		return nil
	}
	run, err := w.verificationRun(ctx, reservation.RunID)
	if err != nil {
		return err
	}
	proof := w.proveHeldVerification(ctx, run, reservation.InvocationID, false)
	switch {
	case proof == nil:
		return w.releaseHeldVerification(ctx, reservation.InvocationID,
			"Resolved when the end-of-task proof showed every container gone and every command joined.")
	case errors.Is(proof, ErrProjectImageBuilderBusy):
		w.verificationMu.Lock()
		delete(w.verificationReproved, reservation.InvocationID)
		w.verificationMu.Unlock()
		return nil
	case errors.Is(proof, ward.ErrVerificationAbsenceUnproven):
		return w.fileVerificationMemoryHeld(ctx, run, reservation, proof)
	default:
		return fmt.Errorf("prove verification %s absent: %w", reservation.InvocationID, proof)
	}
}

func (w *productionPublicationWorkflow) concludeReleasedVerificationAlerts(
	ctx context.Context, open []domain.LaunchReservation,
) error {
	if err := w.loadVerificationHeldAlerts(ctx); err != nil {
		return err
	}
	held := make(map[domain.InvocationID]bool, len(open))
	for _, reservation := range open {
		held[reservation.InvocationID] = true
	}
	var released []domain.InvocationID
	w.verificationMu.Lock()
	for id := range w.verificationHeldAlerts {
		if !held[id] {
			released = append(released, id)
		}
	}
	w.verificationMu.Unlock()
	if len(released) == 0 {
		return nil
	}
	now := w.now().UTC()
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, id := range released {
			if err := concludeVerificationMemoryHeld(ctx, tx, id, now,
				"Resolved when the reservation was released."); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	w.verificationMu.Lock()
	defer w.verificationMu.Unlock()
	for _, id := range released {
		delete(w.verificationHeldAlerts, id)
	}
	return nil
}

func (w *productionPublicationWorkflow) loadVerificationHeldAlerts(ctx context.Context) error {
	w.verificationMu.Lock()
	defer w.verificationMu.Unlock()
	if w.verificationHeldAlerts != nil {
		return nil
	}
	tracked := make(map[domain.InvocationID]bool)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		for _, item := range items {
			if id, ok := verificationMemoryHeldInvocation(item.ID); ok {
				tracked[id] = true
			}
		}
		return err
	}); err != nil {
		return err
	}
	w.verificationHeldAlerts = tracked
	return nil
}

func (w *productionPublicationWorkflow) verificationRun(ctx context.Context, id domain.RunID) (domain.Run, error) {
	var run domain.Run
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, id)
		return err
	})
	return run, err
}

func (w *productionPublicationWorkflow) proveHeldVerification(
	ctx context.Context, run domain.Run, invocation domain.InvocationID, commandGone bool,
) error {
	prove := w.proveVerificationAbsent
	if commandGone {
		prove = w.proveVerificationContainersAbsent
	}
	if prove == nil {
		return errors.New("this daemon has no verification ownership records to prove from")
	}
	proofCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ward.VerificationCleanupTimeout)
	defer cancel()
	if err := prove(proofCtx, run, invocation); err != nil {
		return err
	}
	if w.rebuild == nil || !w.rebuild.laneBuildUnproven(invocation) {
		return nil
	}
	err := w.rebuild.proveLaneBuildGoneOutsideGate(proofCtx, invocation)
	if err == nil || errors.Is(err, ErrProjectImageBuilderBusy) {
		return err
	}
	return errors.Join(ward.ErrVerificationAbsenceUnproven, err)
}

func (w *productionPublicationWorkflow) releaseHeldVerification(
	ctx context.Context, invocation domain.InvocationID, reason string,
) error {
	now := w.now().UTC()
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.ReleaseVerificationReservation(ctx, invocation, now); err != nil {
			return err
		}
		return concludeVerificationMemoryHeld(ctx, tx, invocation, now, reason)
	}); err != nil {
		return err
	}
	w.verificationMu.Lock()
	defer w.verificationMu.Unlock()
	delete(w.verificationHeldAlerts, invocation)
	return nil
}

func concludeVerificationMemoryHeld(
	ctx context.Context, tx *store.WriteTx, invocation domain.InvocationID, now time.Time, reason string,
) error {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return err
	}
	for _, item := range items {
		if id, ok := verificationMemoryHeldInvocation(item.ID); !ok || id != invocation {
			continue
		}
		concluded, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, now, reason, nil)
		if err != nil {
			return err
		}
		concluded.ItemVersion++
		if err := tx.PutAttentionItem(ctx, concluded); err != nil {
			return err
		}
	}
	return nil
}

func (w *productionPublicationWorkflow) fileVerificationMemoryHeld(
	ctx context.Context, run domain.Run, reservation domain.LaunchReservation, proof error,
) error {
	createdAt := w.attentionCreatedAt()
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		rows, err := tx.ListAttentionItemRows(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if id, ok := verificationMemoryHeldInvocation(row.ID); ok && id == reservation.InvocationID {
				return nil
			}
		}
		item, err := verificationMemoryHeldItem(ctx, tx, run, reservation, proof, createdAt)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		return err
	}
	w.verificationMu.Lock()
	defer w.verificationMu.Unlock()
	if w.verificationHeldAlerts != nil {
		w.verificationHeldAlerts[reservation.InvocationID] = true
	}
	return nil
}

func verificationMemoryHeldItem(
	ctx context.Context, tx *store.WriteTx, run domain.Run, reservation domain.LaunchReservation,
	proof error, createdAt time.Time,
) (domain.AttentionItem, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	posture := domain.HealthPostureAdvisory
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%d", verificationMemoryHeldPrefix(reservation.InvocationID), state.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            verificationMemoryHeldReason(run, reservation, proof),
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: verificationMemoryHeldCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
}

func verificationMemoryHeldReason(run domain.Run, reservation domain.LaunchReservation, proof error) string {
	command := fmt.Sprintf("freesided release-verification-memory -task %s", run.TaskID)
	var cause string
	if errors.Is(proof, ward.ErrVerificationCommandUnjoined) {
		cause = fmt.Sprintf(
			"A verification command has no quiescence proof, as after a daemon crash mid-command, so its "+
				"container CLI may still be running. Confirm no container run process from an earlier daemon is "+
				"still running, then run `%s -command-gone`.", command)
	} else {
		cause = fmt.Sprintf(
			"An owned verification container could not be removed or proved absent. Remove it, then run `%s`.",
			command)
	}
	return fmt.Sprintf(
		"Verification %s of task %s (run %s) still holds %d MiB of the memory budget after its task ended. %s "+
			"Until then the budget keeps that memory reserved. Proof: %s",
		reservation.InvocationID, run.TaskID, run.ID, reservation.TotalMiB(), cause,
		strings.ReplaceAll(proof.Error(), "\n", "; "))
}

type VerificationMemoryRelease struct {
	TaskID      domain.TaskID                  `json:"task_id"`
	CommandGone bool                           `json:"command_gone"`
	Invocations []VerificationMemoryInvocation `json:"invocations"`
}

type VerificationMemoryInvocation struct {
	InvocationID domain.InvocationID `json:"invocation_id"`
	RunID        domain.RunID        `json:"run_id"`
	MemoryMiB    int                 `json:"memory_mib"`
	Released     bool                `json:"released"`
	Reason       string              `json:"reason,omitempty"`
}

func (e *Engine) ReleaseVerificationMemory(
	ctx context.Context, taskID domain.TaskID, commandGone bool,
) (VerificationMemoryRelease, error) {
	report := VerificationMemoryRelease{TaskID: taskID, CommandGone: commandGone, Invocations: []VerificationMemoryInvocation{}}
	if taskID == "" {
		return report, domain.ErrEmptyID
	}
	w := e.productionPublication
	if w == nil {
		return report, errors.New("this daemon runs no publication lane")
	}
	owned, err := ownedHeldVerifications(ctx, w.store, taskID, nil)
	if err != nil {
		return report, err
	}
	runIDs := make([]domain.RunID, 0, len(owned))
	for _, h := range owned {
		runIDs = append(runIDs, h.run.ID)
	}
	if !w.holdRuns(runIDs, func() { err = e.releaseHeldVerifications(ctx, w, &report, runIDs) }) {
		return report, ErrPublicationLaneBusy
	}
	return report, err
}

func ownedHeldVerifications(
	ctx context.Context, st *store.Store, taskID domain.TaskID, among []domain.RunID,
) ([]heldVerification, error) {
	var owned []heldVerification
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		open, err := tx.ListOpenVerificationReservations(ctx)
		if err != nil {
			return err
		}
		for _, reservation := range open {
			if among != nil && !slices.Contains(among, reservation.RunID) {
				continue
			}
			run, err := tx.GetRun(ctx, reservation.RunID)
			if err != nil {
				return err
			}
			if run.TaskID == taskID {
				owned = append(owned, heldVerification{run, reservation})
			}
		}
		return nil
	})
	return owned, err
}

type heldVerification struct {
	run         domain.Run
	reservation domain.LaunchReservation
}

func (e *Engine) releaseHeldVerifications(
	ctx context.Context, w *productionPublicationWorkflow, report *VerificationMemoryRelease, runIDs []domain.RunID,
) error {
	owned, err := ownedHeldVerifications(ctx, w.store, report.TaskID, runIDs)
	if err != nil {
		return err
	}
	pending, _, _, err := w.readPendingTasks(ctx)
	if err != nil {
		return err
	}
	pendingRuns := make(map[domain.RunID]bool, len(pending))
	for _, entry := range pending {
		task, err := w.decodePendingTask(ctx, entry)
		if runID, waiting := waitingReevaluationRun(entry, err); waiting {
			pendingRuns[runID] = true
			continue
		}
		if err != nil {
			return fmt.Errorf("pending publication task %q cannot be read, so whether this task has ended is unknown: %w",
				entry.IdempotencyKey, err)
		}
		pendingRuns[task.RunID] = true
	}
	for _, h := range owned {
		if pendingRuns[h.run.ID] {
			return fmt.Errorf("task %s run %s still has a pending publication task; its next pass proves its own containers",
				report.TaskID, h.run.ID)
		}
	}
	for _, h := range owned {
		row := VerificationMemoryInvocation{
			InvocationID: h.reservation.InvocationID, RunID: h.run.ID, MemoryMiB: h.reservation.TotalMiB(),
		}
		proof := w.proveHeldVerification(ctx, h.run, h.reservation.InvocationID, report.CommandGone)
		if proof != nil {
			row.Reason = strings.ReplaceAll(proof.Error(), "\n", "; ")
			report.Invocations = append(report.Invocations, row)
			continue
		}
		reason := "Resolved when the operator's release proved every container gone and every command joined."
		if report.CommandGone {
			reason = "Resolved when the operator confirmed the command gone and the release proved every container gone."
		}
		if err := w.releaseHeldVerification(ctx, h.reservation.InvocationID, reason); err != nil {
			return err
		}
		if report.CommandGone && e.logger != nil {
			e.logger.Warn("released verification memory on the operator's word that its command is gone",
				"task", report.TaskID, "run", h.run.ID, "invocation", h.reservation.InvocationID)
		}
		row.Released = true
		report.Invocations = append(report.Invocations, row)
	}
	return nil
}
