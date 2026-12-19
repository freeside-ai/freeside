package cordon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var instructionBase = map[string]string{
	"CLAUDE.md":         "# Root\n@docs/extra.md\nUse tabs in the root.\n",
	"docs/extra.md":     "Imported from the root.\n",
	"pkg/sub/CLAUDE.md": "# Sub\nFence with ``` here.\n",
	"README.md":         "not an instruction\n",
}

const hostInstructionBody = "# Host\nBe terse on this host.\n"

func writeInstructionTree(dir string, files map[string]string) error {
	for rel, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

type instructionSeeder struct {
	files map[string]string
	links map[string]string
	calls *int
}

func (s instructionSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if s.calls != nil {
		*s.calls++
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if err := writeInstructionTree(dir, s.files); err != nil {
		return err
	}
	for rel, target := range s.links {
		if err := os.Symlink(target, filepath.Join(dir, rel)); err != nil {
			return err
		}
	}
	return nil
}

func hostInstructions(body string) runnerio.VendorInstructions {
	sum := sha256.Sum256([]byte(body))
	return runnerio.VendorInstructions{
		Vendor: domain.AgentVendorClaude, Present: true,
		Digest: domain.Digest(contentaddr.Format(sum[:])), Body: []byte(body),
	}
}

func TestLaunchGivesTheAgentTheBundleWardComposes(t *testing.T) {
	t.Parallel()
	seeded := map[string]string{".git/CLAUDE.md": "git metadata, never an instruction\n"}
	for rel, body := range instructionBase {
		seeded[rel] = body
	}
	base := t.TempDir()
	if err := writeInstructionTree(base, instructionBase); err != nil {
		t.Fatal(err)
	}
	absent := runnerio.VendorInstructions{Vendor: domain.AgentVendorClaude}
	for name, tc := range map[string]struct {
		class domain.RunnerBackendClass
		host  runnerio.VendorInstructions
	}{
		"a host instruction":  {domain.BackendCordonedHostProcess, hostInstructions(hostInstructionBody)},
		"no host instruction": {domain.BackendCordonedHostProcess, absent},
		"a Simulator class":   {domain.BackendUncordonedSimulatorHostProcess, hostInstructions(hostInstructionBody)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			want, err := runnerio.ComposeClaudeInstructions(base, tc.host)
			if err != nil {
				t.Fatalf("runnerio.ComposeClaudeInstructions: %v", err)
			}
			if tc.class.NeedsSimulator() {
				want = []byte(string(want) + "\n" + simulatorInstructions)
			}
			synctest.Test(t, func(t *testing.T) {
				l := &fakeLauncher{host: newFakeHost(), simulator: ownedHost("another-run"), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
				b, err := NewForClass(cfg, tc.class, instructionSeeder{files: seeded})
				if err != nil {
					t.Fatal(err)
				}
				useFakes(b, l)
				req := request("run-given")
				req.Class, req.HostInstructions = tc.class, tc.host
				if _, err := b.Launch(t.Context(), req); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				lay := layoutFor(cfg.RunsRoot, "run-given")
				got, err := os.ReadFile(lay.instructions)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Fatalf("the launch's instructions =\n%s\nwant ward's bundle\n%s", got, want)
				}
				agent := l.specs[1]
				flag := slices.Index(agent.argv, cliInstructions)
				if flag < 0 || agent.argv[flag+1] != lay.instructions {
					t.Fatalf("agent argv %q doesn't name %s after %s", agent.argv, lay.instructions, cliInstructions)
				}
				if within(lay.instructions, lay.runRoot) || filepath.Dir(lay.instructions) != filepath.Join(cfg.RunsRoot, "run-given", "given") {
					t.Fatalf("the instructions sit at %s, inside what the run may write", lay.instructions)
				}
				for _, spec := range l.specs {
					for _, field := range slices.Concat(spec.argv, spec.env) {
						for _, text := range []string{"Be terse on this host", "Use tabs in the root", "Simulator on this Mac"} {
							if strings.Contains(field, text) {
								t.Fatalf("a process's argv or environment holds instruction text: %q", field)
							}
						}
					}
				}
			})
		})
	}
}

func TestLaunchRefusesInstructionsItCantVouchFor(t *testing.T) {
	t.Parallel()
	wrongDigest := hostInstructions(hostInstructionBody)
	wrongDigest.Body = []byte("# Host\nSomething else.\n")
	undeclared := runnerio.VendorInstructions{Vendor: domain.AgentVendorClaude, Body: []byte(hostInstructionBody)}
	codex := hostInstructions(hostInstructionBody)
	codex.Vendor = domain.AgentVendorCodex
	for name, host := range map[string]runnerio.VendorInstructions{
		"no stated instruction or absence": {},
		"another vendor's":                 codex,
		"a body its digest doesn't name":   wrongDigest,
		"a body declared absent":           undeclared,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l, seeds := &fakeLauncher{host: newFakeHost()}, 0
				b, err := New(cfg, instructionSeeder{files: instructionBase, calls: &seeds})
				if err != nil {
					t.Fatal(err)
				}
				useFakes(b, l)
				req := request("run-unvouched")
				req.HostInstructions = host
				if _, err := b.Launch(t.Context(), req); err == nil {
					t.Fatal("Launch succeeded")
				}
				if len(l.specs) != 0 || seeds != 0 {
					t.Fatalf("started %d processes and seeded %d times", len(l.specs), seeds)
				}
				if _, err := os.Stat(filepath.Join(cfg.RunsRoot, "run-unvouched")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the launch directory exists: %v", err)
				}
			})
		})
	}
}

