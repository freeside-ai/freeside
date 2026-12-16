package cordon

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestDiscoverPinsFindsOnlyAnExecutableBuildInsideItsInstallRoot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		target      func(home string) string
		mode        os.FileMode
		vendorCheck bool
		swapDir     bool
		want        string
	}{
		"a build in the versions directory": {
			target: func(home string) string { return filepath.Join(home, ".local", "share", "claude", "versions", "2.1.3") },
			mode:   0o700,
		},
		"an invalid launch path directory": {
			target: func(home string) string {
				return filepath.Join(home, ".local", "share", "claude", "versions", "release:2", "claude")
			},
			mode: 0o700, want: "PATH entry",
		},
		"a build outside the install root": {
			target: func(home string) string { return filepath.Join(home, "Downloads", "claude") },
			mode:   0o700, want: "outside the agent CLI's install root",
		},
		"a build that isn't executable": {
			target: func(home string) string { return filepath.Join(home, ".local", "share", "claude", "versions", "2.1.3") },
			mode:   0o600, want: "not an executable file",
		},
		"a build without its vendor's signature": {
			target:      func(home string) string { return filepath.Join(home, ".local", "share", "claude", "versions", "2.1.3") },
			mode:        0o700,
			vendorCheck: true,
			want:        "does not carry its vendor's signature",
		},
		"a build whose directory is swapped while its signature is checked": {
			target: func(home string) string {
				return filepath.Join(home, ".local", "share", "claude", "versions", "2.1.3", "claude")
			},
			mode:    0o700,
			swapDir: true,
			want:    "changed while it was read",
		},
		"a link to nothing": {
			target: func(home string) string { return filepath.Join(home, ".local", "share", "claude", "versions", "2.1.3") },
			want:   "find the build",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			source := ClaudePinSource(home)
			source.WatchTop = home
			var checked []string
			if !tc.vendorCheck {
				source.Signed = func(path string) error {
					checked = append(checked, path)
					return nil
				}
			}
			target := tc.target(home)
			if tc.swapDir {
				source.Signed = swapDirectoryDuringCheck(t, filepath.Dir(target))
			}
			for _, dir := range []string{source.Root, filepath.Dir(source.Link), filepath.Dir(target)} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mode != 0 {
				if err := os.WriteFile(target, []byte("the agent CLI"), tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, source.Link); err != nil {
				t.Fatal(err)
			}
			discovery, err := DiscoverPins(source, nil)
			pins := discovery.Pins
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("DiscoverPins = %+v, %v; want an error naming %q", pins, err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			digest, err := fileSHA256(target)
			if err != nil {
				t.Fatal(err)
			}
			if pins != (Pins{AgentCLI: target, AgentCLISHA256: digest}) || len(checked) != 1 || checked[0] != target {
				t.Fatalf("DiscoverPins = %+v after signature checks of %v, want the build %s, checked once, and its digest",
					pins, checked, target)
			}
		})
	}
}

func TestDiscoverPinsRejectsARetargetedVendorLink(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := ClaudePinSource(home)
	source.WatchTop = home
	for _, dir := range []string{source.Root, filepath.Dir(source.Link)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, version := range []string{"old", "new"} {
		execfixture.Write(t, filepath.Join(source.Root, version), []byte(version), 0o700)
	}
	if err := os.Symlink(filepath.Join(source.Root, "old"), source.Link); err != nil {
		t.Fatal(err)
	}
	source.Signed = func(string) error { return nil }
	second := source
	second.Link = filepath.Join(source.Root, "new")
	second.Signed = func(string) error {
		if err := os.Rename(source.Link, source.Link+".old"); err != nil {
			t.Fatal(err)
		}
		return os.Symlink(filepath.Join(source.Root, "new"), source.Link)
	}
	if _, err := DiscoverPins(source, &second); err == nil || !strings.Contains(err.Error(), "changed while the build was checked") {
		t.Fatalf("discovery after vendor link moved = %v", err)
	}
}

func TestPinDiscoveryRequiresExecuteAccessForThisAccount(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "claude")
	execfixture.Write(t, path, []byte("build"), 0o641)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = signedFileSHA256(path, info, func(string) error { return nil })
	if os.Geteuid() != 0 && (err == nil || !strings.Contains(err.Error(), "not an executable file")) {
		t.Fatalf("discovery with execute permission only for others = %v", err)
	}
}

func TestPinChecksRefuseNamedPipesWithoutWaitingForAWriter(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cli")
	if err := syscall.Mkfifo(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fileSHA256(path); err == nil {
		t.Fatal("hashed a named pipe as a pinned build")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signedFileSHA256(path, info, func(string) error {
		t.Fatal("attempted signature verification on a named pipe")
		return nil
	}); err == nil {
		t.Fatal("accepted a named pipe as an installed build")
	}
}

func swapDirectoryDuringCheck(t *testing.T, dir string) func(string) error {
	t.Helper()
	return func(string) error {
		aside := dir + ".held"
		if err := os.Rename(dir, aside); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("a signed build"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, dir); err != nil {
			t.Fatal(err)
		}
		return nil
	}
}
