package stage

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func (d *Driver) cordonGate(spec exec.StartSpec) (CordonGate, error) {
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
	if _, err := d.cordonGate(in.Spec); err != nil {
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
	writer, err := acpWriterLaunch(in)
	if err != nil {
		return CordonLaunch{}, CordonExportRequest{}, err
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
	case launch.Writer != nil || req.Writer != nil || launch.ProtectedPaths != nil:
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: the provider names the ACP writer launch or scope the daemon derives", ErrUnsupportedStart)
	case writer != nil && (len(launch.Args) != 0 || launch.AskUsage):
		return CordonLaunch{}, CordonExportRequest{}, fmt.Errorf(
			"%w: an ACP writer launch takes no CLI arguments or usage question", ErrUnsupportedStart)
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
	launch.Writer, req.Writer = writer, writer
	if writer != nil {
		launch.ProtectedPaths = slices.Clone(in.Inputs.ProtectedPaths)
	}
	return launch, req, nil
}

func settingsArg(arg string) bool {
	return arg == "--settings" || strings.HasPrefix(arg, "--settings=")
}

func promptDigest(prompt string) domain.Digest {
	sum := sha256.Sum256([]byte(prompt))
	return domain.Digest(contentaddr.Format(sum[:]))
}

func (d *Driver) bindLaunchPrompt(ctx context.Context, port CordonGate, in intent) error {
	binding := domain.LaunchPromptBinding{
		InvocationID: in.InvocationID,
		PromptDigest: promptDigest(in.Prompt),
		BoundAt:      d.now().UTC(),
	}
	err := d.launchPrompts.RecordLaunchPromptBinding(ctx, binding)
	if err == nil {
		return nil
	}
	if !errors.Is(err, domain.ErrImmutableTransition) {
		return fmt.Errorf("%w: record launch prompt binding: %w", ErrRecoveryRetryable, err)
	}
	started, startedErr := port.Started(ctx, in.RunID)
	if startedErr != nil {
		return fmt.Errorf("%w: check cordon start before replacing prompt binding: %w", ErrRecoveryRetryable, startedErr)
	}
	if started {
		return fmt.Errorf("%w: %w: cannot replace launch prompt binding for started run %s",
			ErrRecoveryRetryable, ErrUnsupportedStart, in.RunID)
	}
	if err := d.launchPrompts.ReplaceLaunchPromptBinding(ctx, binding); err != nil {
		return fmt.Errorf("%w: replace launch prompt binding: %w", ErrRecoveryRetryable, err)
	}
	return nil
}

func (d *Driver) renderCurrentPrompt(in intent) (string, error) {
	provider, err := d.providerForIntent(in)
	if err != nil {
		return "", err
	}
	promptInputs := providerPromptInputsFrom(in.Inputs, in.Instructions, in.Spec)
	promptInputs.Delivery = in.PromptDelivery
	rendered, err := provider.RenderPrompt(promptInputs)
	if err != nil {
		return "", fmt.Errorf("%w: render relaunch prompt %s: %w", ErrUnsupportedStart, in.InvocationID, err)
	}
	return rendered, nil
}

func (d *Driver) rebindUnstartedPrompt(ctx context.Context, in intent) error {
	existing, found, err := d.launchPrompts.LookupLaunchPromptBinding(ctx, in.InvocationID)
	if err != nil {
		return fmt.Errorf("%w: lookup launch prompt binding: %w", ErrRecoveryRetryable, err)
	}
	want := promptDigest(in.Prompt)
	if !found || existing.PromptDigest == want {
		return nil
	}
	if err := d.launchPrompts.ReplaceLaunchPromptBinding(ctx, domain.LaunchPromptBinding{
		InvocationID: in.InvocationID,
		PromptDigest: want,
		BoundAt:      d.now().UTC(),
	}); err != nil {
		return fmt.Errorf("%w: rebind unstarted launch prompt: %w", ErrRecoveryRetryable, err)
	}
	return nil
}

func (d *Driver) bindUnstartedTerminalPrompt(ctx context.Context, in intent, checkStarted bool) error {
	if in.Prompt == "" {
		return nil
	}
	port, err := d.portOf(in.Spec)
	if err != nil || !port.runsOutliveDaemon() {
		return nil
	}
	binding := domain.LaunchPromptBinding{
		InvocationID: in.InvocationID,
		PromptDigest: promptDigest(in.Prompt),
		BoundAt:      d.now().UTC(),
	}
	err = d.launchPrompts.RecordLaunchPromptBinding(ctx, binding)
	if err == nil {
		return nil
	}
	if !errors.Is(err, domain.ErrImmutableTransition) {
		return err
	}
	if checkStarted {
		lost, lostErr := d.onLostHost(ctx, in.Spec)
		if lostErr != nil {
			return lostErr
		}
		if !lost {
			started, startedErr := d.handoffStarted(ctx, in)
			if startedErr != nil {
				return startedErr
			}
			if started {
				return fmt.Errorf("%w: cannot replace launch prompt binding for started run %s",
					ErrUnsupportedStart, in.RunID)
			}
		}
	}
	return d.launchPrompts.ReplaceLaunchPromptBinding(ctx, binding)
}

func (d *Driver) cordonHandoff(ctx context.Context, in intent) (exec.StageResult, error) {
	launch, req, err := d.cordonLaunch(ctx, in)
	if err != nil {
		if !errors.Is(err, ErrUnsupportedStart) {
			return exec.StageResult{}, fmt.Errorf("%w: rebuild cordoned launch: %w", ErrRecoveryRetryable, err)
		}
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	port, err := d.cordonGate(in.Spec)
	if err != nil {
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	if err := d.bindLaunchPrompt(ctx, port, in); err != nil {
		return exec.StageResult{}, err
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
	if refusal := refuseUnprovenWriter(launch.Writer, end); refusal != nil {
		return d.cordonExportRefusedResult(in, refusal), nil
	}
	switch end.EndedBy {
	case CordonEndedByExited:
		if end.ExitCode != 0 {
			return d.cordonFailedResult(ctx, in, end)
		}
	case CordonEndedByStalled:
		return d.cordonFailedResult(ctx, in, end)
	case CordonEndedByCanceled:
		return d.cordonCanceledWriter(in, end), nil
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
			refusal.Writer = cmp.Or(refusal.Writer, end.Writer)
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
		Usage: d.writerTurnUsage(in, end.Writer),
	}, end.Failure)
}

func (d *Driver) cordonCanceledWriter(in intent, end CordonEnd) exec.StageResult {
	result := d.cordonCanceledResult(in)
	result.Usage = d.writerTurnUsage(in, end.Writer)
	return result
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
		Usage:   d.writerTurnUsage(in, refusal.Writer),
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
	port, err := d.cordonGate(in.Spec)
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
		ended := CordonEnd{EndedBy: CordonEndedByExited, Writer: recovered.End.Writer}
		if refusal := refuseUnprovenWriter(req.Writer, ended); refusal != nil {
			return d.commitRecoveredTerminal(in.InvocationID, d.cordonExportRefusedResult(in, refusal))
		}
		return d.recoverReleased(ctx, in, cordonOutcome(recovered.Export))
	case CordonRecoveryFailed:
		if refusal := refuseUnprovenWriter(req.Writer, recovered.End); refusal != nil {
			return d.commitRecoveredTerminal(in.InvocationID, d.cordonExportRefusedResult(in, refusal))
		}
		result, err := d.cordonFailedResult(ctx, in, recovered.End)
		if err != nil {
			return err
		}
		return d.commitRecoveredTerminal(in.InvocationID, result)
	case CordonRecoveryCanceled:
		return d.commitRecoveredTerminal(in.InvocationID, d.cordonCanceledWriter(in, recovered.End))
	case CordonRecoveryLost:
		d.logger.Error("stage recovery lost the cordoned invocation",
			"invocation", string(in.InvocationID), "run", in.RunID, "cause", recovered.Reason)
		return d.commitLost(ctx, in.InvocationID, nil)
	}
	return fmt.Errorf("%w: cordon reported recovery outcome %q", ErrRecoveryRetryable, recovered.Outcome)
}

func (d *Driver) SendMessage(ctx context.Context, id domain.InvocationID, ordinal int64, commandID, text string) error {
	in, err := d.loadIntentAdmission(ctx, id)
	if err != nil {
		return err
	}
	port, err := d.portOf(in.Spec)
	if err != nil {
		return err
	}
	if !port.runsOutliveDaemon() {
		return fmt.Errorf("%w: invocation %s is a warded writer", ErrCordonNotStreamed, id)
	}
	if in.Phase == phaseSeeding {
		return fmt.Errorf("%w: invocation %s is seeding", ErrCordonNotStarted, id)
	}
	gate, err := d.cordonGate(in.Spec)
	if err != nil {
		return err
	}
	err = gate.SendMessage(ctx, in.RunID, ordinal, commandID, text)
	if errors.Is(err, ErrCordonNoRun) && in.Phase == phaseRunning {
		return fmt.Errorf("%w: invocation %s: %w", ErrCordonNotStarted, id, err)
	}
	return err
}
