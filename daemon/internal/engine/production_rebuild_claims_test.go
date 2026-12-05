package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestRebuildWithNoRecoveryComposedKeepsEveryBuildReservation(t *testing.T) {
	t.Parallel()
	memory := newDaemonMemory(t, 16384)
	earlier := &DaemonMemory{Store: memory.Store, Bound: memory.Bound, Now: time.Now}
	left, err := earlier.TryReserve(t.Context(), DaemonWork{
		Kind: domain.ReservationImageBuild, ID: "image-build-left",
		Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rebuild := &ProjectImageRebuild{Memory: memory}
	if err := rebuild.RecoverLeftBuilds(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !openReservation(t, memory, left.ID()) {
		t.Fatal("RecoverLeftBuilds with no RecoverBuild released a left build reservation")
	}
	outcome, err := rebuild.RecoverLeftBuild(t.Context(), left.ID())
	if err != nil || outcome.ProofErr == nil || outcome.Released {
		t.Fatalf("RecoverLeftBuild with no RecoverBuild = %+v, %v; want a proof error", outcome, err)
	}
	if !openReservation(t, memory, left.ID()) {
		t.Fatal("RecoverLeftBuild with no RecoverBuild released a left build reservation")
	}
	if err := rebuild.proveLaneBuildGone(t.Context(), "inv-verification"); !errors.Is(err, projectimage.ErrContainerAbsenceUnproven) {
		t.Fatalf("proveLaneBuildGone with no RecoverBuild = %v, want ErrContainerAbsenceUnproven", err)
	}
}

func TestContainersUnprovenKeepsOnlyAnAbsenceError(t *testing.T) {
	t.Parallel()
	for _, unproven := range []error{
		fmt.Errorf("stop builder: %w", projectimage.ErrContainerAbsenceUnproven),
		fmt.Errorf("prove room: %w", ward.ErrVerificationAbsenceUnproven),
	} {
		if got := containersUnproven(unproven); !errors.Is(got, unproven) {
			t.Errorf("containersUnproven(%v) = %v, want the error kept", unproven, got)
		}
	}
	if got := containersUnproven(errors.New("registry unreachable")); got != nil {
		t.Errorf("containersUnproven(registry fault) = %v, want nil", got)
	}
}

func TestBoundedRebuildTextCutsCandidateOutputAtItsLimit(t *testing.T) {
	t.Parallel()
	if got, want := boundedRebuildText(strings.Repeat("x", 5000)), strconv.Quote(strings.Repeat("x", 1000)+"..."); got != want {
		t.Fatalf("bounded text has %d bytes, want %d", len(got), len(want))
	}
	if got := boundedRebuildText("npm \"error\"\n"); got != `"npm \"error\"\n"` {
		t.Fatalf("short text = %s, want it quoted whole", got)
	}
}

func productionRebuildClaimsForeignImage(t *testing.T, f reentryImageFixture) domain.ProjectImage {
	t.Helper()
	foreign := upkeepImage(t, f.base, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("9", 64))
		input.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("8", 64))
		input.Environment.PreparationDigest = projectimage.PreparationDigest()
	})
	if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(t.Context(), foreign)
	}); err != nil {
		t.Fatal(err)
	}
	return foreign
}

func TestResolveVerificationImageRefusesARowTheGateCouldNeverHaveWritten(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	foreign := productionRebuildClaimsForeignImage(t, f)
	binding := f.binding()
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, binding.run.ID, f.merge,
		productionRebuildRecord{
			Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: f.merge,
			AdmittedImage: f.admitted.ID, ProjectImage: foreign.ID,
		}); err != nil {
		t.Fatal(err)
	}
	err := f.lane.resolveVerificationImage(t.Context(), &binding, f.merge)
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("a row naming another recipe's image = %v, want ErrParentKeyMismatch", err)
	}
	if errors.Is(err, domain.ErrProjectImageIncompatible) {
		t.Fatalf("a forged row reads as the incompatibility a re-entry stops on: %v", err)
	}
	if binding.rebuilt != nil {
		t.Fatalf("a forged row bound %s", binding.rebuilt.ImageRef)
	}
}

