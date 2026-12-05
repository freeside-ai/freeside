package daemoncompose

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func writeSweepFixtureFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runSweepGit runs git in dir and returns its trimmed output.
func runSweepGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: fixed test git arguments
	cmd.Env = append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.test",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.test",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestSweepImageScratchRemovesOnlyPrefixedDirectories(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	seedRoot := filepath.Join(base, "seed")
	rebuildRoot := filepath.Join(seedRoot, projectImageRebuildScratchDir)
	upkeepRoot := filepath.Join(seedRoot, imageUpkeepScratchDir)

	rebuildLeftover := filepath.Join(rebuildRoot, projectimage.ScratchDirPrefix+"12345")
	upkeepLeftover := filepath.Join(upkeepRoot, engine.ImageUpkeepScratchPrefix+"67890")
	writeSweepFixtureFile(t, filepath.Join(rebuildLeftover, "nested", "file.txt"))
	writeSweepFixtureFile(t, filepath.Join(upkeepLeftover, "nested", "file.txt"))

	// Unrelated entries, including agent-base scratch in the rebuild root,
	// stay untouched.
	keptPaths := []string{
		filepath.Join(rebuildRoot, "freeside-agent-base-keep", "nested", "file.txt"),
		filepath.Join(rebuildRoot, "unrelated-dir", "file.txt"),
		filepath.Join(rebuildRoot, "unrelated.txt"),
		filepath.Join(upkeepRoot, "unrelated-dir", "file.txt"),
		filepath.Join(upkeepRoot, "unrelated.txt"),
		filepath.Join(rebuildRoot, projectimage.ScratchDirPrefix+"file"),
		filepath.Join(upkeepRoot, engine.ImageUpkeepScratchPrefix+"file"),
	}
	for _, p := range keptPaths {
		writeSweepFixtureFile(t, p)
	}

	rebuildTarget := filepath.Join(base, "rebuild-symlink-target")
	upkeepTarget := filepath.Join(base, "upkeep-symlink-target")
	rebuildTargetFile := filepath.Join(rebuildTarget, "nested", "keep.txt")
	upkeepTargetFile := filepath.Join(upkeepTarget, "nested", "keep.txt")
	writeSweepFixtureFile(t, rebuildTargetFile)
	writeSweepFixtureFile(t, upkeepTargetFile)

	rebuildLink := filepath.Join(rebuildRoot, projectimage.ScratchDirPrefix+"link")
	upkeepLink := filepath.Join(upkeepRoot, engine.ImageUpkeepScratchPrefix+"link")
	if err := os.Symlink(rebuildTarget, rebuildLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(upkeepTarget, upkeepLink); err != nil {
		t.Fatal(err)
	}

	if err := SweepImageScratch(seedRoot, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("SweepImageScratch: %v", err)
	}

	for _, removed := range []string{rebuildLeftover, upkeepLeftover} {
		if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("leftover %s still exists (err=%v)", removed, err)
		}
	}
	for _, root := range []string{rebuildRoot, upkeepRoot} {
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() {
			t.Errorf("scratch root %s not preserved (info=%v err=%v)", root, info, err)
		}
	}
	for _, kept := range keptPaths {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("expected %s to be kept: %v", kept, err)
		}
	}
	for _, targetFile := range []string{rebuildTargetFile, upkeepTargetFile} {
		if _, err := os.Lstat(targetFile); err != nil {
			t.Errorf("expected symlink target %s to be kept: %v", targetFile, err)
		}
	}
	for _, link := range []string{rebuildLink, upkeepLink} {
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("prefixed symlink %s not kept as symlink (info=%v err=%v)", link, info, err)
		}
	}
}

