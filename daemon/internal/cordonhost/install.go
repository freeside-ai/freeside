package cordonhost

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const maxSocketPath = 104

type Install struct {
	Binary, Plist, Socket string
	ProtectedRoots        []string
}

func CheckInstall(in Install) error {
	return checkInstall(in, installSystem{
		euid: os.Geteuid(),
		owner: func(path string) (int, error) {
			info, err := os.Lstat(path)
			if err != nil {
				return 0, err
			}
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return 0, fmt.Errorf("no owner for %s", path)
			}
			return int(st.Uid), nil
		},
		writable: func(path string) bool { return unix.Access(path, unix.W_OK) == nil },
		resolve:  filepath.EvalSymlinks,
	})
}

type installSystem struct {
	euid     int
	owner    func(path string) (int, error)
	writable func(path string) bool
	resolve  func(path string) (string, error)
}

func checkInstall(in Install, sys installSystem) error {
	if sys.euid == 0 {
		return errors.New("cordonhost: the launcher runs as root; it must run as the run account")
	}
	for _, path := range []string{in.Binary, in.Plist} {
		if err := checkRootOwned(path, sys); err != nil {
			return err
		}
	}
	return checkSocket(in, sys)
}

func checkRootOwned(path string, sys installSystem) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("cordonhost: %q is not a clean absolute path", path)
	}
	resolved, err := sys.resolve(path)
	if err != nil {
		return fmt.Errorf("cordonhost: resolve %s: %w", path, err)
	}
	for _, chain := range []string{path, resolved} {
		for p := chain; ; p = filepath.Dir(p) {
			uid, err := sys.owner(p)
			if err != nil {
				return fmt.Errorf("cordonhost: inspect %s: %w", p, err)
			}
			if uid != 0 {
				return fmt.Errorf("cordonhost: %s is owned by uid %d, not root", p, uid)
			}
			if sys.writable(p) {
				return fmt.Errorf("cordonhost: %s is writable by the run account", p)
			}
			if p == "/" {
				break
			}
		}
	}
	return nil
}

func checkSocket(in Install, sys installSystem) error {
	if !filepath.IsAbs(in.Socket) || filepath.Clean(in.Socket) != in.Socket {
		return fmt.Errorf("cordonhost: socket %q is not a clean absolute path", in.Socket)
	}
	if len(in.Socket) >= maxSocketPath {
		return fmt.Errorf("cordonhost: socket %s is longer than a socket address holds (%d bytes)", in.Socket, maxSocketPath-1)
	}
	dir, err := sys.resolve(filepath.Dir(in.Socket))
	if err != nil {
		return fmt.Errorf("cordonhost: resolve socket directory %s: %w", filepath.Dir(in.Socket), err)
	}
	for _, root := range in.ProtectedRoots {
		resolved, err := sys.resolve(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(resolved, dir); err == nil && filepath.IsLocal(rel) {
			return nil
		}
	}
	return fmt.Errorf("cordonhost: socket %s is outside every protected root, so a run could connect to it", in.Socket)
}
