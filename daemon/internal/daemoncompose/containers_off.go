package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const taskVerificationDir = "task-verification"

const closedReviewIntent = "closed"

const endedReviewOutcome = "ready"

func requireNoWardWorkLeft(ctx context.Context, st *store.Store, stateDir string, now time.Time) error {
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := noWardWorkLeft(ctx, tx, now); err != nil {
			return err
		}
		return noStopNeedsContainers(ctx, tx, stateDir)
	})
	if err == nil {
		err = noAdapterProofLeft(stateDir)
	}
	if err == nil {
		return nil
	}
	return &HostCheckError{
		Check:    "ward_work_left",
		Evidence: err.Error(),
		Fix:      "this build runs no containers: finish or stop that work with the previous Freeside build, then start this one again",
		Err:      err,
	}
}

func warnOfUnusableSetupTokens(
	ctx context.Context, st *store.Store, hostTokens *claudetoken.Store, now func() time.Time, logger *slog.Logger,
) error {
	targets, err := setupTokenGenerations(ctx, st)
	if err != nil {
		return err
	}
	reader := hostTokenReader(st, hostTokens, now, nil)
	for _, target := range targets {
		if _, err := reader.ReadUnheld(ctx, target.enrollment, target.generation); err != nil {
			logger.Warn("a Claude enrollment can't launch until it's enrolled again",
				"enrollment", target.enrollment, "generation", target.generation, "error", err)
		}
	}
	return ctx.Err()
}

func noWardWorkLeft(ctx context.Context, tx *store.ReadTx, now time.Time) error {
	report, err := tx.RestartReadinessReport(ctx, now.UTC(), nil, domain.KeepCordonedNone, false)
	if err != nil {
		return err
	}
	for _, detail := range report.Details {
		id := domain.InvocationID(strings.TrimPrefix(detail.ID, "invocation:"))
		var class domain.RunnerBackendClass
		switch detail.Kind {
		case domain.RestartBlockerExecutionLaunch:
			admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
			if err != nil {
				return fmt.Errorf("execution %s: %w", id, err)
			}
			class = domain.RunnerBackendClass(admission.Backend)
		case domain.RestartBlockerReviewLaunch:
			admission, err := tx.GetReviewAdmission(ctx, id)
			if err != nil {
				return fmt.Errorf("review %s: %w", id, err)
			}
			if admission.Role == domain.RoleShadowReviewer {
				return fmt.Errorf("shadow review %s hasn't ended, and this build runs no shadow reviewer", id)
			}
			class = admission.Class()
		default:
			continue
		}
		if !class.RunsUnderCordon() {
			return fmt.Errorf("invocation %s hasn't ended and isn't a host process", id)
		}
	}
	daemonWork, err := tx.ListOpenDaemonReservations(ctx)
	if err != nil {
		return err
	}
	verifications, err := tx.ListOpenVerificationReservations(ctx)
	if err != nil {
		return err
	}
	for _, reservation := range append(daemonWork, verifications...) {
		return fmt.Errorf("container memory is still reserved for %s", reservation.InvocationID)
	}
	intents, err := tx.ListCodexReviewIntentIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range intents {
		intent, err := tx.GetCodexReviewIntent(ctx, id)
		if err != nil {
			return fmt.Errorf("ward review %s: %w", id, err)
		}
		if intent.State != closedReviewIntent {
			return fmt.Errorf("ward review %s is still open", id)
		}
	}
	workspaces, err := tx.ListCodexReviewWorkspaceIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range workspaces {
		return fmt.Errorf("ward review %s left a workspace volume", id)
	}
	return nil
}

