package stage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// This file ends the attempts of an execution host the operator declared
// lost (#2167; plan §5.7, Host states), without asking the host. The driver
// answers as well as the host's gate, because after a restart a lost host
// has no proof its starts can pass, so current policy refuses its intents,
// and it may have no gate at all. Neither may keep the attempt open.
//
// It is a Tier A gate. It ends an attempt only when the store says its host
// carries lost, and re-checks the intent against its admission first
// (loadIntentAdmission, regateAdmission). It skips current policy, which
// decides whether work may start or be imported: nothing here launches,
// exports, or imports. A released export is the daemon's own by then, so an
// exported or importing intent takes its ordinary path.

// onLostHost reports whether spec's run belongs to a host declared lost. The
// daemon's own host never is, and no warded run has another.
func (d *Driver) onLostHost(ctx context.Context, spec exec.StartSpec) (bool, error) {
	cordoned, err := runnerClassOf(spec)
	if err != nil || !cordoned {
		// The caller's own class check refuses an unknown one.
		return false, nil //nolint:nilerr // see above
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

// lostHostEnds reports whether the intent's attempt is one endOnLostHost
// ends: its host is lost and the host released nothing.
func (d *Driver) lostHostEnds(ctx context.Context, in intent) (bool, error) {
	switch in.Phase {
	case phaseSeeding, phaseRunning:
		return d.onLostHost(ctx, in.Spec)
	case phaseExported, phaseImportPending, phaseCommitted, phaseLost:
	}
	return false, nil
}

// endOnLostHost ends an attempt whose host was declared lost: lost if its
// launch was ever handed to the host, and failed as refused before it
// started if not. Every error is retryable, so the attempt ends on a later
// pass instead of being quarantined or failed for another reason. The
// caller registered the invocation as recovering, so no pipeline of this
// process is driving it.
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
		_, err = d.commitResultLocked(id, d.cordonRefusedResult(id))
		return err
	}()
	if err != nil {
		return fmt.Errorf("%w: end invocation %s on a lost host: %w", ErrRecoveryRetryable, id, err)
	}
	return nil
}

// handedOver reports whether the intent's launch may have reached its host.
func (i intent) handedOver() bool { return i.HandedOver || i.Phase == phaseRunning }

// cordonRefusedResult is the failed result of a launch that started
// nothing.
func (d *Driver) cordonRefusedResult(id domain.InvocationID) exec.StageResult {
	return exec.StageResult{
		InvocationID: id, Status: exec.StatusFailed,
		Summary: d.displayName + " cordoned launch was refused before the writer started.",
	}
}

// refuseLostHostStart is StartWithInputs for a host declared lost: it
// commits the attempt's terminal, failed as refused before it started, and
// launches nothing. It checks everything that binds the attempt to its
// admission, and leaves out what decides whether it may run: current
// policy, the host's gate, and the protected paths import would need.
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
	instructions, err := ward.VendorInstructionsFromStageInputs(inputs)
	if err != nil {
		return err
	}
	delivery := d.provider.PromptDelivery()
	if !delivery.valid() {
		return fmt.Errorf("%w: provider prompt delivery is invalid", ErrUnsupportedStart)
	}
	materialized := durableInputsFrom(inputs)
	promptInputs := providerPromptInputsFrom(materialized, spec)
	promptInputs.Delivery = delivery
	now := d.now().UTC()
	in := intent{
		InvocationID: id, RunID: runID, Phase: phaseSeeding, Spec: spec,
		Seed: filepath.Join(d.seedRoot, runID), PromptDelivery: delivery,
		Inputs: materialized, Instructions: instructions,
		RecordedAt: now, CommitDate: now,
	}
	result := d.cordonRefusedResult(id)
	var promptErr error
	if in.Prompt, promptErr = d.provider.RenderPrompt(promptInputs); promptErr != nil {
		if !errors.Is(promptErr, ErrUnsupportedStart) {
			return promptErr
		}
		// Reconstruction holds a prompt refusal's terminal to its own text,
		// and authenticates it without the outcome.
		result.Summary = truncateFailureSummary(promptErr.Error())
		in.Phase, in.Prompt, in.Result = phaseCommitted, "", &result
	}
	if err := d.regateWithCurrentPolicy(ctx, in, promptErr != nil, false); err != nil {
		return err
	}
	if promptErr != nil {
		if err := d.recordOutcome(ctx, in, result); err != nil {
			return err
		}
		return d.saveIntent(in)
	}
	// The intent comes before the outcome. The outcome releases the host, so
	// lost may clear, and an outcome whose intent a crash kept from being
	// saved would let this invocation start.
	if err := d.saveIntent(in); err != nil {
		return err
	}
	_, err = d.commitResultLocked(id, result)
	return err
}
