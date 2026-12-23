package ward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveCodexReviewLifecycleCrossesReconstructionStartBoundary(t *testing.T) {
	for _, tc := range []struct {
		name       string
		slug       string
		withAgents bool
	}{
		{"candidate with .agents directory", "agents", true},
		{"candidate without .agents", "bare", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			liveCodexReviewLifecycle(t, tc.slug, tc.withAgents)
		})
	}
}

func liveCodexReviewLifecycle(t *testing.T, slug string, withAgents bool) {
	t.Helper()
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live codex-review lifecycle test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, FREESIDE_WARD_EXPORTER_IMAGE, and FREESIDE_WARD_CODEX_AGENT_IMAGE)")
	}
	reviewImage := os.Getenv("FREESIDE_WARD_CODEX_AGENT_IMAGE")
	if reviewImage == "" {
		t.Skip("live codex-review lifecycle test skipped: set FREESIDE_WARD_CODEX_AGENT_IMAGE to the digest-pinned Codex agent image")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, pullErr := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); pullErr != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", pullErr, out)
	}
	exporterImage := liveExporterImage(t)
	requireExporterGit(t, bin, exporterImage)

	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("livereview%s-%d", slug, time.Now().Unix())
	names := codexReviewNames(runID)
	workspace := namesFor(runID).Workspace
	t.Cleanup(func() {
		for _, name := range []string{
			names.workspaceObserver, names.shadowInitializer, names.shadowObserver,
			names.snapshotSeeder, names.snapshotObserver, names.reviewContainer,
		} {
			_ = rt.StopContainer(ctx, name)
			_ = rt.DeleteContainer(ctx, name)
		}
		_ = rt.DeleteNetwork(ctx, names.network)
		_ = rt.DeleteVolume(ctx, names.shadowVolume)
		_ = rt.DeleteVolume(ctx, names.snapshotVolume)
		_ = rt.DeleteVolume(ctx, workspace)
	})

	root := t.TempDir()
	checkout := initLiveSeedCheckout(t, root)
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("review fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if withAgents {
		if err := os.Mkdir(filepath.Join(checkout, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, ".agents", ".keep"), []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	candidate := commitLiveSeedCheckout(t, checkout)
	journal := &fakeCodexReviewJournal{}
	backendConfig := testConfig()
	backendConfig.ExporterImage = exporterImage
	backendConfig.SeedRoot = root
	backendConfig.PollInterval = 500 * time.Millisecond
	backendConfig.SeedTimeout = 2 * time.Minute
	backend, err := NewCodexReviewLifecycle(rt, backendConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.PrepareCodexReviewWorkspace(
		ctx, journal, runID, checkout, candidate, 64,
	); err != nil {
		t.Fatalf("PrepareCodexReviewWorkspace: %v", err)
	}

	reviewConfig, request := testCodexReview(t)
	reviewConfig.ApprovedImage = reviewImage
	reviewConfig.ObserverImage = exporterImage
	reviewConfig.Journal = journal
	reviewConfig.ProxyURL = ""
	reviewConfig.AuthStoreLeaser = &fakeLeaser{volume: request.AuthSnapshot}
	reviewConfig.AuthRefresher = &fakeCodexAuthRefresher{}
	reviewConfig.AuthState = &fakeCodexAuthState{}
	reviewConfig.VolumeLifecycleLeaser, err = NewRuntimeCodexReviewVolumeLeaser(rt)
	if err != nil {
		t.Fatal(err)
	}
	launchSpec := CodexReviewLaunchSpec{
		ExpectedBase: candidate.BaseSHA,
		RunID:        runID, WorkflowRunID: domain.RunID(runID),
		Image: reviewImage, WorkspaceSourceRunID: runID,
		WorkspaceVolume: workspace, ExpectedHead: candidate.BaseSHA,
		Prompt: request.Prompt, Boundary: request.Boundary,
		AuthMode: request.AuthMode, AuthIdentityID: request.AuthIdentityID,
		AuthSnapshot: request.AuthSnapshot, Instructions: request.Instructions,
		InstructionFile: request.InstructionFile, InstructionBinding: request.InstructionBinding,
		ConfigurationDigest: request.ConfigurationDigest,
	}
	launch, err := backend.CodexReview(ctx, reviewConfig, launchSpec)
	if err != nil {
		t.Fatalf("CodexReview through final reconstruction and Start: %v", err)
	}
	if journal.intent == nil || journal.intent.State != CodexReviewIntentStarted {
		t.Fatalf("intent = %+v, want started handoff", journal.intent)
	}
	wantEntry := codexWorkspaceAgentsAbsent
	if withAgents {
		wantEntry = codexWorkspaceAgentsDir
	}
	if launch.Binding.WorkspaceAgentsEntry != wantEntry {
		t.Errorf("durable binding workspace .agents entry = %q, want %q",
			launch.Binding.WorkspaceAgentsEntry, wantEntry)
	}
	workspaceLocal := reviewConfig.WorkspaceTarget + "/.agents"
	if mounted := slices.Contains(launch.Binding.AgentsShadowTargets, workspaceLocal); mounted != withAgents {
		t.Errorf("workspace-local shadow bound = %v, want %v (targets %q)",
			mounted, withAgents, launch.Binding.AgentsShadowTargets)
	}
	if err := launch.Close(); err != nil {
		t.Fatalf("close review proxy: %v", err)
	}

	if err := backend.AbortCodexReview(ctx, reviewConfig, runID); err != nil {
		t.Fatalf("AbortCodexReview: %v", err)
	}
	if journal.intent.State != CodexReviewIntentClosed {
		t.Fatalf("intent state after teardown = %q, want closed", journal.intent.State)
	}

	containers, err := rt.ListContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, container := range containers {
		for _, owned := range []string{
			names.workspaceObserver, names.shadowInitializer, names.shadowObserver,
			names.snapshotSeeder, names.snapshotObserver, names.reviewContainer,
		} {
			if container.ID == owned {
				t.Errorf("container %q survived live Codex review teardown", owned)
			}
		}
	}
	volumes, err := rt.ListVolumes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, volume := range volumes {
		if volume.Name == workspace || volume.Name == names.shadowVolume || volume.Name == names.snapshotVolume {
			t.Errorf("volume %q survived live Codex review teardown", volume.Name)
		}
	}
	networks, err := rt.ListNetworks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range networks {
		if network.Name == names.network {
			t.Errorf("network %q survived live Codex review teardown", network.Name)
		}
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveCodexReviewSnapshotDeliversExactlyTwoFilesReadOnly(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live codex-review snapshot test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, perr := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); perr != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", perr, out)
	}
	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("livesnap-%d", time.Now().Unix())

	volume := codexReviewSnapshotVolumeName(runID)
	seeder := codexReviewSnapshotSeederName(runID)
	observer := codexReviewSnapshotObserverName(runID)
	review := codexReviewContainerName(runID)
	t.Cleanup(func() {
		for _, c := range []string{seeder, observer, review} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		_ = rt.DeleteVolume(ctx, volume)
	})

	label, err := newOwnershipLabel()
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()

	authBody := []byte(`{"auth_mode":"api_key","OPENAI_API_KEY":"live-fixture-key","tokens":null}`)
	instructionBody := []byte("# Review instructions\nlive fixture\n")
	authSum := sha256.Sum256(authBody)
	instrSum := sha256.Sum256(instructionBody)

	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, codexReviewSnapshotAuthName), authBody, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, codexReviewSnapshotInstrName), instructionBody, 0o400); err != nil {
		t.Fatal(err)
	}
	readyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(readyDir, seedReadyFile), []byte("ready\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := rt.CreateVolume(ctx, volume, codexReviewSnapshotVolumeSizeMB, append(runLabels(runID), label)); err != nil {
		t.Fatalf("create snapshot volume: %v", err)
	}

	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:  testContainerSize,
		Name:  seeder,
		Image: liveImage,
		Command: []string{"sh", "-c", codexReviewSnapshotSeederScript(
			cfg, codexReviewSnapshotSeedTarget, codexReviewSnapshotAuthName, codexReviewSnapshotInstrName,
		)},
		Mounts:          []Mount{{Type: MountVolume, Source: volume, Target: codexReviewSnapshotSeedTarget}},
		Labels:          append(runLabels(runID), label),
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create snapshot seeder: %v", err)
	}
	if err := rt.StartContainer(ctx, seeder); err != nil {
		t.Fatalf("start snapshot seeder: %v", err)
	}
	if err := rt.CopyIntoContainer(ctx, seeder, stage, cfg.SeedStageDir); err != nil {
		t.Fatalf("copy snapshot stage: %v", err)
	}
	if err := rt.CopyIntoContainer(ctx, seeder, readyDir, cfg.SeedReadyDir); err != nil {
		t.Fatalf("copy snapshot sentinel: %v", err)
	}
	waitLiveStopped(t, rt, seeder)
	if err := rt.DeleteContainer(ctx, seeder); err != nil {
		t.Fatalf("delete snapshot seeder: %v", err)
	}

	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:  testContainerSize,
		Name:  observer,
		Image: liveImage,
		Command: []string{"sh", "-c", codexReviewSnapshotObserverScript(
			label.Value, codexReviewSnapshotObserverTarget, codexReviewSnapshotProofPath,
			codexReviewSnapshotAuthName, codexReviewSnapshotInstrName,
		)},
		Mounts:          []Mount{{Type: MountVolume, Source: volume, Target: codexReviewSnapshotObserverTarget, ReadOnly: true}},
		Labels:          append(runLabels(runID), label),
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create snapshot observer: %v", err)
	}
	if err := rt.StartContainer(ctx, observer); err != nil {
		t.Fatalf("start snapshot observer: %v", err)
	}
	waitLiveStopped(t, rt, observer)
	proof := liveReadContainerFile(t, rt, observer, codexReviewSnapshotProofPath)
	wantProof := fmt.Sprintf("nonce=%s\nvalid=valid\nauth=sha256:%x\ninstr=sha256:%x\n", label.Value, authSum, instrSum)
	if string(proof) != wantProof {
		t.Fatalf("snapshot observer proof = %q, want %q", proof, wantProof)
	}
	if err := rt.DeleteContainer(ctx, observer); err != nil {
		t.Fatalf("delete snapshot observer: %v", err)
	}

	const (
		authProofPath        = "/live-review-auth.bin"
		instructionProofPath = "/live-review-instruction.bin"
	)
	verify := "set +e; mkdir -p " + shellQuote(CodexHomeTarget) + "; " +
		"ln -s " + shellQuote(codexReviewSnapshotAuthSource) + " " + shellQuote(CodexAuthFileTarget) + "; " +
		"ln -s " + shellQuote(codexReviewSnapshotInstrSource) + " " + shellQuote(CodexInstructionTarget) + "; " +
		"cp " + shellQuote(CodexAuthFileTarget) + " " + shellQuote(authProofPath) + "; " +
		"cp " + shellQuote(CodexInstructionTarget) + " " + shellQuote(instructionProofPath) + "; " +
		"ok=1; " +
		"[ -L " + shellQuote(CodexAuthFileTarget) + " ] || ok=0; " +
		"[ -L " + shellQuote(CodexInstructionTarget) + " ] || ok=0; " +
		"entries=\"$(cd " + shellQuote(codexReviewSnapshotTarget) + " && find . ! -name . -print | sort | tr '\\n' ',')\"; " +
		"[ \"$entries\" = './AGENTS.md,./auth.json,' ] || ok=0; " +
		"if echo probe > " + shellQuote(codexReviewSnapshotTarget+"/probe") + " 2>/dev/null; then ok=0; fi; " +
		"home=\"$(cd " + shellQuote(CodexHomeTarget) + " && find . ! -name . -print | sort | tr '\\n' ',')\"; " +
		"[ \"$home\" = './AGENTS.md,./auth.json,' ] || ok=0; " +
		"printf 'ok=%s\\n' \"$ok\" > /live-review-proof.txt"
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:    testContainerSize,
		Name:    review,
		Image:   liveImage,
		Command: []string{"sh", "-c", verify},
		Env:     []string{"CODEX_HOME=" + CodexHomeTarget},
		Mounts: []Mount{
			{Type: MountVolume, Source: volume, Target: codexReviewSnapshotTarget, ReadOnly: true},
		},
		Labels:          append(runLabels(runID), label),
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create review container: %v", err)
	}
	if err := rt.StartContainer(ctx, review); err != nil {
		t.Fatalf("start review container: %v", err)
	}
	waitLiveStopped(t, rt, review)
	reviewProof := liveReadContainerFile(t, rt, review, "/live-review-proof.txt")
	if string(reviewProof) != "ok=1\n" {
		t.Fatalf("review container snapshot verification = %q, want ok=1", reviewProof)
	}
	if err := compareCodexReviewSnapshotBytes("auth.json", liveReadContainerFile(t, rt, review, authProofPath), authBody); err != nil {
		t.Fatal(err)
	}
	if err := compareCodexReviewSnapshotBytes("AGENTS.md", liveReadContainerFile(t, rt, review, instructionProofPath), instructionBody); err != nil {
		t.Fatal(err)
	}
}

