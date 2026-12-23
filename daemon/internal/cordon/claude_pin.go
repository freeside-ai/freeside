package cordon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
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

func RetainedClaudeCLI(stateDir, path, digest string) string {
	pin := domain.CordonPin{Path: path, SHA256: digest}
	retained, err := RetainedBuild(stateDir, domain.AgentVendorClaude, pin, ClaudePinSource(""))
	if err != nil || retained.Intact() != nil {
		return path
	}
	return retained.Path
}

func PreparePrivateClaudeCopy(executable, dir string) (string, error) {
	app, bundled := claudeBundle(executable)
	if !bundled {
		return filepath.Join(dir, claudeName), nil
	}
	contents := filepath.Join(dir, claudeAppName, "Contents")
	macOS := filepath.Join(contents, "MacOS")
	if err := os.MkdirAll(macOS, 0o700); err != nil {
		return "", err
	}
	for _, name := range claudeBundleCompanions {
		if err := copyCompanion(filepath.Join(app, "Contents", name), filepath.Join(contents, name)); err != nil {
			return "", err
		}
	}
	return filepath.Join(macOS, claudeName), nil
}

func (c Config) checkAgentPin() error {
	if c.launcherPin {
		return c.RetainLauncherClaude()
	}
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
	if err := inspectRetained(c.AgentCLI, c.AgentCLISHA256, !c.launcherPin); err != nil {
		return err
	}
	app, ok := claudeBundle(c.AgentCLI)
	if !ok {
		if c.launcherPin {
			return c.verifyStandaloneClaude(c.AgentCLI)
		}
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
	return c.retainResolvedClaude(source, resolved)
}

func (c Config) retainResolvedClaude(source, resolved string) error {
	if strings.Contains(filepath.Dir(source), ":") || strings.Contains(filepath.Dir(resolved), ":") {
		return fmt.Errorf("invalid PATH directory for %q", source)
	}
	if _, isBundle := claudeBundle(resolved); isBundle != c.agentBundled {
		return fmt.Errorf("%s is not laid out like the approved build at %s", resolved, c.agentSource)
	}
	if !c.agentBundled {
		if c.launcherPin {
			return c.retainStandaloneClaude(resolved)
		}
		return retain(resolved, c.AgentCLI, c.AgentCLISHA256)
	}
	return retainClaudeBundle(resolved, c.AgentCLI, c.AgentCLISHA256, c.agentSigned)
}

func (d PinDiscovery) RetainClaude(stateDir string) error {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return err
	}
	if len(d.builds) == 0 {
		return errors.New("retain Claude: the discovery verified no Claude build")
	}
	build, digest := d.builds[0], d.Pins.AgentCLISHA256
	if build.path != d.Pins.AgentCLI || build.digest != digest || !sha256Hex.MatchString(digest) {
		return errors.New("retain Claude: the pins are not the Claude build the discovery verified")
	}
	_, bundled := claudeBundle(build.path)
	c := Config{
		AgentCLI: retainedClaudePath(state, digest, bundled), AgentCLISHA256: digest,
		agentSource: build.path, agentBundled: bundled, agentSigned: build.source.Signed,
	}
	digestDir := filepath.Dir(retainedToolPath(state, digest, claudeName))
	return keepRetained(c.checkRetainedClaude, func() []string { return []string{build.path} }, func(source string) error {
		for _, dir := range []string{filepath.Dir(digestDir), digestDir} {
			if err := makeSyncedDir(dir); err != nil {
				return err
			}
		}
		return c.retainClaudeFrom(source)
	})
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
	stagedContents := filepath.Join(stagedApp, "Contents")
	for _, dir := range []string{filepath.Join(stagedContents, "_CodeSignature"), stagedContents, stagedApp} {
		if err := atomicfile.SyncDir(dir); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(targetApp); err == nil {
		if err := os.Rename(targetApp, filepath.Join(stage, damagedBundleSetAside)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(stagedApp, targetApp); err != nil {
		return err
	}
	return atomicfile.SyncDir(digestDir)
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
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400) //nolint:gosec // G304: a fresh file in a private directory the caller created
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := copyAndHash(in, info.Size(), out); err != nil {
		return err
	}
	return out.Sync()
}
