package ward

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func writeTreeFixture(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func commitTreeFixture(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	rungitLive(t, dir, "init", "-q")
	writeTreeFixture(t, dir, files)
	rungitLive(t, dir, "add", "--all")
	rungitLive(t, dir, "commit", "-q", "--allow-empty", "-m", "fixture")
	return dir, strings.TrimSpace(rungitLive(t, dir, "rev-parse", "HEAD"))
}

func spikeFixtureTree() map[string]string {
	return map[string]string{
		".agents/hooks.json":          `{}`,
		".agents/skills.json":         `{"entries":[{"path":"tools/agent-skills"}]}`,
		".agents/plugins.json":        `{"entries":[{"path":"tools/agent-plugin"}]}`,
		".agent/hooks.json":           `{}`,
		"_agents/hooks.json":          `{}`,
		"_agent/hooks.json":           `{}`,
		".gemini/settings.json":       `{}`,
		"GEMINI.md":                   "rules\n",
		"AGENTS.md":                   "rules\n",
		"sub/GEMINI.md":               "rules\n",
		"sub/AGENTS.md":               "rules\n",
		"tools/agent-skills/SKILL.md": "skill\n",
		"tools/agent-plugin/hooks":    "hook\n",
		"stats.py":                    "print(1)\n",
	}
}

func TestAntigravityRemovalSetIsReadFromTheCommitNotTheWorktree(t *testing.T) {
	t.Parallel()
	dir, head := commitTreeFixture(t, spikeFixtureTree())
	writeTreeFixture(t, dir, map[string]string{
		".agents/skills.json": `{"entries":[{"path":"stats.py"}]}`,
		"other/GEMINI.md":     "uncommitted\n",
	})
	got, err := antigravityReviewRemovalSet(t.Context(), dir, head, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		".agent", ".agents", ".gemini", "AGENTS.md", "GEMINI.md", "_agent", "_agents",
		"sub/AGENTS.md", "sub/GEMINI.md", "tools/agent-plugin", "tools/agent-skills",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("removal set = %q, want %q", got, want)
	}
}

func TestAntigravityRemovalSetAlwaysHoldsTheFixedRoots(t *testing.T) {
	t.Parallel()
	dir, head := commitTreeFixture(t, map[string]string{"stats.py": "print(1)\n"})
	got, err := antigravityReviewRemovalSet(t.Context(), dir, head, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".agent", ".agents", ".gemini", "_agent", "_agents"}; !slices.Equal(got, want) {
		t.Fatalf("removal set = %q, want %q", got, want)
	}
}

func TestAntigravityRemovalSetReadsNoRegistryUnderGemini(t *testing.T) {
	t.Parallel()
	dir, head := commitTreeFixture(t, map[string]string{
		".gemini/skills.json": `{"entries":[{"path":"../x"}]}`,
		"stats.py":            "print(1)\n",
	})
	got, err := antigravityReviewRemovalSet(t.Context(), dir, head, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".agent", ".agents", ".gemini", "_agent", "_agents"}; !slices.Equal(got, want) {
		t.Fatalf("removal set = %q, want %q", got, want)
	}
}

func TestAntigravityRemovalSetMatchesInstructionDirectoriesByBaseName(t *testing.T) {
	t.Parallel()
	dir, head := commitTreeFixture(t, map[string]string{"docs/AGENTS.md/readme": "x\n"})
	got, err := antigravityReviewRemovalSet(t.Context(), dir, head, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "docs/AGENTS.md") {
		t.Fatalf("removal set = %q, want the AGENTS.md directory in it", got)
	}
}

func TestAntigravityRemovalSetRefusalsFailAsConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"registry entry escapes", map[string]string{".agent/skills.json": `{"entries":[{"path":"../x"}]}`}},
		{"registry has an unknown key", map[string]string{"_agent/plugins.json": `{"entries":[],"extra":1}`}},
		{"registry is not JSON", map[string]string{".agents/skills.json": `entries`}},
		{"registry is over the byte limit", map[string]string{
			".agents/skills.json": `{"entries":[]}` + strings.Repeat(" ", maxAntigravityRegistryBytes),
		}},
		{"removal path has a control character", map[string]string{"a\x01b/GEMINI.md": "x\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, head := commitTreeFixture(t, tc.files)
			_, err := antigravityReviewRemovalSet(t.Context(), dir, head, "")
			if !errors.Is(err, ErrAntigravityRemovalSet) || !errors.Is(err, ErrInvalidCodexReviewSpec) {
				t.Fatalf("removal set error = %v, want a configuration refusal", err)
			}
			if class := classifyCodexLaunchFailure(err); class != domain.ReviewFailureConfiguration {
				t.Fatalf("refusal classifies as %q, want configuration", class)
			}
		})
	}
}

