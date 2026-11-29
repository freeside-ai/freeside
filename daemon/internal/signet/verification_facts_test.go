package signet_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestRunTimelineVerifications pins the timeline's verifications (#3627):
// one entry per verification in the order its commands were recorded, each
// entry's commands in recipe order, and the verdict's class uncordoned when
// any command ran as an uncordoned check, cordoned when any ran as a cordoned
// one, the shared class when the placed
// commands agree, and null when they differ or none recorded a placement.
func TestRunTimelineVerifications(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReviewSubjectFixture(t)
	cordoned, ward, host := domain.BackendCordonedHostProcess,
		domain.RunnerBackendClass("fresh_vm_read_only_volume_handoff"),
		domain.BackendCredentialFreeHostVerification
	uncordoned := domain.BackendUncordonedDesktopHostProcess
	daemonHost := domain.DaemonHostID
	command := func(invocation domain.InvocationID, ordinal int, room string, class *domain.RunnerBackendClass) domain.VerificationCommand {
		recorded := domain.VerificationCommand{InvocationID: invocation, RunID: f.run.ID, Ordinal: ordinal, Room: room}
		if class != nil {
			recorded.IsolationClass, recorded.ExecutionHostID = class, &daemonHost
		}
		return recorded
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordVerificationCommands(ctx, []domain.VerificationCommand{
			command("verify-checks", 1, "macos_host", &cordoned),
			command("verify-checks", 0, "project_image", &ward),
			command("verify-uncordoned", 0, "macos_host", &cordoned),
			command("verify-uncordoned", 1, "macos_host", &uncordoned),
			command("verify-mixed", 0, "project_image", &ward),
			command("verify-mixed", 1, "macos_host", &host),
			command("verify-ward", 0, "project_image", &ward),
			command("verify-ward", 1, "project_image", &ward),
			command("verify-unplaced", 0, "project_image", nil),
		})
	})
	timeline, err := f.service.GetRunTimeline(ctx, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	facts := func(c domain.VerificationCommand) signet.VerificationCommandFacts {
		return signet.VerificationCommandFacts{
			Ordinal: c.Ordinal, Room: c.Room, IsolationClass: c.IsolationClass, ExecutionHostID: c.ExecutionHostID,
		}
	}
	want := []signet.RunVerificationFacts{
		{InvocationID: "verify-checks", IsolationClass: &cordoned, Commands: []signet.VerificationCommandFacts{
			facts(command("verify-checks", 0, "project_image", &ward)),
			facts(command("verify-checks", 1, "macos_host", &cordoned)),
		}},
		{InvocationID: "verify-uncordoned", IsolationClass: &uncordoned, Commands: []signet.VerificationCommandFacts{
			facts(command("verify-uncordoned", 0, "macos_host", &cordoned)),
			facts(command("verify-uncordoned", 1, "macos_host", &uncordoned)),
		}},
		{InvocationID: "verify-mixed", Commands: []signet.VerificationCommandFacts{
			facts(command("verify-mixed", 0, "project_image", &ward)),
			facts(command("verify-mixed", 1, "macos_host", &host)),
		}},
		{InvocationID: "verify-ward", IsolationClass: &ward, Commands: []signet.VerificationCommandFacts{
			facts(command("verify-ward", 0, "project_image", &ward)),
			facts(command("verify-ward", 1, "project_image", &ward)),
		}},
		{InvocationID: "verify-unplaced", Commands: []signet.VerificationCommandFacts{
			facts(command("verify-unplaced", 0, "project_image", nil)),
		}},
	}
	if !reflect.DeepEqual(timeline.Verifications, want) {
		t.Fatalf("verifications = %+v\nwant %+v", timeline.Verifications, want)
	}
}
