package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var (
	antigravityRegistryRoots    = []string{".agents", ".agent", "_agents", "_agent"}
	antigravityConfigRoots      = append(slices.Clone(antigravityRegistryRoots), ".gemini")
	antigravityInstructionNames = []string{"GEMINI.md", "AGENTS.md"}
	antigravityRegistryNames    = []string{"skills.json", "plugins.json"}
)

const (
	maxAntigravityRegistryEntries = 64
	maxAntigravityRegistryBytes   = 64 << 10
	maxAntigravityRemovalPaths    = 1024
)

var ErrAntigravityRemovalSet = errors.New("antigravity review removal set refused")

var errAntigravityRemovalSetUnread = errors.New("antigravity review removal set unread")

type antigravityRegistry struct {
	Entries []antigravityRegistryEntry `json:"entries"`
}

type antigravityRegistryEntry struct {
	Path string `json:"path"`
}

func antigravityReviewRemovalSet(ctx context.Context, checkoutDir, commit, scratchParent string) (_ []string, err error) {
	defer func() {
		switch {
		case err == nil:
		case ctx.Err() != nil || errors.Is(err, errAntigravityRemovalSetUnread):
			err = fmt.Errorf("%w: %w", errAntigravityRemovalSetUnread, err)
		default:
			err = fmt.Errorf("%w: %w: %w", ErrInvalidCodexReviewSpec, ErrAntigravityRemovalSet, err)
		}
	}()
	if !commitSHAPattern.MatchString(commit) {
		return nil, fmt.Errorf("commit %q is not a full object name", commit)
	}
	scratch, err := os.MkdirTemp(scratchParent, "freeside-antigravity-removal-")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAntigravityRemovalSetUnread, err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of the runner's empty scratch home
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAntigravityRemovalSetUnread, err)
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return nil, fmt.Errorf("%w: %w", errAntigravityRemovalSetUnread, err)
	}
	peeled, err := runner.Run(ctx, nil, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	if err != nil || strings.TrimSpace(string(peeled)) != commit {
		return nil, errors.Join(fmt.Errorf("%s is not a commit in the checkout", commit), err)
	}
	removed := slices.Clone(antigravityConfigRoots)
	registries := map[string]string{}
	listing := &nulRecordWriter{consume: func(record []byte) error {
		meta, name, ok := strings.Cut(string(record), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || name == "" {
			return fmt.Errorf("tree listing entry %q is malformed", record)
		}
		if slices.Contains(antigravityInstructionNames, path.Base(name)) {
			removed = append(removed, name)
		}
		if antigravityRegistryPath(name) {
			if (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
				return fmt.Errorf("registry %s is a %s with mode %s, not a regular file", name, fields[1], fields[0])
			}
			registries[name] = fields[2]
		}
		return nil
	}}
	runErr := runner.RunTo(ctx, nil, listing, "ls-tree", "-r", "-t", "-z", "--full-tree", commit)
	if listing.err != nil {
		return nil, listing.err
	}
	if runErr != nil || len(listing.pending) != 0 {
		return nil, fmt.Errorf("%w: tree listing failed: %w", errAntigravityRemovalSetUnread, runErr)
	}
	if len(registries) > 0 {
		objects := runner.Objects(ctx)
		defer func() { _ = objects.Close() }()
		for _, name := range slices.Sorted(maps.Keys(registries)) {
			named, err := readAntigravityRegistry(ctx, objects, name, registries[name])
			if err != nil {
				return nil, err
			}
			removed = append(removed, named...)
		}
	}
	return normalizeAntigravityRemovalSet(removed)
}

func removalSetFailureClass(err error) domain.ReviewFailureClass {
	if errors.Is(err, ErrAntigravityRemovalSet) {
		return domain.ReviewFailureConfiguration
	}
	return domain.ReviewFailureTransient
}

func antigravityRegistryPath(name string) bool {
	root, file, ok := strings.Cut(name, "/")
	return ok && slices.Contains(antigravityRegistryRoots, root) && slices.Contains(antigravityRegistryNames, file)
}

func readAntigravityRegistry(ctx context.Context, objects *gitrun.ObjectReader, name, oid string) ([]string, error) {
	info, content, err := objects.Open(ctx, oid)
	if err != nil {
		return nil, fmt.Errorf("%w: read registry %s: %w", errAntigravityRemovalSetUnread, name, err)
	}
	if info.Type != gitrun.ObjectBlob {
		return nil, fmt.Errorf("registry %s is a %s, not a blob", name, info.Type)
	}
	if info.Size > maxAntigravityRegistryBytes {
		return nil, fmt.Errorf("registry %s is %d bytes, over the %d byte limit", name, info.Size, maxAntigravityRegistryBytes)
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, fmt.Errorf("%w: read registry %s: %w", errAntigravityRemovalSetUnread, name, err)
	}
	paths, err := antigravityRegistryPaths(data)
	if err != nil {
		return nil, fmt.Errorf("registry %s: %w", name, err)
	}
	return paths, nil
}

func antigravityRegistryPaths(data []byte) ([]string, error) {
	var registry antigravityRegistry
	if err := strictjson.Decode(data, &registry, strictjson.RejectInvalidUTF8, maxAntigravityRegistryBytes); err != nil {
		return nil, err
	}
	if len(registry.Entries) > maxAntigravityRegistryEntries {
		return nil, fmt.Errorf("%d entries, over the limit of %d", len(registry.Entries), maxAntigravityRegistryEntries)
	}
	paths := make([]string, 0, len(registry.Entries))
	for _, entry := range registry.Entries {
		if err := checkAntigravityRemovalPath(entry.Path); err != nil {
			return nil, fmt.Errorf("an entry names %w", err)
		}
		paths = append(paths, entry.Path)
	}
	return paths, nil
}

func checkAntigravityRemovalPath(p string) error {
	switch {
	case p == "":
		return errors.New("an empty path")
	case p == ".":
		return errors.New("the repository root")
	case path.IsAbs(p):
		return fmt.Errorf("%q is an absolute path", p)
	case slices.Contains(strings.Split(p, "/"), ".."):
		return fmt.Errorf("%q leaves the repository", p)
	case path.Clean(p) != p:
		return fmt.Errorf("%q is not a clean path", p)
	case p == ".git" || strings.HasPrefix(p, ".git/"):
		return fmt.Errorf("%q is in the repository's git directory", p)
	case !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl):
		return fmt.Errorf("%q has a control character or invalid UTF-8", p)
	}
	return nil
}

