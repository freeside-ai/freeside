package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

// lineupProbeContainerPrefix is the probe container's name before its
// per-run ownership suffix.
const lineupProbeContainerPrefix = "freeside-lineup-probe-"

// lineupProbeSequenceSteps are the probe container's steps a failure row
// injects at: the helper-role steps plus the credential copy, the export,
// and the delete.
var lineupProbeSequenceSteps = []string{"create", "inspect", "allowlist", "start", "copy", "stopped", "export", "delete"}

// newLineupProbeSequenceRun builds the run probeLineupImage builds, so a test
// can read the container claim between probe and teardown.
func newLineupProbeSequenceRun(t *testing.T, rt Runtime) *lineupProbeRun {
	t.Helper()
	cfg := Config{}.withDefaults()
	cfg.Sleep = noWaitSleep
	owner, err := newOwnershipLabel()
	if err != nil {
		t.Fatal(err)
	}
	return &lineupProbeRun{
		cfg: cfg, ops: newRuntimeOps(rt, cfg), rt: rt, owner: owner,
		name: lineupProbeContainerName(owner.Value[:12]), network: lineupProbeNetworkName(owner.Value[:12]),
		labels: append(runLabels("lineup-probe-"+owner.Value[:12]), owner),
	}
}

func newLineupProbeSequenceRuntime(t *testing.T) *lineupProbeFakeRuntime {
	t.Helper()
	return newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("2.1.282 (Claude Code)\n", `{"type":"result"}`, "", "0\n")...)
}

// TestLineupProbeContainerSequence characterizes the lineup probe container
// from the outside, so moving it onto the helper-role runner shows every
// behavior change as a golden diff. It pins the runtime calls of one
// successful probe and, for each step, the error class, check,
// content-evidence mark, the container claim the failure leaves, whether
// teardown succeeded, and what the runtime holds afterward.
func TestLineupProbeContainerSequence(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	out.WriteString("# Successful Claude writer probe: runtime calls in order.\n")
	rt := newLineupProbeSequenceRuntime(t)
	run := newLineupProbeSequenceRun(t, rt)
	if _, err := run.probe(t.Context(), claudeWriterProbe(t)); err != nil {
		t.Fatalf("probe = %v, want success", err)
	}
	if err := run.teardown(t.Context()); err != nil {
		t.Fatalf("teardown = %v, want success", err)
	}
	normalize := claudeEnrollmentCallNormalizer()
	for _, call := range rt.calls {
		out.WriteString(normalize(normalizeHelperRoleCall(call)) + "\n")
	}
	rows := make([]string, len(lineupProbeSequenceSteps))
	// The group returns once every parallel row has run, so rows is complete
	// before the golden comparison.
	t.Run("failures", func(t *testing.T) {
		for i, step := range lineupProbeSequenceSteps {
			t.Run(step, func(t *testing.T) {
				t.Parallel()
				rows[i] = "probe-container " + step + " " + lineupProbeFailureRow(t, step)
			})
		}
	})
	out.WriteString("\n# Injected failures: step, error class, content evidence, claim, teardown, runtime.\n")
	for _, row := range rows {
		out.WriteString(row + "\n")
	}
	golden.Assert(t, "lineup-probe-sequence", out.Bytes())
}

// lineupProbeFailureRow runs one probe that fails its container at step and
// renders the outcome. Each row is a fresh fixture.
func lineupProbeFailureRow(t *testing.T, step string) string {
	t.Helper()
	rt := newLineupProbeSequenceRuntime(t)
	isProbe := func(id string) bool { return strings.HasPrefix(id, lineupProbeContainerPrefix) }
	injected := errors.New("injected " + step + " failure")
	switch step {
	case "copy":
		rt.onCopyIntoContainer = func(id, _, _ string) error {
			if isProbe(id) {
				return injected
			}
			return nil
		}
	case "export":
		rt.exportFailure = func(context.Context) error { return injected }
	case "delete":
		// Only the probe's own delete fails, so teardown can still reap.
		deletes := 0
		rt.onDeleteContainer = func(id string) (bool, error) {
			if !isProbe(id) {
				return false, nil
			}
			deletes++
			if deletes == 1 {
				return false, injected
			}
			return false, nil
		}
	default:
		injectHelperRoleFailure(t, rt.fakeRuntime, "", step, isProbe)
	}
	run := newLineupProbeSequenceRun(t, rt)
	_, err := run.probe(t.Context(), claudeWriterProbe(t))
	if err == nil {
		t.Errorf("probe container %s: probe succeeded, want an error", step)
		return "succeeded"
	}
	fingerprint := "empty"
	if run.container.fingerprint != "" {
		fingerprint = "set"
	}
	claim := fmt.Sprintf("attempted=%t owned=%t fingerprint=%s",
		run.container.attempted, run.container.owned, fingerprint)
	teardown := "teardown=ok"
	if err := run.teardown(t.Context()); err != nil {
		teardown = "teardown=failed"
	}
	return helperRoleErrorClass(err) + " " + helperRoleEvidence(err) + " " + claim + " " + teardown + " " + rt.leftovers()
}

// TestProbeLineupImageReportsAMemoryLimitKill pins the helper-role runner's
// memory-limit check on the probe container: a kill reaches the caller as an
// unwrapped *MemoryLimitError for the probe's launch class and size, before
// anything is exported, and teardown still removes the container and the
// network.
func TestProbeLineupImageReportsAMemoryLimitKill(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeSequenceRuntime(t)
	// The container's name is random, so its boot log is scripted at
	// create. The hook runs under the fake's lock, so it writes the map
	// directly.
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if strings.HasPrefix(spec.Name, lineupProbeContainerPrefix) {
			rt.bootLogs = map[string][]byte{spec.Name: bootLogKilling(t, spec.Name)}
		}
		return nil
	}
	_, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil)
	mle, ok := err.(*MemoryLimitError) //nolint:errorlint // the contract is an unwrapped *MemoryLimitError
	if !ok {
		t.Fatalf("ProbeLineupImage = %v (%T), want an unwrapped *MemoryLimitError", err, err)
	}
	if mle.Class != LaunchReview || mle.Size != DefaultLaunchSize(LaunchReview) {
		t.Fatalf("memory-limit error = class %s size %s, want class %s size %s",
			mle.Class, mle.Size, LaunchReview, DefaultLaunchSize(LaunchReview))
	}
	rt.mu.Lock()
	for _, call := range rt.calls {
		if strings.HasPrefix(call, "export ") {
			t.Errorf("the probe exported a container killed at its memory limit: %q", call)
		}
	}
	rt.mu.Unlock()
	if left := rt.leftovers(); left != "reaped" {
		t.Fatalf("runtime after the probe: %s, want nothing left", left)
	}
}
