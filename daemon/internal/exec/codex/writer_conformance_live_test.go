//go:build darwin

package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestLiveCordonedCodexWriterConformance(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_CODEX_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_CODEX_LIVE_TEST=1, FREESIDE_CORDON_LIVE_CLI, FREESIDE_CORDON_LIVE_CODEX_CLI, " +
			"FREESIDE_CORDON_LIVE_CODEX_AUTH, and FREESIDE_CORDON_LIVE_CODEX_MODEL; see daemon/README.md")
	}
	agentCLI, err := filepath.EvalSymlinks(liveCodexEnv(t, "FREESIDE_CORDON_LIVE_CLI"))
	if err != nil {
		t.Fatal(err)
	}
	codexCLI, err := filepath.EvalSymlinks(liveCodexEnv(t, "FREESIDE_CORDON_LIVE_CODEX_CLI"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := liveAccessOnlySnapshot(t, liveCodexEnv(t, "FREESIDE_CORDON_LIVE_CODEX_AUTH"))
	model := liveCodexEnv(t, "FREESIDE_CORDON_LIVE_CODEX_MODEL")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	daemonRoot, other := filepath.Join(root, "daemon"), filepath.Join(root, "other-instance")
	for _, dir := range []string{daemonRoot, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	backend, err := cordon.New(cordon.Config{
		RunsRoot: filepath.Join(daemonRoot, "cordon"), Home: home,
		OwnerClaudeConfig: filepath.Join(home, ".claude"), Projects: filepath.Join(root, "projects"),
		ProtectedRoots: []string{daemonRoot, other},
		UserTemp:       filepath.Join(root, "user", "T"), UserCache: filepath.Join(root, "user", "C"),
		ReservedPorts: []int{47102, 47103},
		AgentCLI:      agentCLI, AgentCLISHA256: liveFileSHA256(t, agentCLI),
		CodexCLI: codexCLI, CodexCLISHA256: liveFileSHA256(t, codexCLI),
		Path:       []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"},
		StallLimit: 5 * time.Minute, EndGrace: 2 * time.Second, EndProofTimeout: 20 * time.Second,
	}, copySeeder{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	seed := filepath.Join(root, "seed")
	task, err := NewWriterConformanceTask(ctx, seed,
		domain.BaseRevision{Repo: "freeside-live/conformance", RepositoryID: 1, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	id := domain.InvocationID("cordon-adapter-conformance-codex-writer-live")
	launch, err := CordonWriterConformanceLaunch(task, id, model, "low")
	if err != nil {
		t.Fatal(err)
	}
	res, err := backend.CodexWrite(ctx, cordon.CodexWriteRequest{
		Class:        domain.BackendCordonedHostProcess,
		RunID:        launch.RunID,
		Repository:   task.Base.Repo,
		BaseRef:      task.Base.BaseRef,
		BaseSHA:      task.Base.BaseSHA,
		Prompt:       launch.Prompt,
		Instructions: launch.Instructions,
		Args:         launch.Args,
		Credential:   snapshot,
		Seeder:       copySeeder{seed: task.Seed},
	})
	if err != nil {
		t.Fatalf("CodexWrite: %v", err)
	}
	defer func() { _ = backend.ReleaseFinished(context.Background(), []string{launch.RunID}) }()
	if res.EndedBy != cordon.EndedByExited || res.ExitCode != 0 {
		t.Fatalf("live cordoned Codex writer conformance ended %q with exit code %d", res.EndedBy, res.ExitCode)
	}
	exported, err := backend.Export(ctx, launch.Export)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	observed, err := JudgeCordonWriterConformance(exported, task, id)
	if err != nil {
		t.Fatalf("JudgeCordonWriterConformance: %v", err)
	}
	adapter, err := agentbaseline.CodexImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	spec, err := agentbaseline.Launch(domain.StageNameImplementation)
	if err != nil {
		t.Fatal(err)
	}
	expected := spec.RequiredCapabilitiesUnder(domain.BackendCordonedHostProcess)
	if missing := domain.MissingLaunchCapabilities(observed, expected); len(missing) != 0 {
		t.Fatalf("adapter %s missed %v (observed %v, expected %v)", adapter.AdapterBuild, missing, observed, expected)
	}
}