func TestSweepImageScratchLeavesSymlinkedRootsAlone(t *testing.T) {
	t.Parallel()

	t.Run("outside seed root", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		seedRoot := filepath.Join(base, "seed")
		if err := os.MkdirAll(seedRoot, 0o700); err != nil {
			t.Fatal(err)
		}

		rebuildTarget := filepath.Join(base, "outside-rebuild")
		upkeepTarget := filepath.Join(base, "outside-upkeep")
		rebuildChild := filepath.Join(rebuildTarget, projectimage.ScratchDirPrefix+"target", "nested", "file.txt")
		upkeepChild := filepath.Join(upkeepTarget, engine.ImageUpkeepScratchPrefix+"target", "nested", "file.txt")
		writeSweepFixtureFile(t, rebuildChild)
		writeSweepFixtureFile(t, upkeepChild)

		rebuildLink := filepath.Join(seedRoot, projectImageRebuildScratchDir)
		upkeepLink := filepath.Join(seedRoot, imageUpkeepScratchDir)
		if err := os.Symlink(rebuildTarget, rebuildLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(upkeepTarget, upkeepLink); err != nil {
			t.Fatal(err)
		}

		if err := SweepImageScratch(seedRoot, nil); err != nil {
			t.Fatalf("SweepImageScratch: %v", err)
		}
		for _, link := range []string{rebuildLink, upkeepLink} {
			info, err := os.Lstat(link)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("root symlink %s altered (info=%v err=%v)", link, info, err)
			}
		}
		for _, child := range []string{rebuildChild, upkeepChild} {
			if _, err := os.Lstat(child); err != nil {
				t.Errorf("target content %s was removed: %v", child, err)
			}
		}
	})

	t.Run("inside seed root", func(t *testing.T) {
		t.Parallel()
		seedRoot := t.TempDir()
		realDir := filepath.Join(seedRoot, "real-dir")
		child := filepath.Join(realDir, projectimage.ScratchDirPrefix+"inside", "nested", "file.txt")
		writeSweepFixtureFile(t, child)

		rebuildLink := filepath.Join(seedRoot, projectImageRebuildScratchDir)
		if err := os.Symlink("real-dir", rebuildLink); err != nil {
			t.Fatal(err)
		}

		if err := SweepImageScratch(seedRoot, nil); err != nil {
			t.Fatalf("SweepImageScratch: %v", err)
		}
		if _, err := os.Lstat(child); err != nil {
			t.Errorf("intra-seed target content %s was removed: %v", child, err)
		}
	})
}

func TestSweepImageScratchMissingRootsAreNotAnError(t *testing.T) {
	t.Parallel()

	t.Run("missing scratch roots", func(t *testing.T) {
		t.Parallel()
		seedRoot := t.TempDir()

		if err := SweepImageScratch(seedRoot, nil); err != nil {
			t.Fatalf("SweepImageScratch on missing roots: %v", err)
		}
		for _, name := range []string{projectImageRebuildScratchDir, imageUpkeepScratchDir} {
			path := filepath.Join(seedRoot, name)
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("missing root %s was created (err=%v)", path, err)
			}
		}
	})

	t.Run("missing seed root", func(t *testing.T) {
		t.Parallel()
		seedRoot := filepath.Join(t.TempDir(), "missing-seed")

		if err := SweepImageScratch(seedRoot, nil); err != nil {
			t.Fatalf("SweepImageScratch on missing seed root: %v", err)
		}
		if _, err := os.Lstat(seedRoot); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("missing seed root %s was created (err=%v)", seedRoot, err)
		}
	})
}

func TestSweepImageScratchContinuesAfterFailedRemoval(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0500 does not block removal")
	}

	seedRoot := t.TempDir()
	rebuildRoot := filepath.Join(seedRoot, projectImageRebuildScratchDir)
	upkeepRoot := filepath.Join(seedRoot, imageUpkeepScratchDir)

	locked := filepath.Join(rebuildRoot, projectimage.ScratchDirPrefix+"locked")
	lockedNested := filepath.Join(locked, "nested")
	writeSweepFixtureFile(t, filepath.Join(lockedNested, "file.txt"))
	if err := os.Chmod(lockedNested, 0o500); err != nil { //nolint:gosec // G302: read-only directory fixture so removal fails
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedNested, 0o700) }) //nolint:gosec // G302: restore owner-only perms for temp-dir teardown

	removableRebuild := filepath.Join(rebuildRoot, projectimage.ScratchDirPrefix+"removable")
	removableUpkeep := filepath.Join(upkeepRoot, engine.ImageUpkeepScratchPrefix+"removable")
	writeSweepFixtureFile(t, filepath.Join(removableRebuild, "nested", "file.txt"))
	writeSweepFixtureFile(t, filepath.Join(removableUpkeep, "nested", "file.txt"))

	err := SweepImageScratch(seedRoot, nil)
	if err == nil {
		t.Fatal("SweepImageScratch = nil, want error for locked leftover")
	}
	if !strings.Contains(err.Error(), locked) {
		t.Errorf("error %q does not name failed path %s", err, locked)
	}
	if _, statErr := os.Lstat(locked); statErr != nil {
		t.Errorf("locked entry %s unexpectedly missing: %v", locked, statErr)
	}
	for _, gone := range []string{removableRebuild, removableUpkeep} {
		if _, statErr := os.Lstat(gone); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("other leftover %s was not removed after failure (err=%v)", gone, statErr)
		}
	}
}

