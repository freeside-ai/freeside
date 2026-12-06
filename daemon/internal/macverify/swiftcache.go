package macverify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	swiftCacheDirName      = "swift-cache"
	cacheRecordName        = "record.json"
	swiftCacheKeyVersion   = "freeside.macverify.swift-cache-key/v1"
	swiftCacheRecordFormat = "freeside.macverify.swift-cache-record/v1"
	packageResolvedName    = "Package.resolved"
)

var ErrSwiftCacheMissing = errors.New("macverify: no complete Swift dependency cache entry")

var swiftCacheKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type keyedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type swiftCacheKey struct {
	Key   string
	Files []keyedFile
}

func (k swiftCacheKey) paths() []string {
	paths := make([]string, len(k.Files))
	for i, f := range k.Files {
		paths[i] = f.Path
	}
	return paths
}

func skipSourceDir(name string) bool { return name == ".git" || name == ".build" }

func workspaceSwiftCacheKey(workdir string) (swiftCacheKey, error) {
	key, files, err := workspaceFileKey(workdir, swiftCacheKeyVersion, skipSourceDir,
		func(name string) bool { return name == packageResolvedName })
	if err != nil {
		return swiftCacheKey{}, fmt.Errorf("compute Swift dependency key: %w", err)
	}
	return swiftCacheKey{Key: key, Files: files}, nil
}

func workspaceFileKey(workdir, version string, skip, match func(name string) bool) (string, []keyedFile, error) {
	var files []keyedFile
	err := filepath.WalkDir(workdir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != workdir && skip(d.Name()) {
			return filepath.SkipDir
		}
		if !match(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(workdir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a file inside the workspace being keyed
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		files = append(files, keyedFile{Path: rel, SHA256: hex.EncodeToString(sum[:])})
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if len(files) == 0 {
		return "", nil, nil
	}
	slices.SortFunc(files, func(a, b keyedFile) int { return strings.Compare(a.Path, b.Path) })
	body, err := json.Marshal(struct {
		Version string      `json:"version"`
		Files   []keyedFile `json:"files"`
	}{version, files})
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), files, nil
}

type swiftCacheRecord struct {
	Format    string      `json:"format"`
	Key       string      `json:"key"`
	Files     []keyedFile `json:"files"`
	URLs      []string    `json:"urls"`
	Packages  []string    `json:"swiftpm_packages"`
	Container string      `json:"xcode_container,omitempty"`
	Toolchain struct {
		XcodeBuild string `json:"xcode_build"`
		Swift      string `json:"swift"`
	} `json:"toolchain"`
}

func swiftCacheEntry(root, key string) string {
	return filepath.Join(root, swiftCacheDirName, key)
}

func lookupSwiftCache(root string, key swiftCacheKey) error {
	if err := checkSwiftCacheEntry(root, key.Key); err != nil {
		return fmt.Errorf("%w: key %s for %s: %w; run freesided swift-cache populate on a checkout of this commit",
			ErrSwiftCacheMissing, key.Key, strings.Join(key.paths(), ", "), err)
	}
	return nil
}

func checkSwiftCacheEntry(root, key string) error {
	if !swiftCacheKeyPattern.MatchString(key) {
		return fmt.Errorf("malformed key %q", key)
	}
	entry := swiftCacheEntry(root, key)
	info, err := os.Lstat(entry)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", entry)
	}
	recordPath := filepath.Join(entry, cacheRecordName)
	info, err = os.Lstat(recordPath)
	if err != nil {
		return fmt.Errorf("the entry is incomplete: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", recordPath)
	}
	body, err := os.ReadFile(recordPath) //nolint:gosec // G304: the executor's own cache record
	if err != nil {
		return err
	}
	var record swiftCacheRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return fmt.Errorf("decode %s: %w", recordPath, err)
	}
	if record.Format != swiftCacheRecordFormat || record.Key != key {
		return fmt.Errorf("%s records format %q and key %q", recordPath, record.Format, record.Key)
	}
	return nil
}

func writeRecord(entry string, record any) error {
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(entry, cacheRecordName+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // G302,G304: the entry's own record; slots may read it
	if err != nil {
		return err
	}
	if _, err := f.Write(append(body, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(entry, cacheRecordName))
}
