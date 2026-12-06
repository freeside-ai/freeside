package macverify

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

//go:embed slot-run.sh
var helperScript []byte

//go:embed profile.sb
var defaultSandboxProfile []byte

const helperRefused = 120

const commandPath = "/usr/bin:/bin:/usr/sbin:/sbin"

var ErrHelperUntrusted = errors.New("macverify: installed slot-run helper is not trusted")

func HelperScript() []byte { return slices.Clone(helperScript) }

func DefaultSandboxProfile() []byte { return slices.Clone(defaultSandboxProfile) }

func helperPath(executorRoot string) string {
	return filepath.Join(executorRoot, "bin", "slot-run")
}

func checkInstalledHelper(path string, owner uint32) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHelperUntrusted, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrHelperUntrusted, path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != owner {
		return fmt.Errorf("%w: %s is not owned by uid %d", ErrHelperUntrusted, path, owner)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s is writable by group or others (%v)", ErrHelperUntrusted, path, info.Mode().Perm())
	}
	installed, err := os.ReadFile(path) //nolint:gosec // G304: the configured executor's own helper
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHelperUntrusted, err)
	}
	if !bytes.Equal(installed, helperScript) {
		return fmt.Errorf("%w: %s differs from the helper this daemon embeds", ErrHelperUntrusted, path)
	}
	return nil
}
