package stage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type runnerPort interface {
	runsOutliveDaemon() bool
	fitsEgress(profile domain.EgressProfile) bool
	requireStart(spec exec.StartSpec) error
	preJob(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error
	preparation(spec exec.StartSpec) []string
	checkLaunch(ctx context.Context, in intent) error
	launch(ctx context.Context, in intent) (exec.StageResult, error)
	started(ctx context.Context, in intent) (bool, error)
	requestCancellation(ctx context.Context, in intent) error
	recoverRunning(ctx context.Context, in intent) error
	ownsExport(runID, dir string) error
	authenticateExport(ctx context.Context, in intent, dir string) error
	release(ctx context.Context, finished []intent)
}

func runnerPorts(d *Driver) map[domain.RunnerBackendClass]runnerPort {
	return map[domain.RunnerBackendClass]runnerPort{
		domain.BackendFreshVMReadOnlyVolumeHandoff:          wardRunner{d},
		domain.BackendCordonedHostProcess:                   cordonRunner{d},
		domain.BackendUncordonedSimulatorHostProcess:        cordonRunner{d},
		domain.BackendUncordonedDesktopHostProcess:          cordonRunner{d},
		domain.BackendUncordonedSimulatorDesktopHostProcess: cordonRunner{d},
	}
}

func (d *Driver) portOf(spec exec.StartSpec) (runnerPort, error) {
	port, ok := d.ports[spec.BackendClass]
	if !ok {
		return nil, fmt.Errorf("%w: runner class %q has no stage port", ErrUnsupportedStart, spec.BackendClass)
	}
	return port, nil
}

func withNewStartClass(spec exec.StartSpec) exec.StartSpec {
	if spec.BackendClass == "" {
		spec.BackendClass = domain.BackendCordonedHostProcess
	}
	return spec
}

func withStoredIntentClass(spec exec.StartSpec) exec.StartSpec {
	if spec.BackendClass == "" {
		spec.BackendClass = domain.BackendFreshVMReadOnlyVolumeHandoff
	}
	return spec
}

func asStoredIntentClass(spec exec.StartSpec) exec.StartSpec {
	if spec.BackendClass == domain.BackendFreshVMReadOnlyVolumeHandoff {
		spec.BackendClass = ""
	}
	return spec
}

type wardRunner struct{ d *Driver }

func (wardRunner) runsOutliveDaemon() bool { return false }

func (wardRunner) fitsEgress(profile domain.EgressProfile) bool {
	return profile == domain.EgressProviderOnly || profile == domain.EgressProviderRegistry
}

func (w wardRunner) requireStart(spec exec.StartSpec) error {
	switch {
	case w.d.wardLauncher == nil:
		return fmt.Errorf("%w: %w", ErrUnsupportedStart, domain.ErrWardRetired)
	case spec.ImageRef == nil:
		return fmt.Errorf("%w: a warded start names no image", ErrUnsupportedStart)
	case spec.ExecutionHostID != "" && spec.ExecutionHostID != domain.DaemonHostID:
		return fmt.Errorf("%w: %w: a warded start runs on the daemon's host, not %q",
			ErrUnsupportedStart, exec.ErrStartHostUnsupported, spec.ExecutionHostID)
	}
	return nil
}

func (w wardRunner) preJob(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if w.d.preJob == nil {
		return nil
	}
	return w.d.preJob(ctx, id, *spec.ImageRef)
}

func (w wardRunner) preparation(spec exec.StartSpec) []string {
	switch spec.WorkspaceHydration {
	case domain.WorkspaceHydrationNone:
		return nil
	}
	return slices.Clone(w.d.prepare)
}

func (w wardRunner) checkLaunch(ctx context.Context, in intent) error {
	_, err := w.d.handoffSpec(ctx, in)
	return err
}

func (w wardRunner) launch(ctx context.Context, in intent) (exec.StageResult, error) {
	if err := w.requireStart(in.Spec); err != nil {
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	return w.d.wardHandoff(ctx, in)
}

func (w wardRunner) started(ctx context.Context, in intent) (bool, error) {
	return w.d.gate.HandoffStarted(ctx, in.RunID)
}

func (w wardRunner) requestCancellation(ctx context.Context, in intent) error {
	return w.d.gate.RequestCancellation(ctx, in.RunID)
}

func (w wardRunner) recoverRunning(ctx context.Context, in intent) error {
	return w.d.recoverWarded(ctx, in)
}

func (w wardRunner) ownsExport(runID, dir string) error {
	clean := filepath.Clean(dir)
	wantPrefix := "freeside-handoff-" + runID + "-out-"
	if clean != dir || filepath.Dir(clean) != w.d.exportRoot ||
		!strings.HasPrefix(filepath.Base(clean), wantPrefix) ||
		len(filepath.Base(clean)) == len(wantPrefix) {
		return fmt.Errorf("released export path %q is not owned by run %s: %w",
			dir, runID, ErrUnsupportedStart)
	}
	return nil
}

func (w wardRunner) authenticateExport(ctx context.Context, in intent, dir string) error {
	return w.d.gate.AuthenticateReleasedExport(ctx, in.RunID, dir)
}

func (w wardRunner) release(ctx context.Context, finished []intent) {
	runIDs := make([]string, 0, len(finished))
	for _, in := range finished {
		runIDs = append(runIDs, in.RunID)
	}
	w.d.gate.ReleaseFinishedHandoffs(ctx, runIDs)
}

type cordonRunner struct{ d *Driver }

func (cordonRunner) runsOutliveDaemon() bool { return true }

func (cordonRunner) fitsEgress(profile domain.EgressProfile) bool {
	return profile == domain.EgressHostOpen
}

func (c cordonRunner) requireStart(spec exec.StartSpec) error {
	switch {
	case spec.ExecutionHostID == "":
		return fmt.Errorf("%w: %w: a cordoned start names none", ErrUnsupportedStart, exec.ErrStartHostUnsupported)
	case spec.BackendClass.Uncordoned() && spec.ExecutionHostID == domain.DaemonHostID:
		return fmt.Errorf("%w: %w: %w", ErrUnsupportedStart, exec.ErrStartHostUnsupported,
			domain.ErrUncordonedOnDaemonOwnerHost)
	}
	if _, ok := c.d.cordons[spec.ExecutionHostID]; !ok {
		return fmt.Errorf("%w: %w: execution host %q has no cordon gate",
			ErrUnsupportedStart, exec.ErrStartHostUnsupported, spec.ExecutionHostID)
	}
	return nil
}

func (c cordonRunner) preJob(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	gate, err := c.d.cordonGate(spec)
	if err != nil {
		return err
	}
	return gate.PreJob(ctx, id)
}

func (cordonRunner) preparation(exec.StartSpec) []string { return nil }

func (c cordonRunner) checkLaunch(ctx context.Context, in intent) error {
	_, _, err := c.d.cordonLaunch(ctx, in)
	return err
}

func (c cordonRunner) launch(ctx context.Context, in intent) (exec.StageResult, error) {
	return c.d.cordonHandoff(ctx, in)
}

func (c cordonRunner) started(ctx context.Context, in intent) (bool, error) {
	gate, err := c.d.cordonGate(in.Spec)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	return gate.Started(ctx, in.RunID)
}

func (c cordonRunner) requestCancellation(ctx context.Context, in intent) error {
	gate, err := c.d.cordonGate(in.Spec)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	return gate.RequestCancellation(ctx, in.RunID)
}

func (c cordonRunner) recoverRunning(ctx context.Context, in intent) error {
	return c.d.recoverCordoned(ctx, in)
}

func (c cordonRunner) ownsExport(runID, dir string) error {
	if c.d.cordonRunsRoot == "" || dir != filepath.Join(c.d.cordonRunsRoot, runID, "export") {
		return fmt.Errorf("released export path %q is not cordoned run %s's export: %w",
			dir, runID, ErrUnsupportedStart)
	}
	return nil
}

func (c cordonRunner) authenticateExport(ctx context.Context, in intent, dir string) error {
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		return nil
	}
	gate, err := c.d.cordonGate(in.Spec)
	if err != nil {
		return err
	}
	writer, err := acpWriterLaunch(in)
	if err != nil {
		return err
	}
	err = gate.AuthenticateReleasedExport(ctx, in.RunID, dir, writer)
	if err == nil {
		return nil
	}
	if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
		return nil
	}
	_, recorded, lookupErr := c.d.exports.LookupExecutionExportRecord(ctx, in.InvocationID)
	if lookupErr != nil {
		return fmt.Errorf("look up the export record of %s: %w", in.InvocationID, lookupErr)
	}
	if recorded {
		return nil
	}
	return err
}

