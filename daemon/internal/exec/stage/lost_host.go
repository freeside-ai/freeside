package stage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func (d *Driver) onLostHost(ctx context.Context, spec exec.StartSpec) (bool, error) {
	port, err := d.portOf(spec)
	if err != nil || !port.runsOutliveDaemon() {
		return false, nil
	}
	host := cordonHost(spec)
	if d.hostLost == nil || host == domain.DaemonHostID {
		return false, nil
	}
	lost, err := d.hostLost(ctx, host)
	if err != nil {
		return false, fmt.Errorf("%w: read whether host %q is lost: %w", ErrRecoveryRetryable, host, err)
	}
	return lost, nil
}

func (d *Driver) lostHostEnds(ctx context.Context, in intent) (bool, error) {
	switch in.Phase {
	case phaseSeeding, phaseRunning:
		return d.onLostHost(ctx, in.Spec)
	case phaseExported, phaseImportPending, phaseCommitted, phaseLost:
	}
	return false, nil
}

func (d *Driver) endOnLostHost(ctx context.Context, id domain.InvocationID) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	err := func() error {
		in, err := d.loadIntentAdmission(ctx, id)
		if err != nil {
			return err
		}
		switch in.Phase {
		case phaseCommitted, phaseLost:
			return nil
		case phaseExported, phaseImportPending:
			return fmt.Errorf("the host released invocation %s before this pass", id)
		case phaseSeeding, phaseRunning:
		}
		d.logger.Error("attempt ended on a host declared lost",
			"invocation", string(id), "run", in.RunID, "host", string(cordonHost(in.Spec)),
			"handed_over", in.handedOver())
		if in.handedOver() {
			return d.commitLostLocked(ctx, in, in.HandoffCheck)
		}
		_, err = d.commitResultLocked(id, d.cordonRefusedResult(in))
		return err
	}()
	if err != nil {
		return fmt.Errorf("%w: end invocation %s on a lost host: %w", ErrRecoveryRetryable, id, err)
	}
	return nil
}

func (i intent) handedOver() bool { return i.HandedOver || i.Phase == phaseRunning }

func (d *Driver) cordonRefusedResult(in intent) exec.StageResult {
	return exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusFailed,
		Summary: d.providerDisplayName(in) + " cordoned launch was refused before the writer started.",
	}
}

func (d *Driver) refuseLostHostStart(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, load exec.StageInputLoader,
) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrDriverClosed
	}
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return err
	}
	if _, err := d.loadIntentRegatedForRunID(ctx, id, runID, false); err == nil {
		return exec.ErrDuplicateStart
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		return err
	}
	if load == nil {
		return fmt.Errorf("%w: nil input loader", ErrUnsupportedStart)
	}
	inputs, err := load(ctx)
	if err != nil {
		return err
	}
	instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
	if err != nil {
		return err
	}
	provider, harness, err := d.providerFor(ctx, id, spec)
	if err != nil {
		return err
	}
	delivery := provider.PromptDelivery()
	if !delivery.valid() {
		return fmt.Errorf("%w: provider prompt delivery is invalid", ErrUnsupportedStart)
	}
	var intentHarness domain.HarnessClientKind
	if harness != "" && harness != domain.HarnessClientClaudeCode {
		intentHarness = harness
	}
	materialized := durableInputsFrom(inputs)
	promptInputs := providerPromptInputsFrom(materialized, instructions, spec)
	promptInputs.Delivery = delivery
	now := d.now().UTC()
	in := intent{
		InvocationID: id, RunID: runID, Harness: intentHarness, Phase: phaseSeeding, Spec: spec,
		Seed: filepath.Join(d.seedRoot, runID), PromptDelivery: delivery,
		Inputs: materialized, Instructions: instructions,
		RecordedAt: now, CommitDate: now,
	}
	result := d.cordonRefusedResult(in)
	var promptErr error
	if in.Prompt, promptErr = provider.RenderPrompt(promptInputs); promptErr != nil {
		if !errors.Is(promptErr, ErrUnsupportedStart) {
			return promptErr
		}
		result.Summary = truncateFailureSummary(promptErr.Error())
		in.Phase, in.Prompt, in.Result = phaseCommitted, "", &result
	}
	if _, err := d.regateWithCurrentPolicy(ctx, in, promptErr != nil, false); err != nil {
		return err
	}
	if promptErr != nil {
		if err := d.recordOutcome(ctx, in, result); err != nil {
			return err
		}
		return d.saveIntent(in)
	}
	if err := d.saveIntent(in); err != nil {
		return err
	}
	_, err = d.commitResultLocked(id, result)
	return err
}
