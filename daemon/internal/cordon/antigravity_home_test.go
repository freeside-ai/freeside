package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stageHome(t *testing.T, state string) AntigravityHome {
	t.Helper()
	home := NewAntigravityHome()
	for name, body := range map[string]string{
		antigravityTokenFile: homeMarker, antigravitySettingsFile: `{"theme":"dark"}`,
		antigravityInstallation: "id\n", antigravityProjectCache: "project\n",
		"config/projects/default-cli-project.json": "{}\n",
	} {
		path := filepath.Join(home.dir(state), name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestARunsHomeLinksTheSignInAndCopiesOnlyItsSetup(t *testing.T) {
	t.Parallel()
	state, run := t.TempDir(), filepath.Join(t.TempDir(), "run")
	home := stageHome(t, state)
	if err := os.WriteFile(filepath.Join(home.dir(state), "antigravity-cli", "history.jsonl"), []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stageAntigravityHome(home.dir(state), run); err != nil {
		t.Fatal(err)
	}
	gemini := filepath.Join(run, ".gemini")
	target, err := os.Readlink(filepath.Join(gemini, antigravityTokenFile))
	if err != nil || target != filepath.Join(home.dir(state), antigravityTokenFile) {
		t.Fatalf("the run's sign-in = %q, %v; want a link to the home's", target, err)
	}
	for _, name := range []string{antigravitySettingsFile, antigravityInstallation, antigravityProjectCache, "config/projects/default-cli-project.json"} {
		if !exists(t, filepath.Join(gemini, name)) {
			t.Errorf("the run's home lacks %s", name)
		}
	}
	if exists(t, filepath.Join(gemini, "antigravity-cli", "history.jsonl")) {
		t.Error("the run's home carries another session's history")
	}
}

func TestARunRefusesAHomeItCannotTrust(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(home string) error
		want   error
	}{
		"no sign-in":         {func(home string) error { return os.Remove(filepath.Join(home, antigravityTokenFile)) }, ErrAntigravitySignedOut},
		"not set up":         {func(home string) error { return os.Remove(filepath.Join(home, antigravityProjectCache)) }, ErrAntigravityHomeNotSetUp},
		"open to others":     {func(home string) error { return os.Chmod(home, 0o755) }, ErrAntigravityHome}, //nolint:gosec // G302: the fixture is the loose mode the check refuses
		"credit spending on": {settingsSay(`{"useG1Credits":true}`), ErrAntigravityCreditsOn},
		"a trusted folder":   {settingsSay(`{"trustedWorkspaces":["/"]}`), ErrAntigravityTrustedWorkspace},
		"linked settings": {func(home string) error {
			path := filepath.Join(home, antigravitySettingsFile)
			return errors.Join(os.Remove(path), os.Symlink(filepath.Join(home, antigravityInstallation), path))
		}, ErrAntigravityHome},
		"a linked sign-in": {func(home string) error {
			path := filepath.Join(home, antigravityTokenFile)
			return errors.Join(os.Rename(path, path+".moved"), os.Symlink(path+".moved", path))
		}, ErrAntigravityHome},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			home := stageHome(t, state).dir(state)
			if err := tc.change(home); err != nil {
				t.Fatal(err)
			}
			if err := stageAntigravityHome(home, filepath.Join(state, "run")); !errors.Is(err, tc.want) {
				t.Fatalf("staging = %v, want %v", err, tc.want)
			}
		})
	}
}

func settingsSay(body string) func(home string) error {
	return func(home string) error {
		return os.WriteFile(filepath.Join(home, antigravitySettingsFile), []byte(body), 0o600)
	}
}

func TestALocatorNamesOnlyACordonedHome(t *testing.T) {
	t.Parallel()
	home := NewAntigravityHome()
	if got, err := ParseAntigravityHome(home.Locator()); err != nil || got != home {
		t.Fatalf("parse %q = %v, %v", home.Locator(), got, err)
	}
	for _, locator := range []string{"", "freeside-agy-home", home.name, "cordon/", "cordon/../x", home.Locator() + "/..", "cordon/agy-" + strings.Repeat("A", 26)} {
		if _, err := ParseAntigravityHome(locator); !errors.Is(err, ErrAntigravityHome) {
			t.Errorf("parse %q = %v, want a refusal", locator, err)
		}
	}
}

func writeCheckout(t *testing.T, files map[string]string) string {
	t.Helper()
	checkout := t.TempDir()
	for name, body := range files {
		path := filepath.Join(checkout, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return checkout
}

func TestACheckoutLosesEveryFileThatCouldGovernTheReview(t *testing.T) {
	t.Parallel()
	removed := []string{
		".gemini/settings.json", ".Agents/skills.json", "tools/agent-skills/SKILL.md", "_agent/hooks.json",
		"GEMINI.md", "docs/Agents.MD", "deep/er/gemini.md",
	}
	kept := []string{"main.go", "docs/GEMINI.md.txt", "sub/.agents-notes", ".git/HEAD", ".git/info/AGENTS.md", "CLAUDE.md"}
	files := map[string]string{}
	for _, name := range append(append([]string{}, removed...), kept...) {
		files[name] = "x"
	}
	files[".Agents/skills.json"] = `{"entries":[{"path":"tools/agent-skills"}]}`
	checkout := writeCheckout(t, files)
	if err := removeRepositoryConfiguration(checkout); err != nil {
		t.Fatal(err)
	}
	for _, name := range removed {
		if exists(t, filepath.Join(checkout, name)) {
			t.Errorf("%s still governs the review", name)
		}
	}
	for _, name := range kept {
		if !exists(t, filepath.Join(checkout, name)) {
			t.Errorf("%s is gone, though it governs nothing", name)
		}
	}
}

func TestACheckoutLinkIsRemovedWithoutFollowingIt(t *testing.T) {
	t.Parallel()
	outside := writeCheckout(t, map[string]string{"skills.json": `{"entries":[]}`, "keep": "x"})
	checkout := t.TempDir()
	for _, name := range []string{".gemini", ".agents", "GEMINI.md"} {
		if err := os.Symlink(outside, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeRepositoryConfiguration(checkout); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(checkout); err != nil || len(left) != 0 {
		t.Fatalf("the checkout holds %v, %v; want every link gone", left, err)
	}
	if !exists(t, filepath.Join(outside, "keep")) {
		t.Fatal("removing a link deleted what it pointed at")
	}
}

func TestACheckoutWithAnUnreadableRegistryIsRefused(t *testing.T) {
	t.Parallel()
	tooMany := `{"entries":[` + strings.TrimSuffix(strings.Repeat(`{"path":"x"},`, maxAntigravityRegistryEntries+1), ",") + `]}`
	for name, body := range map[string]string{
		"unknown key": `{"entries":[],"hooks":[]}`, "duplicate key": `{"entries":[{"path":"x","path":"y"}]}`,
		"absolute path": `{"entries":[{"path":"/etc"}]}`, "parent path": `{"entries":[{"path":"a/../../b"}]}`,
		"whole checkout": `{"entries":[{"path":"."}]}`, "no path": `{"entries":[{}]}`,
		"git directory": `{"entries":[{"path":".GIT/hooks"}]}`, "over the cap": tooMany, "trailing data": `{"entries":[]} {}`,
	} {
		checkout := writeCheckout(t, map[string]string{".agents/plugins.json": body})
		if err := removeRepositoryConfiguration(checkout); !errors.Is(err, ErrAntigravityCheckout) {
			t.Errorf("%s = %v, want a refusal", name, err)
		}
	}
}