func TestCompareCodexReviewSnapshotBytesRejectsTrailingDifferences(t *testing.T) {
	t.Parallel()
	authBody := []byte(`{"auth_mode":"api_key","OPENAI_API_KEY":"live-fixture-key","tokens":null}`)
	instructionBody := []byte("# Review instructions\nlive fixture\n")

	tests := []struct {
		name string
		want []byte
		got  []byte
	}{
		{name: "auth trailing byte added", want: authBody, got: append(append([]byte(nil), authBody...), '\n')},
		{name: "auth trailing byte removed", want: authBody, got: authBody[:len(authBody)-1]},
		{name: "instruction trailing byte added", want: instructionBody, got: append(append([]byte(nil), instructionBody...), 0)},
		{name: "instruction trailing newline removed", want: instructionBody, got: instructionBody[:len(instructionBody)-1]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := compareCodexReviewSnapshotBytes(tt.name, tt.got, tt.want); err == nil {
				t.Fatal("trailing difference accepted")
			}
		})
	}
}

func compareCodexReviewSnapshotBytes(name string, got, want []byte) error {
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s bytes differ: got %q, want %q", name, got, want)
	}
	return nil
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveCodexReviewSnapshotPreambleFailsClosedWhenImageShadowsCredential(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live codex-review fail-closed test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, perr := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); perr != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", perr, out)
	}
	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("livesnapfc-%d", time.Now().Unix())
	review := codexReviewContainerName(runID)
	t.Cleanup(func() {
		_ = rt.StopContainer(ctx, review)
		_ = rt.DeleteContainer(ctx, review)
	})

	label, err := newOwnershipLabel()
	if err != nil {
		t.Fatal(err)
	}

	prod := reviewjournal.CodexReviewCommand("/workspace/project", "gpt-5.2-codex", "high", "unused", "base", "head")
	command := "mkdir -p " + shellQuote(CodexHomeTarget) + "; " +
		"printf 'image-shadow' > " + shellQuote(CodexAuthFileTarget) + "; " + prod[2]

	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:            testContainerSize,
		Name:            review,
		Image:           liveImage,
		Command:         []string{"sh", "-c", command, prod[3], prod[4]},
		Env:             []string{"CODEX_HOME=" + CodexHomeTarget},
		Labels:          append(runLabels(runID), label),
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create review container: %v", err)
	}
	if err := rt.StartContainer(ctx, review); err != nil {
		t.Fatalf("start review container: %v", err)
	}
	waitLiveStopped(t, rt, review)

	if _, found := liveContainerFileOptional(t, rt, review, codexReviewSchemaPath); found {
		t.Fatal("fail-open: schema.json was written, so the prologue continued past the failed credential link toward codex exec")
	}
	shadow, found := liveContainerFileOptional(t, rt, review, CodexAuthFileTarget)
	if !found {
		t.Fatal("image-provided credential file vanished; expected the aborted prologue to leave it intact")
	}
	if string(shadow) != "image-shadow" {
		t.Fatalf("image credential = %q, want it untouched (%q)", shadow, "image-shadow")
	}
}

func liveReadContainerFile(t *testing.T, rt Runtime, id, path string) []byte {
	t.Helper()
	data, found := liveContainerFileOptional(t, rt, id, path)
	if !found {
		t.Fatalf("%s produced no %s", id, path)
	}
	return data
}

func liveContainerFileOptional(t *testing.T, rt Runtime, id, path string) ([]byte, bool) {
	t.Helper()
	var buf bytes.Buffer
	if err := rt.ExportRootFS(context.Background(), id, &buf, maxBaseProofBytes<<4); err != nil {
		t.Fatalf("export %s rootfs: %v", id, err)
	}
	data, found, err := extractArchiveRegularFile(bytes.NewReader(buf.Bytes()), path, maxBaseProofBytes)
	if err != nil {
		t.Fatalf("read %s from %s rootfs: %v", path, id, err)
	}
	return data, found
}
