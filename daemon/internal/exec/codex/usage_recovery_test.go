package codex

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const leftoverToken = "synthetic-access-token"

func seedLeftoverUsageDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(dir, "home", "auth.json")
	if err := os.WriteFile(snapshot, []byte(leftoverToken), 0o400); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func privateUsageParent(t *testing.T) string {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "codex-usage")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	return parent
}

func TestUsageRecoveryKeepsWhatItCannotProve(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		seed  func(t *testing.T, entry string) (snapshot string)
		quiet bool
	}{
		"unprefixed directory": {quiet: true, seed: func(t *testing.T, entry string) string {
			return seedLeftoverUsageDir(t, filepath.Join(filepath.Dir(entry), "other"))
		}},
		"symlink to an outside directory": {seed: func(t *testing.T, entry string) string {
			outside := filepath.Join(t.TempDir(), "outside")
			snapshot := seedLeftoverUsageDir(t, outside)
			if err := os.Chmod(outside, 0o700); err != nil { //nolint:gosec // G302: a private directory
				t.Fatal(err)
			}
			if err := os.Symlink(outside, entry); err != nil {
				t.Fatal(err)
			}
			return snapshot
		}},
		"regular file": {seed: func(t *testing.T, entry string) string {
			if err := os.WriteFile(entry, []byte(leftoverToken), 0o600); err != nil {
				t.Fatal(err)
			}
			return entry
		}},
		"group-readable directory": {seed: func(t *testing.T, entry string) string {
			snapshot := seedLeftoverUsageDir(t, entry)
			if err := os.Chmod(entry, 0o750); err != nil { //nolint:gosec // G302: the refused mode
				t.Fatal(err)
			}
			return snapshot
		}},
		"directory a live read holds": {seed: func(t *testing.T, entry string) string {
			snapshot := seedLeftoverUsageDir(t, entry)
			held, err := os.Open(entry) //nolint:gosec // G304: the test's own directory
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = held.Close() })
			if err := lockUsageDir(held); err != nil {
				t.Fatal(err)
			}
			return snapshot
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry := filepath.Join(privateUsageParent(t), usageDirPrefix+"left")
			snapshot := tc.seed(t, entry)
			var logged bytes.Buffer
			if err := RecoverUsageSnapshots(filepath.Dir(entry), slog.New(slog.NewTextHandler(&logged, nil))); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(snapshot); err != nil {
				t.Errorf("recovery removed the snapshot: %v", err)
			}
			if _, err := os.Lstat(entry); err != nil && !tc.quiet {
				t.Errorf("recovery removed the entry: %v", err)
			}
			if strings.Contains(logged.String(), entry) == tc.quiet || strings.Contains(logged.String(), leftoverToken) {
				t.Errorf("log = %q, want the kept path %t and no contents", logged.String(), !tc.quiet)
			}
		})
	}
}

func TestUsageRecoveryKeepsAnEntryReplacedAfterItsCheck(t *testing.T) {
	t.Parallel()
	path := privateUsageParent(t)
	sibling := seedLeftoverUsageDir(t, filepath.Join(path, "sibling"))
	seedLeftoverUsageDir(t, filepath.Join(path, usageDirPrefix+"left"))
	parent, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	name := usageDirPrefix + "left"
	checked, err := parent.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	root, err := openPrivateUsageDir(checked, func() (*os.Root, error) {
		if err := parent.Rename(name, "moved"); err != nil {
			return nil, err
		}
		if err := parent.Symlink("sibling", name); err != nil {
			return nil, err
		}
		return parent.OpenRoot(name)
	})
	if root != nil || !errors.Is(err, errUsageDirReplaced) {
		t.Fatalf("open after the swap = %v, %v, want errUsageDirReplaced", root, err)
	}
	if err := removeEmptyUsageDir(parent, name, checked); !errors.Is(err, errUsageDirReplaced) {
		t.Fatalf("removal after the swap = %v, want errUsageDirReplaced", err)
	}
	if _, err := parent.Lstat(name); err != nil {
		t.Fatalf("the substitute was removed: %v", err)
	}
	if _, err := os.Lstat(sibling); err != nil {
		t.Fatal(err)
	}
}

type foreignOwned struct{ fs.FileInfo }

func (foreignOwned) Sys() any { return &syscall.Stat_t{Uid: uint32(os.Geteuid()) + 1} } //nolint:gosec // G115: a small user ID

func TestUsageDirRefusesAnotherOwner(t *testing.T) {
	t.Parallel()
	info, err := os.Lstat(privateUsageParent(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = openPrivateUsageDir(foreignOwned{info}, func() (*os.Root, error) {
		t.Error("opened a directory another user owns")
		return nil, errUsageDirNotPrivate
	})
	if !errors.Is(err, errUsageDirNotPrivate) {
		t.Fatalf("open = %v, want errUsageDirNotPrivate", err)
	}
}

func TestUsageParentRefusals(t *testing.T) {
	t.Parallel()
	target := privateUsageParent(t)
	snapshot := seedLeftoverUsageDir(t, filepath.Join(target, usageDirPrefix+"left"))
	link := filepath.Join(t.TempDir(), "codex-usage")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	shared := privateUsageParent(t)
	sharedSnapshot := seedLeftoverUsageDir(t, filepath.Join(shared, usageDirPrefix+"left"))
	if err := os.Chmod(shared, 0o750); err != nil { //nolint:gosec // G302: the refused mode
		t.Fatal(err)
	}
	for name, parent := range map[string]string{
		"unset": "", "relative": "codex-usage", "symlink": link, "open to the group": shared,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if prepareUsageParent(parent) == nil {
				t.Error("a read may stage under a refused parent")
			}
			if RecoverUsageSnapshots(parent, slog.New(slog.DiscardHandler)) == nil {
				t.Error("recovery accepted a refused parent")
			}
			for _, kept := range []string{snapshot, sharedSnapshot} {
				if _, err := os.Lstat(kept); err != nil {
					t.Errorf("recovery removed a snapshot under a refused parent: %v", err)
				}
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "codex-usage")
	if err := RecoverUsageSnapshots(missing, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("recovery with no parent directory: %v", err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("recovery created the parent directory: %v", err)
	}
}

func TestUsageRecoveryStaysInsideTheLeftover(t *testing.T) {
	t.Parallel()
	parent := privateUsageParent(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(parent, usageDirPrefix+"left")
	seedLeftoverUsageDir(t, left)
	locked := filepath.Join(left, "home", "cache")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(locked, "link")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{locked, filepath.Dir(locked)} {
		if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // G302: a directory the CLI left read-only
			t.Fatal(err)
		}
	}
	if err := RecoverUsageSnapshots(parent, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("left after recovery = %v, %v, want nothing", entries, err)
	}
	if body, err := os.ReadFile(outside); err != nil || string(body) != "kept" { //nolint:gosec // G304: the test's own file
		t.Fatalf("outside file = %q, %v", body, err)
	}
}
