package stage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func runnerClassOf(spec exec.StartSpec) (cordoned bool, err error) {
	if spec.RunnerClass == "" {
		return false, nil
	}
	if spec.RunnerClass.RunsUnderCordon() {
		return true, nil
	}
	return false, fmt.Errorf("%w: runner class %q has no stage port", ErrUnsupportedStart, spec.RunnerClass)
}

func (d *Driver) requireStartHost(spec exec.StartSpec, cordoned bool) error {
	switch {
	case cordoned && spec.ExecutionHostID == "":
		return fmt.Errorf("%w: %w: a cordoned start names none", ErrUnsupportedStart, exec.ErrStartHostUnsupported)
	case spec.RunnerClass.Uncordoned() && spec.ExecutionHostID == domain.DaemonHostID:
		return fmt.Errorf("%w: %w: %w", ErrUnsupportedStart, exec.ErrStartHostUnsupported,
			domain.ErrUncordonedOnDaemonOwnerHost)
	case cordoned:
		if _, ok := d.cordons[spec.ExecutionHostID]; !ok {
			return fmt.Errorf("%w: %w: execution host %q has no cordon gate",
				ErrUnsupportedStart, exec.ErrStartHostUnsupported, spec.ExecutionHostID)
		}
	case spec.ExecutionHostID != "" && spec.ExecutionHostID != domain.DaemonHostID:
		return fmt.Errorf("%w: %w: a warded start runs on the daemon's host, not %q",
			ErrUnsupportedStart, exec.ErrStartHostUnsupported, spec.ExecutionHostID)
	}
	return nil
}

func egressFitsClass(cordoned bool, profile domain.EgressProfile) bool {
	if cordoned {
		return profile == domain.EgressHostOpen
	}
	return profile == domain.EgressProviderOnly || profile == domain.EgressProviderRegistry
}

func (d *Driver) authenticateCordonExport(ctx context.Context, in intent, dir string) error {
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		return nil
	}
	port, err := d.cordonPort(in.Spec)
	if err != nil {
		return err
	}
	err = port.AuthenticateReleasedExport(ctx, in.RunID, dir)
	if err == nil {
		return nil
	}
	if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
		return nil
	}
	_, recorded, lookupErr := d.exports.LookupExecutionExportRecord(ctx, in.InvocationID)
	if lookupErr != nil {
		return fmt.Errorf("look up the export record of %s: %w", in.InvocationID, lookupErr)
	}
	if recorded {
		return nil
	}
	return err
}

func (d *Driver) cordonPort(spec exec.StartSpec) (CordonGate, error) {
	host := cordonHost(spec)
	gate, ok := d.cordons[host]
	if !ok {
		return nil, fmt.Errorf("%w: no cordon is composed on execution host %q", ErrUnsupportedStart, host)
	}
	return gate, nil
}

func cordonHost(spec exec.StartSpec) domain.ExecutionHostID {
	if spec.ExecutionHostID == "" {
		return domain.DaemonHostID
	}
	return spec.ExecutionHostID
}

