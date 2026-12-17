package cordon

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

const AntigravityCLIVersion = "1.5.22"

const antigravityCLISHA256 = "3c7890dbe3ecd9311ff89a0b68d82acc3438d4cdd1990e5c178b412e5ed0f90d"

var ErrNoAntigravityCLI = errors.New("cordon: no Antigravity CLI is retained on this host; sign in to Antigravity here to retain it")

type antigravityPin string

func (p antigravityPin) path(state string) string {
	return retainedToolPath(state, string(p), "agy")
}

func (p antigravityPin) check(state string) error {
	err := checkRetained(p.path(state), string(p))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrNoAntigravityCLI, err)
	}
	if err != nil {
		return failure("Antigravity CLI pin", "%v", err)
	}
	return nil
}

func (p antigravityPin) retain(state, source string) error {
	target := p.path(state)
	if checkRetained(target, string(p)) == nil {
		return nil
	}
	if source == "" {
		return fmt.Errorf("%w: name the downloaded agy %s binary", ErrNoAntigravityCLI, AntigravityCLIVersion)
	}
	return retainTool(source, target, string(p))
}

func retainTool(source, target, digest string) error {
	for _, dir := range []string{filepath.Dir(filepath.Dir(target)), filepath.Dir(target)} {
		if err := makeSyncedDir(dir); err != nil {
			return err
		}
	}
	return retain(source, target, digest)
}

func (b *Backend) stateDir() string { return filepath.Dir(b.cfg.RunsRoot) }

func (b *Backend) HasAntigravityCLI() bool {
	return b.antigravity.check(b.stateDir()) == nil
}
