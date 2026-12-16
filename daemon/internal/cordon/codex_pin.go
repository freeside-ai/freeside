package cordon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

func retainedCodexPath(state, digest string) string {
	return filepath.Join(state, "cordon-tools", digest, "codex")
}

func (c Config) checkCodexPin() error {
	digest, err := fileSHA256(c.CodexCLI)
	if err == nil && digest == c.CodexCLISHA256 {
		if c.codexSource != "" {
			return ensureCodexExecutable(c.CodexCLI)
		}
		return nil
	}
	if err == nil {
		err = fmt.Errorf("%s is %s, not the pinned %s", c.CodexCLI, digest, c.CodexCLISHA256)
	}
	if c.codexSource == "" {
		return err
	}
	sourceErr := c.retainCodex(c.codexSource)
	if sourceErr == nil {
		return nil
	}
	if path, lookupErr := exec.LookPath("codex"); lookupErr == nil && path != c.codexSource {
		fallbackErr := c.retainCodex(path)
		if fallbackErr == nil {
			return nil
		}
		sourceErr = errors.Join(sourceErr, fallbackErr)
	}
	return fmt.Errorf("restore Codex matching %s at %s or update the cordon path and pin together: %w",
		c.CodexCLISHA256, c.codexSource, errors.Join(err, sourceErr))
}

func (c Config) retainCodex(source string) (err error) {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not a regular executable", source)
	}
	in, err := os.Open(source) //nolint:gosec // G304: only bytes matching the configured digest can be installed
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	dir := filepath.Dir(c.CodexCLI)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	out, err := atomicfile.Create(dir, ".codex-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Abort()) }()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, hash), in); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != c.CodexCLISHA256 {
		return fmt.Errorf("%s does not match the approved Codex digest", source)
	}
	if err := out.Chmod(0o500); err != nil {
		return err
	}
	return out.Commit(c.CodexCLI)
}

func ensureCodexExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() == 0o500 {
		return err
	}
	return os.Chmod(path, 0o500) //nolint:gosec // G302: the owner must execute the verified copy
}
