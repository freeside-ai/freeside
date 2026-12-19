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

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const taskVerificationDir = "task-verification"

var (
	errContainersOff     = errors.New("this daemon started without containers, so it reads no credential volume")
	errNoVolumeToObserve = fmt.Errorf("%w: %w", errContainersOff, runnerio.ErrCredentialStoreAbsent)
)

func decideContainersOff(
	ctx context.Context, st *store.Store, cfg *ClaudeDriverConfig, now time.Time, logger *slog.Logger,
) {
	if !NativeCodexReviewer(*cfg) {
		return
	}
	if err := containersUnused(ctx, st, projectAuthoritySource(*cfg), *cfg, now); err != nil {
		logger.Info("this start still needs the container CLI and images", "reason", err)
		return
	}
	cfg.containersOff = true
	logger.Info("this start uses no containers: every project is cordoned and no ward work is left")
}

func containersUnused(
	ctx context.Context, st *store.Store, source engine.ProjectAuthoritySource, cfg ClaudeDriverConfig, now time.Time,
) error {
	if !NativeCodexReviewer(cfg) {
		return errors.New("the reviewer isn't a Codex subscription on a pinned CLI")
	}
	if cfg.ShadowReviewImage != "" {
		return errors.New("a shadow reviewer image is set")
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		needed, err := wardNeeded(ctx, tx, source, cfg.served())
		if err != nil {
			return err
		}
		if needed {
			return errors.New("a served project still uses the ward")
		}
		if err := noWardWorkLeft(ctx, tx, now); err != nil {
			return err
		}
		return noStopNeedsContainers(ctx, tx, cfg.StateDir)
	}); err != nil {
		return err
	}
	if err := noAdapterProofLeft(cfg.StateDir); err != nil {
		return err
	}
	return setupTokensOnHost(ctx, st, cfg.StateDir, now)
}

func noWardWorkLeft(ctx context.Context, tx *store.ReadTx, now time.Time) error {
	report, err := tx.RestartReadinessReport(ctx, now.UTC(), nil, false)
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
		if intent.State != string(ward.CodexReviewIntentClosed) {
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
	verified, err := containerVerifiedTasks(stateDir)
	if err != nil {
		return err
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

func containerVerifiedTasks(stateDir string) (map[domain.TaskID]bool, error) {
	tasks := make(map[domain.TaskID]bool)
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
		var record struct {
			TaskID domain.TaskID `json:"task_id"`
		}
		if err := json.Unmarshal(body, &record); err != nil {
			return fmt.Errorf("verification record %s: %w", path, err)
		}
		if record.TaskID == "" {
			return fmt.Errorf("verification record %s names no task", path)
		}
		tasks[record.TaskID] = true
		return nil
	})
	return tasks, err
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

func setupTokensOnHost(ctx context.Context, st *store.Store, stateDir string, now time.Time) error {
	hostTokens, err := openClaudeTokenStore(stateDir)
	if err != nil {
		return err
	}
	reader := hostTokenReader(st, hostTokens, func() time.Time { return now.UTC() })
	targets, err := setupTokenGenerations(ctx, st)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if _, err := reader.ReadUnheld(ctx, target.enrollment, target.generation); err != nil {
			return fmt.Errorf("claude enrollment %s generation %d: %w", target.enrollment, target.generation, err)
		}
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

type uninspectedContainerRuntime struct{ *ward.CLIRuntime }

func (c ClaudeDriverConfig) containerRuntime() ward.Runtime {
	runtime := ward.NewCLIRuntime(c.ContainerBin)
	if c.containersOff {
		return uninspectedContainerRuntime{runtime}
	}
	return runtime
}

func (c ClaudeDriverConfig) setupTokenVolumeReader(
	runtime ward.Runtime, scratchParent string,
) func(context.Context, string) (runnerio.SetupTokenRead, error) {
	if c.containersOff {
		return func(context.Context, string) (runnerio.SetupTokenRead, error) {
			return runnerio.SetupTokenRead{}, errContainersOff
		}
	}
	return productionSetupTokenReader(
		runtime, c.ExporterImage, ProductionRigRuntimeAuthorizer(c.StateDir, c.RigTokenFile), scratchParent)
}
