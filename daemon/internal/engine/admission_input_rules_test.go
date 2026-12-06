package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestOperatorInputFilesRefuseARunThatNamesNoTask(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.putTaskAttachments(t, []domain.TaskAttachment{
		taskAttachment("notes.txt", domain.TaskAttachmentMediaOctetStream, []byte("notes")),
	})
	binding := f.binding
	binding.run.TaskID = ""
	files, err := f.engine.operatorInputFiles(t.Context(), binding)
	if !errors.Is(err, domain.ErrEmptyID) {
		t.Fatalf("run with no task: files %v, err %v; want ErrEmptyID", files, err)
	}
}

func TestASnapshotRefusalOutsideTheAttachmentRulesStaysRetryable(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.putTaskAttachments(t, []domain.TaskAttachment{
		taskAttachment("notes.txt", domain.TaskAttachmentMediaOctetStream, []byte("notes")),
	})
	_, err := f.engine.stageInputSnapshotWithArtifacts(t.Context(), f.binding,
		"not-a-digest", f.engine.admission.environment.PromptPackageDigest, false, true, nil)
	if err == nil {
		t.Fatal("snapshot with an invalid input digest succeeded")
	}
	if errors.Is(err, errOperatorInputsUndeliverable) {
		t.Fatalf("invalid input digest with attachments = %v; want it not marked undeliverable", err)
	}
}

func TestThePrimarySpecificationIsNeverRepeatedAsAPriorArtifact(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	spec := domain.Artifact{ID: "artifact-spec", Type: "specification", Digest: f.binding.run.SpecDigest}
	prior := domain.Artifact{ID: "artifact-prior", Type: "log", Digest: agentTestDigest("7")}
	binding := f.binding
	binding.invocation.InputIDs = []domain.ArtifactID{spec.ID, prior.ID}
	snapshot, err := f.engine.stageInputSnapshotWithArtifacts(t.Context(), binding,
		agentTestDigest("8"), f.engine.admission.environment.PromptPackageDigest, false, true,
		map[domain.ArtifactID]domain.Artifact{spec.ID: spec, prior.ID: prior})
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.PriorArtifactDigests; len(got) != 1 || got[0] != prior.Digest {
		t.Fatalf("prior artifacts = %v, want only %s", got, prior.Digest)
	}
}
