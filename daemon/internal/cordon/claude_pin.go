package cordon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	claudeName            = "claude"
	claudeAppName         = "claude.app"
	maxBundleCompanion    = 1 << 20
	damagedBundleSetAside = "damaged"
)

var claudeBundleCompanions = []string{"Info.plist", filepath.Join("_CodeSignature", "CodeResources")}

func claudeBundle(executable string) (app string, ok bool) {
	macOS := filepath.Dir(executable)
	contents := filepath.Dir(macOS)
	app = filepath.Dir(contents)
	return app, filepath.Base(executable) == claudeName &&
		filepath.Base(macOS) == "MacOS" &&
		filepath.Base(contents) == "Contents" &&
		filepath.Ext(app) == ".app" && len(filepath.Base(app)) > len(".app")
}

func retainedClaudePath(state, digest string, bundled bool) string {
	if bundled {
		return filepath.Join(retainedToolPath(state, digest, claudeAppName), "Contents", "MacOS", claudeName)
	}
	return retainedToolPath(state, digest, claudeName)
}

func retainedClaudeBundled(state, digest, source string) bool {
	if info, err := os.Lstat(retainedToolPath(state, digest, claudeAppName)); err == nil && info.IsDir() {
		return true
	}
	if _, err := os.Lstat(retainedToolPath(state, digest, claudeName)); err == nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(source); err == nil {
		source = resolved
	}
	_, bundled := claudeBundle(source)
	return bundled
}

func (c Config) checkAgentPin() error {
	if c.agentSource == "" {
		digest, err := hashFile(c.AgentCLI, maxCLISize)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("%s is gone", c.AgentCLI)
		case err != nil:
			return fmt.Errorf("read %s: %w", c.AgentCLI, err)
		case digest != c.AgentCLISHA256:
			return fmt.Errorf("%s is %s, not the pinned %s", c.AgentCLI, digest, c.AgentCLISHA256)
		}
		return nil
	}
	err := keepRetained(c.checkRetainedClaude, c.claudeSources, c.retainClaudeFrom)
	if err != nil {
		return fmt.Errorf("restore Claude matching %s at %s or update the cordon path and pin together: %w",
			c.AgentCLISHA256, c.agentSource, err)
	}
	return nil
}

func (c Config) checkRetainedClaude() error {
	if err := checkRetained(c.AgentCLI, c.AgentCLISHA256); err != nil {
		return err
	}
	app, ok := claudeBundle(c.AgentCLI)
	if !ok {
		return nil
	}
	for _, name := range claudeBundleCompanions {
		path := filepath.Join(app, "Contents", name)
		if err := retainedDirsAreReal(path); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
	}
	return c.agentSigned(c.AgentCLI)
}

func (c Config) claudeSources() []string {
	sources := []string{c.agentSource}
	if link := ClaudePinSource(c.Home).Link; link != c.agentSource {
		sources = append(sources, link)
	}
	return sources
}

func (c Config) retainClaudeFrom(source string) error {
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	if strings.Contains(filepath.Dir(source), ":") || strings.Contains(filepath.Dir(resolved), ":") {
		return fmt.Errorf("invalid PATH directory for %q", source)
	}
	if _, isBundle := claudeBundle(resolved); isBundle != c.agentBundled {
		return fmt.Errorf("%s is not laid out like the approved build at %s", resolved, c.agentSource)
	}
	if !c.agentBundled {
		return retain(resolved, c.AgentCLI, c.AgentCLISHA256)
	}
	return retainClaudeBundle(resolved, c.AgentCLI, c.AgentCLISHA256, c.agentSigned)
}

func retainClaudeBundle(source, target, digest string, signed func(string) error) (err error) {
	sourceApp, _ := claudeBundle(source)
	targetApp, _ := claudeBundle(target)
	digestDir := filepath.Dir(targetApp)
	if err := os.MkdirAll(digestDir, 0o700); err != nil {
		return err
	}
	if err := retainedDirsAreReal(targetApp); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(digestDir, "."+filepath.Base(targetApp)+"-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	stagedApp := filepath.Join(stage, filepath.Base(targetApp))
	stagedExecutable := filepath.Join(stagedApp, "Contents", "MacOS", claudeName)
	if err := retain(source, stagedExecutable, digest); err != nil {
		return err
	}
	for _, name := range claudeBundleCompanions {
		if err := copyCompanion(filepath.Join(sourceApp, "Contents", name), filepath.Join(stagedApp, "Contents", name)); err != nil {
			return err
		}
	}
	if err := signed(stagedExecutable); err != nil {
		return err
	}
	if _, err := os.Lstat(targetApp); err == nil {
		if err := os.Rename(targetApp, filepath.Join(stage, damagedBundleSetAside)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(stagedApp, targetApp)
}

func copyCompanion(source, target string) (err error) {
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: the approved bundle's signature covers what is kept
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	if info.Size() > maxBundleCompanion {
		return fmt.Errorf("%q exceeds the bundle file size limit of %d bytes", source, maxBundleCompanion)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400) //nolint:gosec // G304: a fresh file in a staging directory this repair created
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = copyAndHash(in, info.Size(), out)
	return err
}
