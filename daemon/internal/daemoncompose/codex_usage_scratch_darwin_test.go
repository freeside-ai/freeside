package daemoncompose

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestCodexSnapshotsStageUnderTheStateDirectory(t *testing.T) {
	t.Parallel()
	const account = "acct-auth-codex"
	claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix())))
	snapshot, err := runnerio.NewCodexAccessSnapshot([]byte(fmt.Sprintf(
		`{"auth_mode":"chatgpt","tokens":{"id_token":"e30.e30.fake","access_token":"e30.%s.fake","refresh_token":"","account_id":%q}}`, claims, account)))
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "db"), store.Options{})
	for name, read := range map[string]func(context.Context, string, *ClaudeDriverConfig) error{
		"usage reader": func(ctx context.Context, stateDir string, cfg *ClaudeDriverConfig) error {
			collectors, _ := usageCollectorsFor(st, StartOptions{Claude: cfg, StateDir: stateDir}, nil)
			_, err := collectors[domain.HarnessClientCodexCLI].(*credential.CodexUsageCollector).Read(ctx, snapshot,
				runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{AccountBinding: account}, Generation: 1})
			return err
		},
		"model lister": func(ctx context.Context, _ string, cfg *ClaudeDriverConfig) error {
			_, err := listRetainedCodexModels(*cfg)(ctx, snapshot, account)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			cfg := &ClaudeDriverConfig{ReviewInputRoot: t.TempDir(), StateDir: stateDir}
			cfg.Cordon.CodexCLI = filepath.Join(t.TempDir(), "codex")
			cfg.Cordon.CodexCLISHA256 = strings.Repeat("a", 64)
			if err := os.WriteFile(cfg.Cordon.CodexCLI, []byte("never executed"), 0o500); err != nil { //nolint:gosec // G306: the reader refuses a CLI without an execute bit
				t.Fatal(err)
			}
			if err := read(t.Context(), stateDir, cfg); err == nil || !strings.Contains(err.Error(), "SHA-256 pin") {
				t.Fatalf("read with a wrong pin = %v, want the pin refusal", err)
			}
			info, err := os.Lstat(filepath.Join(stateDir, "codex-usage"))
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("codex-usage = %v, %v, want a private directory", info, err)
			}
			if left, err := os.ReadDir(filepath.Join(stateDir, "codex-usage")); err != nil || len(left) != 0 {
				t.Fatalf("left after the refused read = %v, %v, want nothing", left, err)
			}
		})
	}
}
