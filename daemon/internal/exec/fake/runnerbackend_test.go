package fake_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestRunnerBackendCapabilityCheck(t *testing.T) {
	b := fake.RunnerBackend{
		BackendName: "fake-runner",
		Caps: exec.NewCapabilitySet(
			exec.CapPostExitExport,
			exec.CapReadOnlyRemount,
		),
	}

	if _, err := exec.CheckCapabilities(b, []exec.Capability{exec.CapPostExitExport}); err != nil {
		t.Fatalf("declared minimum = %v, want pass", err)
	}

	_, err := exec.CheckCapabilities(b, exec.AllCapabilities)
	var refusal *exec.CapabilityRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("want *CapabilityRefusal, got %v", err)
	}
	if refusal.Backend != "fake-runner" {
		t.Errorf("refusal backend = %q, want %q", refusal.Backend, "fake-runner")
	}
	wantMissing := []exec.Capability{
		exec.CapCordonedDaemonProtection,
		exec.CapCordonedLaunchDenial,
		exec.CapCordonedLaunchDenialOutsideSimulator,
		exec.CapCordonedRunEndProof,
		exec.CapCordonedSecretDenial,
		exec.CapCredentialFreeHostVerification,
		exec.CapCredentialVolumeDetach,
		exec.CapDetachableWorkspace,
		exec.CapEnforcedProviderEgress,
		exec.CapNetworklessExport,
		exec.CapWorkspaceSnapshot,
	}
	if !slices.Equal(refusal.Missing, wantMissing) {
		t.Errorf("refusal missing = %v, want %v", refusal.Missing, wantMissing)
	}
}

func TestRunnerBackendCapabilitiesAreCopied(t *testing.T) {
	b := fake.RunnerBackend{
		BackendName: "fake-runner",
		Caps:        exec.NewCapabilitySet(exec.CapPostExitExport),
	}

	got := b.Capabilities()
	got[exec.CapDetachableWorkspace] = struct{}{}
	delete(got, exec.CapPostExitExport)

	again := b.Capabilities()
	if !again.Has(exec.CapPostExitExport) {
		t.Error("mutating a returned set removed a declared capability from the backend")
	}
	if again.Has(exec.CapDetachableWorkspace) {
		t.Error("mutating a returned set added a capability to the backend")
	}
}
