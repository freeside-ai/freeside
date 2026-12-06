package exec_test

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type backend struct {
	name string
	caps exec.CapabilitySet
}

func (b backend) Name() string                     { return b.name }
func (b backend) Capabilities() exec.CapabilitySet { return b.caps }

func allExcept(absent exec.Capability) []exec.Capability {
	return slices.DeleteFunc(slices.Clone(exec.AllCapabilities), func(c exec.Capability) bool { return c == absent })
}

func TestCheckCapabilities(t *testing.T) {
	cases := []struct {
		name        string
		declared    []exec.Capability
		minimum     []exec.Capability
		wantMissing []exec.Capability
	}{
		{
			name:     "full set meets full minimum",
			declared: exec.AllCapabilities,
			minimum:  exec.AllCapabilities,
		},
		{
			name:     "empty minimum always met",
			declared: nil,
			minimum:  nil,
		},
		{
			name:     "superset declaration meets narrow minimum",
			declared: exec.AllCapabilities,
			minimum:  []exec.Capability{exec.CapPostExitExport},
		},
		{
			name:        "missing detachable workspace",
			declared:    allExcept(exec.CapDetachableWorkspace),
			minimum:     exec.AllCapabilities,
			wantMissing: []exec.Capability{exec.CapDetachableWorkspace},
		},
		{
			name:        "missing post-exit export",
			declared:    allExcept(exec.CapPostExitExport),
			minimum:     exec.AllCapabilities,
			wantMissing: []exec.Capability{exec.CapPostExitExport},
		},
		{
			name:        "missing read-only remount",
			declared:    allExcept(exec.CapReadOnlyRemount),
			minimum:     exec.AllCapabilities,
			wantMissing: []exec.Capability{exec.CapReadOnlyRemount},
		},
		{
			name:        "missing credential volume detach",
			declared:    allExcept(exec.CapCredentialVolumeDetach),
			minimum:     exec.AllCapabilities,
			wantMissing: []exec.Capability{exec.CapCredentialVolumeDetach},
		},
		{
			name:        "missing workspace snapshot",
			declared:    allExcept(exec.CapWorkspaceSnapshot),
			minimum:     exec.AllCapabilities,
			wantMissing: []exec.Capability{exec.CapWorkspaceSnapshot},
		},
		{
			name:        "missing networkless export",
			declared:    allExcept(exec.CapNetworklessExport),
			minimum:     exec.AllCapabilities,
			wantMissing: []exec.Capability{exec.CapNetworklessExport},
		},
		{
			name:     "empty declaration misses everything, sorted",
			declared: nil,
			minimum:  exec.AllCapabilities,
			wantMissing: []exec.Capability{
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
				exec.CapPostExitExport,
				exec.CapReadOnlyRemount,
				exec.CapWorkspaceSnapshot,
			},
		},
		{
			name:        "unknown capability in the minimum fails closed",
			declared:    exec.AllCapabilities,
			minimum:     []exec.Capability{"supports_time_travel"},
			wantMissing: []exec.Capability{"supports_time_travel"},
		},
		{
			name:        "duplicate missing capability reported once",
			declared:    nil,
			minimum:     []exec.Capability{exec.CapPostExitExport, exec.CapPostExitExport},
			wantMissing: []exec.Capability{exec.CapPostExitExport},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := backend{name: "test-backend", caps: exec.NewCapabilitySet(tc.declared...)}
			adm, err := exec.CheckCapabilities(b, tc.minimum)

			if tc.wantMissing == nil {
				if err != nil {
					t.Fatalf("want pass, got %v", err)
				}
				if adm.Backend != "test-backend" {
					t.Errorf("admission backend = %q, want %q", adm.Backend, "test-backend")
				}
				if want := exec.NewCapabilitySet(tc.declared...); !maps.Equal(adm.Declared, want) {
					t.Errorf("admission declared = %v, want %v", adm.Declared, want)
				}
				return
			}
			if adm.Backend != "" || adm.Declared != nil {
				t.Errorf("refusal admission = %+v, want zero", adm)
			}
			if !errors.Is(err, exec.ErrCapabilityRefused) {
				t.Fatalf("want ErrCapabilityRefused class, got %v", err)
			}
			var refusal *exec.CapabilityRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("want *CapabilityRefusal, got %T", err)
			}
			if refusal.Backend != "test-backend" {
				t.Errorf("refusal backend = %q, want %q", refusal.Backend, "test-backend")
			}
			if !slices.Equal(refusal.Missing, tc.wantMissing) {
				t.Errorf("refusal missing = %v, want %v", refusal.Missing, tc.wantMissing)
			}
		})
	}
}

