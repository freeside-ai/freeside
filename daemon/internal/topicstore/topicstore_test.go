package topicstore

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestOpenRetriesAfterTopicKeyPublicationFailure(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	publicationErr := errors.New("injected topic-key publication failure")
	failingWrite := func(string, []byte, fs.FileMode) error {
		return publicationErr
	}

	if _, _, err := open(t.Context(), dbPath, store.Options{}, failingWrite); !errors.Is(err, publicationErr) {
		t.Fatalf("first open error = %v, want injected publication failure", err)
	}
	for _, path := range []string{dbPath, dbPath + KeySuffix} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stat %s after failed publication = %v, want ErrNotExist", path, err)
		}
	}

	st, key, err := Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatalf("retry open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close retry store: %v", err)
	}
	if len(key) == 0 {
		t.Fatal("retry returned an empty topic key")
	}
}

func TestInspectKeyNeverCreatesMissingKey(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	if err := InspectKey(dbPath); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("InspectKey error = %v, want ErrKeyMissing", err)
	}
	if _, err := os.Stat(dbPath + KeySuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat key after inspection = %v, want ErrNotExist", err)
	}
}

func TestOpenRefusesExistingStoreWithoutItsKey(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(t.Context(), dbPath, store.Options{}); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("Open error = %v, want ErrKeyMissing", err)
	}
	if _, err := os.Stat(dbPath + KeySuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat key after refused open = %v, want ErrNotExist", err)
	}
}
