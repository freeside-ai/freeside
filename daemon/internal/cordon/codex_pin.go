package cordon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func retainedCodexPath(state, digest string) string {
	return retainedToolPath(state, digest, "codex")
}

func RetainedCodexCLI(stateDir, path, digest string) string {
	if retained := retainedCodexPath(stateDir, digest); checkRetained(retained, digest) == nil {
		return retained
	}
	return path
}

func (c Config) checkCodexPin() error {
	if c.codexSource == "" {
		digest, err := hashFile(c.CodexCLI, maxCLISize)
		if err == nil && digest != c.CodexCLISHA256 {
			err = fmt.Errorf("%s is %s, not the pinned %s", c.CodexCLI, digest, c.CodexCLISHA256)
		}
		return err
	}
	err := keepRetained(
		func() error { return checkRetained(c.CodexCLI, c.CodexCLISHA256) },
		c.codexSources,
		func(source string) error { return retain(source, c.CodexCLI, c.CodexCLISHA256) },
	)
	if err != nil {
		return fmt.Errorf("restore Codex matching %s at %s or update the cordon path and pin together: %w",
			c.CodexCLISHA256, c.codexSource, err)
	}
	return nil
}

func (c Config) codexSources() []string {
	sources := []string{c.codexSource}
	if path, err := exec.LookPath("codex"); err == nil && path != c.codexSource {
		sources = append(sources, path)
	}
	return sources
}

func CheckCodexCLI(stateDir, path, digest string) error {
	if !sha256Hex.MatchString(digest) {
		return errors.New("the pinned Codex CLI digest isn't 64 lowercase hex digits")
	}
	if checkRetained(retainedCodexPath(stateDir, digest), digest) == nil {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", path)
	}
	got, err := hashFile(path, maxCLISize)
	if err == nil && got != digest {
		err = fmt.Errorf("%s is %s, not the pinned %s", path, got, digest)
	}
	return err
}

func (d PinDiscovery) RetainCodex(stateDir string) error {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return err
	}
	source, digest := d.Pins.CodexCLI, d.Pins.CodexCLISHA256
	if source == "" || !sha256Hex.MatchString(digest) {
		return errors.New("retain Codex: the discovery verified no Codex build")
	}
	target := retainedCodexPath(state, digest)
	if checkRetained(target, digest) == nil {
		return nil
	}
	dir := filepath.Dir(target)
	for _, parent := range []string{filepath.Dir(dir), dir} {
		if err := makeSyncedDir(parent); err != nil {
			return err
		}
	}
	return retain(source, target, digest)
}
