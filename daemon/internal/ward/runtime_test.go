package ward

import (
	"strings"
	"testing"
)

func TestMountTypeValid(t *testing.T) {
	t.Parallel()
	for _, m := range AllMountTypes {
		if !m.valid() {
			t.Errorf("MountType %q: valid() = false, want true", m)
		}
	}
	for _, m := range []MountType{"", "tmpfs", "virtiofs", MountBind} {
		if m.valid() {
			t.Errorf("MountType %q: valid() = true, want false", m)
		}
	}
}

func TestContainerStateValid(t *testing.T) {
	t.Parallel()
	for _, s := range AllContainerStates {
		if !s.valid() {
			t.Errorf("ContainerState %q: valid() = false, want true", s)
		}
	}
	for _, s := range []ContainerState{"", "stopping", "STOPPED"} {
		if s.valid() {
			t.Errorf("ContainerState %q: valid() = true, want false", s)
		}
	}
}

func TestNetworkModeValid(t *testing.T) {
	t.Parallel()
	for _, m := range AllNetworkModes {
		if !m.valid() {
			t.Errorf("NetworkMode %q: valid() = false, want true", m)
		}
	}
	for _, m := range []NetworkMode{"", "hostOnly", "bridge"} {
		if m.valid() {
			t.Errorf("NetworkMode %q: valid() = true, want false", m)
		}
	}
}

func TestWriterWaitReadsAnUnknownStateAsNotStoppedUntilItsBudgetEnds(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent && rep.State == StateRunning {
			rep.State = ContainerState("stopping")
		}
		return rep, nil
	}
	fx.rt.runningInspects[names.Agent] = 1 << 30
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	if !strings.Contains(err.Error(), `state "stopping"`) || !strings.Contains(err.Error(), "never observed") {
		t.Fatalf("Handoff = %v, want a writer-stop timeout naming the unknown state", err)
	}
	if i := fx.rt.callIndex("create-container " + names.Exporter); i >= 0 {
		t.Fatal("exporter was created after an unknown writer state")
	}
}

func TestDecodeInspectTellsAnExplicitEmptyNetworkAndLabelSetFromAnOmittedOne(t *testing.T) {
	t.Parallel()
	explicit, err := decodeInspect([]byte(`[{"id":"c","configuration":{"id":"c","networks":[],"labels":{}},"status":{"state":"stopped"}}]`), "c")
	if err != nil {
		t.Fatal(err)
	}
	if !explicit.NetworksObserved || !explicit.LabelsObserved {
		t.Fatalf("explicit empty sets: NetworksObserved=%t LabelsObserved=%t, want both observed", explicit.NetworksObserved, explicit.LabelsObserved)
	}
	omitted, err := decodeInspect([]byte(`[{"id":"c","configuration":{"id":"c"},"status":{"state":"stopped"}}]`), "c")
	if err != nil {
		t.Fatal(err)
	}
	if omitted.NetworksObserved || omitted.LabelsObserved {
		t.Fatalf("omitted fields: NetworksObserved=%t LabelsObserved=%t, want neither observed", omitted.NetworksObserved, omitted.LabelsObserved)
	}
}

func TestCreationDateFingerprintIsComparedAsRawTextNeverAsAnInstant(t *testing.T) {
	t.Parallel()
	owner := Label{Key: "freeside.handoff-owner", Value: "fixture-owner"}
	claim := objectClaim{attempted: true, owned: true, fingerprint: "2026-07-16T21:08:15Z"}
	sameInstantOtherText := "2026-07-16T21:08:15+00:00"
	if got := classifyEvidence(claim, owner, sameInstantOtherText, []Label{owner}, true); got != evidenceForeign {
		t.Fatalf("classifyEvidence(same instant, other text) = %v, want foreign", got)
	}
	if got := classifyEvidence(claim, owner, claim.fingerprint, []Label{owner}, true); got != evidenceOurs {
		t.Fatalf("classifyEvidence(identical text) = %v, want ours", got)
	}
}