func TestSweepImageScratchCleansGitSeedCheckout(t *testing.T) {
	t.Parallel()
	seedRoot := t.TempDir()
	runSweepGit(t, seedRoot, "init", "-q")
	writeSweepFixtureFile(t, filepath.Join(seedRoot, "README.md"))
	runSweepGit(t, seedRoot, "add", "README.md")
	runSweepGit(t, seedRoot, "commit", "-q", "-m", "initial")

	if err := ward.CheckCanonicalSeedWorkspaceClean(t.Context(), seedRoot, maxSeedEntries); err != nil {
		t.Fatalf("clean seed checkout refused before planting: %v", err)
	}

	writeSweepFixtureFile(t, filepath.Join(
		seedRoot, projectImageRebuildScratchDir, projectimage.ScratchDirPrefix+"leak", "nested", "file.txt",
	))
	writeSweepFixtureFile(t, filepath.Join(
		seedRoot, imageUpkeepScratchDir, engine.ImageUpkeepScratchPrefix+"leak", "nested", "file.txt",
	))

	if err := ward.CheckCanonicalSeedWorkspaceClean(t.Context(), seedRoot, maxSeedEntries); err == nil {
		t.Fatal("CheckCanonicalSeedWorkspaceClean passed with planted leftovers, want refusal")
	}

	if err := SweepImageScratch(seedRoot, nil); err != nil {
		t.Fatalf("SweepImageScratch: %v", err)
	}
	if err := ward.CheckCanonicalSeedWorkspaceClean(t.Context(), seedRoot, maxSeedEntries); err != nil {
		t.Fatalf("CheckCanonicalSeedWorkspaceClean refused seed checkout after sweep: %v", err)
	}
}

func TestSweepImageScratchLogsRemovalsAtInfoAndKeptNonDirectoriesAtWarn(t *testing.T) {
	t.Parallel()
	seedRoot := filepath.Join(t.TempDir(), "seed")
	writeSweepFixtureFile(t, filepath.Join(seedRoot, projectImageRebuildScratchDir))
	upkeepRoot := filepath.Join(seedRoot, imageUpkeepScratchDir)
	writeSweepFixtureFile(t, filepath.Join(upkeepRoot, engine.ImageUpkeepScratchPrefix+"gone", "file.txt"))
	writeSweepFixtureFile(t, filepath.Join(upkeepRoot, engine.ImageUpkeepScratchPrefix+"file"))
	var logs bytes.Buffer
	if err := SweepImageScratch(seedRoot, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatalf("SweepImageScratch: %v", err)
	}
	levels := map[string]string{}
	for line := range strings.Lines(logs.String()) {
		for _, msg := range []string{
			"removed leftover image scratch", "kept non-directory image scratch root", "kept non-directory image scratch entry",
		} {
			if strings.Contains(line, `msg="`+msg+`"`) {
				level, _, _ := strings.Cut(strings.SplitN(line, "level=", 2)[1], " ")
				levels[msg] = level
			}
		}
	}
	for msg, want := range map[string]string{
		"removed leftover image scratch":         "INFO",
		"kept non-directory image scratch root":  "WARN",
		"kept non-directory image scratch entry": "WARN",
	} {
		if levels[msg] != want {
			t.Errorf("%q logged at %q, want %s\n%s", msg, levels[msg], want, logs.String())
		}
	}
}