func (d *Driver) cordonLaunch(ctx context.Context, in intent) (CordonLaunch, CordonExportRequest, error) {
	if _, err := d.cordonPort(in.Spec); err != nil {
		return CordonLaunch{}, CordonExportRequest{}, err
	}
	selected, err := d.providerForIntent(in)
	if err != nil {
		return CordonLaunch{}, CordonExportRequest{}, err
	}
	provider, ok := selected.(CordonLaunchProvider)
	if !ok {
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: the provider can't build a cordoned launch", ErrUnsupportedStart)
	}
	if len(in.Preparation) != 0 {
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: a cordoned start records no workspace preparation", ErrUnsupportedStart)
	}
	launch, req, err := provider.CordonLaunch(ctx, providerHandoffInputFrom(in))
	if err != nil {
		return CordonLaunch{}, CordonExportRequest{}, err
	}
	launch.Prompt = slices.Clone(launch.Prompt)
	launch.Instructions.Body = slices.Clone(launch.Instructions.Body)
	launch.Args = slices.Clone(launch.Args)
	launch.Inputs = slices.Clone(launch.Inputs)
	req.Sources = slices.Clone(req.Sources)
	switch {
	case launch.InvocationID != in.InvocationID:
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch invocation differs from the durable input", ErrUnsupportedStart)
	case launch.RunID != in.RunID || req.RunID != in.RunID:
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch run ID differs from the durable input", ErrUnsupportedStart)
	case launch.Base != in.Spec.Base:
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch base differs from the durable input", ErrUnsupportedStart)
	case !bytes.Equal(launch.Prompt, []byte(in.Prompt)):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch prompt differs from durable input", ErrUnsupportedStart)
	case !vendorInstructionsEqual(launch.Instructions, in.Instructions):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch instructions differ from the durable input", ErrUnsupportedStart)
	case !slices.Equal(launch.Inputs, InputFilesFor(in.Spec)):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch input files differ from admitted attachments", ErrUnsupportedStart)
	case slices.ContainsFunc(launch.Args, settingsArg):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned launch arguments set the CLI's settings", ErrUnsupportedStart)
	case req.Transcript.ProducerInvocationID != string(in.InvocationID):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned transcript names another producer", ErrUnsupportedStart)
	case slices.ContainsFunc(req.Sources, func(s export.EvidenceSource) bool {
		return s.ProducerInvocationID != string(in.InvocationID)
	}):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: cordoned evidence source names another producer", ErrUnsupportedStart)
	}
	return launch, req, nil
}

func settingsArg(arg string) bool {
	return arg == "--settings" || strings.HasPrefix(arg, "--settings=")
}