func TestAntigravityRemovalSetRefusesASymlinkedRegistry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rungitLive(t, dir, "init", "-q")
	writeTreeFixture(t, dir, map[string]string{"real.json": `{"entries":[]}`})
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real.json", filepath.Join(dir, ".agents", "skills.json")); err != nil {
		t.Fatal(err)
	}
	rungitLive(t, dir, "add", "--all")
	rungitLive(t, dir, "commit", "-q", "-m", "fixture")
	head := strings.TrimSpace(rungitLive(t, dir, "rev-parse", "HEAD"))
	if _, err := antigravityReviewRemovalSet(t.Context(), dir, head, ""); !errors.Is(err, ErrAntigravityRemovalSet) {
		t.Fatalf("removal set error = %v, want the symlinked registry refused", err)
	}
}

func TestAntigravityRemovalSetRefusesAnythingButAFullCommit(t *testing.T) {
	t.Parallel()
	dir, head := commitTreeFixture(t, map[string]string{"stats.py": "print(1)\n"})
	tree := strings.TrimSpace(rungitLive(t, dir, "rev-parse", "HEAD^{tree}"))
	for _, name := range []string{"HEAD", head[:12], tree, strings.Repeat("0", 40)} {
		if _, err := antigravityReviewRemovalSet(t.Context(), dir, name, ""); !errors.Is(err, ErrAntigravityRemovalSet) {
			t.Fatalf("removal set for %q = %v, want a refusal", name, err)
		}
	}
}

func TestAntigravityRemovalSetReadFailureIsTransientNotARefusal(t *testing.T) {
	t.Parallel()
	dir, head := commitTreeFixture(t, map[string]string{"stats.py": "print(1)\n"})
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, read := range map[string]func() error{
		"missing checkout": func() error {
			_, err := antigravityReviewRemovalSet(t.Context(), filepath.Join(t.TempDir(), "gone"), head, "")
			return err
		},
		"canceled": func() error {
			_, err := antigravityReviewRemovalSet(canceled, dir, head, "")
			return err
		},
	} {
		err := read()
		if err == nil || errors.Is(err, ErrAntigravityRemovalSet) || removalSetFailureClass(err) != domain.ReviewFailureTransient {
			t.Errorf("%s: error = %v, want a transient read failure, not a refusal", name, err)
		}
	}
	if _, err := antigravityReviewRemovalSet(t.Context(), dir, strings.Repeat("0", 40), ""); removalSetFailureClass(err) != domain.ReviewFailureConfiguration {
		t.Errorf("a commit missing from the checkout = %v, want a configuration refusal", err)
	}
}

func TestAntigravityRegistryPaths(t *testing.T) {
	t.Parallel()
	got, err := antigravityRegistryPaths([]byte(`{"entries":[{"path":"tools/agent-skills"},{"path":"x"}]}`))
	if err != nil || !slices.Equal(got, []string{"tools/agent-skills", "x"}) {
		t.Fatalf("registry paths = %q, %v", got, err)
	}
	tooMany := `{"entries":[` + strings.TrimSuffix(strings.Repeat(`{"path":"x"},`, maxAntigravityRegistryEntries+1), ",") + `]}`
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"unknown top-level key", `{"entries":[],"hooks":[]}`, nil},
		{"unknown entry key", `{"entries":[{"path":"x","name":"y"}]}`, nil},
		{"duplicate key", `{"entries":[{"path":"x","path":"y"}]}`, strictjson.ErrDuplicateName},
		{"absolute path", `{"entries":[{"path":"/etc"}]}`, nil},
		{"parent component", `{"entries":[{"path":"a/../../b"}]}`, nil},
		{"dot", `{"entries":[{"path":"."}]}`, nil},
		{"empty path", `{"entries":[{"path":""}]}`, nil},
		{"missing path", `{"entries":[{}]}`, nil},
		{"unclean path", `{"entries":[{"path":"a//b"}]}`, nil},
		{"git directory", `{"entries":[{"path":".git/hooks"}]}`, nil},
		{"over the entry cap", tooMany, nil},
		{"trailing data", `{"entries":[]} {}`, strictjson.ErrTrailingData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := antigravityRegistryPaths([]byte(tc.body))
			if err == nil {
				t.Fatal("registry accepted")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("registry error = %v, want %v", err, tc.want)
			}
		})
	}
}