func (c cordonRunner) release(ctx context.Context, finished []intent) {
	byHost := map[domain.ExecutionHostID][]string{}
	for _, in := range finished {
		host := cordonHost(in.Spec)
		byHost[host] = append(byHost[host], in.RunID)
	}
	for _, host := range slices.Sorted(maps.Keys(byHost)) {
		if gate, ok := c.d.cordons[host]; ok {
			gate.ReleaseFinished(ctx, byHost[host])
		}
	}
}

func (d *Driver) handoffStarted(ctx context.Context, in intent) (bool, error) {
	port, err := d.portOf(in.Spec)
	if err != nil {
		return false, err
	}
	return port.started(ctx, in)
}

func (d *Driver) requestCancellation(ctx context.Context, in intent) error {
	port, err := d.portOf(in.Spec)
	if err != nil {
		return err
	}
	return port.requestCancellation(ctx, in)
}

func (d *Driver) releaseFinished(ctx context.Context, terminal []intent) {
	finished := map[runnerPort][]intent{wardRunner{d}: nil}
	for _, in := range terminal {
		if port, err := d.portOf(in.Spec); err == nil {
			finished[port] = append(finished[port], in)
		}
	}
	for port, intents := range finished {
		port.release(ctx, intents)
	}
}

func (d *Driver) recoverWarded(ctx context.Context, in intent) error {
	hs, err := d.handoffSpec(ctx, in)
	if err != nil {
		return fmt.Errorf("%w: rebuild running handoff: %w", ErrRecoveryRetryable, err)
	}
	recovered, err := d.gate.Recover(ctx, in.RunID, hs)
	if err != nil {
		return fmt.Errorf("%w: ward recovery: %w", ErrRecoveryRetryable, err)
	}
	switch recovered.Outcome {
	case runnerio.RecoveryExported:
		out := exportOutcome{
			dir: recovered.ExportDir, manifest: recovered.Manifest,
			evidence: recovered.Evidence, evidencePresent: recovered.EvidencePresent,
			commitPlanPresent: recovered.CommitPlanPresent,
			observedBaseSHA:   recovered.Workspace.ObservedBaseSHA,
		}
		return d.recoverReleased(ctx, in, out)
	case runnerio.RecoveryLoss:
		if recovered.LossCause != "" {
			d.logger.Error("stage recovery lost the invocation",
				"invocation", string(in.InvocationID), "run", in.RunID,
				"cause", recovered.LossCause)
		}
		return d.commitLost(ctx, in.InvocationID, recovered.LossCheck)
	case runnerio.RecoveryFailed:
		result, err := d.failedWriterResult(ctx, in, recovered, hs.Size)
		if err != nil {
			return err
		}
		return d.commitRecoveredTerminal(in.InvocationID, result)
	case runnerio.RecoveryCanceled:
		return d.commitRecoveredTerminal(in.InvocationID, exec.StageResult{
			InvocationID: in.InvocationID,
			Status:       exec.StatusCanceled,
			Summary:      d.displayName + " invocation canceled by daemon request.",
		})
	}
	return fmt.Errorf("%w: gate reported recovery outcome %q",
		ErrRecoveryRetryable, recovered.Outcome)
}
