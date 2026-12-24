package cordon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const maxConfigurationLinkHops = 40

type writerConfiguration struct {
	withheld []string
	absent   []string
}

func findWriterConfiguration(worktree *os.Root) (writerConfiguration, error) {
	pending, err := repositoryConfiguration(worktree)
	if err != nil {
		return writerConfiguration{}, err
	}
	var found writerConfiguration
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		if err := withholdable(name); err != nil {
			return writerConfiguration{}, err
		}
		stored, err := storedPath(worktree, name)
		if errors.Is(err, fs.ErrNotExist) {
			found.absent = append(found.absent, name)
			continue
		}
		if err != nil {
			return writerConfiguration{}, fmt.Errorf("%w: %q: %w", ErrAntigravityCheckout, name, err)
		}
		if withinAny(found.withheld, stored) {
			continue
		}
		found.withheld = append(found.withheld, stored)
		linked, err := linkedFrom(worktree, stored)
		if err != nil {
			return writerConfiguration{}, err
		}
		pending = append(pending, linked...)
		if len(found.withheld)+len(found.absent)+len(pending) > maxAntigravityRemovals {
			return writerConfiguration{}, fmt.Errorf("%w: it reaches over %d configuration paths", ErrAntigravityCheckout, maxAntigravityRemovals)
		}
	}
	found.withheld = outermost(found.withheld)
	found.absent = slices.DeleteFunc(outermost(found.absent), func(name string) bool {
		return slices.ContainsFunc(found.withheld, func(dir string) bool { return foldedWithin(dir, name) })
	})
	return found, nil
}

func withholdable(name string) error {
	if err := removablePath(name); err != nil {
		return fmt.Errorf("%w: %w", ErrAntigravityCheckout, err)
	}
	if foldedWithin(export.EvidenceWorkspaceDir, name) {
		return fmt.Errorf("%w: %q is the launch's own directory", ErrAntigravityCheckout, name)
	}
	return nil
}

func outermost(names []string) []string {
	var kept []string
	for _, name := range slices.Sorted(slices.Values(names)) {
		if !withinAny(kept, name) {
			kept = append(kept, name)
		}
	}
	return kept
}

func withinAny(dirs []string, name string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool { return within(name, dir) })
}

func linkedFrom(worktree *os.Root, name string) ([]string, error) {
	info, err := worktree.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("cordon: read the writer's checkout: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return linkedRoot(worktree, name)
	}
	if !info.IsDir() {
		return nil, nil
	}
	var linked []string
	err = fs.WalkDir(worktree.FS(), name, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("cordon: read the writer's checkout: %w", err)
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		followed, err := followLink(worktree, at)
		linked = append(linked, followed.names()...)
		return err
	})
	return linked, err
}

func linkedRoot(worktree *os.Root, name string) ([]string, error) {
	followed, err := followLink(worktree, name)
	if err != nil {
		return nil, err
	}
	linked := followed.names()
	if followed.dir && namesAny(antigravityRegistryRoots, name) {
		registered, err := registeredPaths(worktree, followed.target)
		if err != nil {
			return nil, err
		}
		linked = append(linked, registered...)
	}
	return linked, nil
}

type followedLink struct {
	links  []string
	target string
	dir    bool
}

func (f followedLink) names() []string {
	if f.target == "" {
		return f.links
	}
	return append(slices.Clone(f.links), f.target)
}

func followLink(worktree *os.Root, link string) (followedLink, error) {
	var followed followedLink
	at, rest := ".", strings.Split(link, "/")
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if at == "." {
				return followedLink{links: followed.links}, nil
			}
			at = path.Dir(at)
			continue
		}
		next := path.Join(at, part)
		info, err := worktree.Lstat(next)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			target := path.Join(append([]string{next}, rest...)...)
			if !fs.ValidPath(target) {
				return followedLink{links: followed.links}, nil
			}
			followed.target = target
			return followed, nil
		case err != nil:
			return followedLink{}, fmt.Errorf("cordon: follow %q in the writer's checkout: %w", link, err)
		case info.Mode()&fs.ModeSymlink != 0:
			if next != link {
				followed.links = append(followed.links, next)
			}
			if len(followed.links) > maxConfigurationLinkHops {
				return followedLink{}, fmt.Errorf("%w: %q follows too many links", ErrAntigravityCheckout, link)
			}
			to, err := worktree.Readlink(next)
			if err != nil {
				return followedLink{}, fmt.Errorf("cordon: follow %q in the writer's checkout: %w", link, err)
			}
			if filepath.IsAbs(to) {
				return followedLink{links: followed.links}, nil
			}
			rest = append(strings.Split(to, "/"), rest...)
			continue
		case !info.IsDir() && len(rest) > 0:
			return followedLink{}, fmt.Errorf("%w: %q leads through the file %q", ErrAntigravityCheckout, link, next)
		}
		at, followed.dir = next, info.IsDir()
	}
	followed.target = at
	return followed, nil
}

func storedPath(root *os.Root, name string) (string, error) {
	stored := "."
	parts := strings.Split(name, "/")
	for i, part := range parts {
		info, err := root.Lstat(path.Join(stored, part))
		if err != nil {
			return "", err
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", fmt.Errorf("%q is not a directory", path.Join(stored, part))
		}
		entries, err := fs.ReadDir(root.FS(), stored)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == part }) {
			at := slices.IndexFunc(entries, func(e fs.DirEntry) bool {
				other, err := e.Info()
				return err == nil && os.SameFile(info, other)
			})
			if at < 0 {
				return "", fmt.Errorf("%q has no directory entry", path.Join(stored, part))
			}
			part = entries[at].Name()
		}
		stored = path.Join(stored, part)
	}
	return stored, nil
}
