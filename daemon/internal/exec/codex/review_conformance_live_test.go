//go:build darwin

package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestMain(m *testing.M) {
	if args := os.Args[1:]; len(args) > 1 && args[0] == "cordon" {
		switch args[1] {
		case "probe":
			os.Exit(cordon.RunProbe(args[2:], os.Stdout))
		case "supervise":
			os.Exit(cordon.RunSupervisor(args[2:]))
		case "disclaim":
			os.Exit(cordon.RunDisclaimed(args[2:], os.Stderr))
		case "stand-in":
			os.Exit(cordon.RunStandIn(args[2:], os.Stdin))
		}
	}
	os.Exit(m.Run())
}

type copySeeder struct{ seed string }

func (s copySeeder) FetchBaseWorktree(ctx context.Context, _, _, _, dir string) error {
	return exec.CommandContext(ctx, "/bin/cp", "-Rp", s.seed, dir).Run() //nolint:gosec // G204: the test's own fixture
}

func liveCodexEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is unset; the cordoned Codex review live test needs it", name)
	}
	return v
}

func liveFileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // G304: the binary the test was given
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // read-only
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func liveAccessOnlySnapshot(t *testing.T, path string) runnerio.CodexAccessSnapshot {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // G304: the Codex store the test was given
	if err != nil {
		t.Fatal(err)
	}
	defer clear(body)
	var store map[string]any
	if err := json.Unmarshal(body, &store); err != nil {
		t.Fatalf("decode %s: not a Codex auth.json", path)
	}
	tokens, ok := store["tokens"].(map[string]any)
	if !ok {
		t.Fatalf("%s holds no subscription tokens", path)
	}
	tokens["refresh_token"] = ""
	accessOnly, err := json.Marshal(store)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(accessOnly)
	snapshot, err := runnerio.NewCodexAccessSnapshot(accessOnly)
	if err != nil {
		t.Fatalf("make the access-only snapshot from %s: %v", path, err)
	}
	if remaining := time.Until(snapshot.Expires()); remaining < 10*time.Minute {
		t.Fatalf("the access token in %s expires in %s; refresh it with the Codex CLI first", path, remaining)
	}
	return snapshot
}

func TestLiveCordonedCodexReviewConformance(t *testing.T) {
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
		ReservedPorts: []int{47100, 47101},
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
	task, err := NewReviewConformanceTask(ctx, seed,
		domain.BaseRevision{Repo: "freeside-live/conformance", RepositoryID: 1, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	runID := "codex-review-conformance"
	paths := backend.CodexReviewPaths(runID)
	launch, err := CordonReviewConformanceLaunch(task, model, "low", paths.Checkout, paths.Schema)
	if err != nil {
		t.Fatal(err)
	}
	result, err := backend.CodexReview(ctx, cordon.CodexReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: runID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: launch.Prompt, Instructions: launch.Instructions, Args: launch.Args,
		Credential: snapshot, Checkout: copySeeder{seed: task.Seed},
	})
	t.Cleanup(func() { _ = backend.ReleaseFinished(context.WithoutCancel(ctx), []string{runID}) })
	if err != nil {
		t.Fatal(err)
	}
	if result.EndedBy != cordon.EndedByExited || result.ExitCode != 0 {
		t.Fatalf("the proof's run ended %q with exit code %d", result.EndedBy, result.ExitCode)
	}
	events, err := os.ReadFile(result.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := JudgeCordonReviewConformance(events, task)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agentbaseline.CodexReviewAdapter()
	if err != nil {
		t.Fatal(err)
	}
	want := domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, adapter.LaunchCapabilities)
	if missing := domain.MissingLaunchCapabilities(observed, want); len(missing) != 0 {
		t.Fatalf("the cordoned Codex review proved %v, missing %v", observed, missing)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(paths.Checkout), "auth.json")); err == nil {
		t.Fatal("the access-only credential outlived the run")
	}
	t.Logf("proved %v", observed)
}
