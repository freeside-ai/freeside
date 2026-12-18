package cordon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const pinnedCodexVariable = "FREESIDE_CORDON_CODEX_PINNED_CLI"

func TestThePinnedCodexCLIOffersOnlyCommandToolsAndKeepsTheSnapshotFromThem(t *testing.T) {
	t.Parallel()
	source := os.Getenv(pinnedCodexVariable)
	if source == "" {
		t.Skip("set " + pinnedCodexVariable + " to a Codex CLI to probe its tool closure offline")
	}
	f := newHostFixture(t)
	cli, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.CodexCLI = filepath.Join(t.TempDir(), "codex")
	body, err := os.ReadFile(cli) //nolint:gosec // G703: the operator names the CLI this opt-in probe copies
	if err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, f.cfg.CodexCLI, body, 0o500)
	if f.cfg.CodexCLISHA256, err = fileSHA256(f.cfg.CodexCLI); err != nil {
		t.Fatal(err)
	}
	b := f.backend(t)
	raw, err := b.codexModels(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := sealCodexCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	model := os.Getenv("FREESIDE_CORDON_CODEX_PINNED_MODEL")
	if model == "" {
		model = "gpt-5.5"
	}
	if err := b.proveCodexClosure(t.Context(), catalog, model); err != nil {
		t.Fatal(err)
	}
}