func noStopNeedsContainers(ctx context.Context, tx *store.ReadTx, stateDir string) error {
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return err
	}
	deleted, err := tx.DeletedTaskIDs(ctx)
	if err != nil {
		return err
	}
	verifications, err := containerVerifications(stateDir)
	if err != nil {
		return err
	}
	verified := make(map[domain.TaskID]bool, len(verifications))
	for _, verification := range verifications {
		verified[verification.TaskID] = true
	}
	for _, snapshot := range tasks {
		task := snapshot.Value
		if deleted[task.ID] || !stopMayBeOwed(task) {
			continue
		}
		if verified[task.ID] {
			return fmt.Errorf("task %s is open and was verified in a container, so stopping it needs containers", task.ID)
		}
		admissions, err := tx.ListTaskExecutionAdmissionRecords(ctx, task.ID)
		if err != nil {
			return err
		}
		for _, admission := range admissions {
			if !domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
				return fmt.Errorf("task %s is open and ran %s in a container, so stopping it needs containers",
					task.ID, admission.InvocationID)
			}
		}
	}
	return nil
}

func stopMayBeOwed(task domain.Task) bool {
	if task.Cancellation != nil && task.Cancellation.State != domain.TaskCancellationConfirmed {
		return true
	}
	if task.CurrentStart() == nil {
		return task.Cancellation == nil
	}
	return domain.TaskWIP(task)
}

type containerVerification struct {
	TaskID domain.TaskID `json:"task_id"`
	RunID  domain.RunID  `json:"run_id"`
}

func containerVerifications(stateDir string) ([]containerVerification, error) {
	var records []containerVerification
	root := filepath.Join(stateDir, taskVerificationDir)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if path == root && errors.Is(err, fs.ErrNotExist) {
			return filepath.SkipAll
		}
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".json" {
			return err
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a record the daemon wrote under its own state directory
		if err != nil {
			return err
		}
		var record containerVerification
		if err := json.Unmarshal(body, &record); err != nil {
			return fmt.Errorf("verification record %s: %w", path, err)
		}
		if record.TaskID == "" || record.RunID == "" {
			return fmt.Errorf("verification record %s names no task or no run", path)
		}
		records = append(records, record)
		return nil
	})
	return records, err
}

func refuseStopOfContainerVerification(stateDir string, run domain.RunID) error {
	verifications, err := containerVerifications(stateDir)
	if err != nil {
		return err
	}
	for _, verification := range verifications {
		if verification.RunID == run {
			return fmt.Errorf("%w: run %s was verified in a container, so this build can't prove that ended",
				domain.ErrWardRetired, run)
		}
	}
	return nil
}

type endedShadowReviews struct {
	noWardedReview
	store *store.Store
}

func newEndedShadowReviews(st *store.Store) endedShadowReviews {
	return endedShadowReviews{
		noWardedReview: noWardedReview{harness: ShadowReviewProvider().HarnessClient, intents: storedReviewIntents{store: st}},
		store:          st,
	}
}

func (r endedShadowReviews) CancelReview(ctx context.Context, id domain.InvocationID) error {
	admission, admitted, err := storedReviewAdmission(r.store)(ctx, id)
	if err != nil {
		return transientReviewFailure(err)
	}
	if !admitted || !admission.Cordoned() {
		return r.requireNoOpenWardReview(ctx, id)
	}
	err = r.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetCodexReviewRequest(ctx, string(id)); errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		outcome, err := tx.GetCodexReviewOutcome(ctx, string(id))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err != nil || outcome.State != endedReviewOutcome {
			return fmt.Errorf("shadow review %s from before this build hasn't ended; finish or stop it with the previous Freeside build", id)
		}
		return nil
	})
	if err != nil {
		return transientReviewFailure(err)
	}
	return nil
}

func noAdapterProofLeft(stateDir string) error {
	entries, err := os.ReadDir(filepath.Join(stateDir, adapterConformanceDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		return fmt.Errorf("the interrupted ward proof %s isn't cleaned up", entry.Name())
	}
	return nil
}

func setupTokenGenerations(ctx context.Context, st *store.Store) ([]modelCatalogTarget, error) {
	var targets []modelCatalogTarget
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		enrollments, err := enabledEnrollments(ctx, tx)
		if err != nil {
			return err
		}
		for _, enrollment := range enrollments {
			if !isSetupTokenEnrollment(enrollment) {
				continue
			}
			generation, err := tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, domain.DaemonHostID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			targets = append(targets, modelCatalogTarget{enrollment: enrollment.ID, generation: generation.Ordinal})
		}
		return nil
	})
	return targets, err
}
