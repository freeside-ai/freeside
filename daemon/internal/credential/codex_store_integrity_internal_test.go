package credential

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const codexStoreSentinelToken = "sk-ant-" + "oat-INTEGRITY-SENTINEL-0123456789abcdefghijklmnop"

func codexIntegrityStore(t *testing.T, body []byte) (root, path string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // a private directory is the fixture
		t.Fatal(err)
	}
	path = filepath.Join(root, "auth.json")
	if body != nil {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, path
}

func TestObserveCodexStoreIntegrity(t *testing.T) {
	t.Parallel()
	complete := `{"tokens":{"access_token":"` + codexStoreSentinelToken + `"}}`
	cases := []struct {
		name      string
		body      string
		truncated bool
	}{
		{"complete document", complete, false},
		{"complete document with a trailing newline", complete + "\n", false},
		{"empty file", "", true},
		{"whitespace only", " \n", true},
		{"cut off inside a string", complete[:len(complete)-8], true},
		{"cut off before the closing brace", complete[:len(complete)-1], true},
		{"cut off inside a literal", `{"refresh":tru`, true},
		{"not JSON", "not json at all", false},
		{"closed document followed by a cut-off one", complete + `{"tokens":`, false},
		{"closed document followed by other bytes", complete + "trailing", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, path := codexIntegrityStore(t, []byte(tc.body))
			got, err := ObserveCodexStoreIntegrity(root, path)
			if err != nil {
				t.Fatalf("ObserveCodexStoreIntegrity = %v", err)
			}
			want := CodexStoreIntegrity{
				ContentDigest: domain.Digest(contentaddr.Sum([]byte(tc.body))),
				Truncated:     tc.truncated,
			}
			if got != want {
				t.Errorf("observation = %+v, want %+v", got, want)
			}
		})
	}
}

func TestObserveCodexStoreIntegrityNeverReportsAnUnobservedStore(t *testing.T) {
	t.Parallel()
	t.Run("missing file", func(t *testing.T) {
		root, path := codexIntegrityStore(t, nil)
		_, err := ObserveCodexStoreIntegrity(root, path)
		if !errors.Is(err, runnerio.ErrCredentialStoreAbsent) {
			t.Fatalf("missing file = %v, want ErrCredentialStoreAbsent", err)
		}
	})
	t.Run("group-readable file", func(t *testing.T) {
		root, path := codexIntegrityStore(t, []byte(codexStoreSentinelToken))
		if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // the loosened mode is what the reader must refuse
			t.Fatal(err)
		}
		got, err := ObserveCodexStoreIntegrity(root, path)
		if err == nil || errors.Is(err, runnerio.ErrCredentialStoreAbsent) || got != (CodexStoreIntegrity{}) {
			t.Fatalf("group-readable store = %+v, %v; want a refusal that is not absence", got, err)
		}
		if strings.Contains(err.Error(), codexStoreSentinelToken) {
			t.Error("the refusal echoes file content")
		}
	})
	t.Run("path outside the root", func(t *testing.T) {
		root, _ := codexIntegrityStore(t, nil)
		_, outside := codexIntegrityStore(t, []byte(`{}`))
		if _, err := ObserveCodexStoreIntegrity(root, outside); err == nil {
			t.Fatal("a store outside the private root was observed")
		}
	})
	t.Run("root that is not private", func(t *testing.T) {
		root, path := codexIntegrityStore(t, []byte(`{}`))
		if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // the loosened mode is what the resolver must refuse
			t.Fatal(err)
		}
		if _, err := ObserveCodexStoreIntegrity(root, path); err == nil {
			t.Fatal("a store under a non-private root was observed")
		}
	})
}

func TestObserveCodexStoreIntegrityRefusesAPathThatResolvesElsewhere(t *testing.T) {
	t.Parallel()
	root, _ := codexIntegrityStore(t, nil)
	realDir := filepath.Join(root, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "auth.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if got, err := ObserveCodexStoreIntegrity(root, filepath.Join(root, "alias", "auth.json")); err == nil {
		t.Fatalf("observed %+v through a directory link inside the root", got)
	}
}