func runRemovalObserverScript(t *testing.T, checkout string, removed []string) (string, string) {
	t.Helper()
	scratch := t.TempDir()
	script := "h=\"$(cat " + shellQuote(filepath.Join(checkout, ".git", "HEAD")) + ")\"; " +
		"d=yes; s=none; w=error; r=error; " +
		observerGitScript(checkout, filepath.Join(scratch, "git"), true) +
		"printf '%s\\n%s\\n' \"$s\" \"$w\""
	shell := "sh"
	if dash, err := osexec.LookPath("dash"); err == nil {
		shell = dash
	}
	cmd := osexec.Command(shell, append([]string{"-c", script, "sh"}, removed...)...) //nolint:gosec // fixed shell and test-owned script
	cmd.Env = scrubbedLiveGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("observer git script: %v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("observer git output = %q, want sha and worktree state", out)
	}
	return lines[0], lines[1]
}

func strippedObserverCheckout(t *testing.T) (string, string, []string) {
	t.Helper()
	checkout := initLiveSeedCheckout(t, t.TempDir())
	writeTreeFixture(t, checkout, spikeFixtureTree())
	writeTreeFixture(t, checkout, map[string]string{"docs/AGENTS.md/readme": "x\n", "tab\tname.txt": "tab\n"})
	base := commitLiveSeedCheckout(t, checkout)
	removed, err := antigravityReviewRemovalSet(t.Context(), checkout, base.BaseSHA, "")
	if err != nil {
		t.Fatal(err)
	}
	return checkout, base.BaseSHA, removed
}

