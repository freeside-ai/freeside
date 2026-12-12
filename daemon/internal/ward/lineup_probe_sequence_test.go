package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

const lineupProbeContainerPrefix = "freeside-lineup-probe-"

var lineupProbeSequenceSteps = []string{"create", "inspect", "allowlist", "start", "copy", "stopped", "export", "delete"}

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
	normalize := numberedNameSuffixes()
	for _, call := range rt.calls {
		out.WriteString(normalize(normalizeHelperRoleCall(call)) + "\n")
	}
	rows := make([]string, len(lineupProbeSequenceSteps))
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

func TestProbeLineupImageReportsAMemoryLimitKill(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeSequenceRuntime(t)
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

var mintedNameSuffix = regexp.MustCompile(`-[0-9a-f]{12}\b`)

func numberedNameSuffixes() func(string) string {
	seen := map[string]string{}
	return func(call string) string {
		return mintedNameSuffix.ReplaceAllStringFunc(call, func(suffix string) string {
			if _, ok := seen[suffix]; !ok {
				seen[suffix] = fmt.Sprintf("-<id%d>", len(seen)+1)
			}
			return seen[suffix]
		})
	}
}
