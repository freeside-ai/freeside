package importer

import (
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func gatePaths(m export.Manifest) error {
	paths := make(map[string]struct{}, len(m.Entries))
	for _, e := range m.Entries {
		if e.Kind == export.EntryInvalidPath || e.Kind == export.EntryGitDir {
			continue
		}
		if export.IsCommitPlanNamespacePath(e.Path) {
			return fmt.Errorf("manifest path %q occupies the reserved commit-plan namespace: %w", e.Path, ErrCommitPlanCollision)
		}
		for _, comp := range strings.Split(e.Path, "/") {
			if GitUnsafeComponent(comp) {
				return fmt.Errorf("path %q component %q: %w", e.Path, comp, ErrGitPathInjection)
			}
		}
		paths[e.Path] = struct{}{}
	}
	for _, e := range m.Entries {
		if e.Kind == export.EntryInvalidPath || e.Kind == export.EntryGitDir {
			continue
		}
		for dir := parentDir(e.Path); dir != ""; dir = parentDir(dir) {
			if _, ok := paths[dir]; ok {
				return fmt.Errorf("entry %q is also a directory of %q: %w", dir, e.Path, ErrPathConflict)
			}
		}
	}
	return nil
}

func parentDir(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return ""
	}
	return p[:i]
}

func GitUnsafeComponent(c string) bool {
	if strings.ContainsRune(c, '\\') {
		return true
	}
	return isDotGitVariant(pathfold.NormalizeAliases(c))
}

func isDotGitVariant(c string) bool {
	c = strings.TrimRight(c, ". ")
	return strings.EqualFold(c, ".git") || strings.EqualFold(c, "git~1")
}