func TestCheckCapabilitiesAdmissionFrozen(t *testing.T) {
	minimum := []exec.Capability{exec.CapDetachableWorkspace, exec.CapPostExitExport}
	b := backend{name: "test-backend", caps: exec.NewCapabilitySet(exec.AllCapabilities...)}

	adm, err := exec.CheckCapabilities(b, minimum)
	if err != nil {
		t.Fatalf("want admission, got %v", err)
	}
	if !adm.Declared.Has(exec.CapDetachableWorkspace) {
		t.Fatal("snapshot should declare detachable workspace")
	}

	delete(b.caps, exec.CapDetachableWorkspace)
	if !adm.Declared.Has(exec.CapDetachableWorkspace) {
		t.Error("backend mutation after admission must not narrow the snapshot")
	}

	adm.Declared[exec.Capability("supports_time_travel")] = struct{}{}
	delete(adm.Declared, exec.CapPostExitExport)
	adm2, err := exec.CheckCapabilities(b, []exec.Capability{exec.CapPostExitExport})
	if err != nil {
		t.Fatalf("post-exit export is still declared; want pass, got %v", err)
	}
	if adm2.Declared.Has("supports_time_travel") {
		t.Error("a mutated prior snapshot must not leak into a new admission")
	}
}

func TestCapabilitySetSnapshotIsCanonical(t *testing.T) {
	set := exec.NewCapabilitySet(exec.CapReadOnlyRemount, exec.CapDetachableWorkspace)
	want := domain.CapabilitySnapshot{exec.CapDetachableWorkspace, exec.CapReadOnlyRemount}
	for range 8 {
		if got := set.Snapshot(); !slices.Equal(got, want) {
			t.Fatalf("Snapshot() = %v, want %v", got, want)
		}
	}
	if err := set.Snapshot().Validate(); err != nil {
		t.Fatalf("snapshot of a declared set must validate: %v", err)
	}
	if got := exec.NewCapabilitySet().Snapshot(); got != nil {
		t.Errorf("empty set Snapshot() = %v, want nil", got)
	}
	snapshot := set.Snapshot()
	delete(set, exec.CapDetachableWorkspace)
	if !slices.Equal(snapshot, want) {
		t.Errorf("snapshot = %v after the set was narrowed, want %v", snapshot, want)
	}
}

type narrowingBackend struct{ reads *int }

func (b narrowingBackend) Name() string { return "narrowing-backend" }

func (b narrowingBackend) Capabilities() exec.CapabilitySet {
	*b.reads++
	if *b.reads == 1 {
		return exec.NewCapabilitySet(exec.AllCapabilities...)
	}
	return exec.NewCapabilitySet()
}

func TestCheckCapabilitiesAdmitsTheDeclarationItChecked(t *testing.T) {
	reads := 0
	adm, err := exec.CheckCapabilities(narrowingBackend{reads: &reads}, exec.AllCapabilities)
	if err != nil {
		t.Fatalf("the first declaration meets the minimum; got %v", err)
	}
	if want := exec.NewCapabilitySet(exec.AllCapabilities...); reads != 1 || !maps.Equal(adm.Declared, want) {
		t.Errorf("%d reads admitted %v, want one read admitting %v", reads, adm.Declared, want)
	}
}
