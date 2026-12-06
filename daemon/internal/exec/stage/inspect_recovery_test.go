package stage

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func inspectChecked(t *testing.T, ctx context.Context, d *Driver, id domain.InvocationID) (exec.Inspection, error) {
	t.Helper()
	d.mu.Lock()
	checked := d.currentChecks[id].state == currentCheckPassed
	d.mu.Unlock()
	got, err := d.Inspect(ctx, id)
	if checked || err == nil && (got.Status != exec.StatusRunning || got.Live) {
		return got, err
	}
	d.recoveries.Wait()
	d.mu.Lock()
	_, hasAnswer := d.currentChecks[id]
	d.mu.Unlock()
	if !hasAnswer {
		return got, err
	}
	return d.Inspect(ctx, id)
}

func inspectRecovered(t *testing.T, ctx context.Context, d *Driver, id domain.InvocationID) (exec.Inspection, error) {
	t.Helper()
	got, err := inspectChecked(t, ctx, d, id)
	d.recoveries.Wait()
	d.mu.Lock()
	refusal := d.relaunchRefusals[id]
	d.mu.Unlock()
	if refusal.err != nil && !refusal.reported {
		return d.Inspect(ctx, id)
	}
	if err != nil || got.Status != exec.StatusRunning || got.Live {
		return got, err
	}
	d.mu.Lock()
	recoveryErr, failed := d.recoveryFailures[id]
	delete(d.recoveryFailures, id)
	d.mu.Unlock()
	if failed {
		return exec.Inspection{}, fmt.Errorf("reconcile invocation %s: %w", id, recoveryErr)
	}
	in, live, checking, err := d.inspectIntent(ctx, id)
	if errors.Is(err, ErrRecoveryRetryable) {
		return exec.Inspection{Status: exec.StatusRunning}, nil
	}
	if err != nil {
		return exec.Inspection{}, err
	}
	if checking != nil {
		d.recoveries.Wait()
		return exec.Inspection{Status: exec.StatusRunning}, nil
	}
	switch in.Phase {
	case phaseCommitted:
		return exec.Inspection{Status: in.Result.Status}, nil
	case phaseLost:
		return exec.Inspection{Status: exec.StatusGone}, nil
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
	}
	return exec.Inspection{Status: exec.StatusRunning, Live: live}, nil
}