func TestLaunchStartsNothingOverABaseWardsComposerRefuses(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		b, err := New(cfg, instructionSeeder{
			files: map[string]string{"real.md": "# Elsewhere\n"},
			links: map[string]string{"CLAUDE.md": "real.md"},
		})
		if err != nil {
			t.Fatal(err)
		}
		useFakes(b, l)
		if _, err := b.Launch(t.Context(), request("run-linked")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Launch = %v, want the composer's symbolic-link refusal", err)
		}
		if len(l.specs) != 0 {
			t.Fatalf("a launch with no instructions started %d processes", len(l.specs))
		}
		if _, err := os.Lstat(layoutFor(cfg.RunsRoot, "run-linked").instructions); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused launch left an instruction file: %v", err)
		}
	})
}

func TestComposeCodexInstructionsPrefersOverrideAndIncludesHostOrAbsence(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := writeInstructionTree(root, map[string]string{
		"AGENTS.md":          "root agents\n",
		"AGENTS.override.md": "root override\n",
		"sub/AGENTS.md":      "sub agents\n",
		".git/AGENTS.md":     "git ignored\n",
	}); err != nil {
		t.Fatal(err)
	}

	hostBody := []byte("host codex rules\n")
	bundle, err := composeCodexInstructions(root, runnerio.VendorInstructions{
		Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile,
		Present: true, Digest: domain.Digest(contentaddr.Sum(hostBody)), Body: hostBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	has := func(body []byte, needle string) bool { return bytes.Contains(body, []byte(needle)) }
	for _, want := range []string{"root override", "sub agents", "host codex rules"} {
		if !has(bundle, want) {
			t.Fatalf("bundle missing %q:\n%s", want, bundle)
		}
	}
	for _, unwanted := range []string{"root agents", "git ignored"} {
		if has(bundle, unwanted) {
			t.Fatalf("bundle unexpectedly included %q:\n%s", unwanted, bundle)
		}
	}

	absent, err := composeCodexInstructions(root, runnerio.VendorInstructions{
		Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile, Present: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !has(absent, "No operator-host instruction file was admitted") {
		t.Fatalf("absent bundle did not record explicit absence:\n%s", absent)
	}

	if _, err := composeCodexInstructions(root, runnerio.VendorInstructions{
		Vendor: domain.AgentVendorClaude, Delivery: domain.VendorInstructionDeliveryAppendFile,
	}); err == nil {
		t.Fatal("composeCodexInstructions accepted Claude instructions")
	}

	badHost := []byte{0xff, 0xfe}
	if _, err := composeCodexInstructions(root, runnerio.VendorInstructions{
		Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile,
		Present: true, Digest: domain.Digest(contentaddr.Sum(badHost)), Body: badHost,
	}); err == nil {
		t.Fatal("composeCodexInstructions accepted invalid UTF-8 host instructions")
	}

	badRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(badRoot, "AGENTS.md"), []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := composeCodexInstructions(badRoot, runnerio.VendorInstructions{
		Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile, Present: false,
	}); err == nil {
		t.Fatal("composeCodexInstructions accepted invalid UTF-8 repo instructions")
	}
}
