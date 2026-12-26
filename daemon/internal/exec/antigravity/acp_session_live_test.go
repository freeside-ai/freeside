//go:build darwin

package antigravity

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const liveACPSessionTask = "Read conformance/input.txt and reply with its text. " +
	"Then create a new file conformance/output.txt that holds the same text."

func liveACPRecords(t *testing.T, path string) (permissionAsks, rejections int) {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // G304: the run's own transcript
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // read-only
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, acp.MaxRecordBytes+1)
	for lines.Scan() {
		var rec struct {
			Dir string `json:"dir"`
			Msg struct {
				Method string `json:"method"`
			} `json:"msg"`
			Policy string `json:"policy"`
		}
		if err := json.Unmarshal(lines.Bytes(), &rec); err != nil {
			t.Fatalf("a transcript line is not a relay record: %v", err)
		}
		switch {
		case rec.Dir == "in" && rec.Msg.Method == "session/request_permission":
			permissionAsks++
		case rec.Dir == "out" && rec.Policy != "" && rec.Policy != string(acp.ReasonWorkspaceRead):
			rejections++
		case rec.Dir != "in" && rec.Dir != "out":
			t.Fatalf("a transcript line has direction %q", rec.Dir)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return permissionAsks, rejections
}

type liveSession struct {
	backend        *cordon.Backend
	runsRoot, root string
	homeDir, model string
	signIn         cordon.AntigravityHome
}

func newLiveSession(t *testing.T) liveSession {
	t.Helper()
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
	return liveSession{
		backend: backend, runsRoot: filepath.Join(state, "cordon-runs"), root: root,
		homeDir: filepath.Join(state, "antigravity-homes", filepath.Base(locator)), model: model, signIn: signIn,
	}
}

func TestLiveCordonedAntigravityACPSession(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_ANTIGRAVITY_ACP_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_ANTIGRAVITY_ACP_LIVE_TEST=1, FREESIDE_CORDON_LIVE_CLI, " +
			"FREESIDE_CORDON_LIVE_ANTIGRAVITY_ROOT, FREESIDE_CORDON_LIVE_ANTIGRAVITY_HOME, and " +
			"FREESIDE_CORDON_LIVE_ANTIGRAVITY_MODEL, with the owner's approval; see daemon/README.md")
	}
	live := newLiveSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	before := liveHomeDigests(t, live.homeDir)
	task, err := NewReviewConformanceTask(ctx, filepath.Join(live.root, "seed"),
		domain.BaseRevision{Repo: "freeside-live/conformance", RepositoryID: 1, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	runID := "antigravity-acp-session"
	result, err := live.backend.AntigravitySession(ctx, cordon.AntigravitySessionRequest{
		Class: domain.BackendCordonedHostProcess, RunID: runID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: []byte(liveACPSessionTask), Model: live.model, Home: live.signIn,
		Checkout: copySeeder{seed: task.Seed},
	})
	t.Cleanup(func() { _ = live.backend.ReleaseFinished(context.WithoutCancel(ctx), []string{runID}) })
	if err != nil {
		t.Fatal(err)
	}
	if result.Launch.EndedBy != cordon.EndedByExited {
		t.Fatalf("the session ended %q", result.Launch.EndedBy)
	}
	if result.Failure != "" || len(result.Turns) != 1 {
		t.Fatalf("the relay reported failure %q over %d turns", result.Failure, len(result.Turns))
	}
	if turn := result.Turns[0]; turn.Outcome != acp.OutcomeRefused {
		t.Fatalf("the turn ended %q (%s), not refused by the rejected write", turn.Outcome, turn.Detail)
	}
	if !maps.Equal(before, liveHomeDigests(t, live.homeDir)) {
		t.Fatal("the run changed the sign-in's home")
	}
	asks, rejections := liveACPRecords(t, result.Launch.TranscriptPath)
	if asks == 0 || rejections == 0 {
		t.Fatalf("the transcript holds %d permission requests and %d rejections", asks, rejections)
	}
	t.Logf("the turn was refused after %d permission requests and %d rejections", asks, rejections)
}
