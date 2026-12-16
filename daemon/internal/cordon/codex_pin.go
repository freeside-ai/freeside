package cordon

import (
	"fmt"
	"os/exec"
)

func retainedCodexPath(state, digest string) string {
	return retainedToolPath(state, digest, "codex")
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