func TestRecordRebuildRowRefusesADifferingStoredRow(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	foreign := productionRebuildClaimsForeignImage(t, f)
	row := func(image domain.Digest) productionRebuildRecord {
		return productionRebuildRecord{
			Version: productionRebuildVersion, RunID: "reentry-run", VerifiedSHA: f.merge,
			AdmittedImage: f.admitted.ID, ProjectImage: image,
		}
	}
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, "reentry-run", f.merge, row(f.served.ID)); err != nil {
		t.Fatal(err)
	}
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, "reentry-run", f.merge, row(f.served.ID)); err != nil {
		t.Fatalf("the same row again = %v, want it accepted", err)
	}
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, "reentry-run", f.merge, row(foreign.ID)); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("a differing row = %v, want ErrImmutableTransition", err)
	}
}

func TestRecordedRebuildPicksTheFirstRecordedServingImage(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	second := upkeepImage(t, f.base, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("7", 64))
		input.Environment = f.served.Environment
	})
	if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(t.Context(), second)
	}); err != nil {
		t.Fatal(err)
	}
	head, err := projectimage.ObserveBaseInputs(t.Context(), "git", f.repo.dir, f.base,
		domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM})
	if err != nil {
		t.Fatal(err)
	}
	if err := rebuiltImageServes(second, f.admitted, head, projectimage.PreparationDigest()); err != nil {
		t.Fatalf("the second image does not serve the head: %v", err)
	}
	for range 3 {
		image, found, err := f.lane.recordedRebuild(t.Context(), f.admitted, head)
		if err != nil || !found || image.ID != f.served.ID {
			t.Fatalf("recordedRebuild = %s, %t, %v; want the first recorded %s", image.ImageRef, found, err, f.served.ImageRef)
		}
	}
}

func TestLaneRebuildUnderAnExecutionPauseIsARetryableHold(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	setExecutionPause(t, f.st, domain.ExecutionPauseRequested)
	f.lane.rebuild = &ProjectImageRebuild{Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
		t.Error("a paused lane built")
		return domain.ProjectImage{}, errors.New("built")
	})}
	f.lane.running = NewRunningWork()
	head, err := projectimage.ObserveBaseInputs(t.Context(), "git", f.repo.dir, f.merge,
		domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM})
	if err != nil {
		t.Fatal(err)
	}
	_, refusal, err := f.lane.rebuildUnderGate(t.Context(), productionPublicationTask{}, f.binding(), f.repo.dir, f.merge, head)
	if refusal != nil || !errors.Is(err, errProductionRetryable) || !store.NewWorkClosed(err) {
		t.Fatalf("paused rebuild = %+v, %v; want a retryable new-work-closed hold", refusal, err)
	}
}

func TestLaneRebuildProvesAnEarlierPassesBuildGoneUnderItsOwnSlot(t *testing.T) {
	t.Parallel()
	rf := newReleaseFixture(t, false)
	invocation := rf.task.verificationInvocationID()
	recipe := []byte(upkeepRecipe)
	image := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.RecipeDigest = verify.RecipeDigest(recipe)
	})
	rf.w.recipeReadTimeout = time.Minute
	rf.w.newRoom = func(domain.ProjectImage, ward.ContainerSize) (ProductionVerificationRoom, error) {
		return upkeepRoom{recipe: recipe}, nil
	}
	var recovered []domain.InvocationID
	rf.w.rebuild = &ProjectImageRebuild{
		Inputs: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
		Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
			return domain.ProjectImage{}, errors.New("registry unreachable")
		}),
		RecoverBuild: func(_ context.Context, id domain.InvocationID) error {
			recovered = append(recovered, id)
			return nil
		},
	}
	rf.w.rebuild.markLaneUnproven(invocation)
	if !rf.w.rebuild.gate.tryAcquire(rf.w.rebuild.BuildLimit) {
		t.Fatal("gate busy")
	}
	defer rf.w.rebuild.gate.release()
	_, refusal, err := rf.w.rebuildProjectImage(t.Context(), rf.task,
		productionBinding{run: rf.run, image: image}, t.TempDir(), strings.Repeat("b", 40),
		domain.ProjectImageBaseInputs{})
	if refusal != nil || !errors.Is(err, errProductionRetryable) {
		t.Fatalf("rebuild = %+v, %v; want a retryable failure", refusal, err)
	}
	if len(recovered) != 1 || recovered[0] != invocation {
		t.Fatalf("recovered %q, want the earlier pass's build proved under this pass's slot", recovered)
	}
	if rf.held(t) {
		t.Fatal("the verification reservation stayed held after the earlier build was proved gone")
	}
}

