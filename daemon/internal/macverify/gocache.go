package macverify

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	goCacheDirName      = "go-cache"
	goCacheModcache     = "modcache"
	goCacheKeyVersion   = "freeside.macverify.go-cache-key/v1"
	goCacheRecordFormat = "freeside.macverify.go-cache-record/v1"
)

const goToolchainVersion = "1.27.5"

var goToolchainArchives = map[string]string{
	"arm64": "fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0",
	"amd64": "830cfc7aa9cac957f03908131bee2a0e0e5d5b22f1596e2b5dcdd8740e1ee597",
}

func goToolchainPin() (archive, sha256 string, err error) {
	sum, ok := goToolchainArchives[runtime.GOARCH]
	if !ok {
		return "", "", fmt.Errorf("no Go %s toolchain is pinned for darwin-%s", goToolchainVersion, runtime.GOARCH)
	}
	return "go" + goToolchainVersion + ".darwin-" + runtime.GOARCH + ".tar.gz", sum, nil
}

var ErrGoCacheMissing = errors.New("macverify: no complete Go module cache entry")

func skipGoSourceDir(name string) bool { return skipSourceDir(name) || name == "testdata" }

func isGoModuleFile(name string) bool { return name == "go.mod" || name == "go.sum" }

type goCacheKey struct {
	Key   string
	Files []keyedFile
}

func (k goCacheKey) paths() []string {
	paths := make([]string, len(k.Files))
	for i, f := range k.Files {
		paths[i] = f.Path
	}
	return paths
}

func (k goCacheKey) modules() []string {
	var dirs []string
	for _, f := range k.Files {
		if dir, ok := strings.CutSuffix(f.Path, "go.mod"); ok && (dir == "" || strings.HasSuffix(dir, "/")) {
			dirs = append(dirs, strings.TrimSuffix(dir, "/"))
		}
	}
	return dirs
}

func workspaceGoCacheKey(workdir string) (goCacheKey, error) {
	key, files, err := workspaceFileKey(workdir, goCacheKeyVersion, skipGoSourceDir, isGoModuleFile)
	if err != nil {
		return goCacheKey{}, fmt.Errorf("compute Go module key: %w", err)
	}
	return goCacheKey{Key: key, Files: files}, nil
}

type goCacheRecord struct {
	Format string      `json:"format"`
	Key    string      `json:"key"`
	Files  []keyedFile `json:"files"`
	Go     string      `json:"go"`
}

func goCacheDir(root string) string { return filepath.Join(root, goCacheDirName) }

func goCacheEntry(root, key string) string { return filepath.Join(goCacheDir(root), key) }

func goToolchainRoot(root string) string {
	return filepath.Join(goCacheDir(root), "go"+goToolchainVersion)
}

func lookupGoCache(root string, key goCacheKey) error {
	err := checkGoToolchain(root)
	if err == nil {
		err = checkGoCacheEntry(root, key.Key)
	}
	if err != nil {
		return fmt.Errorf("%w: key %s for %s: %w; run freesided go-cache populate on a checkout of this commit",
			ErrGoCacheMissing, key.Key, strings.Join(key.paths(), ", "), err)
	}
	return nil
}

func checkGoToolchain(root string) error {
	goBin := filepath.Join(goToolchainRoot(root), "bin", "go")
	info, err := os.Lstat(goBin)
	if err != nil {
		return fmt.Errorf("the Go %s toolchain is missing: %w", goToolchainVersion, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", goBin)
	}
	return nil
}

func checkGoCacheEntry(root, key string) error {
	if !swiftCacheKeyPattern.MatchString(key) {
		return fmt.Errorf("malformed key %q", key)
	}
	entry := goCacheEntry(root, key)
	for _, dir := range []string{entry, filepath.Join(entry, goCacheModcache)} {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
	}
	recordPath := filepath.Join(entry, cacheRecordName)
	info, err := os.Lstat(recordPath)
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
	var record goCacheRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return fmt.Errorf("decode %s: %w", recordPath, err)
	}
	if record.Format != goCacheRecordFormat || record.Key != key || record.Go != goToolchainVersion {
		return fmt.Errorf("%s records format %q, key %q, and Go %q", recordPath, record.Format, record.Key, record.Go)
	}
	return nil
}
