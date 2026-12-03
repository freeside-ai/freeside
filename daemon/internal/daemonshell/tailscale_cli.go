package daemonshell

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// tailscaleCLIPaths are the only places the daemon looks for the Tailscale
// CLI, which it runs only when tailscaled's socket gives no answer, as with
// the Tailscale app. In order: the app's bundle (App Store or standalone),
// then the CLI that Tailscale's own installer links into /usr/local/bin. Both
// are installed by root. Homebrew's /opt/homebrew/bin/tailscale is
// deliberately absent, as is any PATH lookup: a cordoned run on the daemon's
// host runs as the owner's account and can replace a file there, and the
// daemon would then start the replacement unconfined. A Homebrew tailscaled
// answers on the socket instead
// (devlog/2026-12-03-1212-daemon-tailscale-cli.md).
var tailscaleCLIPaths = []string{
	"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
	"/usr/local/bin/tailscale",
}

// chooseTailscaleCLI is the gate on which Tailscale CLI the daemon starts.
// It returns the link-free path of the first candidate whose file, after
// following links, is a regular executable owned by root whose mode lets only
// root write it, and whose link's directory and file's directory are owned by
// root with the same mode rule. It reads owner and mode bits, not ACLs, and
// checks no other ancestor directory. Callers start the returned path, never
// the candidate, so a link swapped after the check isn't followed. When no
// candidate passes, the error names each candidate with its refusal. It never
// consults PATH.
func chooseTailscaleCLI(candidates []string) (string, error) {
	refusals := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		resolved, err := rootOnlyExecutable(candidate)
		if err == nil {
			return resolved, nil
		}
		refusals = append(refusals, fmt.Sprintf("%s: %v", candidate, err))
	}
	return "", fmt.Errorf("no root-owned Tailscale CLI to run (%s); the App Store and Tailscale's "+
		"package install the Tailscale app as root", strings.Join(refusals, "; "))
}

func rootOnlyExecutable(candidate string) (string, error) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("not installed")
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", resolved)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not executable", resolved)
	}
	if err := rootOnlyWritable(info); err != nil {
		return "", fmt.Errorf("%s %w", resolved, err)
	}
	for _, dir := range []string{filepath.Dir(candidate), filepath.Dir(resolved)} {
		dirInfo, err := os.Stat(dir)
		if err != nil {
			return "", err
		}
		if !dirInfo.IsDir() {
			return "", fmt.Errorf("%s is not a directory", dir)
		}
		if err := rootOnlyWritable(dirInfo); err != nil {
			return "", fmt.Errorf("directory %s %w", dir, err)
		}
	}
	return resolved, nil
}

func rootOnlyWritable(info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("has no owner to check")
	}
	return rootOnlyWritableMode(stat.Uid, info.Mode())
}

// rootOnlyWritableMode is the ownership and mode half of rootOnlyWritable,
// apart so a test can reach the group- and other-writable cases, which a
// non-root test can't create on a root-owned file.
func rootOnlyWritableMode(uid uint32, mode fs.FileMode) error {
	if uid != 0 {
		return fmt.Errorf("is owned by uid %d, not root", uid)
	}
	if mode.Perm()&0o022 != 0 {
		return fmt.Errorf("is writable by group or others (mode %v)", mode.Perm())
	}
	return nil
}
