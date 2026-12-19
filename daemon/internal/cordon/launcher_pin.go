package cordon

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

func (c Config) verifyStandaloneClaude(path string) error {
	f, err := os.OpenInRoot(filepath.Dir(path), claudeName)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var prefix [2]byte
	if _, err := io.ReadFull(f, prefix[:]); err != nil {
		return err
	}
	if string(prefix[:]) == "#!" {
		return nil
	}
	return c.agentSigned(path)
}

func (c Config) retainStandaloneClaude(source string) (err error) {
	dir := filepath.Dir(c.AgentCLI)
	stage, err := os.MkdirTemp(dir, ".claude-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	path := filepath.Join(stage, claudeName)
	if err := retain(source, path, c.AgentCLISHA256); err != nil {
		return err
	}
	if err := c.verifyStandaloneClaude(path); err != nil {
		return err
	}
	if err := os.Rename(path, c.AgentCLI); err != nil {
		return err
	}
	return atomicfile.SyncDir(dir)
}

func PrepareLauncherRoot(root string) error {
	if err := trustedParents(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	return checkLauncherRoot(root)
}

func checkLauncherRoot(root string) error {
	if err := trustedParents(root); err != nil {
		return err
	}
	return privatePinDir(root)
}

func trustedParents(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%q must be a clean absolute path", path)
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || !trustedPinOwner(info) || (info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("unsafe directory above the Claude pin: %s", dir)
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

func trustedPinOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

func privatePinDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || info.Mode() != os.ModeDir|0o700 {
		return fmt.Errorf("%s must be a private directory owned by the run account (0700)", path)
	}
	return nil
}

func pinFile(path string, mode fs.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return checkPinFile(path, info, mode)
}

func checkPinFile(path string, info fs.FileInfo, mode fs.FileMode) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || !trustedPinOwner(info) || info.Mode()&^0o755 != 0 {
		return fmt.Errorf("unsafe Claude pin file %s", path)
	}
	if mode != 0 && (int(stat.Uid) != os.Geteuid() || info.Mode() != mode) {
		return fmt.Errorf("%s must belong to the run account with mode %04o", path, mode)
	}
	return nil
}

func launcherSource(source string) (string, error) {
	path, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	if err := checkSourceLinks(source, path); err != nil {
		return "", err
	}
	if err := pinFile(path, 0); err != nil {
		return "", err
	}
	if app, bundled := claudeBundle(path); bundled {
		for _, name := range claudeBundleCompanions {
			companion := filepath.Join(app, "Contents", name)
			if err := trustedParents(companion); err != nil {
				return "", err
			}
			if err := pinFile(companion, 0); err != nil {
				return "", err
			}
		}
	}
	return path, nil
}

func checkSourceLinks(path, resolved string) error {
	for links := 0; links < 40; links++ {
		if err := trustedParents(path); err != nil {
			return err
		}
		if path == resolved {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !trustedPinOwner(info) {
			return fmt.Errorf("untrusted owner of %s", path)
		}
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return errors.New("too many links to the Claude pin")
}

func (c Config) checkLauncherPath() error {
	if !c.launcherPin || c.agentSource == "" || !sha256Hex.MatchString(c.AgentCLISHA256) ||
		c.AgentCLI != retainedClaudePath(filepath.Dir(c.RunsRoot), c.AgentCLISHA256, c.agentBundled) {
		return errors.New("invalid launcher Claude pin")
	}
	return nil
}

func (c Config) launcherPinDir(create bool) (string, error) {
	if err := c.checkLauncherPath(); err != nil {
		return "", err
	}
	root := filepath.Dir(c.RunsRoot)
	if err := checkLauncherRoot(root); err != nil {
		return "", err
	}
	dir := root
	for _, part := range []string{retainedToolsDir, c.AgentCLISHA256} {
		dir = filepath.Join(dir, part)
		if create {
			if err := makeSyncedDir(dir); err != nil {
				return "", err
			}
		}
		if err := privatePinDir(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (c Config) checkLauncherTree(dir string) error {
	if _, bundle := claudeBundle(c.agentSource); bundle && !c.agentBundled {
		return fmt.Errorf("expected a Claude bundle for %s", c.agentSource)
	}
	standalone, app := filepath.Join(dir, claudeName), filepath.Join(dir, claudeAppName)
	other := app
	if c.agentBundled {
		other = standalone
	}
	if _, err := os.Lstat(other); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("conflicting Claude layout at %s", other)
	}
	if !c.agentBundled {
		return pinFile(standalone, 0o500)
	}
	contents := filepath.Join(app, "Contents")
	return filepath.WalkDir(app, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch path {
		case app, contents, filepath.Dir(c.AgentCLI), filepath.Join(contents, "_CodeSignature"):
			return privatePinDir(path)
		case c.AgentCLI:
			return pinFile(path, 0o500)
		}
		for _, name := range claudeBundleCompanions {
			if path == filepath.Join(contents, name) {
				return pinFile(path, 0o400)
			}
		}
		return fmt.Errorf("unexpected path in retained Claude bundle: %s", path)
	})
}

func (c Config) VerifyLauncherClaude() error {
	dir, err := c.launcherPinDir(false)
	if err != nil {
		return err
	}
	if err := c.checkLauncherTree(dir); err != nil {
		return err
	}
	return c.checkRetainedClaude()
}

func (c Config) RetainLauncherClaude() error {
	if err := c.VerifyLauncherClaude(); err == nil {
		return nil
	}
	if err := c.repairLauncherClaude(); err != nil {
		return fmt.Errorf("restore Claude matching %s at %s: %w", c.AgentCLISHA256, c.agentSource, err)
	}
	return nil
}

func (c Config) repairLauncherClaude() error {
	dir, err := c.launcherPinDir(true)
	if err != nil {
		return err
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		return err
	}
	if err := c.checkLauncherTree(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := c.checkRetainedClaude(); err == nil {
		return nil
	}
	source, err := launcherSource(c.agentSource)
	if err != nil {
		return err
	}
	if err := c.retainResolvedClaude(c.agentSource, source); err != nil {
		return err
	}
	return c.VerifyLauncherClaude()
}
