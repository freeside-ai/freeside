package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

const topicKeyLen = sha256.Size

var (
	errTopicKeyPermissions    = errors.New("topic key file is not a private (0600) regular file")
	errTopicKeyMalformed      = errors.New("topic key file is corrupt")
	errTopicKeyInStore        = errors.New("topic key file must be disjoint from the store and its blob tree")
	errTopicKeyAbsentForStore = errors.New("topic key file is absent but the store already exists")
)

func resolveTopicKey(path, dbPath string, storePreexisting bool) ([]byte, error) {
	if path != "" {
		if err := ensureTopicKeyDisjoint(path, dbPath); err != nil {
			return nil, err
		}
		return loadOrCreateTopicKey(path, storePreexisting)
	}
	if storePreexisting {
		return nil, fmt.Errorf(
			"%w: pass -topic-key-file to persist device topics across restarts, "+
				"or start against a fresh -db",
			errTopicKeyAbsentForStore)
	}
	key := make([]byte, topicKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("topic key: generate ephemeral: %w", err)
	}
	return key, nil
}

func loadOrCreateTopicKey(path string, storePreexisting bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // operator-supplied dev-harness credential path
	switch {
	case err == nil:
		defer f.Close() //nolint:errcheck // read-only descriptor; the read result is the durability signal
		return loadTopicKey(path, f)
	case errors.Is(err, fs.ErrNotExist):
		if storePreexisting {
			return nil, fmt.Errorf(
				"%w (%s): refusing to mint a new key against an existing store, "+
					"which would rekey every paired device; restore the original "+
					"key file, or remove the store to re-pair and rotate deliberately",
				errTopicKeyAbsentForStore, path)
		}
		return createTopicKey(path)
	case errors.Is(err, syscall.ELOOP):
		return nil, fmt.Errorf("topic key %s is a symlink: %w", path, errTopicKeyPermissions)
	default:
		return nil, fmt.Errorf("topic key: open %s: %w", path, err)
	}
}

func loadTopicKey(path string, f *os.File) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("topic key: stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("topic key %s is not a regular file: %w", path, errTopicKeyPermissions)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("topic key %s is mode %04o: %w", path, info.Mode().Perm(), errTopicKeyPermissions)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return nil, fmt.Errorf("topic key %s has %d hard links, want 1: %w", path, st.Nlink, errTopicKeyPermissions)
	}
	if info.Size() != topicKeyLen {
		return nil, fmt.Errorf("topic key %s is %d bytes, want %d: %w", path, info.Size(), topicKeyLen, errTopicKeyMalformed)
	}
	key := make([]byte, topicKeyLen)
	if _, err := io.ReadFull(f, key); err != nil {
		return nil, fmt.Errorf("topic key: read %s: %w", path, err)
	}
	return key, nil
}

func createTopicKey(path string) ([]byte, error) {
	key := make([]byte, topicKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("topic key: generate: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // operator-supplied dev-harness credential path
	if err != nil {
		return nil, fmt.Errorf("topic key: create %s: %w", path, err)
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("topic key: write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("topic key: sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("topic key: close %s: %w", path, err)
	}
	if err := atomicfile.SyncDir(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("topic key: sync dir %s: %w", path, err)
	}
	return key, nil
}

func ensureTopicKeyDisjoint(keyPath, dbPath string) error {
	key, err := resolveExisting(keyPath)
	if err != nil {
		return fmt.Errorf("topic key: resolve %s: %w", keyPath, err)
	}
	key = strings.ToLower(key)
	files, dirs, err := storeSurface(dbPath)
	if err != nil {
		return err
	}
	for _, f := range files {
		if key == strings.ToLower(f) {
			return fmt.Errorf("%w: %s coincides with the store file %s", errTopicKeyInStore, keyPath, f)
		}
	}
	for _, d := range dirs {
		if within(strings.ToLower(d), key) {
			return fmt.Errorf("%w: %s is inside the store directory %s", errTopicKeyInStore, keyPath, d)
		}
	}
	return nil
}

func storeSurface(dbPath string) (files, dirs []string, err error) {
	resolvedDB, err := resolveExisting(dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("topic key: resolve store path %s: %w", dbPath, err)
	}
	seenFile, seenDir := map[string]bool{}, map[string]bool{}
	add := func(candidate string, seen map[string]bool, out *[]string) error {
		resolved, err := resolveExisting(candidate)
		if err != nil {
			return fmt.Errorf("topic key: resolve store path %s: %w", candidate, err)
		}
		if !seen[resolved] {
			seen[resolved] = true
			*out = append(*out, resolved)
		}
		return nil
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := add(dbPath+suffix, seenFile, &files); err != nil {
			return nil, nil, err
		}
		if err := add(resolvedDB+suffix, seenFile, &files); err != nil {
			return nil, nil, err
		}
	}
	for _, suffix := range []string{".blobs", ".checkpoints"} {
		if err := add(dbPath+suffix, seenDir, &dirs); err != nil {
			return nil, nil, err
		}
		if err := add(resolvedDB+suffix, seenDir, &dirs); err != nil {
			return nil, nil, err
		}
	}
	return files, dirs, nil
}

func resolveExisting(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for cur := filepath.Clean(abs); ; {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if _, lerr := os.Lstat(cur); lerr == nil {
			return "", fmt.Errorf("path component %s exists but does not resolve (dangling symlink?): %w", cur, fs.ErrInvalid)
		} else if !errors.Is(lerr, fs.ErrNotExist) {
			return "", lerr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("no existing ancestor for %s", abs)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func within(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
