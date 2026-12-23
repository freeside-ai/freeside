package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type claudePinFixture struct {
	home, state, version, link string
	settings                   BackendConfig
}

func newClaudePinFixture(t *testing.T) claudePinFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "Application Support", "Freeside")
	version := filepath.Join(home, ".local", "share", "claude", "versions", "1")
	link := ClaudePinSource(home).Link
	for _, dir := range []string{state, filepath.Dir(version), filepath.Dir(link)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	execfixture.Write(t, version, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	if err := os.Symlink(version, link); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(version)
	if err != nil {
		t.Fatal(err)
	}
	return claudePinFixture{home: home, state: state, version: version, link: link, settings: BackendConfig{
		AgentCLI: version, AgentCLISHA256: digest, Projects: home,
		StallLimit: DefaultStallLimit, EndGrace: DefaultEndGrace, EndProofTimeout: DefaultEndProofTimeout,
	}}
}

func (f claudePinFixture) configure(t *testing.T) Config {
	t.Helper()
	cfg, err := NewDaemonConfig(f.settings, Account{Home: f.home, UserTemp: f.home, UserCache: f.home}, f.state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func (f claudePinFixture) launcher(t *testing.T) Config {
	t.Helper()
	cfg, err := NewLauncherConfig(f.settings, Account{Home: f.home, UserTemp: f.home, UserCache: f.home}, f.state)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestLauncherRepairUsesOnlyTheConfiguredSource(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	cfg := f.launcher(t)
	if err := cfg.RetainLauncherClaude(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg.AgentCLI); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.version, f.link); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RetainLauncherClaude(); err == nil {
		t.Fatal("a launcher recovered the pin from an unconfigured vendor link")
	}
	if err := os.Symlink(f.link, f.version); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RetainLauncherClaude(); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(cfg.AgentCLI, filepath.Join(f.state, "other")); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RetainLauncherClaude(); err == nil {
		t.Fatal("accepted a hard-linked executable")
	}
}

func TestLauncherRefusesABundleExecutableAloneBehindAVersionLink(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	body := []byte("native executable requiring its signed companions")
	execfixture.Write(t, f.version, body, 0o700)
	digest, err := fileSHA256(f.version)
	if err != nil {
		t.Fatal(err)
	}
	f.settings.AgentCLI, f.settings.AgentCLISHA256 = f.link, digest
	cfg := f.launcher(t)
	cfg.agentSigned = func(string) error { return ErrSignatureRefused }
	if err := cfg.RetainLauncherClaude(); !errors.Is(err, ErrSignatureRefused) {
		t.Fatalf("staged lone executable: %v", err)
	}
	if _, err := os.Lstat(cfg.AgentCLI); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published a lone executable: %v", err)
	}
	execfixture.Write(t, cfg.AgentCLI, body, 0o500)
	if err := cfg.VerifyLauncherClaude(); !errors.Is(err, ErrSignatureRefused) {
		t.Fatalf("verified a lone executable: %v", err)
	}
}

func TestLauncherRefusesUnsafeClaudePathsBeforeWriting(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	cfg := f.launcher(t)
	info, err := os.Lstat(f.version)
	if err != nil {
		t.Fatal(err)
	}
	info.Sys().(*syscall.Stat_t).Uid += 1
	if err := checkPinFile(f.version, info, 0); err == nil {
		t.Fatal("accepted a source owned by a different account")
	}
	outside := filepath.Join(f.state, "seeds")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(f.state, retainedToolsDir)
	if err := os.Symlink(outside, tools); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RetainLauncherClaude(); err == nil {
		t.Fatal("followed a redirected tool root")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("wrote through a redirected tool root: %v, %v", entries, err)
	}
	if err := os.Remove(tools); err != nil {
		t.Fatal(err)
	}
	setFixtureMode := func(path string, mode os.FileMode) {
		t.Helper()
		parent, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = parent.Close() }()
		if err := parent.Chmod(filepath.Base(path), mode); err != nil {
			t.Fatal(err)
		}
	}
	setFixtureMode(f.version, 0o722)
	if err := cfg.RetainLauncherClaude(); err == nil {
		t.Fatal("used a writable source")
	}
	setFixtureMode(f.state, 0o755)
	if err := PrepareLauncherRoot(f.state); err == nil {
		t.Fatal("accepted a public control root")
	}
}

func (f claudePinFixture) replaceVendorBuild(t *testing.T) {
	t.Helper()
	if err := os.Rename(f.version, filepath.Join(filepath.Dir(f.version), "removed")); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(f.version), "2")
	execfixture.Write(t, replacement, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement, f.link); err != nil {
		t.Fatal(err)
	}
}