func stripCheckout(t *testing.T, checkout string, removed []string) {
	t.Helper()
	for _, p := range removed {
		if err := os.RemoveAll(filepath.Join(checkout, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemovalObserverAcceptsOnlyTheStrippedTree(t *testing.T) {
	t.Parallel()
	checkout, head, removed := strippedObserverCheckout(t)
	if !slices.Contains(removed, "docs/AGENTS.md") {
		t.Fatalf("removal set = %q, want the AGENTS.md directory in it", removed)
	}
	if _, state := runRemovalObserverScript(t, checkout, removed); state != "dirty" {
		t.Fatalf("unstripped tree reported %q, want dirty", state)
	}
	stripCheckout(t, checkout, removed)
	if sha, state := runRemovalObserverScript(t, checkout, removed); sha != head || state != "clean" {
		t.Fatalf("stripped tree = (%q, %q), want (%q, clean)", sha, state, head)
	}
}

func TestRemovalObserverRefusesARemovedPathThatCameBack(t *testing.T) {
	t.Parallel()
	for _, put := range []func(t *testing.T, checkout string){
		func(t *testing.T, checkout string) {
			writeTreeFixture(t, checkout, map[string]string{"sub/GEMINI.md": "rules\n"})
		},
		func(t *testing.T, checkout string) {
			if err := os.Mkdir(filepath.Join(checkout, ".gemini"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		func(t *testing.T, checkout string) {
			if err := os.Symlink("stats.py", filepath.Join(checkout, "GEMINI.md")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		checkout, _, removed := strippedObserverCheckout(t)
		stripCheckout(t, checkout, removed)
		put(t, checkout)
		if _, state := runRemovalObserverScript(t, checkout, removed); state != "dirty" {
			t.Fatalf("tree with a removed path back reported %q, want dirty", state)
		}
	}
}

func TestRemovalObserverRefusesAChangeOutsideTheRemovalSet(t *testing.T) {
	t.Parallel()
	checkout, _, removed := strippedObserverCheckout(t)
	stripCheckout(t, checkout, removed)
	if err := os.Remove(filepath.Join(checkout, "stats.py")); err != nil {
		t.Fatal(err)
	}
	if _, state := runRemovalObserverScript(t, checkout, removed); state != "dirty" {
		t.Fatalf("tree missing a kept file reported %q, want dirty", state)
	}
	checkout, _, removed = strippedObserverCheckout(t)
	stripCheckout(t, checkout, removed)
	writeTreeFixture(t, checkout, map[string]string{"tab\tname.txt": "changed\n"})
	if _, state := runRemovalObserverScript(t, checkout, removed); state != "dirty" {
		t.Fatalf("tree with a changed kept file reported %q, want dirty", state)
	}
}

func seederCommandsDuringPrepare(
	t *testing.T, lifecycle func(*handoffFixture) (*CodexReviewLifecycle, error), removed []string,
) ([][]string, error) {
	t.Helper()
	fx := newHandoffFixture(t)
	seed := fx.seed(t).Seed
	lc, err := lifecycle(fx)
	if err != nil {
		t.Fatal(err)
	}
	const runID = "review-strip"
	var commands [][]string
	fx.rt.onStart = func(id string) error {
		if id == namesFor(runID).Seeder {
			commands = append(commands, slices.Clone(fx.rt.ctrs[id].spec.Command))
		}
		return nil
	}
	_, err = lc.prepareReviewWorkspace(
		t.Context(), &fakeCodexReviewJournal{}, runID, seed.SourceDir, seed.Base, 64, removed,
	)
	return commands, err
}

func TestAntigravityPrepareStripsTheRemovalSetAfterTheBaseIsObserved(t *testing.T) {
	t.Parallel()
	removed := []string{".agent", ".agents", ".gemini", "GEMINI.md", "_agent", "_agents"}
	commands, err := seederCommandsDuringPrepare(t, func(fx *handoffFixture) (*CodexReviewLifecycle, error) {
		return NewAntigravityReviewLifecycle(fx.rt, fx.cfg, nil)
	}, removed)
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 {
		t.Fatalf("seeder role ran %d times, want the seed and then the strip", len(commands))
	}
	if want := reviewWorkspaceStripCommand(newHandoffFixture(t).cfg.WorkspaceTarget, removed); !slices.Equal(commands[1], want) {
		t.Fatalf("strip command = %q, want %q", commands[1], want)
	}
}

func TestPrepareRefusesARemovalSetTheProviderDoesNotStrip(t *testing.T) {
	t.Parallel()
	commands, err := seederCommandsDuringPrepare(t, func(fx *handoffFixture) (*CodexReviewLifecycle, error) {
		return NewCodexReviewLifecycle(fx.rt, fx.cfg, nil)
	}, []string{".agents"})
	if !errors.Is(err, ErrInvalidCodexReviewSpec) || len(commands) != 0 {
		t.Fatalf("codex prepare with a removal set = %v after %d seeder runs, want a refusal before any", err, len(commands))
	}
	commands, err = seederCommandsDuringPrepare(t, func(fx *handoffFixture) (*CodexReviewLifecycle, error) {
		return NewAntigravityReviewLifecycle(fx.rt, fx.cfg, nil)
	}, []string{"GEMINI.md"})
	if !errors.Is(err, ErrInvalidCodexReviewSpec) || len(commands) != 0 {
		t.Fatalf("antigravity prepare without the fixed roots = %v after %d seeder runs, want a refusal", err, len(commands))
	}
}

func TestReviewWorkspaceStripCommandRemovesEachPathUnderTheWorkspace(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	writeTreeFixture(t, workspace, map[string]string{
		".agents/hooks.json": "{}", "sub/GEMINI.md": "x\n", "a b/AGENTS.md": "x\n", "keep.txt": "k\n",
	})
	outside := t.TempDir()
	writeTreeFixture(t, outside, map[string]string{"GEMINI.md": "x\n"})
	command := reviewWorkspaceStripCommand(workspace, []string{".agents", "a b/AGENTS.md", "sub/GEMINI.md"})
	if out, err := osexec.Command(command[0], command[1:]...).CombinedOutput(); err != nil { //nolint:gosec // test-owned command
		t.Fatalf("strip: %v: %s", err, out)
	}
	for _, gone := range []string{".agents", "a b/AGENTS.md", "sub/GEMINI.md"} {
		if _, err := os.Lstat(filepath.Join(workspace, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived the strip: %v", gone, err)
		}
	}
	for _, kept := range []string{filepath.Join(workspace, "keep.txt"), filepath.Join(outside, "GEMINI.md")} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s was removed: %v", kept, err)
		}
	}
}

func TestCodexAndClaudePrepareRunNoStrip(t *testing.T) {
	t.Parallel()
	for _, newLifecycle := range []func(*handoffFixture) (*CodexReviewLifecycle, error){
		func(fx *handoffFixture) (*CodexReviewLifecycle, error) {
			return NewCodexReviewLifecycle(fx.rt, fx.cfg, nil)
		},
		func(fx *handoffFixture) (*CodexReviewLifecycle, error) {
			return NewClaudeReviewLifecycle(fx.rt, fx.cfg, nil)
		},
	} {
		commands, err := seederCommandsDuringPrepare(t, newLifecycle, nil)
		if err != nil || len(commands) != 1 {
			t.Fatalf("prepare = %v with %d seeder runs, want the seed alone", err, len(commands))
		}
	}
}