func (d *Driver) cordonHandoff(ctx context.Context, in intent) (exec.StageResult, error) {
	launch, req, err := d.cordonLaunch(ctx, in)
	if err != nil {
		if !errors.Is(err, ErrUnsupportedStart) {
			return exec.StageResult{}, fmt.Errorf("%w: rebuild cordoned launch: %w", ErrRecoveryRetryable, err)
		}
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	port, err := d.cordonPort(in.Spec)
	if err != nil {
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	handedOver := in.HandedOver
	in.HandedOver = true
	if err := d.advance(&in, phaseRunning, nil); err != nil {
		return exec.StageResult{}, err
	}
	closeLive := d.openLiveTranscript(in.InvocationID, cordonLiveTranscript(port, in.RunID))
	end, err := port.Launch(ctx, launch)
	closeLive()
	if errors.Is(err, ErrCordonHostLost) {
		if handedOver {
			return exec.StageResult{}, fmt.Errorf("%w: cordoned launch: %w", ErrRecoveryRetryable, err)
		}
		return d.cordonRefusedResult(in), nil
	}
	if err != nil {
		return d.cordonLaunchFailed(ctx, port, in, err)
	}
	if !end.EndedBy.valid() {
		return exec.StageResult{}, fmt.Errorf("%w: cordon reported an invalid end %q", ErrRecoveryRetryable, end.EndedBy)
	}
	switch end.EndedBy {
	case CordonEndedByExited:
		if end.ExitCode != 0 {
			return d.cordonFailedResult(ctx, in, end)
		}
	case CordonEndedByStalled:
		return d.cordonFailedResult(ctx, in, end)
	case CordonEndedByCanceled:
		return d.cordonCanceledResult(in), nil
	case CordonEndedByLost:
		return exec.StageResult{}, fmt.Errorf("%w: a cordoned launch reported a lost end", ErrRecoveryRetryable)
	}
	exp, err := port.Export(ctx, req)
	if err != nil {
		if errors.Is(err, ErrCordonCanceled) {
			return d.cordonCanceledResult(in), nil
		}
		var refusal *CordonExportRefusal
		if errors.As(err, &refusal) {
			return d.cordonExportRefusedResult(in, refusal), nil
		}
		return exec.StageResult{}, fmt.Errorf("%w: export cordoned run: %w", ErrRecoveryRetryable, err)
	}
	return d.importReleased(ctx, in, cordonOutcome(exp))
}

func (d *Driver) cordonLaunchFailed(ctx context.Context, port CordonGate, in intent, err error) (exec.StageResult, error) {
	if errors.Is(err, ErrCordonDetached) || errors.Is(err, ErrCordonEndUnproven) {
		return exec.StageResult{}, fmt.Errorf("%w: cordoned launch: %w", ErrRecoveryRetryable, err)
	}
	started, startedErr := port.Started(context.WithoutCancel(ctx), in.RunID)
	if startedErr != nil {
		return exec.StageResult{}, fmt.Errorf("%w: cordoned launch: %w", ErrRecoveryRetryable,
			errors.Join(err, startedErr))
	}
	d.logger.Error("cordoned launch failed",
		"invocation", string(in.InvocationID), "run", in.RunID, "started", started, "error", err)
	if started {
		return exec.StageResult{}, fmt.Errorf("%w: cordoned launch ended without an end; recovery owns the run",
			ErrRecoveryRetryable)
	}
	if ctx.Err() != nil {
		return d.cordonCanceledResult(in), nil
	}
	return d.cordonRefusedResult(in), nil
}

func cordonedRoleName(in intent) string {
	if in.Spec.StageID == domain.SpecificationStageID(in.Spec.RunID) {
		return "specifier"
	}
	return "writer"
}

func (d *Driver) cordonFailedResult(ctx context.Context, in intent, end CordonEnd) (exec.StageResult, error) {
	role := cordonedRoleName(in)
	name := d.providerDisplayName(in)
	var summary string
	switch end.EndedBy {
	case CordonEndedByExited:
		switch {
		case end.ExitCode == -1:
			summary = fmt.Sprintf("%s %s was ended by a signal.", name, role)
		case end.ExitCode >= 1 && end.ExitCode <= 255:
			summary = fmt.Sprintf("%s %s exited with status %d.", name, role, end.ExitCode)
		default:
			return exec.StageResult{}, fmt.Errorf("%w: invalid cordoned exit code %d", ErrRecoveryRetryable, end.ExitCode)
		}
	case CordonEndedByStalled:
		summary = fmt.Sprintf("%s %s stalled: it wrote nothing for the cordon's stall limit.", name, role)
	case CordonEndedByCanceled, CordonEndedByLost:
		return exec.StageResult{}, fmt.Errorf("%w: a %s cordoned run is not a failed %s", ErrRecoveryRetryable, end.EndedBy, role)
	}
	if summary == "" {
		return exec.StageResult{}, fmt.Errorf("%w: invalid cordoned end %q", ErrRecoveryRetryable, end.EndedBy)
	}
	return d.retainFailureEvidence(ctx, in, exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusFailed, Summary: summary,
	}, end.Failure)
}

func (d *Driver) cordonCanceledResult(in intent) exec.StageResult {
	return exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusCanceled,
		Summary: d.providerDisplayName(in) + " invocation canceled by daemon request.",
	}
}

func (d *Driver) cordonExportRefusedResult(in intent, refusal *CordonExportRefusal) exec.StageResult {
	d.logger.Error("cordoned export refused",
		"invocation", string(in.InvocationID), "run", in.RunID, "error", refusal.Err)
	return exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusFailed,
		Summary: truncateFailureSummary(d.providerDisplayName(in) + " " + cordonedRoleName(in) + "'s export was refused: " + refusal.Reason),
	}
}

func cordonOutcome(exp CordonExport) exportOutcome {
	return exportOutcome{
		dir: exp.Dir, manifest: exp.Manifest,
		evidence: exp.Evidence, evidencePresent: exp.EvidencePresent,
		commitPlanPresent: exp.CommitPlanPresent,
		observedBaseSHA:   exp.BaseSHA,
	}
}