func TestClaudePinSurvivesItsVendorRemovingTheApprovedBuild(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	cfg := f.configure(t)
	if err := (&Backend{cfg: cfg}).pinRefusal(); err != nil {
		t.Fatal(err)
	}
	f.replaceVendorBuild(t)
	if err := (&Backend{cfg: cfg}).pinRefusal(); err != nil {
		t.Fatalf("the running cordon after its vendor removed the approved build: %v", err)
	}
	if err := (&Backend{cfg: f.configure(t)}).pinRefusal(); err != nil {
		t.Fatalf("a restarted cordon after its vendor removed the approved build: %v", err)
	}
}

func TestClaudePinIdentityFollowsTheApprovedBytesNotTheirSource(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	digestOf := func(cfg Config) string {
		t.Helper()
		b, err := New(cfg, &fakeSeeder{})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.pinRefusal(); err != nil {
			t.Fatal(err)
		}
		if pins := b.Pins(); pins.AgentCLI != f.version || pins.AgentCLISHA256 != f.settings.AgentCLISHA256 {
			t.Fatalf("running pins = %+v, want the configured source and digest", pins)
		}
		return string(b.ConfigurationDigest())
	}
	cfg := f.configure(t)
	before := digestOf(cfg)
	if cfg.Path[0] != filepath.Dir(cfg.AgentCLI) || cfg.AgentCLI != retainedClaudePath(f.state, f.settings.AgentCLISHA256, false) {
		t.Fatalf("launch PATH %q doesn't lead with the retained %q", cfg.Path, cfg.AgentCLI)
	}
	f.replaceVendorBuild(t)
	if after := digestOf(f.configure(t)); after != before {
		t.Fatal("losing the source changed what the proof covers")
	}
	unmanaged, err := NewConfig(f.settings, Account{Home: f.home, UserTemp: f.home, UserCache: f.home}, f.state, nil, nil)
	if err == nil {
		t.Fatalf("a strict configuration accepted a removed CLI at %q", unmanaged.AgentCLI)
	}
	next := f
	next.settings.AgentCLI = filepath.Join(filepath.Dir(f.version), "2")
	next.settings.AgentCLISHA256, err = fileSHA256(next.settings.AgentCLI)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(next.configure(t), &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.pinRefusal(); err != nil {
		t.Fatal(err)
	}
	if string(b.ConfigurationDigest()) == before {
		t.Fatal("a new approved digest kept the old proof's identity")
	}
	if got, err := fileSHA256(cfg.AgentCLI); err != nil || got != f.settings.AgentCLISHA256 {
		t.Fatalf("the earlier digest's copy after a new pin = %q, %v", got, err)
	}
}

func TestClaudePinUpgradeNeedsAFreshProof(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	account := Account{Home: f.home, UserTemp: f.home, UserCache: f.home}
	strict, err := NewConfig(f.settings, account, f.state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := New(strict, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(f.configure(t), &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if earlier.ConfigurationDigest() == upgraded.ConfigurationDigest() {
		t.Fatal("running the retained copy kept a proof made against the vendor's path")
	}
}

func TestClaudePinRepairsOnlyFromApprovedBytes(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	moved := filepath.Join(filepath.Dir(f.version), "moved")
	if err := os.Rename(f.version, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, f.link); err != nil {
		t.Fatal(err)
	}
	cfg := f.configure(t)
	if err := cfg.checkAgentPin(); err != nil {
		t.Fatalf("a fresh install whose approved build moved under the vendor link: %v", err)
	}
	if err := os.Chmod(cfg.AgentCLI, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cfg.checkAgentPin(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(cfg.AgentCLI); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("retained copy after its mode changed = %v, %v", info, err)
	}

	execfixture.Write(t, moved, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	if err := os.Chmod(cfg.AgentCLI, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.AgentCLI, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	var failed *ConformanceFailure
	err := (&Backend{cfg: cfg}).pinRefusal()
	if !errors.As(err, &failed) || failed.Check != CheckAgentCLIPin ||
		!strings.Contains(failed.Reason, f.settings.AgentCLISHA256) || !strings.Contains(failed.Reason, "refresh-cordon") {
		t.Fatalf("a damaged copy with no approved bytes = %v, want the agent CLI pin unproven", err)
	}
	if body, err := os.ReadFile(cfg.AgentCLI); err != nil || string(body) != "damaged" {
		t.Fatalf("unapproved bytes replaced the damaged copy: %q, %v", body, err)
	}
	entries, err := os.ReadDir(filepath.Dir(cfg.AgentCLI))
	if err != nil || len(entries) != 1 {
		t.Fatalf("a refused repair left staging behind: %v, %v", entries, err)
	}

	execfixture.Write(t, moved, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	digestDir := filepath.Dir(cfg.AgentCLI)
	elsewhere := filepath.Join(filepath.Dir(f.state), "elsewhere")
	if err := os.Rename(digestDir, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, digestDir); err != nil {
		t.Fatal(err)
	}
	if err := cfg.checkAgentPin(); err == nil {
		t.Fatal("a redirected retained directory passed the pin check")
	}
}

func TestConcurrentClaudePinRepairsPublishOneApprovedCopy(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	cfg := f.configure(t)
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() { errs <- cfg.checkAgentPin() }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got, err := fileSHA256(cfg.AgentCLI); err != nil || got != f.settings.AgentCLISHA256 {
		t.Fatalf("retained digest = %q, %v", got, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(cfg.AgentCLI)); err != nil || len(entries) != 1 {
		t.Fatalf("concurrent repairs left %v, %v", entries, err)
	}
}

func TestEveryStartRunsTheRetainedClaudeAfterItsSourceIsGone(t *testing.T) {
	t.Parallel()
	base := codexConfig(t)
	source := filepath.Join(base.Home, "bin", "claude")
	execfixture.Write(t, source, []byte("the approved agent CLI"), 0o700)
	digest, err := fileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	base.agentSource, base.AgentCLISHA256 = source, digest
	base.AgentCLI = retainedClaudePath(filepath.Dir(base.RunsRoot), digest, false)
	if err := base.checkAgentPin(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	type start func(*testing.T, *Backend) error
	for name, run := range map[string]start{
		"approval questions": func(t *testing.T, b *Backend) error { return b.askBeforeJob(t.Context(), false) },
		"writer": func(t *testing.T, b *Backend) error {
			_, err := b.Launch(t.Context(), request("run-writer"))
			return err
		},
		"Claude review": func(t *testing.T, b *Backend) error {
			token, err := runnerio.NewSetupToken([]byte(fixtureToken))
			if err != nil {
				t.Fatal(err)
			}
			_, err = b.Review(t.Context(), ReviewRequest{
				Class: domain.BackendCordonedHostProcess, RunID: "run-review", Repository: "owner/repo", BaseRef: "main",
				HeadSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte("review"),
				Instructions: []byte("# Review instructions\n"), Token: token, Checkout: &fakeSeeder{},
			})
			return err
		},
		"Codex review": func(t *testing.T, b *Backend) error {
			_, err := b.CodexReview(t.Context(), codexReviewRequest(t, "run-codex-review"))
			return err
		},
		"check": func(t *testing.T, b *Backend) error {
			_, err := b.Check(t.Context(), checkRequest("run-check"))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
					if n := len(spec.argv); n >= 3 && slices.Equal(spec.argv[n-3:n-1], probeVerb) {
						_, _ = spec.stdout.Write([]byte(everyCheckPasses(specOf(spec))))
					}
					p.exit(0)
				}}
				b := fakeBackend(t, base, l)
				b.programs = askedPrograms(base, b.class)
				testSuite(t, b)
				declared(t, b)
				if err := run(t, b); err != nil {
					t.Fatalf("a start after the source was removed: %v", err)
				}
				if !declares(b) || len(l.specs) == 0 {
					t.Fatalf("the start withdrew its proof or started nothing: %d starts", len(l.specs))
				}
				var ranRetained bool
				for _, spec := range l.specs {
					programs := slices.Clone(spec.argv)
					for _, q := range specOf(spec).Programs {
						programs = append(programs, q.Program)
					}
					if slices.Contains(programs, source) {
						t.Fatalf("a start ran the removed source: %q", programs)
					}
					ranRetained = ranRetained || slices.Contains(programs, base.AgentCLI)
				}
				if !ranRetained {
					t.Fatal("no start ran or asked the retained Claude")
				}
			})
		})
	}
}

func TestClaudeBundlePinKeepsItsSignedFilesTogether(t *testing.T) {
	t.Parallel()
	f := newClaudePinFixture(t)
	sourceApp := filepath.Join(filepath.Dir(f.version), "bundles", "1@a", "claude.app")
	signed := map[string]string{"Info.plist": "plist", filepath.Join("_CodeSignature", "CodeResources"): "seal"}
	writeSource := func(files map[string]string) {
		t.Helper()
		for name, body := range files {
			path := filepath.Join(sourceApp, "Contents", name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		executable := filepath.Join(sourceApp, "Contents", "MacOS", claudeName)
		if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
			t.Fatal(err)
		}
		execfixture.Write(t, executable, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	}
	writeSource(map[string]string{"Info.plist": "plist", filepath.Join("_CodeSignature", "CodeResources"): "seal", "CodeResources": "unbound"})
	f.settings.AgentCLI = filepath.Join(sourceApp, "Contents", "MacOS", claudeName)
	linked := f
	linked.settings.AgentCLI = filepath.Join(f.home, "bin", claudeName)
	if err := os.MkdirAll(filepath.Dir(linked.settings.AgentCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.settings.AgentCLI, linked.settings.AgentCLI); err != nil {
		t.Fatal(err)
	}
	cfg := f.configure(t)
	if got := linked.configure(t).AgentCLI; got != cfg.AgentCLI {
		t.Fatalf("a linked agent_cli retains at %q, its target at %q", got, cfg.AgentCLI)
	}
	cfg.agentSigned = func(path string) error {
		app, _ := claudeBundle(path)
		for name, want := range signed {
			if got, err := os.ReadFile(filepath.Join(app, "Contents", name)); err != nil || string(got) != want { //nolint:gosec // G304: a test-owned bundle
				return errors.New("the seal doesn't cover " + name)
			}
		}
		return nil
	}
	t.Run("launcher repairs serialize and preserve unrelated files", func(t *testing.T) {
		remote := linked
		remote.state = filepath.Join(f.state, "launcher")
		if err := PrepareLauncherRoot(remote.state); err != nil {
			t.Fatal(err)
		}
		pin := remote.launcher(t)
		pin.agentSigned = cfg.agentSigned
		if err := pin.RetainLauncherClaude(); err != nil {
			t.Fatal(err)
		}
		app, _ := claudeBundle(pin.AgentCLI)
		partial := filepath.Join(filepath.Dir(app), ".claude.app-interrupted")
		if err := os.Rename(app, partial); err != nil {
			t.Fatal(err)
		}
		if err := pin.VerifyLauncherClaude(); err == nil {
			t.Fatal("accepted an unpublished stage")
		}
		if err := pin.RetainLauncherClaude(); err != nil {
			t.Fatal(err)
		}
		plist := filepath.Join(app, "Contents", "Info.plist")
		if err := os.Remove(plist); err != nil {
			t.Fatal(err)
		}
		writeSource(map[string]string{"Info.plist": "another build"})
		if err := pin.RetainLauncherClaude(); err == nil || !strings.Contains(err.Error(), "seal") {
			t.Fatalf("bad source signature: %v", err)
		}
		if _, err := os.Lstat(plist); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("published a failed repair: %v", err)
		}
		writeSource(signed)
		errs := make(chan error, 8)
		for range cap(errs) {
			go func() { errs <- pin.RetainLauncherClaude() }()
		}
		for range cap(errs) {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if err := pin.VerifyLauncherClaude(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(partial); err != nil {
			t.Fatalf("repair disturbed a different stage: %v", err)
		}
	})
	if want := filepath.Join(f.state, retainedToolsDir, f.settings.AgentCLISHA256, "claude.app", "Contents", "MacOS", claudeName); cfg.AgentCLI != want || cfg.Path[0] != filepath.Dir(want) {
		t.Fatalf("retained %q with PATH %q, want the bundle's executable at %q", cfg.AgentCLI, cfg.Path, want)
	}
	if err := (&Backend{cfg: cfg}).pinRefusal(); err != nil {
		t.Fatal(err)
	}
	retainedApp, _ := claudeBundle(cfg.AgentCLI)
	if _, err := os.Lstat(filepath.Join(retainedApp, "Contents", "CodeResources")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("kept a file the signature doesn't bind: %v", err)
	}
	if err := os.RemoveAll(sourceApp); err != nil {
		t.Fatal(err)
	}
	if err := (&Backend{cfg: cfg}).pinRefusal(); err != nil {
		t.Fatalf("the retained bundle after its source was removed: %v", err)
	}
	if got := linked.configure(t).AgentCLI; got != cfg.AgentCLI {
		t.Fatalf("a dangling linked agent_cli retains at %q, not the kept bundle %q", got, cfg.AgentCLI)
	}
	if err := os.Remove(linked.settings.AgentCLI); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.version, linked.settings.AgentCLI); err != nil {
		t.Fatal(err)
	}
	if got := linked.configure(t).AgentCLI; got != cfg.AgentCLI {
		t.Fatalf("a linked agent_cli moved to a lone build retains at %q, not the kept bundle %q", got, cfg.AgentCLI)
	}

	writeSource(signed)
	for name := range signed {
		path := filepath.Join(retainedApp, "Contents", name)
		for damage, apply := range map[string]func() error{
			"removed": func() error { return os.Remove(path) },
			"rewritten": func() error {
				if err := os.Chmod(path, 0o600); err != nil {
					return err
				}
				return os.WriteFile(path, []byte("tampered"), 0o600)
			},
			"a link": func() error {
				elsewhere := filepath.Join(f.home, "seal-"+filepath.Base(name))
				if err := os.WriteFile(elsewhere, []byte(signed[name]), 0o600); err != nil {
					return err
				}
				if err := os.Remove(path); err != nil {
					return err
				}
				return os.Symlink(elsewhere, path)
			},
		} {
			if err := apply(); err != nil {
				t.Fatal(err)
			}
			if err := cfg.checkAgentPin(); err != nil {
				t.Fatalf("repairing %s %s: %v", name, damage, err)
			}
			info, err := os.Lstat(path)
			if got, readErr := os.ReadFile(path); err != nil || readErr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o400 || string(got) != signed[name] { //nolint:gosec // G304: a test-owned bundle
				t.Fatalf("%s after it was %s = %v, %q", name, damage, info, got)
			}
		}
	}

	writeSource(map[string]string{"Info.plist": "another build's plist"})
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.version, f.link); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, f.version, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	damaged := filepath.Join(retainedApp, "Contents", "Info.plist")
	if err := os.Remove(damaged); err != nil {
		t.Fatal(err)
	}
	err := cfg.checkAgentPin()
	if err == nil || !strings.Contains(err.Error(), "the seal doesn't cover Info.plist") || !strings.Contains(err.Error(), "not laid out like the approved build") {
		t.Fatalf("repair from a mismatched bundle or a lone copy = %v, want both refused", err)
	}
	if _, statErr := os.Lstat(damaged); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a refused repair replaced the damaged bundle: %v", statErr)
	}
	if entries, err := os.ReadDir(filepath.Dir(retainedApp)); err != nil || len(entries) != 1 {
		t.Fatalf("a refused repair left staging behind: %v, %v", entries, err)
	}
}

func TestPreparePrivateClaudeCopyRefusesABundleMissingASignedFile(t *testing.T) {
	t.Parallel()
	for _, missing := range claudeBundleCompanions {
		t.Run(filepath.Base(missing), func(t *testing.T) {
			t.Parallel()
			app := filepath.Join(t.TempDir(), claudeAppName)
			for _, name := range claudeBundleCompanions {
				path := filepath.Join(app, "Contents", name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if name == missing {
					continue
				}
				if err := os.WriteFile(path, []byte("signed"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			executable := filepath.Join(app, "Contents", "MacOS", claudeName)
			if path, err := PreparePrivateClaudeCopy(executable, t.TempDir()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a bundle without %s prepared %q, %v", missing, path, err)
			}
		})
	}
}

func TestRetainedClaudeServesTheFirstProofAfterItsSourceGoes(t *testing.T) {
	t.Parallel()
	for name, bundled := range map[string]bool{"standalone": false, "bundled": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newClaudePinFixture(t)
			approved := []byte("#!/bin/sh\nexit 2\n")
			source := filepath.Join(filepath.Dir(f.version), "2.1.0")
			if bundled {
				source = filepath.Join(filepath.Dir(f.version), "bundles", "2.1.0@a", "claude.app", "Contents", "MacOS", claudeName)
			}
			var refuseSignature error
			vendor := ClaudePinSource(f.home)
			vendor.WatchTop = f.home
			vendor.Signed = func(path string) error {
				if app, ok := claudeBundle(path); ok {
					for _, companion := range claudeBundleCompanions {
						if body, err := os.ReadFile(filepath.Join(app, "Contents", companion)); err != nil || string(body) != "sealed "+companion { //nolint:gosec // G304: a test-owned bundle
							return errors.New("the seal doesn't cover " + companion)
						}
					}
				}
				return refuseSignature
			}
			install := func() {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
					t.Fatal(err)
				}
				execfixture.Write(t, source, approved, 0o755)
				if bundled {
					for _, companion := range claudeBundleCompanions {
						path := filepath.Join(source, "..", "..", companion)
						if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte("sealed "+companion), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := os.Remove(f.link); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(source, f.link); err != nil {
					t.Fatal(err)
				}
			}
			discover := func() PinDiscovery {
				t.Helper()
				d, err := DiscoverPins(vendor, nil)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			install()
			d := discover()
			digest := d.Pins.AgentCLISHA256
			target := retainedClaudePath(f.state, digest, bundled)
			digestDir := filepath.Dir(retainedToolPath(f.state, digest, claudeName))
			refused := func(d PinDiscovery, want string) {
				t.Helper()
				if err := d.RetainClaude(f.state); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("RetainClaude = %v, want a refusal naming %q", err, want)
				}
				if entries, err := os.ReadDir(digestDir); err != nil && !errors.Is(err, os.ErrNotExist) || len(entries) != 0 {
					t.Fatalf("a refused copy left %v, %v", entries, err)
				}
			}

			refused(PinDiscovery{Pins: d.Pins}, "verified no Claude build")
			forged := d
			forged.Pins.AgentCLISHA256 = strings.Repeat("a", 64)
			refused(forged, "not the Claude build the discovery verified")
			forged = d
			forged.Pins.AgentCLI = f.version
			refused(forged, "not the Claude build the discovery verified")

			execfixture.Write(t, source, []byte("#!/bin/sh\nexit 3\n"), 0o755)
			refused(d, "does not match")
			install()
			if bundled {
				d = discover()
				for _, companion := range claudeBundleCompanions {
					path := filepath.Join(source, "..", "..", companion)
					if err := os.WriteFile(path, []byte("altered"), 0o600); err != nil {
						t.Fatal(err)
					}
					refused(d, "the seal doesn't cover "+companion)
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					refused(d, "no such file")
					install()
				}
				refuseSignature = errors.New("no vendor signature")
				refused(d, "no vendor signature")
				refuseSignature = nil
				if err := os.MkdirAll(digestDir, 0o700); err != nil {
					t.Fatal(err)
				}
				execfixture.Write(t, filepath.Join(digestDir, claudeName), approved, 0o500)
			}

			d = discover()
			if err := d.RetainClaude(f.state); err != nil {
				t.Fatal(err)
			}
			first, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.RetainClaude(f.state); err != nil {
				t.Fatal(err)
			}
			if again, err := os.Stat(target); err != nil || !os.SameFile(first, again) {
				t.Fatalf("a valid copy was not reused: %v, %v", again, err)
			}

			damaged := target
			if bundled {
				damaged = filepath.Join(target, "..", "..", "Info.plist")
			}
			if err := os.Chmod(damaged, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(damaged, []byte("altered"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := d.RetainClaude(f.state); err != nil {
				t.Fatalf("replacing an altered copy from the verified build: %v", err)
			}

			refuseSignature = errors.New("no vendor signature")
			if _, err := DiscoverPins(vendor, nil); err == nil || !strings.Contains(err.Error(), "no vendor signature") {
				t.Fatalf("a kept copy bypassed the source's signature: %v", err)
			}
			refuseSignature = nil
			if err := os.Remove(f.link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(f.version, f.link); err != nil {
				t.Fatal(err)
			}
			if err := d.Recheck(); err == nil {
				t.Fatal("a kept copy bypassed the recheck of a moved vendor link")
			}
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}

			f.settings.AgentCLI, f.settings.AgentCLISHA256 = d.Pins.AgentCLI, digest
			cfg := f.configure(t)
			cfg.agentSigned = vendor.Signed
			b, err := New(cfg, &fakeSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			if declares(b) {
				t.Fatal("a kept copy declared the cordon before a proof")
			}
			if err := testSuite(t, b).preconditions(); err != nil {
				t.Fatalf("the first proof after the approved build was removed: %v", err)
			}
			if body, err := os.ReadFile(cfg.AgentCLI); cfg.AgentCLI != target || err != nil || string(body) != string(approved) {
				t.Fatalf("the first proof runs %q holding %q, %v; want the approved build at %q", cfg.AgentCLI, body, err, target)
			}
			if pins := b.Pins(); pins != d.Pins {
				t.Fatalf("running pins = %+v, want the approved %+v", pins, d.Pins)
			}
		})
	}
}
