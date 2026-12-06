package domain

import (
	"reflect"
	"testing"
	"time"
)

func TestCloneAdmissionFactsSharesNothingWithTheCaller(t *testing.T) {
	build := func() InvocationAdmissionFacts {
		return InvocationAdmissionFacts{
			InvocationID: "inv-1", Kind: AdmissionKindExecution,
			AdmittedAt:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Role:             new(RoleImplementer),
			AgentDigest:      new(Digest("sha256:agent")),
			SelectionSource:  new(AgentSelectionSource("lineup")),
			Harness:          new(HarnessClientKind("claude")),
			Model:            new("model"),
			RequestedEffort:  new(EffortLevel("high")),
			NativeEffort:     new("high"),
			EnrollmentID:     new(ClientEnrollmentID("enrollment-1")),
			SelectionModelID: new("selection-model"),
			SelectionEffort:  new("selection-effort"),
			SelectionDigest:  new(Digest("sha256:selection")),
			CostOwner:        new("owner"),
			LineageGroup:     new("lineage"),
			CredentialMode:   new(CredentialMode("mode")),
			EgressProfile:    new(EgressProfile("egress")),
			OperatingMode:    new(OperatingMode("operating")),
			IsolationClass:   new("ward"),
			ExecutionHostID:  new(DaemonHostID),
			Independence:     []IndependenceEntry{{WritingRole: RoleImplementer, Lineage: LineageMatched}},
		}
	}
	want := build()
	original := build()
	cloned := cloneAdmissionFacts(&original)
	*original.Role = RoleRemediator
	*original.AgentDigest = "sha256:edited"
	*original.SelectionSource = "edited"
	*original.Harness = "edited"
	*original.Model = "edited"
	*original.RequestedEffort = "edited"
	*original.NativeEffort = "edited"
	*original.EnrollmentID = "edited"
	*original.SelectionModelID = "edited"
	*original.SelectionEffort = "edited"
	*original.SelectionDigest = "sha256:edited"
	*original.CostOwner = "edited"
	*original.LineageGroup = "edited"
	*original.CredentialMode = "edited"
	*original.EgressProfile = "edited"
	*original.OperatingMode = "edited"
	*original.IsolationClass = "edited"
	*original.ExecutionHostID = "edited"
	original.Independence[0].Lineage = LineageDiffered
	if !reflect.DeepEqual(*cloned, want) {
		t.Fatalf("clone followed the caller's edits:\n got %+v\nwant %+v", *cloned, want)
	}
}