func (d *Driver) recoverCordoned(ctx context.Context, in intent) error {
	_, req, err := d.cordonLaunch(ctx, in)
	if err != nil {
		return fmt.Errorf("%w: rebuild cordoned launch: %w", ErrRecoveryRetryable, err)
	}
	port, err := d.cordonPort(in.Spec)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	recovered, err := port.Recover(ctx, req)
	if err != nil {
		if errors.Is(err, ErrCordonCanceled) {
			return d.commitRecoveredTerminal(in.InvocationID, d.cordonCanceledResult(in))
		}
		var refusal *CordonExportRefusal
		if errors.As(err, &refusal) {
			return d.commitRecoveredTerminal(in.InvocationID, d.cordonExportRefusedResult(in, refusal))
		}
		return fmt.Errorf("%w: cordon recovery: %w", ErrRecoveryRetryable, err)
	}
	if !recovered.Outcome.valid() {
		return fmt.Errorf("%w: cordon reported recovery outcome %q", ErrRecoveryRetryable, recovered.Outcome)
	}
	switch recovered.Outcome {
	case CordonRecoveryExported:
		return d.recoverReleased(ctx, in, cordonOutcome(recovered.Export))
	case CordonRecoveryFailed:
		result, err := d.cordonFailedResult(ctx, in, recovered.End)
		if err != nil {
			return err
		}
		return d.commitRecoveredTerminal(in.InvocationID, result)
	case CordonRecoveryCanceled:
		return d.commitRecoveredTerminal(in.InvocationID, d.cordonCanceledResult(in))
	case CordonRecoveryLost:
		d.logger.Error("stage recovery lost the cordoned invocation",
			"invocation", string(in.InvocationID), "run", in.RunID, "cause", recovered.Reason)
		return d.commitLost(ctx, in.InvocationID, nil)
	}
	return fmt.Errorf("%w: cordon reported recovery outcome %q", ErrRecoveryRetryable, recovered.Outcome)
}

func (d *Driver) handoffStarted(ctx context.Context, in intent) (bool, error) {
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return false, err
	}
	if !cordoned {
		return d.gate.HandoffStarted(ctx, in.RunID)
	}
	port, err := d.cordonPort(in.Spec)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	return port.Started(ctx, in.RunID)
}

func (d *Driver) requestCancellation(ctx context.Context, in intent) error {
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return err
	}
	if !cordoned {
		return d.gate.RequestCancellation(ctx, in.RunID)
	}
	port, err := d.cordonPort(in.Spec)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	return port.RequestCancellation(ctx, in.RunID)
}

func (d *Driver) SendMessage(ctx context.Context, id domain.InvocationID, ordinal int64, commandID, text string) error {
	in, err := d.loadIntentAdmission(ctx, id)
	if err != nil {
		return err
	}
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return err
	}
	if !cordoned {
		return fmt.Errorf("%w: invocation %s is a warded writer", ErrCordonNotStreamed, id)
	}
	if in.Phase == phaseSeeding {
		return fmt.Errorf("%w: invocation %s is seeding", ErrCordonNotStarted, id)
	}
	port, err := d.cordonPort(in.Spec)
	if err != nil {
		return err
	}
	err = port.SendMessage(ctx, in.RunID, ordinal, commandID, text)
	if errors.Is(err, ErrCordonNoRun) && in.Phase == phaseRunning {
		return fmt.Errorf("%w: invocation %s: %w", ErrCordonNotStarted, id, err)
	}
	return err
}

func (d *Driver) releaseFinished(ctx context.Context, terminal []intent) {
	var warded []string
	cordoned := map[domain.ExecutionHostID][]string{}
	for _, in := range terminal {
		isCordoned, err := runnerClassOf(in.Spec)
		switch {
		case err != nil:
		case isCordoned:
			host := cordonHost(in.Spec)
			cordoned[host] = append(cordoned[host], in.RunID)
		default:
			warded = append(warded, in.RunID)
		}
	}
	d.gate.ReleaseFinishedHandoffs(ctx, warded)
	for _, host := range slices.Sorted(maps.Keys(cordoned)) {
		if gate, ok := d.cordons[host]; ok {
			gate.ReleaseFinished(ctx, cordoned[host])
		}
	}
}
