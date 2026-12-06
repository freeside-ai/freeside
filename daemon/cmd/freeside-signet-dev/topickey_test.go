package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLoadOrCreateTopicKeyStates(t *testing.T) {
	t.Parallel()
	t.Run("creates a 0600 key against a fresh store", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "topic.key")
		key, err := loadOrCreateTopicKey(path, false)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if len(key) != topicKeyLen {
			t.Fatalf("key length = %d, want %d", len(key), topicKeyLen)
		}
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("key file mode = %04o, want 0600", info.Mode().Perm())
		}
	})

	t.Run("reloads the persisted key unchanged even once the store exists", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "topic.key")
		first, err := loadOrCreateTopicKey(path, false)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		second, err := loadOrCreateTopicKey(path, true)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if !bytes.Equal(first, second) {
			t.Errorf("reloaded key differs from the persisted key")
		}
	})

	t.Run("absent key against an existing store fails closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "topic.key")
		if _, err := loadOrCreateTopicKey(path, true); !errors.Is(err, errTopicKeyAbsentForStore) {
			t.Fatalf("err = %v, want errTopicKeyAbsentForStore", err)
		}
	})

	t.Run("widened permissions fail closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "topic.key")
		if _, err := loadOrCreateTopicKey(path, false); err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // deliberately widening perms to prove the load path rejects an exposed key
			t.Fatalf("chmod: %v", err)
		}
		if _, err := loadOrCreateTopicKey(path, true); !errors.Is(err, errTopicKeyPermissions) {
			t.Fatalf("err = %v, want errTopicKeyPermissions", err)
		}
	})

	t.Run("a symlink to a valid key fails closed", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "real.key")
		if _, err := loadOrCreateTopicKey(target, false); err != nil {
			t.Fatalf("create target: %v", err)
		}
		link := filepath.Join(dir, "link.key")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := loadOrCreateTopicKey(link, true); !errors.Is(err, errTopicKeyPermissions) {
			t.Fatalf("err = %v, want errTopicKeyPermissions", err)
		}
	})

	t.Run("a wrong-length key fails closed", func(t *testing.T) {
		for name, content := range map[string][]byte{
			"too short":                      []byte("too short"),
			"one over":                       make([]byte, topicKeyLen+1),
			"much too big (bounds the read)": make([]byte, 8<<20),
		} {
			path := filepath.Join(t.TempDir(), "topic.key")
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatalf("%s: write: %v", name, err)
			}
			if _, err := loadOrCreateTopicKey(path, false); !errors.Is(err, errTopicKeyMalformed) {
				t.Errorf("%s: err = %v, want errTopicKeyMalformed", name, err)
			}
		}
	})

	t.Run("a hard-linked key fails closed", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "topic.key")
		if _, err := loadOrCreateTopicKey(path, false); err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := os.Link(path, filepath.Join(dir, "alias.key")); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
		if _, err := loadOrCreateTopicKey(path, true); !errors.Is(err, errTopicKeyPermissions) {
			t.Errorf("hard-linked key: err = %v, want errTopicKeyPermissions", err)
		}
	})

	t.Run("create refuses to write through an existing file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "topic.key")
		first, err := loadOrCreateTopicKey(path, false)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		again, err := loadOrCreateTopicKey(path, false)
		if err != nil {
			t.Fatalf("second call: %v", err)
		}
		if !bytes.Equal(first, again) {
			t.Errorf("second call minted a new key instead of loading the existing one")
		}
	})
}

func TestResolveTopicKeyPolicy(t *testing.T) {
	t.Parallel()
	t.Run("no file + fresh store mints an ephemeral key", func(t *testing.T) {
		key, err := resolveTopicKey("", filepath.Join(t.TempDir(), "signet.db"), false)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if len(key) != topicKeyLen {
			t.Errorf("key length = %d, want %d", len(key), topicKeyLen)
		}
	})

	t.Run("no file + existing store fails closed", func(t *testing.T) {
		if _, err := resolveTopicKey("", filepath.Join(t.TempDir(), "signet.db"), true); !errors.Is(err, errTopicKeyAbsentForStore) {
			t.Fatalf("err = %v, want errTopicKeyAbsentForStore", err)
		}
	})

	t.Run("a file path persists across calls", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "signet.db")
		path := filepath.Join(t.TempDir(), "topic.key")
		first, err := resolveTopicKey(path, dbPath, false)
		if err != nil {
			t.Fatalf("first resolve: %v", err)
		}
		second, err := resolveTopicKey(path, dbPath, true)
		if err != nil {
			t.Fatalf("second resolve: %v", err)
		}
		if !bytes.Equal(first, second) {
			t.Errorf("persisted key changed across resolve calls")
		}
	})
}

func TestResolveTopicKeyRejectsStorePaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "signet.db")
	for name, keyPath := range map[string]string{
		"the store file itself":     dbPath,
		"a SQLite WAL sidecar":      dbPath + "-wal",
		"the blob store dir":        dbPath + ".blobs",
		"a file in the blobtree":    filepath.Join(dbPath+".blobs", "ab", "cdef"),
		"the checkpoint dir":        dbPath + ".checkpoints",
		"a file in the checkpoints": filepath.Join(dbPath+".checkpoints", "topic.key"),
	} {
		if _, err := resolveTopicKey(keyPath, dbPath, false); !errors.Is(err, errTopicKeyInStore) {
			t.Errorf("%s: err = %v, want errTopicKeyInStore", name, err)
		}
	}
	if _, err := resolveTopicKey(filepath.Join(t.TempDir(), "topic.key"), dbPath, false); err != nil {
		t.Errorf("disjoint key path rejected: %v", err)
	}
}

func TestResolveTopicKeyRejectsAliasedStorePaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "signet.db")
	blobs := dbPath + ".blobs"
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(blobs, alias); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := resolveTopicKey(filepath.Join(alias, "topic.key"), dbPath, false); !errors.Is(err, errTopicKeyInStore) {
		t.Errorf("aliased-into-blobs key path: err = %v, want errTopicKeyInStore", err)
	}
}

func TestResolveTopicKeyResolvesSymlinkedDB(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "realdb")
	if err := os.WriteFile(target, []byte("db"), 0o600); err != nil {
		t.Fatalf("write symlink target: %v", err)
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db")
	if err := os.Symlink(target, dbPath); err != nil {
		t.Fatalf("symlink -db: %v", err)
	}
	blobs := dbPath + ".blobs"
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	if _, err := resolveTopicKey(filepath.Join(blobs, "topic.key"), dbPath, false); !errors.Is(err, errTopicKeyInStore) {
		t.Errorf("key in the symlinked db's real blob tree: err = %v, want errTopicKeyInStore", err)
	}
}

func TestResolveTopicKeyRejectsResolvedSidecars(t *testing.T) {
	t.Parallel()
	realDir := t.TempDir()
	realDB := filepath.Join(realDir, "real.db")
	if err := os.WriteFile(realDB, []byte("db"), 0o600); err != nil {
		t.Fatalf("write db target: %v", err)
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db")
	if err := os.Symlink(realDB, dbPath); err != nil {
		t.Fatalf("symlink -db: %v", err)
	}
	for _, sidecar := range []string{"-wal", "-shm", "-journal"} {
		keyPath := realDB + sidecar
		if _, err := resolveTopicKey(keyPath, dbPath, false); !errors.Is(err, errTopicKeyInStore) {
			t.Errorf("key at resolved sidecar %s: err = %v, want errTopicKeyInStore", keyPath, err)
		}
	}
}

func TestResolveTopicKeyRejectsSidecarSymlink(t *testing.T) {
	t.Parallel()
	realDir := t.TempDir()
	realDB := filepath.Join(realDir, "real.db")
	if err := os.WriteFile(realDB, []byte("db"), 0o600); err != nil {
		t.Fatalf("write db: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "db")
	if err := os.Symlink(realDB, dbPath); err != nil {
		t.Fatalf("symlink -db: %v", err)
	}
	keyFile := filepath.Join(t.TempDir(), "topic.key")
	if err := os.WriteFile(keyFile, make([]byte, topicKeyLen), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.Symlink(keyFile, realDB+"-journal"); err != nil {
		t.Fatalf("symlink sidecar: %v", err)
	}
	if _, err := resolveTopicKey(keyFile, dbPath, false); !errors.Is(err, errTopicKeyInStore) {
		t.Errorf("key aliased by a resolved-db sidecar: err = %v, want errTopicKeyInStore", err)
	}
}

func TestResolveTopicKeyRejectsDanglingStoreSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db")
	keyFile := filepath.Join(dir, "creds", "topic.key")
	if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
		t.Fatalf("mkdir creds: %v", err)
	}
	if err := os.Symlink(keyFile, dbPath+"-wal"); err != nil {
		t.Fatalf("dangling symlink: %v", err)
	}
	if _, err := resolveTopicKey(keyFile, dbPath, false); err == nil {
		t.Error("dangling store-surface symlink accepted, want a fail-closed refusal")
	}
	if _, statErr := os.Stat(keyFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("key was created despite the dangling store symlink: stat err = %v", statErr)
	}
}

func TestLoadOrCreateTopicKeyRejectsFifo(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "topic.key")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	type result struct {
		err error
	}
	done := make(chan result, 1)
	go func() {
		_, err := loadOrCreateTopicKey(path, true)
		done <- result{err}
	}()
	select {
	case r := <-done:
		if !errors.Is(r.err, errTopicKeyPermissions) {
			t.Fatalf("err = %v, want errTopicKeyPermissions for a non-regular file", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loadOrCreateTopicKey blocked on a FIFO key path instead of failing closed")
	}
}

func TestResolveTopicKeyRejectsStorePathsDifferingOnlyInCase(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "signet.db")
	for _, keyPath := range []string{
		filepath.Join(dir, "SIGNET.DB"),
		filepath.Join(dir, "Signet.db.BLOBS", "ab", "cdef"),
	} {
		if _, err := resolveTopicKey(keyPath, dbPath, false); !errors.Is(err, errTopicKeyInStore) {
			t.Errorf("%s: err = %v, want errTopicKeyInStore", keyPath, err)
		}
	}
}
