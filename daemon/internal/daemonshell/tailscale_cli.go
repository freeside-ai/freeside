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

var tailscaleCLIPaths = []string{
	"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
	"/usr/local/bin/tailscale",
}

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

func rootOnlyWritableMode(uid uint32, mode fs.FileMode) error {
	if uid != 0 {
		return fmt.Errorf("is owned by uid %d, not root", uid)
	}
	if mode.Perm()&0o022 != 0 {
		return fmt.Errorf("is writable by group or others (mode %v)", mode.Perm())
	}
	return nil
}
