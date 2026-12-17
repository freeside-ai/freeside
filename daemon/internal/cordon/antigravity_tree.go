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

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	maxAntigravityRegistryEntries = 64
	maxAntigravityRemovals        = 1024

	maxAntigravityRegistry strictjson.Limit = 64 << 10
)

var antigravityRegistryNames = []string{"skills.json", "plugins.json"}

var ErrAntigravityCheckout = errors.New("cordon: the checkout's Antigravity configuration can't be removed")

func removeRepositoryConfiguration(checkout string) error {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return fmt.Errorf("cordon: open the review's checkout: %w", err)
	}
	defer func() { _ = root.Close() }()
	governing, err := repositoryConfiguration(root)
	if err != nil {
		return err
	}
	for _, name := range governing {
		if err := root.RemoveAll(name); err != nil {
			return fmt.Errorf("cordon: remove %q from the review's checkout: %w", name, err)
		}
	}
	left, err := repositoryConfiguration(root)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("%w: %q is still there", ErrAntigravityCheckout, left[0])
	}
	return nil
}

func repositoryConfiguration(root *os.Root) ([]string, error) {
	var names []string
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("cordon: read the review's checkout: %w", err)
		}
		top, base := !strings.Contains(name, "/"), entry.Name()
		switch {
		case top && strings.EqualFold(base, ".git"):
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		case top && namesAny(antigravityConfigRoots, base):
			names = append(names, name)
			if namesAny(antigravityRegistryRoots, base) && entry.IsDir() {
				named, err := registeredPaths(root, name)
				if err != nil {
					return err
				}
				names = append(names, named...)
			}
		case namesAny(antigravityInstructionNames, base):
			names = append(names, name)
		}
		if len(names) > maxAntigravityRemovals {
			return fmt.Errorf("%w: it holds over %d configuration paths", ErrAntigravityCheckout, maxAntigravityRemovals)
		}
		return nil
	})
	return names, err
}

func namesAny(names []string, name string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
}

func registeredPaths(root *os.Root, registry string) ([]string, error) {
	entries, err := fs.ReadDir(root.FS(), registry)
	if err != nil {
		return nil, fmt.Errorf("cordon: read the review's checkout: %w", err)
	}
	var paths []string
	for _, entry := range entries {
		if !namesAny(antigravityRegistryNames, entry.Name()) {
			continue
		}
		name := filepath.Join(registry, entry.Name())
		body, err := readHomeFile(root, name)
		if err != nil {
			return nil, fmt.Errorf("%w: read %s: %w", ErrAntigravityCheckout, name, err)
		}
		var list struct {
			Entries []struct {
				Path string `json:"path"`
			} `json:"entries"`
		}
		if err := strictjson.Decode(body, &list, strictjson.RejectInvalidUTF8, maxAntigravityRegistry); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrAntigravityCheckout, name, err)
		}
		if len(list.Entries) > maxAntigravityRegistryEntries {
			return nil, fmt.Errorf("%w: %s has over %d entries", ErrAntigravityCheckout, name, maxAntigravityRegistryEntries)
		}
		for _, entry := range list.Entries {
			if err := removablePath(entry.Path); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", ErrAntigravityCheckout, name, err)
			}
			paths = append(paths, entry.Path)
		}
	}
	return paths, nil
}

func removablePath(p string) error {
	top, _, _ := strings.Cut(p, "/")
	if p == "." || !fs.ValidPath(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) || strings.EqualFold(top, ".git") {
		return fmt.Errorf("%q isn't a path in the repository's files", p)
	}
	return nil
}
