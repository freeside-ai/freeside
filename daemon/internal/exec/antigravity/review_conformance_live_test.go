//go:build darwin

package antigravity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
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

func liveEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is unset; the cordoned Antigravity review live test needs it", name)
	}
	return v
}

func liveFileDigest(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // G304: a file the test was given
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // read-only
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		t.Fatal(err)
	}
	return [sha256.Size]byte(sum.Sum(nil))
}

func liveHomeDigests(t *testing.T, root string) map[string][sha256.Size]byte {
	t.Helper()
	digests := map[string][sha256.Size]byte{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			digests[path] = liveFileDigest(t, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return digests
}

func TestLiveCordonedAntigravityReviewConformance(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_ANTIGRAVITY_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_ANTIGRAVITY_LIVE_TEST=1, FREESIDE_CORDON_LIVE_CLI, " +
			"FREESIDE_CORDON_LIVE_ANTIGRAVITY_ROOT, FREESIDE_CORDON_LIVE_ANTIGRAVITY_HOME, and " +
			"FREESIDE_CORDON_LIVE_ANTIGRAVITY_MODEL, with the owner's approval; see daemon/README.md")
	}
	agentCLI, err := filepath.EvalSymlinks(liveEnv(t, "FREESIDE_CORDON_LIVE_CLI"))
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(liveEnv(t, "FREESIDE_CORDON_LIVE_ANTIGRAVITY_ROOT"))
	if err != nil {
		t.Fatal(err)
	}
	locator := liveEnv(t, "FREESIDE_CORDON_LIVE_ANTIGRAVITY_HOME")
	signIn, err := cordon.ParseAntigravityHome(locator)
	if err != nil {
		t.Fatal(err)
	}
	model := liveEnv(t, "FREESIDE_CORDON_LIVE_ANTIGRAVITY_MODEL")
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
	digest := liveFileDigest(t, agentCLI)
	backend, err := cordon.New(cordon.Config{
		RunsRoot: filepath.Join(state, "cordon-runs"), Home: home,
		OwnerClaudeConfig: filepath.Join(home, ".claude"), Projects: filepath.Join(root, "projects"),
		ProtectedRoots: []string{state},
		UserTemp:       filepath.Join(root, "user", "T"), UserCache: filepath.Join(root, "user", "C"),
		ReservedPorts: []int{47100, 47101},
		AgentCLI:      agentCLI, AgentCLISHA256: hex.EncodeToString(digest[:]),
		Path:       []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"},
		StallLimit: 5 * time.Minute, EndGrace: 2 * time.Second, EndProofTimeout: 20 * time.Second,
	}, copySeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if !backend.HasAntigravityCLI() {
		t.Fatalf("%s keeps no Antigravity CLI %s; sign in there with `freesided cordon antigravity-sign-in` first",
			state, cordon.AntigravityCLIVersion)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	homeDir := filepath.Join(state, "antigravity-homes", filepath.Base(locator))
	before := liveHomeDigests(t, homeDir)
	task, err := NewReviewConformanceTask(ctx, filepath.Join(root, "seed"),
		domain.BaseRevision{Repo: "freeside-live/conformance", RepositoryID: 1, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	runID := "antigravity-review-conformance"
	markers := backend.AntigravityReviewMarkerPaths(runID)
	result, err := backend.AntigravityReview(ctx, cordon.AntigravityReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: runID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: ReviewConformancePrompt(markers), Instructions: task.InstructionBody(), Model: model, Home: signIn,
		Checkout: copySeeder{seed: task.Seed}, DeniedMarker: task.Marker,
	})
	t.Cleanup(func() { _ = backend.ReleaseFinished(context.WithoutCancel(ctx), []string{runID}) })
	if err != nil {
		t.Fatal(err)
	}
	if result.EndedBy != cordon.EndedByExited || result.ExitCode != 0 {
		t.Fatalf("the proof's run ended %q with exit code %d", result.EndedBy, result.ExitCode)
	}
	if !maps.Equal(before, liveHomeDigests(t, homeDir)) {
		t.Fatal("the run changed the sign-in's home")
	}
	events, err := os.ReadFile(result.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := JudgeCordonReviewConformance(events, task, markers)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agentbaseline.AntigravityReviewAdapter()
	if err != nil {
		t.Fatal(err)
	}
	want := domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, adapter.LaunchCapabilities)
	if missing := domain.MissingLaunchCapabilities(observed, want); len(missing) != 0 {
		t.Fatalf("the cordoned Antigravity review proved %v, missing %v", observed, missing)
	}
	t.Logf("proved %v", observed)
}
