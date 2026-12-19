package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestRetainingCodexRefusesOversizedInputBeforeStaging(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	execfixture.Write(t, source, nil, 0o700)
	if err := os.Truncate(source, maxCLISize+1); err != nil {
		t.Fatal(err)
	}
	target := retainedCodexPath(root, strings.Repeat("a", 64))
	if err := retain(source, target, strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("retaining oversized Codex = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(target)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized Codex reached staging: %v", err)
	}
}

func TestCodexPinSurvivesPackageRemovalAndRejectsUnapprovedRecovery(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	source := filepath.Join(root, "original")
	approved := []byte("#!/bin/sh\nexit 0\n")
	execfixture.Write(t, source, approved, 0o700)
	agent := filepath.Join(root, "claude")
	execfixture.Write(t, agent, approved, 0o700)
	pin, err := fileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "Application Support")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	configure := func(codexPin string) Config {
		t.Helper()
		cfg, err := NewConfig(BackendConfig{
			AgentCLI: agent, AgentCLISHA256: pin, Projects: root, CodexCLI: source, CodexCLISHA256: codexPin,
			StallLimit: DefaultStallLimit, EndGrace: DefaultEndGrace, EndProofTimeout: DefaultEndProofTimeout,
		}, Account{Home: root, UserTemp: root, UserCache: root}, state, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.validate(); err != nil {
			t.Fatal(err)
		}
		if cfg.CodexCLISHA256 != codexPin || cfg.CodexCLI != retainedCodexPath(state, codexPin) {
			t.Fatalf("configured Codex = %q at %q, want retained %q", cfg.CodexCLISHA256, cfg.CodexCLI, codexPin)
		}
		return cfg
	}
	cfg := configure(pin)
	check := func(c Config) {
		t.Helper()
		b := &Backend{cfg: c}
		if err := b.pinRefusal(); err != nil {
			t.Fatal(err)
		}
		if pins := b.Pins(); pins.CodexCLI != source || pins.CodexCLISHA256 != c.CodexCLISHA256 {
			t.Fatalf("running pins = %+v, want the configured source and digest", pins)
		}
		if got, err := fileSHA256(c.CodexCLI); err != nil || got != c.CodexCLISHA256 {
			t.Fatalf("retained digest = %q, %v", got, err)
		}
		if info, err := os.Stat(c.CodexCLI); err != nil || info.Mode().Perm() != 0o500 {
			t.Fatalf("retained executable = %v, %v", info, err)
		}
	}
	check(cfg)
	if err := os.Rename(source, filepath.Join(root, "removed")); err != nil {
		t.Fatal(err)
	}
	check(cfg)
	check(configure(pin))
	if err := os.Chmod(cfg.CodexCLI, 0o600); err != nil {
		t.Fatal(err)
	}
	check(cfg)
	if err := os.Chmod(cfg.CodexCLI, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.CodexCLI, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(root, "codex")
	execfixture.Write(t, fallback, []byte("unapproved replacement"), 0o700)
	if err := cfg.checkCodexPin(); err == nil || !strings.Contains(err.Error(), pin) {
		t.Fatalf("unapproved replacement error = %v", err)
	}
	backend := Backend{cfg: cfg}
	if err := backend.askBeforeJob(t.Context(), false); err == nil || !strings.Contains(err.Error(), pin) {
		t.Fatalf("attended probe accepted an unapproved replacement: %v", err)
	}
	execfixture.Write(t, fallback, approved, 0o700)
	check(configure(pin))
	execfixture.Write(t, source, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	next, err := fileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	check(configure(next))
	if got, err := fileSHA256(cfg.CodexCLI); err != nil || got != pin {
		t.Fatalf("previous retained build after refresh = %q, %v", got, err)
	}
	if !strings.Contains(string(cordonedRules(t, cfg)), "(allow file-read-data file-read-xattr (literal "+sbString(cfg.CodexCLI)+"))") {
		t.Fatal("the retained executable is unreadable under the cordon")
	}
}

func TestRetainedCodexServesTheFirstProofAfterItsSourceGoes(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	approved := []byte("#!/bin/sh\nexit 0\n")
	install := func(name, version string) PinSource {
		source := PinSource{
			Name: name, Link: filepath.Join(root, "bin", name), Root: filepath.Join(root, "Caskroom", name),
			Signed: func(string) error { return nil }, WatchTop: root,
		}
		path := filepath.Join(source.Root, version, name)
		for _, dir := range []string{filepath.Dir(path), filepath.Dir(source.Link)} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		execfixture.Write(t, path, approved, 0o755)
		if err := os.Symlink(path, source.Link); err != nil {
			t.Fatal(err)
		}
		return source
	}
	claude, codex := install("claude", "2.0.0"), install("codex", "1.0.0")
	discover := func() PinDiscovery {
		t.Helper()
		d, err := DiscoverPins(claude, &codex)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	d := discover()
	source, digest := d.Pins.CodexCLI, d.Pins.CodexCLISHA256
	target := retainedCodexPath(state, digest)

	execfixture.Write(t, source, []byte("#!/bin/sh\nexit 2\n"), 0o755)
	if err := d.RetainCodex(state); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("retaining replaced bytes = %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(target)); err != nil || len(entries) != 0 {
		t.Fatalf("a refused copy left %v, %v", entries, err)
	}
	execfixture.Write(t, source, approved, 0o755)
	d = discover()

	if err := os.WriteFile(filepath.Join(filepath.Dir(target), ".codex-interrupted"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.RetainCodex(state); err != nil {
		t.Fatal(err)
	}
	first, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.RetainCodex(state); err != nil {
		t.Fatal(err)
	}
	if again, err := os.Stat(target); err != nil || !os.SameFile(first, again) || again.Mode().Perm() != 0o500 {
		t.Fatalf("matching copy was not reused at 0500: %v, %v", again, err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RetainedCodexCLI(state, source, digest); got != source {
		t.Fatalf("a corrupt copy resolved to %s, want the configured %s", got, source)
	}
	if err := d.RetainCodex(state); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(filepath.Join(codex.Root, "1.0.0")); err != nil {
		t.Fatal(err)
	}
	if got := RetainedCodexCLI(state, source, digest); got != target {
		t.Fatalf("with its source gone the pin resolved to %s, want %s", got, target)
	}
	execfixture.Write(t, filepath.Join(root, "codex"), []byte("#!/bin/sh\nexit 3\n"), 0o700)
	cfg, err := NewDaemonConfig(BackendConfig{
		AgentCLI: d.Pins.AgentCLI, AgentCLISHA256: d.Pins.AgentCLISHA256, Projects: root,
		CodexCLI: source, CodexCLISHA256: digest,
		StallLimit: DefaultStallLimit, EndGrace: DefaultEndGrace, EndProofTimeout: DefaultEndProofTimeout,
	}, Account{Home: root, UserTemp: root, UserCache: root}, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Backend{cfg: cfg}
	if err := b.pinRefusal(); err != nil {
		t.Fatal(err)
	}
	if pins := b.Pins(); pins != d.Pins {
		t.Fatalf("running pins = %+v, want the approved %+v", pins, d.Pins)
	}
	if got, err := fileSHA256(target); err != nil || got != digest {
		t.Fatalf("protected copy after the proof = %q, %v", got, err)
	}
}
