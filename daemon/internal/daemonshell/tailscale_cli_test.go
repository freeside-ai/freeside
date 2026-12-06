package daemonshell

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

// A cordoned run on the daemon's host can write a directory on the
// LaunchAgent's old PATH, so a tailscale it plants there must never run. The
// CLI branch is called directly too, since on a host whose tailscaled socket
// answers, ReadTailscaleIPs never reaches it. Not parallel: it sets PATH for
// the whole process.
func TestReadTailscaleIPsNeverRunsATailscaleOnPATH(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "decoy-ran")
	execfixture.Write(t, filepath.Join(dir, "tailscale"),
		[]byte("#!/bin/sh\n: > '"+marker+"'\necho 100.64.0.7\n"), 0o700)
	t.Setenv("PATH", dir)

	_, _ = ReadTailscaleIPs()
	_, _ = readTailscaleCLIIPs()

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("ReadTailscaleIPs ran the tailscale on PATH (marker stat: %v)", err)
	}
}

// rootOwnedExecutable is a root-owned, root-only-writable executable in a
// root-owned, root-only-writable directory on both macOS and Linux.
const rootOwnedExecutable = "/usr/bin/true"

func TestChooseTailscaleCLI(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("a root test owns its temp files, so they can't stand in for a run's plant")
	}
	resolvedTrue, err := filepath.EvalSymlinks(rootOwnedExecutable)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	userOwned := filepath.Join(dir, "user-owned")
	execfixture.Write(t, userOwned, []byte("#!/bin/sh\n"), 0o700)
	// The refusal names the resolved file; macOS's temp directory is under
	// /var, a link to /private/var.
	resolvedUserOwned, err := filepath.EvalSymlinks(userOwned)
	if err != nil {
		t.Fatal(err)
	}
	// Homebrew's shape: a link the run account can replace, to a root file.
	linkInUserDir := filepath.Join(dir, "tailscale")
	if err := os.Symlink(rootOwnedExecutable, linkInUserDir); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		candidates []string
		want       string
		refusals   []string
	}{
		{name: "root-owned executable", candidates: []string{rootOwnedExecutable}, want: resolvedTrue},
		{
			name:       "refused candidate skipped for a later one",
			candidates: []string{missing, userOwned, linkInUserDir, rootOwnedExecutable}, want: resolvedTrue,
		},
		{
			name: "missing", candidates: []string{missing},
			refusals: []string{missing + ": not installed"},
		},
		{
			name: "owned by the test user", candidates: []string{userOwned},
			refusals: []string{userOwned + ": " + resolvedUserOwned + " is owned by uid"},
		},
		{
			name: "link in a directory the run account owns", candidates: []string{linkInUserDir},
			refusals: []string{linkInUserDir + ": directory " + dir + " is owned by uid"},
		},
		{
			name: "all refused", candidates: []string{missing, userOwned, linkInUserDir},
			refusals: []string{missing + ": not installed", userOwned + ": ", linkInUserDir + ": directory"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := chooseTailscaleCLI(tt.candidates)
			if tt.refusals == nil {
				if err != nil || got != tt.want {
					t.Fatalf("chooseTailscaleCLI = %q, %v; want %q", got, err, tt.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("chooseTailscaleCLI = %q; want a refusal", got)
			}
			for _, refusal := range append(tt.refusals, "install the Tailscale app as root") {
				if !strings.Contains(err.Error(), refusal) {
					t.Errorf("error %q does not contain %q", err, refusal)
				}
			}
		})
	}
}

func TestRootOnlyWritableMode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		uid  uint32
		mode fs.FileMode
		ok   bool
	}{
		{name: "root, owner-writable", uid: 0, mode: 0o755, ok: true},
		{name: "root directory, owner-writable", uid: 0, mode: fs.ModeDir | 0o755, ok: true},
		{name: "group-writable", uid: 0, mode: 0o775},
		{name: "other-writable", uid: 0, mode: 0o757},
		{name: "other-writable sticky directory", uid: 0, mode: fs.ModeDir | fs.ModeSticky | 0o777},
		{name: "not root", uid: 501, mode: 0o755},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := rootOnlyWritableMode(tt.uid, tt.mode); (err == nil) != tt.ok {
				t.Fatalf("rootOnlyWritableMode(%d, %v) = %v; want ok=%v", tt.uid, tt.mode, err, tt.ok)
			}
		})
	}
}

func TestTailscaleCLIPathsAreOnlyTheRootInstalledAppAndInstallerLink(t *testing.T) {
	t.Parallel()
	want := []string{"/Applications/Tailscale.app/Contents/MacOS/Tailscale", "/usr/local/bin/tailscale"}
	if !slices.Equal(tailscaleCLIPaths, want) {
		t.Fatalf("tailscaleCLIPaths = %q; want %q", tailscaleCLIPaths, want)
	}
}

func TestChooseTailscaleCLIReturnsTheResolvedFileNotTheLink(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir("/usr/bin")
	if err != nil {
		t.Skipf("no /usr/bin: %v", err)
	}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join("/usr/bin", entry.Name())
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil || resolved == link {
			continue
		}
		got, err := chooseTailscaleCLI([]string{link})
		if err != nil {
			continue
		}
		if got != resolved {
			t.Fatalf("chooseTailscaleCLI(%q) = %q; want the resolved file %q", link, got, resolved)
		}
		return
	}
	t.Skip("no root-owned link to a root-owned executable in /usr/bin")
}

func TestChooseTailscaleCLIRefusesANonRegularOrNonExecutableFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(dir, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for candidate, refusal := range map[string]string{
		notExecutable: "is not executable",
		directory:     "is not a regular file",
	} {
		if _, err := chooseTailscaleCLI([]string{candidate}); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("chooseTailscaleCLI(%q) = %v; want a refusal containing %q", candidate, err, refusal)
		}
	}
}