func normalizeAntigravityRemovalSet(paths []string) ([]string, error) {
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if len(paths) > maxAntigravityRemovalPaths {
		return nil, fmt.Errorf("%d paths to remove, over the limit of %d", len(paths), maxAntigravityRemovalPaths)
	}
	for _, p := range paths {
		if err := checkAntigravityRemovalPath(p); err != nil {
			return nil, fmt.Errorf("the removal set holds %w", err)
		}
	}
	return paths, nil
}

func checkReviewRemovedPaths(provider reviewProvider, removed []string) error {
	if !provider.stripsRepositoryConfig() {
		if len(removed) != 0 {
			return fmt.Errorf("%w: a %s review removes no repository paths", ErrInvalidCodexReviewSpec, provider.vendor())
		}
		return nil
	}
	normalized, err := normalizeAntigravityRemovalSet(slices.Clone(removed))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCodexReviewSpec, err)
	}
	if !slices.Equal(normalized, removed) {
		return fmt.Errorf("%w: the removal set is not sorted and unique", ErrInvalidCodexReviewSpec)
	}
	for _, root := range antigravityConfigRoots {
		if !slices.Contains(removed, root) {
			return fmt.Errorf("%w: the removal set lacks %s", ErrInvalidCodexReviewSpec, root)
		}
	}
	return nil
}
