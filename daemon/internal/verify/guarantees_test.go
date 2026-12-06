package verify

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnlyProcRoomImportsExec(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{"procroom.go": true}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			if imp.Path.Value == `"os/exec"` && !allowed[filepath.Base(name)] {
				t.Errorf("%s imports os/exec; only procroom.go may shell out directly", name)
			}
		}
	}
}

func TestVerifyFiresNoHooksAndLeavesCheckoutClean(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	hookDir := filepath.Join(checkout, ".git", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil { //nolint:gosec // G301: test-owned fixture checkout
		t.Fatalf("mkdir hooks: %v", err)
	}
	sentinel := filepath.Join(t.TempDir(), "hook-fired")
	hook := "#!/bin/sh\necho fired > " + sentinel + "\n"
	for _, name := range []string{"post-checkout", "post-index-change", "pre-auto-gc", "reference-transaction"} {
		if err := os.WriteFile(filepath.Join(hookDir, name), []byte(hook), 0o700); err != nil { //nolint:gosec // G306: a hook must be executable; this is the attack we prove inert
			t.Fatalf("write hook %s: %v", name, err)
		}
	}
	configBefore, err := os.ReadFile(filepath.Join(checkout, ".git", "config")) //nolint:gosec // G304: test-owned fixture checkout
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if _, err := Verify(context.Background(), checkout, opts); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Error("a checkout hook fired during verification")
	}
	configAfter, err := os.ReadFile(filepath.Join(checkout, ".git", "config")) //nolint:gosec // G304: test-owned fixture checkout
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(configBefore) != string(configAfter) {
		t.Error("verification changed the checkout's config")
	}
	if got := runGit(t, checkout, "rev-parse", "HEAD"); got != opts.BaseSHA {
		t.Errorf("checkout HEAD moved to %s, want base %s", got, opts.BaseSHA)
	}
	if status := runGit(t, checkout, "status", "--porcelain"); status != "" {
		t.Errorf("checkout status not clean after verification:\n%s", status)
	}
}