func TestLaneRebuildGatesTheRecordedImageNotTheBuildersReturn(t *testing.T) {
	t.Parallel()
	rf := newReleaseFixture(t, false)
	recipe := []byte(upkeepRecipe)
	verifiedSHA := strings.Repeat("b", 40)
	admitted := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.RecipeDigest = verify.RecipeDigest(recipe)
	})
	head := domain.ProjectImageBaseInputs{
		CommitSHA:         verifiedSHA,
		PackageJSONSHA256: strings.Repeat("4", 64), PackageLockSHA256: strings.Repeat("5", 64),
	}
	unrecorded := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.RecipeDigest = admitted.RecipeDigest
		input.CommitSHA = verifiedSHA
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
		input.Environment = &domain.ProjectImageEnvironment{
			PackageJSONSHA256: head.PackageJSONSHA256, PackageLockSHA256: head.PackageLockSHA256,
			PreparationDigest: projectimage.PreparationDigest(),
		}
	})
	if err := rebuiltImageServes(unrecorded, admitted, head, projectimage.PreparationDigest()); err != nil {
		t.Fatalf("the builder's return would pass the gate on its own fields: %v", err)
	}
	rf.w.preparationDigest = projectimage.PreparationDigest()
	rf.w.recipeReadTimeout = time.Minute
	rf.w.newRoom = func(domain.ProjectImage, ward.ContainerSize) (ProductionVerificationRoom, error) {
		return upkeepRoom{recipe: recipe}, nil
	}
	rf.w.rebuild = &ProjectImageRebuild{
		Inputs: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
		Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
			return unrecorded, nil
		}),
	}
	image, refusal, err := rf.w.rebuildProjectImage(t.Context(), rf.task,
		productionBinding{run: rf.run, image: admitted}, t.TempDir(), verifiedSHA, head)
	if refusal != nil || !errors.Is(err, store.ErrNotFound) || image.ID != "" {
		t.Fatalf("rebuild = %s, %+v, %v; want the unrecorded return refused as a fault", image.ImageRef, refusal, err)
	}
}

func TestRefusedRebuildVerificationEvidenceConvergesOnReplay(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, nil)
	recordedAt := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	binding := productionBinding{image: admitted, export: domain.ExecutionExport{RecordedAt: recordedAt}}
	task := productionPublicationTask{RunID: "run-refused-rebuild", VerificationID: "inv-verification"}
	refusal := rebuildRefusal{clause: projectimage.RebuildRefusalUndeclaredAuthority, detail: "registry.example.com"}
	approved := map[domain.Digest]bool{admitted.RecipeDigest: true}
	first, err := refusedRebuildVerification(task, binding, strings.Repeat("b", 40), refusal, approved)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := refusedRebuildVerification(task, binding, strings.Repeat("b", 40), refusal, approved)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, replay) {
		t.Fatalf("a replayed refusal differs:\n%+v\n%+v", first.Evidence[0].Artifact, replay.Evidence[0].Artifact)
	}
	if got := first.Evidence[0].Artifact.Metadata.CreatedAt; !got.Equal(recordedAt) {
		t.Fatalf("evidence created at %s, want the export's %s", got, recordedAt)
	}
}

func TestBoundRebuiltImageIsRegatedAgainstTheRunningPreparationSources(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	head, err := projectimage.ObserveBaseInputs(t.Context(), "git", f.repo.dir, f.merge, f.admitted.InputLayout())
	if err != nil {
		t.Fatal(err)
	}
	decision := projectimage.RebuildDecision{Needed: true, Head: head}
	binding := f.binding()
	binding.rebuilt = &f.served
	if _, refusal, err := f.lane.bindRebuiltImage(
		t.Context(), productionPublicationTask{}, binding, f.repo.dir, f.merge, decision,
	); err != nil || refusal != nil {
		t.Fatalf("bound image under its own preparation sources = %v, %v; want it kept", refusal, err)
	}
	f.lane.preparationDigest = domain.Digest("sha256:" + strings.Repeat("6", 64))
	if _, _, err := f.lane.bindRebuiltImage(
		t.Context(), productionPublicationTask{}, binding, f.repo.dir, f.merge, decision,
	); !errors.Is(err, domain.ErrProjectImageIncompatible) {
		t.Fatalf("bound image after the preparation sources moved = %v, want it refused", err)
	}
}
